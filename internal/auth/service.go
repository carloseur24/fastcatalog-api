package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Sentinel errors the HTTP layer maps to status codes.
var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrUnauthorized       = errors.New("unauthorized")
)

// Principal is the authenticated identity behind a request. TenantID always
// comes from the database, never from a client-supplied header.
type Principal struct {
	UserID    uuid.UUID  `json:"user_id"`
	TenantID  uuid.UUID  `json:"tenant_id"`
	SessionID *uuid.UUID `json:"session_id,omitempty"`
	DeviceID  *uuid.UUID `json:"device_id,omitempty"`
	Email     string     `json:"email"`
	Role      Role       `json:"role"`
}

// AppTokenPrefix marks an application bearer token. The prefix is informational
// (the database lookup is by SHA-256 hash) and makes a leaked token easy to
// identify in a log or a secret scan.
const AppTokenPrefix = "fc_app_"

// Service implements login, session validation, device tokens and application
// tokens on top of the four persistence ports.
type Service struct {
	sessions  SessionRepository
	devices   DeviceRepository
	users     UserRepository
	tokens    APITokenRepository
	params    ArgonParams
	ttl       time.Duration
	deviceTTL time.Duration
}

// NewService builds the production configuration.
func NewService(store Store) *Service {
	return NewServiceWithOptions(store, DefaultArgonParams, 12*time.Hour)
}

// NewServiceWithOptions lets tests trade argon cost and session lifetime.
func NewServiceWithOptions(store Store, params ArgonParams, ttl time.Duration) *Service {
	return &Service{
		sessions:  store,
		devices:   store,
		users:     store,
		tokens:    store,
		params:    params,
		ttl:       ttl,
		deviceTTL: 30 * 24 * time.Hour,
	}
}

// SessionTTL is the fixed browser-session lifetime. Sessions do not slide; a
// user re-authenticates when the cookie expires.
func (s *Service) SessionTTL() time.Duration { return s.ttl }

// dummyHash equalises the time spent on unknown users, so login timing does not
// reveal whether an email exists.
var dummyHash, _ = HashPassword("timing-equaliser-not-a-real-password", DefaultArgonParams)

// Login verifies credentials and creates a session. The returned token is the
// only copy; the database stores its hash.
func (s *Service) Login(ctx context.Context, tenantSlug, email, password string) (string, Principal, error) {
	user, found, err := s.sessions.FindUserByEmail(ctx, tenantSlug, email)
	if err != nil {
		return "", Principal{}, err
	}
	if !found {
		_, _ = VerifyPassword(dummyHash, password)
		return "", Principal{}, ErrInvalidCredentials
	}
	if user.Status != "active" {
		return "", Principal{}, ErrInvalidCredentials
	}

	ok, err := VerifyPassword(user.PasswordHash, password)
	if err != nil || !ok {
		return "", Principal{}, ErrInvalidCredentials
	}

	parsedRole, err := ParseRole(user.Role)
	if err != nil {
		return "", Principal{}, fmt.Errorf("user role: %w", err)
	}

	token, tokenHash, err := NewToken()
	if err != nil {
		return "", Principal{}, err
	}

	sessionID := uuid.New()
	if err := s.sessions.CreateSession(ctx, SessionRecord{
		ID: sessionID, TenantID: user.TenantID, UserID: user.ID,
		TokenHash: tokenHash, ExpiresAt: time.Now().Add(s.ttl),
	}); err != nil {
		return "", Principal{}, err
	}

	if err := s.sessions.TouchUser(ctx, user.TenantID, user.ID); err != nil {
		return "", Principal{}, err
	}

	return token, Principal{
		UserID:    user.ID,
		TenantID:  user.TenantID,
		SessionID: &sessionID,
		Email:     email,
		Role:      parsedRole,
	}, nil
}

// Authenticate resolves a session token to a principal.
func (s *Service) Authenticate(ctx context.Context, token string) (Principal, error) {
	if token == "" {
		return Principal{}, ErrUnauthorized
	}
	principal, found, err := s.sessions.FindSession(ctx, HashToken(token))
	if err != nil {
		return Principal{}, err
	}
	if !found {
		return Principal{}, ErrUnauthorized
	}
	return principal, nil
}

// Logout deletes the session. Deleting an unknown token is not an error.
func (s *Service) Logout(ctx context.Context, token string, tenantID uuid.UUID) error {
	if token == "" {
		return nil
	}
	return s.sessions.DeleteSession(ctx, HashToken(token), tenantID)
}

