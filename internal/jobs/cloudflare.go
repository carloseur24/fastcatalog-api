package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// PurgeTags asks Cloudflare to drop the cached objects carrying these tags.
// With no zone/token configured it is a no-op, which keeps local development
// and the first deployment free of a hard dependency.
func PurgeTags(ctx context.Context, zoneID, token string, tags []string) error {
	if zoneID == "" || token == "" || len(tags) == 0 {
		return nil
	}
	return purgeTags(ctx, "https://api.cloudflare.com/client/v4", zoneID, token, tags)
}

func purgeTags(ctx context.Context, baseURL, zoneID, token string, tags []string) error {
	body, err := json.Marshal(map[string]any{"tags": tags})
	if err != nil {
		return err
	}

	endpoint := fmt.Sprintf("%s/zones/%s/purge_cache", strings.TrimRight(baseURL, "/"), zoneID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare purge: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cloudflare purge returned %d", resp.StatusCode)
	}
	return nil
}
