package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
	"github.com/carloseur24/fastcatalog-api/internal/platform/httpkit"
	"github.com/carloseur24/fastcatalog-api/internal/platform/reqctx"
	syncsvc "github.com/carloseur24/fastcatalog-api/internal/sync"
)

func (s *server) registerDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string `json:"name"`
		RangeSize int    `json:"range_size"`
	}
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	if strings.TrimSpace(body.Name) == "" {
		apierr.Write(w, r, apierr.Validation("bad_request", "name is required"))
		return
	}
	if body.RangeSize == 0 {
		body.RangeSize = 100
	}

	principal := s.principal(r)
	deviceID, token, err := s.deps.Auth.RegisterDevice(r.Context(), principal, body.Name)
	if err != nil {
		s.fail(w, r, "register device", err)
		return
	}

	start, end, err := s.deps.Billing.Lease(r.Context(), s.tenantID(r), deviceID, body.RangeSize)
	if err != nil {
		// Compensate the device/token creation so a failed lease does not leave
		// an active orphan device whose token the caller never received.
		if revokeErr := s.deps.Auth.RevokeDevice(context.WithoutCancel(r.Context()), principal.TenantID, deviceID); revokeErr != nil {
			s.logger(r.Context()).Warn("revoke device after lease failure", "device_id", deviceID, "error", revokeErr)
		}
		s.billingError(w, r, err)
		return
	}

	httpkit.WriteJSON(w, http.StatusCreated, deviceRegistrationResponse{
		DeviceID: deviceID, Token: token, FolioStart: start, FolioEnd: end,
	})
}

// requireDevice authenticates a biller with its bearer token.
func (s *server) requireDevice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Auth == nil {
			apierr.Write(w, r, apierr.Unavailable("unavailable", "auth is not configured"))
			return
		}

		header := r.Header.Get("Authorization")
		token, ok := strings.CutPrefix(header, "Bearer ")
		if !ok || token == "" {
			apierr.Write(w, r, apierr.Unauthorized("unauthorized", "missing device token"))
			return
		}

		principal, err := s.deps.Auth.AuthenticateDevice(r.Context(), token)
		if err != nil {
			if errors.Is(err, auth.ErrUnauthorized) {
				apierr.Write(w, r, apierr.Unauthorized("unauthorized", "invalid or expired device token"))
				return
			}
			s.fail(w, r, "device auth", err)
			return
		}

		if !s.tenantAllowed(w, r, principal) {
			return
		}
		ctx := reqctx.WithTenant(withPrincipal(r.Context(), principal), principal.TenantID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// syncBatch applies a device's outbox. Each item is its own transaction, so one
// bad bill cannot roll back the rest of the batch.
func (s *server) syncBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []syncsvc.Item `json:"items"`
	}
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	if len(body.Items) == 0 {
		apierr.Write(w, r, apierr.Validation("bad_request", "items is required"))
		return
	}
	if len(body.Items) > 50 {
		apierr.Write(w, r, apierr.Validation("bad_request", "at most 50 items per batch"))
		return
	}
	if s.deps.Sync == nil {
		apierr.Write(w, r, apierr.Unavailable("unavailable", "sync is not configured"))
		return
	}

	principal := s.principal(r)
	results := s.deps.Sync.Batch(r.Context(), s.tenantID(r), principal, body.Items)
	s.invalidate(r)
	httpkit.WriteJSON(w, http.StatusOK, syncBatchResponse{Results: results})
}

// syncCatalog returns the full storefront snapshot. The device replaces its
// local copy wholesale, which is simpler and safer than a diff at this size.
// /v1/sync/catalog is the deprecated alias; /v1/sync/catalog-snapshot is the
// documented name.
func (s *server) syncCatalog(w http.ResponseWriter, r *http.Request) {
	if s.deps.Catalog == nil {
		apierr.Write(w, r, apierr.Unavailable("unavailable", "catalog is not configured"))
		return
	}
	snapshot, err := s.deps.Catalog.Get(r.Context(), s.tenantID(r))
	if err != nil {
		s.fail(w, r, "sync catalog", err)
		return
	}

	etag := fmt.Sprintf(`W/"v%d"`, snapshot.Version)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, syncCatalogResponse{
		Version: snapshot.Version, GeneratedAt: time.Now().UTC(), Products: snapshot.Products,
	})
}

func (s *server) syncHeartbeat(w http.ResponseWriter, r *http.Request) {
	principal := s.principal(r)
	if principal.DeviceID == nil {
		apierr.Write(w, r, apierr.Unauthorized("unauthorized", "not a device"))
		return
	}

	if err := s.deps.Auth.TouchDevice(r.Context(), s.tenantID(r), *principal.DeviceID); err != nil {
		s.fail(w, r, "heartbeat", err)
		return
	}

	httpkit.WriteJSON(w, http.StatusOK, heartbeatResponse{
		ServerTime: time.Now().UTC(), DeviceID: principal.DeviceID,
	})
}
