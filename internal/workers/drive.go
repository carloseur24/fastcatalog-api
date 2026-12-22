package workers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
)

const folderMimeType = "application/vnd.google-apps.folder"

type driveFile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	MimeType     string `json:"mimeType"`
	Size         string `json:"size"`
	CreatedTime  string `json:"createdTime"`
	ModifiedTime string `json:"modifiedTime"`
}

func (f driveFile) sizeInt() int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(f.Size), 10, 64)
	return n
}

type driveListResponse struct {
	NextPageToken string      `json:"nextPageToken"`
	Files         []driveFile `json:"files"`
}

func escapeQueryValue(value string) string {
	return strings.ReplaceAll(value, "'", `\'`)
}

func (w *Worker) listChildren(ctx context.Context, client *http.Client, parentID string) ([]driveFile, error) {
	var out []driveFile
	pageToken := ""
	for {
		query := url.Values{}
		query.Set("q", fmt.Sprintf("'%s' in parents and trashed = false", escapeQueryValue(parentID)))
		query.Set("fields", "nextPageToken, files(id,name,mimeType,size,createdTime,modifiedTime)")
		query.Set("pageSize", "1000")
		query.Set("supportsAllDrives", "true")
		query.Set("includeItemsFromAllDrives", "true")
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		payload, err := w.request(ctx, client, http.MethodGet, w.driveBase+"/files?"+query.Encode(), nil, nil)
		if err != nil {
			return nil, fmt.Errorf("list children of %s: %w", parentID, err)
		}
		var page driveListResponse
		if err := json.Unmarshal(payload, &page); err != nil {
			return nil, fmt.Errorf("decode drive listing: %w", err)
		}
		out = append(out, page.Files...)
		if page.NextPageToken == "" {
			return out, nil
		}
		pageToken = page.NextPageToken
	}
}

type driveFolder struct {
	ID   string
	Name string
	Path string
}

type driveImage struct {
	ID           string
	Name         string
	MimeType     string
	Size         int64
	Folder       string
	Path         string
	CreatedTime  string
	ModifiedTime string
}

func (w *Worker) walkImages(ctx context.Context, client *http.Client, rootID string, skipFolders map[string]bool) ([]driveImage, error) {
	var images []driveImage
	queue := []driveFolder{{ID: rootID}}
	seen := map[string]bool{rootID: true}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		children, err := w.listChildren(ctx, client, current.ID)
		if err != nil {
			return nil, err
		}
		for _, file := range children {
			path := current.Path
			if path != "" {
				path += "/"
			}
			path += file.Name
			if file.MimeType == folderMimeType {
				if skipFolders[file.Name] {
					continue
				}
				if file.ID != "" && !seen[file.ID] {
					seen[file.ID] = true
					queue = append(queue, driveFolder{ID: file.ID, Name: file.Name, Path: path})
				}
				continue
			}
			if !strings.HasPrefix(file.MimeType, "image/") {
				continue
			}
			images = append(images, driveImage{
				ID:           file.ID,
				Name:         file.Name,
				MimeType:     file.MimeType,
				Size:         file.sizeInt(),
				Folder:       current.Path,
				Path:         path,
				CreatedTime:  file.CreatedTime,
				ModifiedTime: file.ModifiedTime,
			})
		}
	}
	return images, nil
}

func (w *Worker) findChildFolder(ctx context.Context, client *http.Client, parentID, name string) (string, error) {
	query := url.Values{}
	query.Set("q", fmt.Sprintf("'%s' in parents and name = '%s' and mimeType = '%s' and trashed = false",
		escapeQueryValue(parentID), escapeQueryValue(name), folderMimeType))
	query.Set("fields", "files(id,name)")
	query.Set("pageSize", "10")
	query.Set("supportsAllDrives", "true")
	query.Set("includeItemsFromAllDrives", "true")
	payload, err := w.request(ctx, client, http.MethodGet, w.driveBase+"/files?"+query.Encode(), nil, nil)
	if err != nil {
		return "", fmt.Errorf("find folder %s: %w", name, err)
	}
	var page driveListResponse
	if err := json.Unmarshal(payload, &page); err != nil {
		return "", fmt.Errorf("decode folder lookup: %w", err)
	}
	if len(page.Files) == 0 {
		return "", nil
	}
	return page.Files[0].ID, nil
}

func (w *Worker) ensureFolder(ctx context.Context, client *http.Client, parentID, name string) (string, error) {
	existing, err := w.findChildFolder(ctx, client, parentID, name)
	if err != nil {
		return "", err
	}
	if existing != "" {
		return existing, nil
	}
	body, err := json.Marshal(map[string]any{
		"name":     name,
		"mimeType": folderMimeType,
		"parents":  []string{parentID},
	})
	if err != nil {
		return "", err
	}
	payload, err := w.request(ctx, client, http.MethodPost,
		w.driveBase+"/files?fields=id&supportsAllDrives=true",
		map[string]string{"Content-Type": "application/json"}, body)
	if err != nil {
		return "", fmt.Errorf("create folder %s: %w", name, err)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(payload, &created); err != nil {
		return "", fmt.Errorf("decode created folder: %w", err)
	}
	return created.ID, nil
}

func (w *Worker) downloadFile(ctx context.Context, client *http.Client, fileID string) ([]byte, error) {
	payload, err := w.request(ctx, client, http.MethodGet,
		w.driveBase+"/files/"+url.PathEscape(fileID)+"?alt=media&supportsAllDrives=true",
		nil, nil)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", fileID, err)
	}
	return payload, nil
}

