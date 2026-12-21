package auth

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// UserRecord is the persistence view of a tenant user.
type UserRecord struct {
	ID           uuid.UUID
	TenantID     uuid.UUID
	Email        string
	Name         string
	PasswordHash string
	Role         string
	Status       string
}

// SessionRecord is a newly created browser session.
type SessionRecord struct {
	ID        uuid.UUID
	TenantID  uuid.UUID
	UserID    uuid.UUID
	TokenHash []byte
	ExpiresAt time.Time
}

// DeviceRecord is a registered offline device.
type DeviceRecord struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	UserID   uuid.UUID
	Name     string
}

// DeviceTokenRecord is a newly issued device bearer token.
type DeviceTokenRecord struct {
	ID        uuid.UUID
	TenantID  uuid.UUID
	DeviceID  uuid.UUID
	TokenHash []byte
	ExpiresAt time.Time
}

// SessionRepository persists users and browser sessions.
type SessionRepository interface {
	FindUserByEmail(ctx context.Context, tenantSlug, email string) (UserRecord, bool, error)
	CreateSession(ctx context.Context, session SessionRecord) error
	TouchUser(ctx context.Context, tenantID, userID uuid.UUID) error
	FindSession(ctx context.Context, tokenHash []byte) (Principal, bool, error)
	DeleteSession(ctx context.Context, tokenHash []byte, tenantID uuid.UUID) error
}

// DeviceRepository persists devices and their bearer tokens.
type DeviceRepository interface {
	CreateDevice(ctx context.Context, device DeviceRecord) error
	CreateDeviceToken(ctx context.Context, token DeviceTokenRecord) error
	FindDevice(ctx context.Context, tokenHash []byte) (Principal, bool, error)
	RevokeDevice(ctx context.Context, tenantID, deviceID uuid.UUID) error
	TouchDevice(ctx context.Context, tenantID, deviceID uuid.UUID) error
}

// UserRepository persists users.
type UserRepository interface {
	CreateUser(ctx context.Context, user UserRecord) error
}

// APITokenRecord is the persistence view of a tenant-bound application token.
type APITokenRecord struct {
	ID        uuid.UUID  `json:"id"`
	TenantID  uuid.UUID  `json:"tenant_id"`
	Name      string     `json:"name"`
	TokenHash []byte     `json:"-"`
	Scopes    []string   `json:"scopes"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// APITokenRepository persists server-to-server application tokens.
type APITokenRepository interface {
	CreateAPIToken(ctx context.Context, token APITokenRecord) error
	ListAPITokens(ctx context.Context, tenantID uuid.UUID) ([]APITokenRecord, error)
	FindAPIToken(ctx context.Context, tokenHash []byte) (APITokenRecord, bool, error)
	RotateAPIToken(ctx context.Context, tenantID uuid.UUID, name string, tokenHash []byte, scopes []string, expiresAt *time.Time) (bool, error)
	UpdateAPITokenScopes(ctx context.Context, tenantID uuid.UUID, name string, scopes []string) (bool, error)
	RevokeAPIToken(ctx context.Context, tenantID uuid.UUID, name string) (bool, error)
}

// Store bundles the persistence ports used by the auth service.
type Store interface {
	SessionRepository
	DeviceRepository
	UserRepository
	APITokenRepository
}
