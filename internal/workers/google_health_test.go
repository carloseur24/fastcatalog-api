package workers

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/carloseur24/fastcatalog-api/internal/jobs"
)

var (
	testKeyOnce sync.Once
	testKeyPEM  string
)

func testServiceAccountKey(t *testing.T) string {
	t.Helper()
	testKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			panic(err)
		}
		testKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	})
	return testKeyPEM
}

func discard() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestGoogleHealthSuccessAndMissingEnv(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"ok-token","token_type":"Bearer","expires_in":3600}`))
		case strings.HasPrefix(r.URL.Path, "/drive/v3/files/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"bills","name":"Recibos"}`))
		case strings.Contains(r.URL.Path, "/values/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"values":[["a","b"],["c","d"],["e","f"]]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	env := map[string]string{
		"GOOGLE_OAUTH_CLIENT_ID":             "client",
		"GOOGLE_OAUTH_CLIENT_SECRET":         "secret",
		"GOOGLE_OAUTH_REFRESH_TOKEN":         "refresh",
		"GOOGLE_SERVICE_ACCOUNT_EMAIL":       "sa@example.iam.gserviceaccount.com",
		"GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY": strings.ReplaceAll(testServiceAccountKey(t), "\n", `\n`),
		"SHEET_ID":                           "sheet123",
		"SHEET_RANGE":                        "Inventario!A1:N2000",
	}
	worker := New(Options{
		Env:           func(key string) string { return env[key] },
		Logger:        discard(),
		HTTPClient:    server.Client(),
		RetryBase:     time.Millisecond,
		DriveBase:     server.URL + "/drive/v3",
		SheetsBase:    server.URL + "/v4",
		OAuthEndpoint: oauthTestEndpoint(server.URL),
	})
	result, err := worker.GoogleHealth(context.Background(), jobs.Job{})
	if err != nil {
		t.Fatalf("GoogleHealth: %v", err)
	}
	object, ok := result.(map[string]any)
	if !ok || object["ok"] != true {
		t.Fatalf("result = %#v", result)
	}
	checks := object["checks"].(map[string]any)
	if checks["oauth"] != true || checks["drive"] != "Recibos" || checks["sheet_rows"] != 3 || checks["sheet_range"] != "Inventario!A1:N2000" {
		t.Fatalf("checks = %#v", checks)
	}

	delete(env, "SHEET_ID")
	env["FC_SHEET_ID"] = ""
	if _, err := worker.GoogleHealth(context.Background(), jobs.Job{}); err == nil || !strings.Contains(err.Error(), "SHEET_ID") {
		t.Fatalf("missing env error = %v", err)
	}
}

func TestGoogleHealthAuthFailureIsReported(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	env := map[string]string{
		"GOOGLE_OAUTH_CLIENT_ID":             "client",
		"GOOGLE_OAUTH_CLIENT_SECRET":         "secret",
		"GOOGLE_OAUTH_REFRESH_TOKEN":         "bad",
		"GOOGLE_SERVICE_ACCOUNT_EMAIL":       "sa@example.iam.gserviceaccount.com",
		"GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY": testServiceAccountKey(t),
		"SHEET_ID":                           "sheet123",
		"SHEET_RANGE":                        "Inventario!A1:N2000",
	}
	worker := New(Options{
		Env:           func(key string) string { return env[key] },
		Logger:        discard(),
		HTTPClient:    server.Client(),
		RetryBase:     time.Millisecond,
		DriveBase:     server.URL + "/drive/v3",
		SheetsBase:    server.URL + "/v4",
		OAuthEndpoint: oauthTestEndpoint(server.URL),
	})
	if _, err := worker.GoogleHealth(context.Background(), jobs.Job{}); err == nil || !strings.Contains(err.Error(), "oauth") {
		t.Fatalf("auth failure = %v", err)
	}
}

func oauthTestEndpoint(base string) *oauth2.Endpoint {
	return &oauth2.Endpoint{AuthURL: base + "/auth", TokenURL: base + "/token"}
}
