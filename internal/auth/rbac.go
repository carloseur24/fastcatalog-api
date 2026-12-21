package auth

import (
	"fmt"
	"strings"
)

// Role is a tenant-scoped permission level.
type Role string

const (
	RoleOwner   Role = "owner"
	RoleAdmin   Role = "admin"
	RoleCashier Role = "cashier"
	RoleViewer  Role = "viewer"
)

// Permission is one capability checked at the HTTP boundary.
type Permission string

const (
	PermissionProductsRead  Permission = "products:read"
	PermissionProductsWrite Permission = "products:write"
	PermissionStockRead     Permission = "stock:read"
	PermissionStockAdjust   Permission = "stock:adjust"
	PermissionClientsRead   Permission = "clients:read"
	PermissionClientsWrite  Permission = "clients:write"
	PermissionInvoicesRead  Permission = "invoices:read"
	PermissionInvoicesWrite Permission = "invoices:write"
	PermissionInvoicesVoid  Permission = "invoices:void"
	PermissionFoliosRead    Permission = "folios:read"
	PermissionFoliosManage  Permission = "folios:manage"
	PermissionSettingsRead  Permission = "settings:read"
	PermissionSettingsWrite Permission = "settings:write"
	PermissionAuditRead     Permission = "audit:read"
	PermissionJobsRead      Permission = "jobs:read"
	PermissionJobsManage    Permission = "jobs:manage"
	PermissionSyncManage    Permission = "sync:manage"
	PermissionDevicesManage Permission = "devices:manage"
	PermissionAdmin         Permission = "admin"
)

// APIToken scopes are explicit capabilities for server-to-server applications.
// They are not roles: a token holds exactly the scopes it was created with.
const (
	ScopeShortLinksWrite = "short-links:write"
	ScopeJobsRun         = "jobs:run"
	// ScopeProductsWrite lets the storefront's server-side admin routes mirror a
	// Firestore product write into PostgreSQL during the migration. It is
	// narrower than the products:write permission: it can only reach the
	// routes registered with allowSessionOrApp.
	ScopeProductsWrite = "products:write"
)

var apiTokenScopes = map[string]struct{}{
	ScopeShortLinksWrite: {},
	ScopeJobsRun:         {},
	ScopeProductsWrite:   {},
}

// ValidAPITokenScope reports whether a scope is part of the published allowlist.
func ValidAPITokenScope(scope string) bool {
	_, ok := apiTokenScopes[scope]
	return ok
}

// ParseRole validates a role read from the database or a request.
func ParseRole(raw string) (Role, error) {
	switch Role(raw) {
	case RoleOwner, RoleAdmin, RoleCashier, RoleViewer:
		return Role(raw), nil
	default:
		return "", fmt.Errorf("unknown role %q", raw)
	}
}

func (r Role) rank() int {
	switch r {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleCashier:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// Allows reports whether the role grants at least the required level. Prefer
// Can for new checks; Allows remains for compatibility with existing callers.
func (r Role) Allows(required Role) bool {
	return r.rank() >= required.rank() && r.rank() > 0
}

// Can reports whether the role holds a permission.
func (r Role) Can(permission Permission) bool {
	for _, granted := range permissionsFor(r) {
		if granted == permission {
			return true
		}
	}
	return false
}

// Valid reports whether the role is known.
func (r Role) Valid() bool { return r.rank() > 0 }

// String keeps logs readable.
func (r Role) String() string { return strings.ToLower(string(r)) }

var readPermissions = []Permission{
	PermissionProductsRead,
	PermissionStockRead,
	PermissionClientsRead,
	PermissionInvoicesRead,
	PermissionFoliosRead,
	PermissionSettingsRead,
}

var cashierPermissions = append(append([]Permission{}, readPermissions...),
	PermissionClientsWrite,
	PermissionInvoicesWrite,
	PermissionStockAdjust,
	PermissionDevicesManage,
)

var adminPermissions = append(append([]Permission{}, cashierPermissions...),
	PermissionProductsWrite,
	PermissionInvoicesVoid,
	PermissionFoliosManage,
	PermissionSettingsWrite,
	PermissionAuditRead,
	PermissionJobsRead,
	PermissionJobsManage,
	PermissionSyncManage,
	PermissionAdmin,
)

func permissionsFor(role Role) []Permission {
	switch role {
	case RoleOwner, RoleAdmin:
		return adminPermissions
	case RoleCashier:
		return cashierPermissions
	case RoleViewer:
		return readPermissions
	default:
		return nil
	}
}
