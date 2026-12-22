package workers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gen2brain/webp"

	"github.com/carloseur24/fastcatalog-api/internal/jobs"
)

type fakeGoogleDrive struct {
	t            *testing.T
	mu           sync.Mutex
	files        map[string]*driveFile
	children     map[string][]string
	bodies       map[string][]byte
	uploads      []string
	updates      []string
	deleted      []string
	rootID       string
	optID        string
	originalID   string
	originalTime string
	nextID       int
	imageBytes   []byte
}

func newFakeGoogleDrive(t *testing.T) *fakeGoogleDrive {
	t.Helper()
	imageBytes := sampleImage(t, 800, 600, false)
	f := &fakeGoogleDrive{
		t:            t,
		files:        map[string]*driveFile{},
		children:     map[string][]string{},
		bodies:       map[string][]byte{},
		rootID:       "root1234567890",
		originalID:   "orig1234567890",
		originalTime: "2026-01-01T00:00:00Z",
		imageBytes:   imageBytes,
	}
	f.files[f.originalID] = &driveFile{
		ID:           f.originalID,
		Name:         "producto.png",
		MimeType:     "image/png",
		Size:         strconv.Itoa(len(imageBytes)),
		ModifiedTime: f.originalTime,
	}
	f.bodies[f.originalID] = imageBytes
	f.children[f.rootID] = []string{f.originalID}
	return f
}

var parentPattern = regexp.MustCompile(`^'([^']+)' in parents`)

func (f *fakeGoogleDrive) listFor(parentID, nameFilter, mimeFilter string) []driveFile {
	var out []driveFile
	for _, id := range f.children[parentID] {
		file := f.files[id]
		if file == nil {
			continue
		}
		if nameFilter != "" && file.Name != nameFilter {
			continue
		}
		if mimeFilter != "" && file.MimeType != mimeFilter {
			continue
		}
		out = append(out, *file)
	}
	return out
}

func (f *fakeGoogleDrive) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"token","token_type":"Bearer","expires_in":3600}`))
		case r.URL.Path == "/v1/public/catalog":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"items":[{"sku":"SKU-1","images":["%s"],"media":[]}],"next_cursor":""}`, f.originalID)
		case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files":
			q := r.URL.Query().Get("q")
			parent := f.rootID
			if match := parentPattern.FindStringSubmatch(q); len(match) == 2 {
				parent = match[1]
			}
			nameFilter := ""
			if strings.Contains(q, "name = '") {
				parts := strings.Split(strings.Split(q, "name = '")[1], "'")
				nameFilter = parts[0]
			}
			mimeFilter := ""
			if strings.Contains(q, "mimeType = '") {
				parts := strings.Split(strings.Split(q, "mimeType = '")[1], "'")
				mimeFilter = parts[0]
			}
			response := map[string]any{"files": f.listFor(parent, nameFilter, mimeFilter)}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(response)
		case r.Method == http.MethodPost && r.URL.Path == "/drive/v3/files":
			var body struct {
				Name     string   `json:"name"`
				MimeType string   `json:"mimeType"`
				Parents  []string `json:"parents"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := "opt1234567890"
			f.files[id] = &driveFile{ID: id, Name: body.Name, MimeType: body.MimeType}
			if len(body.Parents) > 0 {
				f.children[body.Parents[0]] = append(f.children[body.Parents[0]], id)
			}
			f.optID = id
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"%s"}`, id)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/drive/v3/files/"):
			id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
			if r.URL.Query().Get("alt") == "media" {
				body, ok := f.bodies[id]
				if !ok {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(body)
				return
			}
			file := f.files[id]
			if file == nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(file)
		case r.Method == http.MethodPost && r.URL.Path == "/upload/drive/v3/files":
			meta, media, mimeType := f.readMultipart(w, r)
			var metadata struct {
				Name    string   `json:"name"`
				Parents []string `json:"parents"`
			}
			if err := json.Unmarshal(meta, &metadata); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.nextID++
			id := fmt.Sprintf("upload%06d", f.nextID)
			parent := f.optID
			if len(metadata.Parents) > 0 {
				parent = metadata.Parents[0]
			}
			f.files[id] = &driveFile{
				ID:           id,
				Name:         metadata.Name,
				MimeType:     mimeType,
				Size:         strconv.Itoa(len(media)),
				ModifiedTime: "2026-03-01T00:00:00Z",
			}
			f.bodies[id] = media
			f.children[parent] = append(f.children[parent], id)
			f.uploads = append(f.uploads, metadata.Name)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "name": metadata.Name})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/upload/drive/v3/files/"):
			id := strings.TrimPrefix(r.URL.Path, "/upload/drive/v3/files/")
			_, media, mimeType := f.readMultipart(w, r)
			file := f.files[id]
			if file == nil {
				http.NotFound(w, r)
				return
			}
			f.bodies[id] = media
			file.MimeType = mimeType
			file.Size = strconv.Itoa(len(media))
			f.updates = append(f.updates, id)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "name": file.Name})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/drive/v3/files/"):
			id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
			delete(f.files, id)
			delete(f.bodies, id)
			f.deleted = append(f.deleted, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
}

