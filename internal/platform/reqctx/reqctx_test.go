package reqctx

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
)

func TestValuesRoundTrip(t *testing.T) {
	tenant := uuid.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := With(context.Background(), Info{RequestID: "req-1", Logger: logger})

	if got := RequestID(ctx); got != "req-1" {
		t.Fatalf("RequestID = %q", got)
	}
	ctx = WithRoute(ctx, "/v1/products")
	ctx = WithTenant(ctx, tenant)
	info := From(ctx)
	if info.Route != "/v1/products" {
		t.Errorf("route = %q", info.Route)
	}
	if info.TenantID != tenant {
		t.Errorf("tenant = %s", info.TenantID)
	}
	if info.RequestID != "req-1" {
		t.Errorf("request id was lost: %q", info.RequestID)
	}
	if Logger(ctx, nil) != logger {
		t.Error("logger was lost")
	}
}

func TestZeroValueOutsideRequest(t *testing.T) {
	ctx := context.Background()
	if got := From(ctx); got.RequestID != "" || got.Route != "" || got.TenantID != uuid.Nil {
		t.Fatalf("From(background) = %+v", got)
	}
	fallback := slog.New(slog.NewTextHandler(io.Discard, nil))
	if Logger(ctx, fallback) != fallback {
		t.Error("Logger did not use the fallback")
	}
}
