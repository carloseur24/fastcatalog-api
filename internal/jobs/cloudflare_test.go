package jobs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPurgeTagsPostsTheTags(t *testing.T) {
	var received struct {
		Tags []string `json:"tags"`
	}
	var auth string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &received)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if err := purgeTags(context.Background(), server.URL, "zone-1", "token-1", []string{"tenant:abc"}); err != nil {
		t.Fatalf("purgeTags: %v", err)
	}
	if auth != "Bearer token-1" {
		t.Errorf("authorization = %q", auth)
	}
	if len(received.Tags) != 1 || received.Tags[0] != "tenant:abc" {
		t.Errorf("tags = %v", received.Tags)
	}
}

func TestPurgeTagsWithoutCredentialsIsANoop(t *testing.T) {
	if err := PurgeTags(context.Background(), "", "", []string{"tenant:abc"}); err != nil {
		t.Fatalf("PurgeTags: %v", err)
	}
}
