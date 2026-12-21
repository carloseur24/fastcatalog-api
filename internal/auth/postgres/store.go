// Package postgres implements the auth persistence ports on PostgreSQL.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
)

// Store is the PostgreSQL auth adapter.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore builds the auth adapter.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// FindUserByEmail looks up an active tenant by slug and one user by email.
func (s *Store) FindUserByEmail(ctx context.Context, tenantSlug, email string) (auth.UserRecord, bool, error) {
	var user auth.UserRecord
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.tenant_id, u.password_hash, u.role, u.status
		  FROM users u
		  JOIN tenants t ON t.id = u.tenant_id
		 WHERE t.slug = $1
		   AND lower(u.email) = lower($2)
		   AND t.status = 'active'`,
		tenantSlug, email).Scan(&user.ID, &user.TenantID, &user.PasswordHash, &user.Role, &user.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.UserRecord{}, false, nil
	}
	if err != nil {
		return auth.UserRecord{}, false, fmt.Errorf("lookup user: %w", err)
	}
	user.Email = email
	return user, true, nil
}

// CreateSession inserts a browser session.
func (s *Store) CreateSession(ctx context.Context, session auth.SessionRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sessions (id, tenant_id, user_id, token_hash, expires_at)
		VALUES ($1, $2, $3, $4, $5)`,
		session.ID, session.TenantID, session.UserID, session.TokenHash, session.ExpiresAt)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// TouchUser records a successful login.
func (s *Store) TouchUser(ctx context.Context, tenantID, userID uuid.UUID) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE users SET last_login_at = now()
		 WHERE tenant_id = $1 AND id = $2`, tenantID, userID); err != nil {
		return fmt.Errorf("touch user: %w", err)
	}
	return nil
}

// FindSession resolves an unexpired session token hash.
func (s *Store) FindSession(ctx context.Context, tokenHash []byte) (auth.Principal, bool, error) {
	var (
		principal auth.Principal
		sessionID uuid.UUID
		role      string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT s.id, s.user_id, s.tenant_id, u.email, u.role
		  FROM sessions s
		  JOIN users u ON u.id = s.user_id AND u.tenant_id = s.tenant_id
		  JOIN tenants t ON t.id = s.tenant_id AND t.status = 'active'
		 WHERE s.token_hash = $1
		   AND s.expires_at > now()
		   AND u.status = 'active'`,
		tokenHash).Scan(&sessionID, &principal.UserID, &principal.TenantID, &principal.Email, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Principal{}, false, nil
	}
	if err != nil {
		return auth.Principal{}, false, fmt.Errorf("lookup session: %w", err)
	}
	principal.SessionID = &sessionID
	parsed, err := auth.ParseRole(role)
	if err != nil {
		return auth.Principal{}, false, fmt.Errorf("session role: %w", err)
	}
	principal.Role = parsed
	return principal, true, nil
}

// DeleteSession removes a session.
func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte, tenantID uuid.UUID) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM sessions WHERE token_hash = $1 AND tenant_id = $2`,
		tokenHash, tenantID); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// CreateDevice inserts a device.
func (s *Store) CreateDevice(ctx context.Context, device auth.DeviceRecord) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO devices (id, tenant_id, user_id, name)
		VALUES ($1, $2, $3, $4)`,
		device.ID, device.TenantID, device.UserID, device.Name); err != nil {
		return fmt.Errorf("create device: %w", err)
	}
	return nil
}

// CreateDeviceToken inserts a bearer token.
func (s *Store) CreateDeviceToken(ctx context.Context, token auth.DeviceTokenRecord) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO device_tokens (id, tenant_id, device_id, token_hash, expires_at)
		VALUES ($1, $2, $3, $4, $5)`,
		token.ID, token.TenantID, token.DeviceID, token.TokenHash, token.ExpiresAt); err != nil {
		return fmt.Errorf("create device token: %w", err)
	}
	return nil
}

// FindDevice resolves an active device bearer token.
func (s *Store) FindDevice(ctx context.Context, tokenHash []byte) (auth.Principal, bool, error) {
	var (
		principal auth.Principal
		deviceID  uuid.UUID
		role      string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT d.id, d.user_id, d.tenant_id, u.email, u.role
		  FROM device_tokens dt
		  JOIN devices d ON d.id = dt.device_id AND d.tenant_id = dt.tenant_id
		  JOIN users u ON u.id = d.user_id AND u.tenant_id = d.tenant_id
		  JOIN tenants t ON t.id = d.tenant_id AND t.status = 'active'
		 WHERE dt.token_hash = $1
		   AND dt.revoked_at IS NULL
		   AND dt.expires_at > now()
		   AND d.status = 'active'
		   AND u.status = 'active'`,
		tokenHash).Scan(&deviceID, &principal.UserID, &principal.TenantID, &principal.Email, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Principal{}, false, nil
	}
	if err != nil {
		return auth.Principal{}, false, fmt.Errorf("lookup device: %w", err)
	}
	principal.DeviceID = &deviceID
	parsed, err := auth.ParseRole(role)
	if err != nil {
		return auth.Principal{}, false, fmt.Errorf("device role: %w", err)
	}
	principal.Role = parsed
	return principal, true, nil
}