// RegisterDevice creates a device and returns its 30-day token.
func (s *Service) RegisterDevice(ctx context.Context, principal Principal, name string) (uuid.UUID, string, error) {
	deviceID := uuid.New()
	if err := s.devices.CreateDevice(ctx, DeviceRecord{
		ID: deviceID, TenantID: principal.TenantID, UserID: principal.UserID, Name: name,
	}); err != nil {
		return uuid.Nil, "", err
	}

	token, tokenHash, err := NewToken()
	if err != nil {
		return uuid.Nil, "", err
	}

	if err := s.devices.CreateDeviceToken(ctx, DeviceTokenRecord{
		ID: uuid.New(), TenantID: principal.TenantID, DeviceID: deviceID,
		TokenHash: tokenHash, ExpiresAt: time.Now().Add(s.deviceTTL),
	}); err != nil {
		return uuid.Nil, "", err
	}

	return deviceID, token, nil
}

// AuthenticateDevice resolves a device token to a principal.
func (s *Service) AuthenticateDevice(ctx context.Context, token string) (Principal, error) {
	if token == "" {
		return Principal{}, ErrUnauthorized
	}
	principal, found, err := s.devices.FindDevice(ctx, HashToken(token))
	if err != nil {
		return Principal{}, err
	}
	if !found {
		return Principal{}, ErrUnauthorized
	}
	return principal, nil
}

// RevokeDevice disables a device and its tokens.
func (s *Service) RevokeDevice(ctx context.Context, tenantID, deviceID uuid.UUID) error {
	return s.devices.RevokeDevice(ctx, tenantID, deviceID)
}

// TouchDevice records a device heartbeat for the given tenant.
func (s *Service) TouchDevice(ctx context.Context, tenantID, deviceID uuid.UUID) error {
	return s.devices.TouchDevice(ctx, tenantID, deviceID)
}

// CreateUser hashes the password and inserts a tenant-scoped user. It is used by
// the bootstrap command, not by an HTTP route.
func (s *Service) CreateUser(ctx context.Context, tenantID uuid.UUID, email, name, password string, role Role) (uuid.UUID, error) {
	if !role.Valid() {
		return uuid.Nil, fmt.Errorf("invalid role %q", role)
	}

	hash, err := HashPassword(password, s.params)
	if err != nil {
		return uuid.Nil, err
	}

	id := uuid.New()
	if err := s.users.CreateUser(ctx, UserRecord{
		ID: id, TenantID: tenantID, Email: email, Name: name,
		PasswordHash: hash, Role: string(role),
	}); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// CreateAPIToken mints a tenant-bound application token. The plaintext token is
// returned exactly once; only its SHA-256 hash is stored.
func (s *Service) CreateAPIToken(ctx context.Context, tenantID uuid.UUID, name string, scopes []string, expiresAt *time.Time) (string, APITokenRecord, error) {
	name, normalized, err := normalizeAPITokenInput(tenantID, name, scopes, expiresAt)
	if err != nil {
		return "", APITokenRecord{}, err
	}

	raw, _, err := NewToken()
	if err != nil {
		return "", APITokenRecord{}, err
	}
	token := AppTokenPrefix + raw
	record := APITokenRecord{
		ID:        uuid.New(),
		TenantID:  tenantID,
		Name:      name,
		TokenHash: HashToken(token),
		Scopes:    normalized,
		ExpiresAt: expiresAt,
	}
	if err := s.tokens.CreateAPIToken(ctx, record); err != nil {
		return "", APITokenRecord{}, err
	}
	record.CreatedAt = time.Now()
	return token, record, nil
}

// RotateAPIToken replaces an existing application token in place. The old
// secret stops working immediately; the new one is returned exactly once. A
// revoked name is reactivated with the new secret, so revoke+rotate is a
// deliberate recovery path rather than a duplicate-name collision.
func (s *Service) RotateAPIToken(ctx context.Context, tenantID uuid.UUID, name string, scopes []string, expiresAt *time.Time) (string, APITokenRecord, error) {
	name, normalized, err := normalizeAPITokenInput(tenantID, name, scopes, expiresAt)
	if err != nil {
		return "", APITokenRecord{}, err
	}

	raw, _, err := NewToken()
	if err != nil {
		return "", APITokenRecord{}, err
	}
	token := AppTokenPrefix + raw
	rotated, err := s.tokens.RotateAPIToken(ctx, tenantID, name, HashToken(token), normalized, expiresAt)
	if err != nil {
		return "", APITokenRecord{}, err
	}
	if !rotated {
		return "", APITokenRecord{}, fmt.Errorf("api token %q not found", name)
	}
	return token, APITokenRecord{
		TenantID:  tenantID,
		Name:      name,
		Scopes:    normalized,
		ExpiresAt: expiresAt,
	}, nil
}

// normalizeAPITokenInput validates and canonicalizes the shared create/rotate
// input. It returns the trimmed name and the de-duplicated scope list.
func normalizeAPITokenInput(tenantID uuid.UUID, name string, scopes []string, expiresAt *time.Time) (string, []string, error) {
	if tenantID == uuid.Nil {
		return "", nil, errors.New("api token: tenant is required")
	}

	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return "", nil, errors.New("api token: name must be between 1 and 80 characters")
	}

	normalized, err := normalizeAPITokenScopes(scopes)
	if err != nil {
		return "", nil, err
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		return "", nil, errors.New("api token: expiry must be in the future")
	}
	return name, normalized, nil
}