func (w *Worker) getFile(ctx context.Context, client *http.Client, fileID, fields string) (driveFile, error) {
	query := url.Values{}
	query.Set("fields", fields)
	query.Set("supportsAllDrives", "true")
	payload, err := w.request(ctx, client, http.MethodGet,
		w.driveBase+"/files/"+url.PathEscape(fileID)+"?"+query.Encode(), nil, nil)
	if err != nil {
		return driveFile{}, fmt.Errorf("get file %s: %w", fileID, err)
	}
	var file driveFile
	if err := json.Unmarshal(payload, &file); err != nil {
		return driveFile{}, fmt.Errorf("decode file %s: %w", fileID, err)
	}
	return file, nil
}

func (w *Worker) fetchGoogleImage(ctx context.Context, client *http.Client, fileID string, width int, format string) ([]byte, error) {
	url := fmt.Sprintf("%s/%s=w%d", w.googleCDNBase, url.PathEscape(fileID), width)
	if format == "webp" {
		url += "-rw"
	}
	payload, err := w.request(ctx, client, http.MethodGet, url, map[string]string{
		"Accept": "image/avif,image/webp,image/*,*/*;q=0.8",
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("google CDN %s: %w", fileID, err)
	}
	return payload, nil
}

func multipartRelated(metadata []byte, mimeType string, body []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	metaHeader := textproto.MIMEHeader{"Content-Type": []string{"application/json; charset=UTF-8"}}
	metaPart, err := writer.CreatePart(metaHeader)
	if err != nil {
		return nil, "", err
	}
	if _, err := metaPart.Write(metadata); err != nil {
		return nil, "", err
	}
	mediaHeader := textproto.MIMEHeader{"Content-Type": []string{mimeType}}
	mediaPart, err := writer.CreatePart(mediaHeader)
	if err != nil {
		return nil, "", err
	}
	if _, err := mediaPart.Write(body); err != nil {
		return nil, "", err
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "multipart/related; boundary=" + writer.Boundary(), nil
}

func (w *Worker) uploadFile(ctx context.Context, client *http.Client, name, parentID, mimeType string, body []byte) (string, error) {
	metadata, err := json.Marshal(map[string]any{
		"name":    name,
		"parents": []string{parentID},
	})
	if err != nil {
		return "", err
	}
	payload, contentType, err := multipartRelated(metadata, mimeType, body)
	if err != nil {
		return "", err
	}
	response, err := w.request(ctx, client, http.MethodPost,
		w.driveUploadBase+"/files?uploadType=multipart&fields=id,name&supportsAllDrives=true",
		map[string]string{"Content-Type": contentType}, payload)
	if err != nil {
		return "", fmt.Errorf("upload %s: %w", name, err)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response, &created); err != nil {
		return "", fmt.Errorf("decode uploaded file: %w", err)
	}
	if created.ID == "" {
		return "", fmt.Errorf("upload %s returned no id", name)
	}
	return created.ID, nil
}

func (w *Worker) updateFile(ctx context.Context, client *http.Client, fileID, mimeType string, body []byte) (string, error) {
	metadata, err := json.Marshal(map[string]any{"mimeType": mimeType})
	if err != nil {
		return "", err
	}
	payload, contentType, err := multipartRelated(metadata, mimeType, body)
	if err != nil {
		return "", err
	}
	response, err := w.request(ctx, client, http.MethodPatch,
		w.driveUploadBase+"/files/"+url.PathEscape(fileID)+"?uploadType=multipart&fields=id,name&supportsAllDrives=true",
		map[string]string{"Content-Type": contentType}, payload)
	if err != nil {
		return "", fmt.Errorf("update %s: %w", fileID, err)
	}
	var updated struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response, &updated); err != nil {
		return "", fmt.Errorf("decode updated file: %w", err)
	}
	if updated.ID != "" {
		return updated.ID, nil
	}
	return fileID, nil
}

func (w *Worker) deleteFile(ctx context.Context, client *http.Client, fileID string) error {
	_, err := w.request(ctx, client, http.MethodDelete,
		w.driveBase+"/files/"+url.PathEscape(fileID)+"?supportsAllDrives=true", nil, nil)
	if err != nil {
		return fmt.Errorf("delete %s: %w", fileID, err)
	}
	return nil
}

func (w *Worker) sheetsGetValues(ctx context.Context, client *http.Client, spreadsheetID, sheetRange string) ([][]string, error) {
	endpoint := fmt.Sprintf("%s/spreadsheets/%s/values/%s?majorDimension=ROWS",
		w.sheetsBase, url.PathEscape(spreadsheetID), url.PathEscape(sheetRange))
	payload, err := w.request(ctx, client, http.MethodGet, endpoint, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("read sheet: %w", err)
	}
	var result struct {
		Values [][]string `json:"values"`
	}
	if err := json.Unmarshal(payload, &result); err != nil {
		return nil, fmt.Errorf("decode sheet: %w", err)
	}
	return result.Values, nil
}