func (f *fakeGoogleDrive) readMultipart(w http.ResponseWriter, r *http.Request) ([]byte, []byte, string) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil, nil, ""
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	metaPart, err := reader.NextPart()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil, nil, ""
	}
	meta, _ := io.ReadAll(metaPart)
	mediaPart, err := reader.NextPart()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil, meta, ""
	}
	media, _ := io.ReadAll(mediaPart)
	mimeType := mediaPart.Header.Get("Content-Type")
	if mimeType == "" {
		mimeType = metaPart.Header.Get("Content-Type")
	}
	return meta, media, mimeType
}

func (f *fakeGoogleDrive) removeOriginal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, f.originalID)
	delete(f.bodies, f.originalID)
	var remaining []string
	for _, id := range f.children[f.rootID] {
		if id != f.originalID {
			remaining = append(remaining, id)
		}
	}
	f.children[f.rootID] = remaining
}

func newImagesWorker(t *testing.T, server *httptest.Server, manifestPath string) *Worker {
	t.Helper()
	env := map[string]string{
		"GOOGLE_OAUTH_CLIENT_ID":         "client",
		"GOOGLE_OAUTH_CLIENT_SECRET":     "secret",
		"GOOGLE_OAUTH_REFRESH_TOKEN":     "refresh",
		"GOOGLE_DRIVE_CATALOG_FOLDER_ID": "root1234567890",
		"IMAGE_OPTIMIZATION_MANIFEST":    manifestPath,
		"FC_API_URL":                     server.URL,
	}
	return New(Options{
		Env:             func(key string) string { return env[key] },
		Logger:          discard(),
		HTTPClient:      server.Client(),
		RetryBase:       time.Millisecond,
		DriveBase:       server.URL + "/drive/v3",
		DriveUploadBase: server.URL + "/upload/drive/v3",
		CatalogBase:     server.URL,
		OAuthEndpoint:   oauthTestEndpoint(server.URL),
	})
}