// normalizeAPITokenScopes validates and de-duplicates a scope grant.
func normalizeAPITokenScopes(scopes []string) ([]string, error) {
	normalized := make([]string, 0, len(scopes))
	seen := make(map[string]struct{}, len(scopes))
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if !ValidAPITokenScope(scope) {
			return nil, fmt.Errorf("api token: unknown scope %q", scope)
		}
		if _, duplicate := seen[scope]; duplicate {
			continue
		}
		seen[scope] = struct{}{}
		normalized = append(normalized, scope)
	}
	if len(normalized) == 0 {
		return nil, errors.New("api token: at least one scope is required")
	}
	return normalized, nil
}

// GrantAPITokenScopes adds scopes to an existing active token without rotating
// its secret. It is used by deployment automation to extend a storefront token
// that was created for another scope.
func (s *Service) GrantAPITokenScopes(ctx context.Context, tenantID uuid.UUID, name string, scopes []string) (APITokenRecord, bool, error) {
	name = strings.TrimSpace(name)
	if tenantID == uuid.Nil || name == "" {
		return APITokenRecord{}, false, errors.New("api token: tenant and name are required")
	}
	normalized, err := normalizeAPITokenScopes(scopes)
	if err != nil {
		return APITokenRecord{}, false, err
	}

	records, err := s.tokens.ListAPITokens(ctx, tenantID)
	if err != nil {
		return APITokenRecord{}, false, err
	}

	var target *APITokenRecord
	for i := range records {
		if !strings.EqualFold(records[i].Name, name) {
			continue
		}
		if records[i].RevokedAt != nil {
			continue
		}
		if records[i].ExpiresAt != nil && !records[i].ExpiresAt.After(time.Now()) {
			continue
		}
		target = &records[i]
		break
	}
	if target == nil {
		return APITokenRecord{}, false, fmt.Errorf("api token %q not found or inactive", name)
	}

	merged := append([]string(nil), target.Scopes...)
	changed := false
	for _, scope := range normalized {
		if target.HasScope(scope) {
			continue
		}
		merged = append(merged, scope)
		changed = true
	}
	target.Scopes = merged
	if !changed {
		return *target, false, nil
	}

	updated, err := s.tokens.UpdateAPITokenScopes(ctx, tenantID, target.Name, merged)
	if err != nil {
		return APITokenRecord{}, false, err
	}
	if !updated {
		return APITokenRecord{}, false, fmt.Errorf("api token %q was revoked during update", name)
	}
	return *target, true, nil
}

// ListAPITokens returns every application token for a tenant. The token secret
// is not recoverable: TokenHash is deliberately not selected by the adapter.
func (s *Service) ListAPITokens(ctx context.Context, tenantID uuid.UUID) ([]APITokenRecord, error) {
	if tenantID == uuid.Nil {
		return nil, errors.New("api token: tenant is required")
	}
	return s.tokens.ListAPITokens(ctx, tenantID)
}

// RevokeAPIToken marks an active token revoked. It returns false when no active
// token with that name exists for the tenant.
func (s *Service) RevokeAPIToken(ctx context.Context, tenantID uuid.UUID, name string) (bool, error) {
	name = strings.TrimSpace(name)
	if tenantID == uuid.Nil || name == "" {
		return false, errors.New("api token: tenant and name are required")
	}
	return s.tokens.RevokeAPIToken(ctx, tenantID, name)
}

// AuthenticateAPIToken resolves an application bearer token to its record.
func (s *Service) AuthenticateAPIToken(ctx context.Context, token string) (APITokenRecord, error) {
	token = strings.TrimSpace(token)
	if token == "" || !strings.HasPrefix(token, AppTokenPrefix) {
		return APITokenRecord{}, ErrUnauthorized
	}
	record, found, err := s.tokens.FindAPIToken(ctx, HashToken(token))
	if err != nil {
		return APITokenRecord{}, err
	}
	if !found {
		return APITokenRecord{}, ErrUnauthorized
	}
	return record, nil
}

// HasScope reports whether the token was granted a scope.
func (t APITokenRecord) HasScope(scope string) bool {
	for _, granted := range t.Scopes {
		if granted == scope {
			return true
		}
	}
	return false
}
