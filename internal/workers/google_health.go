package workers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/carloseur24/fastcatalog-api/internal/jobs"
)

// GoogleHealth probes the owner OAuth token (Drive bills folder) and the
// service account (master Sheet) without mutating anything.
func (w *Worker) GoogleHealth(ctx context.Context, _ jobs.Job) (any, error) {
	get := func(key string) string { return strings.TrimSpace(w.env(key)) }
	required := []struct {
		key      string
		fallback string
	}{
		{"GOOGLE_OAUTH_CLIENT_ID", ""},
		{"GOOGLE_OAUTH_CLIENT_SECRET", ""},
		{"GOOGLE_OAUTH_REFRESH_TOKEN", ""},
		{"GOOGLE_SERVICE_ACCOUNT_EMAIL", ""},
		{"GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY", ""},
		{"SHEET_ID", "FC_SHEET_ID"},
		{"SHEET_RANGE", "FC_SHEET_RANGE"},
	}
	var missing []string
	for _, item := range required {
		value := get(item.key)
		if value == "" && item.fallback != "" {
			value = get(item.fallback)
		}
		if value == "" {
			missing = append(missing, item.key)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("google.health: missing env %s", strings.Join(missing, ", "))
	}

	checks := map[string]any{}

	oauth := w.oauthFromEnv()
	if oauth == nil {
		return nil, errors.New("google.health: GOOGLE_OAUTH_* is incomplete")
	}
	oauthClient, tokenSource := w.oauthClient(ctx, oauth, driveReadScope)
	if _, err := tokenSource.Token(); err != nil {
		return nil, fmt.Errorf("google.health oauth: %w", err)
	}
	checks["oauth"] = true

	folderID := w.getenv("GOOGLE_DRIVE_BILLS_FOLDER_ID")
	if folderID == "" {
		folderID = defaultBillsID
	}
	folder, err := w.getFile(ctx, oauthClient, folderID, "id,name")
	if err != nil {
		return nil, fmt.Errorf("google.health drive (Recibos): %w", err)
	}
	folderName := folder.Name
	if folderName == "" {
		folderName = folderID
	}
	checks["drive"] = folderName

	serviceAccount := w.serviceAccountFromEnv()
	if serviceAccount == nil {
		return nil, errors.New("google.health: GOOGLE_SERVICE_ACCOUNT_* is incomplete")
	}
	sheetClient, err := w.serviceAccountClient(ctx, serviceAccount, sheetsReadScope)
	if err != nil {
		return nil, fmt.Errorf("google.health sheet auth: %w", err)
	}
	sheetID := w.envOr("SHEET_ID", w.getenv("FC_SHEET_ID"))
	sheetRange := w.envOr("SHEET_RANGE", w.getenv("FC_SHEET_RANGE"))
	rows, err := w.sheetsGetValues(ctx, sheetClient, sheetID, sheetRange)
	if err != nil {
		return nil, fmt.Errorf("google.health sheet (service account): %w", err)
	}
	checks["sheet_rows"] = len(rows)
	checks["sheet_range"] = sheetRange

	return map[string]any{"ok": true, "checks": checks}, nil
}

var _ jobs.Handler = (*Worker)(nil).GoogleHealth