func TestImagesOptimizeApplySkipRefreshAndPrune(t *testing.T) {
	fake := newFakeGoogleDrive(t)
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	manifestPath := filepath.Join(t.TempDir(), "image-optimization.csv")
	worker := newImagesWorker(t, server, manifestPath)

	result, err := worker.ImagesOptimize(context.Background(), jobs.Job{Payload: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	out := result.(optimizeResult)
	if out.Mode != "apply" || out.Created != 4 || out.Failed != 0 || out.ToProcess != 1 {
		t.Fatalf("apply result = %+v", out)
	}
	if len(fake.uploads) != 4 {
		t.Fatalf("uploads = %v, want 4", fake.uploads)
	}
	if fake.optID == "" {
		t.Fatal("_optimized folder was not created")
	}

	raw, err := os.ReadFile(manifestPath) //nolint:gosec // path is inside t.TempDir().
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	rows, err := parseManifest(string(raw))
	if err != nil || len(rows) != 1 {
		t.Fatalf("manifest rows = %+v, err=%v", rows, err)
	}
	if rows[0].W200 == "" || rows[0].W400 == "" || rows[0].W800 == "" || rows[0].HeroJPG == "" || rows[0].SKUs != "SKU-1" {
		t.Fatalf("manifest row = %+v", rows[0])
	}

	// Verify uploaded renditions are valid images at the expected dimensions.
	for _, id := range fake.children[fake.optID] {
		file := fake.files[id]
		body := fake.bodies[id]
		switch file.MimeType {
		case "image/webp":
			img, err := webp.Decode(bytes.NewReader(body))
			if err != nil {
				t.Fatalf("decode %s: %v", file.Name, err)
			}
			if img.Bounds().Dx() > 800 || img.Bounds().Dy() <= 0 {
				t.Fatalf("%s bounds = %v", file.Name, img.Bounds())
			}
		case "image/jpeg":
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
			if err != nil || cfg.Width != 800 || cfg.Height != 600 {
				t.Fatalf("hero config = %+v err=%v", cfg, err)
			}
		}
	}

	// Second run over unchanged Drive is a no-op.
	second, err := worker.ImagesOptimize(context.Background(), jobs.Job{Payload: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	secondOut := second.(optimizeResult)
	if !secondOut.Skipped || secondOut.ToProcess != 0 || len(fake.uploads) != 4 {
		t.Fatalf("second result = %+v uploads=%d", secondOut, len(fake.uploads))
	}

	// A newer original + refresh updates the four renditions in place.
	fake.mu.Lock()
	fake.files[fake.originalID].ModifiedTime = "2026-04-01T00:00:00Z"
	fake.mu.Unlock()
	refreshed, err := worker.ImagesOptimize(context.Background(), jobs.Job{Payload: json.RawMessage(`{"refresh":true}`)})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	refreshOut := refreshed.(optimizeResult)
	if refreshOut.Updated != 4 || len(fake.uploads) != 4 || len(fake.updates) != 4 {
		t.Fatalf("refresh result = %+v uploads=%d updates=%d", refreshOut, len(fake.uploads), len(fake.updates))
	}

	// Removing the original and running prune deletes every orphan rendition.
	fake.removeOriginal()
	pruned, err := worker.ImagesOptimize(context.Background(), jobs.Job{Payload: json.RawMessage(`{"prune_orphans":true}`)})
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	pruneOut := pruned.(optimizeResult)
	if pruneOut.Pruned != 4 || len(fake.deleted) != 4 {
		t.Fatalf("prune result = %+v deleted=%v", pruneOut, fake.deleted)
	}
}

func TestImagesOptimizeDryRunDoesNotWriteDrive(t *testing.T) {
	fake := newFakeGoogleDrive(t)
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	manifestPath := filepath.Join(t.TempDir(), "image-optimization.csv")
	worker := newImagesWorker(t, server, manifestPath)

	result, err := worker.ImagesOptimize(context.Background(), jobs.Job{Payload: json.RawMessage(`{"apply":false}`)})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	out := result.(optimizeResult)
	if out.Mode != "dry_run" || out.Created != 0 || out.ToProcess != 1 || len(fake.uploads) != 0 {
		t.Fatalf("dry-run result = %+v uploads=%v", out, fake.uploads)
	}
	raw, err := os.ReadFile(manifestPath) //nolint:gosec // path is inside t.TempDir().
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	rows, err := parseManifest(string(raw))
	if err != nil || len(rows) != 1 || rows[0].W200 != "" || rows[0].SKUs != "SKU-1" {
		t.Fatalf("dry-run manifest = %+v err=%v", rows, err)
	}
}

func TestParseImagesOptimizePayloadValidation(t *testing.T) {
	if _, _, _, _, _, err := parseImagesOptimizePayload(json.RawMessage(`not-json`)); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	if _, _, _, _, _, err := parseImagesOptimizePayload(json.RawMessage(`{"limit":0}`)); err == nil {
		t.Fatal("limit 0 accepted")
	}
	apply, refresh, prune, limit, manifest, err := parseImagesOptimizePayload(json.RawMessage(`{"apply":false,"refresh":true,"pruneOrphans":true,"limit":3,"manifest":"x.csv"}`))
	if err != nil || apply || !refresh || !prune || limit != 3 || manifest != "x.csv" {
		t.Fatalf("payload parsed = %v %v %v %d %q %v", apply, refresh, prune, limit, manifest, err)
	}
	apply, _, _, limit, _, err = parseImagesOptimizePayload(nil)
	if err != nil || !apply || limit != -1 {
		t.Fatalf("default payload = %v %d %v", apply, limit, err)
	}
	_ = strings.TrimSpace
}
