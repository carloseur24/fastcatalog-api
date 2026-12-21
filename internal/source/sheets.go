package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2/google"
)

// SheetsConfig points at the master spreadsheet.
type SheetsConfig struct {
	SpreadsheetID   string
	Range           string
	CredentialsJSON []byte
}

// SheetsSource reads the master Sheet through the REST API. It only needs the
// read-only scope, and it never writes.
type SheetsSource struct {
	spreadsheetID string
	sheetRange    string
	client        *http.Client
}

// NewSheetsSource builds a client from a service-account JSON key.
func NewSheetsSource(ctx context.Context, cfg SheetsConfig) (*SheetsSource, error) {
	if cfg.SpreadsheetID == "" || cfg.Range == "" {
		return nil, errors.New("sheet id and range are required")
	}
	if len(cfg.CredentialsJSON) == 0 {
		return nil, errors.New("google credentials are required")
	}

	conf, err := google.JWTConfigFromJSON(cfg.CredentialsJSON,
		"https://www.googleapis.com/auth/spreadsheets.readonly")
	if err != nil {
		return nil, fmt.Errorf("parse credentials: %w", err)
	}

	return &SheetsSource{
		spreadsheetID: cfg.SpreadsheetID,
		sheetRange:    cfg.Range,
		client:        conf.Client(ctx),
	}, nil
}

// Fetch returns the raw grid.
func (s *SheetsSource) Fetch(ctx context.Context) ([][]string, error) {
	endpoint := fmt.Sprintf(
		"https://sheets.googleapis.com/v4/spreadsheets/%s/values/%s?majorDimension=ROWS",
		url.PathEscape(s.spreadsheetID), url.PathEscape(s.sheetRange))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}

	client := s.client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read sheet: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("sheet returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var payload struct {
		Values [][]string `json:"values"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode sheet: %w", err)
	}
	return payload.Values, nil
}

// StaticSource is a Source backed by an in-memory grid, used by tests and by the
// future Excel upload adapter.
type StaticSource struct {
	Rows [][]string
	Err  error
}

// Fetch implements Source.
func (s StaticSource) Fetch(context.Context) ([][]string, error) {
	return s.Rows, s.Err
}
