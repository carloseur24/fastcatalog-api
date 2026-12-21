// Package settings owns tenant settings sections, their allowlist and the
// role-aware read/write policy.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// ErrInvalidSection reports a section outside the allowlist.
var ErrInvalidSection = errors.New("invalid settings section")

// ErrInvalidValue reports a value that is not a JSON object.
var ErrInvalidValue = errors.New("settings value must be a JSON object")

// ErrForbidden reports a section the caller's role may not modify.
var ErrForbidden = errors.New("forbidden settings change")

// Standard sections. Unknown sections are rejected instead of becoming a
// free-form key/value store.
var (
	writableSections = map[string]bool{
		"storefront": true, "shipping": true, "notifications": true,
		"billing": true, "security": true, "integrations": true,
	}
	sensitiveSections = map[string]bool{
		"billing": true, "security": true, "integrations": true,
	}
)

// Service reads and writes tenant settings.
type Service struct {
	exec pg.Executor
}

// NewService builds the settings service around its persistence executor.
func NewService(exec pg.Executor) *Service { return &Service{exec: exec} }

// Sensitive reports whether a section is sensitive (admin/owner read, owner
// write).
func Sensitive(section string) bool { return sensitiveSections[section] }

// Get returns the sections the role may read.
func (s *Service) Get(ctx context.Context, tenantID uuid.UUID, role auth.Role) (map[string]json.RawMessage, error) {
	rows, err := s.exec.Query(ctx, `
		SELECT section, value FROM tenant_settings
		 WHERE tenant_id = $1 ORDER BY section`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("get settings: %w", err)
	}
	defer rows.Close()

	sections := map[string]json.RawMessage{}
	for rows.Next() {
		var (
			section string
			value   []byte
		)
		if err := rows.Scan(&section, &value); err != nil {
			return nil, fmt.Errorf("scan setting: %w", err)
		}
		if sensitiveSections[section] && role != auth.RoleOwner && role != auth.RoleAdmin {
			continue
		}
		sections[section] = value
	}
	return sections, rows.Err()
}

// Patch validates and upserts one section, returning its stored value.
func (s *Service) Patch(ctx context.Context, tenantID uuid.UUID, section string, value json.RawMessage, role auth.Role) (json.RawMessage, error) {
	if !writableSections[section] {
		return nil, fmt.Errorf("%w: %q", ErrInvalidSection, section)
	}
	if sensitiveSections[section] && role != auth.RoleOwner {
		return nil, fmt.Errorf("%w: %q requires the owner role", ErrForbidden, section)
	}
	var object map[string]any
	if err := json.Unmarshal(value, &object); err != nil || object == nil {
		return nil, ErrInvalidValue
	}
	if _, err := s.exec.Exec(ctx, `
		INSERT INTO tenant_settings (tenant_id, section, value)
		VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, section) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
		tenantID, section, []byte(value)); err != nil {
		return nil, fmt.Errorf("patch settings: %w", err)
	}
	return value, nil
}