// TouchDevice records the last-seen timestamp for a device.
func (s *Store) TouchDevice(ctx context.Context, tenantID, deviceID uuid.UUID) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE devices SET last_seen_at = now()
		 WHERE tenant_id = $1 AND id = $2`, tenantID, deviceID); err != nil {
		return fmt.Errorf("touch device: %w", err)
	}
	return nil
}

// RevokeDevice disables a device and its tokens.
func (s *Store) RevokeDevice(ctx context.Context, tenantID, deviceID uuid.UUID) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE devices SET status = 'revoked'
		 WHERE tenant_id = $1 AND id = $2`, tenantID, deviceID); err != nil {
		return fmt.Errorf("revoke device: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE device_tokens SET revoked_at = now()
		 WHERE tenant_id = $1 AND device_id = $2 AND revoked_at IS NULL`, tenantID, deviceID); err != nil {
		return fmt.Errorf("revoke device tokens: %w", err)
	}
	return nil
}

// CreateUser inserts a user with its password hash.
func (s *Store) CreateUser(ctx context.Context, user auth.UserRecord) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, tenant_id, email, name, password_hash, role)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		user.ID, user.TenantID, user.Email, user.Name, user.PasswordHash, user.Role); err != nil {
		return fmt.Errorf("create user: %w", err)
	}
	return nil
}

// CreateAPIToken inserts an application token; only its hash is stored.
func (s *Store) CreateAPIToken(ctx context.Context, token auth.APITokenRecord) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO api_tokens (id, tenant_id, name, token_hash, scopes, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		token.ID, token.TenantID, token.Name, token.TokenHash, token.Scopes, token.ExpiresAt); err != nil {
		return fmt.Errorf("create api token: %w", err)
	}
	return nil
}

// ListAPITokens returns every application token for a tenant, newest first.
func (s *Store) ListAPITokens(ctx context.Context, tenantID uuid.UUID) ([]auth.APITokenRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, name, scopes, expires_at, revoked_at, created_at
		  FROM api_tokens
		 WHERE tenant_id = $1
		 ORDER BY created_at DESC, name`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list api tokens: %w", err)
	}
	defer rows.Close()

	var tokens []auth.APITokenRecord
	for rows.Next() {
		var token auth.APITokenRecord
		if err := rows.Scan(
			&token.ID, &token.TenantID, &token.Name, &token.Scopes,
			&token.ExpiresAt, &token.RevokedAt, &token.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan api token: %w", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list api tokens: %w", err)
	}
	return tokens, nil
}

// FindAPIToken resolves an unrevoked, unexpired application token.
func (s *Store) FindAPIToken(ctx context.Context, tokenHash []byte) (auth.APITokenRecord, bool, error) {
	var token auth.APITokenRecord
	err := s.pool.QueryRow(ctx, `
		SELECT t.id, t.tenant_id, t.name, t.scopes, t.expires_at, t.revoked_at, t.created_at
		  FROM api_tokens t
		  JOIN tenants tn ON tn.id = t.tenant_id
		 WHERE t.token_hash = $1
		   AND t.revoked_at IS NULL
		   AND (t.expires_at IS NULL OR t.expires_at > now())
		   AND tn.status = 'active'`,
		tokenHash).Scan(
		&token.ID, &token.TenantID, &token.Name, &token.Scopes,
		&token.ExpiresAt, &token.RevokedAt, &token.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.APITokenRecord{}, false, nil
	}
	if err != nil {
		return auth.APITokenRecord{}, false, fmt.Errorf("lookup api token: %w", err)
	}
	return token, true, nil
}

// RotateAPIToken replaces an existing token's secret, scopes and expiry. A
// revoked row is reactivated, which is the documented recovery path for a lost
// or leaked token without a duplicate-name collision.
func (s *Store) RotateAPIToken(ctx context.Context, tenantID uuid.UUID, name string, tokenHash []byte, scopes []string, expiresAt *time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE api_tokens
		   SET token_hash = $3, scopes = $4, expires_at = $5, revoked_at = NULL
		 WHERE tenant_id = $1 AND lower(name) = lower($2)`,
		tenantID, name, tokenHash, scopes, expiresAt)
	if err != nil {
		return false, fmt.Errorf("rotate api token: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// UpdateAPITokenScopes replaces an active token's scopes without touching its
// secret, so deployment automation can widen an existing storefront token.
func (s *Store) UpdateAPITokenScopes(ctx context.Context, tenantID uuid.UUID, name string, scopes []string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE api_tokens
		   SET scopes = $3
		 WHERE tenant_id = $1 AND lower(name) = lower($2) AND revoked_at IS NULL`,
		tenantID, name, scopes)
	if err != nil {
		return false, fmt.Errorf("update api token scopes: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// RevokeAPIToken marks an active token revoked. It reports whether a row matched.
func (s *Store) RevokeAPIToken(ctx context.Context, tenantID uuid.UUID, name string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE api_tokens SET revoked_at = now()
		 WHERE tenant_id = $1 AND lower(name) = lower($2) AND revoked_at IS NULL`,
		tenantID, name)
	if err != nil {
		return false, fmt.Errorf("revoke api token: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
