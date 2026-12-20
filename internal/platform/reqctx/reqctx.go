// Package reqctx carries request-scoped values (request id, route, tenant and
// logger) without threading them through every handler signature.
package reqctx

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
)

// Info is the request-scoped metadata attached by the HTTP middleware.
type Info struct {
	RequestID string
	Route     string
	TenantID  uuid.UUID
	Logger    *slog.Logger
	IP        string
}

type key struct{}

// With attaches info to ctx. The info is stored by pointer so middleware can
// observe updates made by inner handlers (for example the matched route).
func With(ctx context.Context, info Info) context.Context {
	holder := info
	return context.WithValue(ctx, key{}, &holder)
}

// From returns a copy of the request info, or the zero value outside a request.
func From(ctx context.Context) Info {
	if info, ok := ctx.Value(key{}).(*Info); ok && info != nil {
		return *info
	}
	return Info{}
}

func infoPtr(ctx context.Context) *Info {
	info, _ := ctx.Value(key{}).(*Info)
	return info
}

// WithRoute updates the request-scoped route, preserving the shared Info.
func WithRoute(ctx context.Context, route string) context.Context {
	if info := infoPtr(ctx); info != nil {
		info.Route = route
		return ctx
	}
	info := Info{Route: route}
	return context.WithValue(ctx, key{}, &info)
}

// WithTenant updates the request-scoped tenant, preserving the shared Info.
func WithTenant(ctx context.Context, tenantID uuid.UUID) context.Context {
	if info := infoPtr(ctx); info != nil {
		info.TenantID = tenantID
		return ctx
	}
	info := Info{TenantID: tenantID}
	return context.WithValue(ctx, key{}, &info)
}

// RequestID returns the request id, or an empty string.
func RequestID(ctx context.Context) string {
	return From(ctx).RequestID
}

// Logger returns the request logger, falling back to fallback when unset.
func Logger(ctx context.Context, fallback *slog.Logger) *slog.Logger {
	if logger := From(ctx).Logger; logger != nil {
		return logger
	}
	if fallback != nil {
		return fallback
	}
	return slog.Default()
}
