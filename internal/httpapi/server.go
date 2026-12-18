// Package httpapi wires the HTTP surface.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/audit"
	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/billing"
	"github.com/carloseur24/fastcatalog-api/internal/catalog"
	"github.com/carloseur24/fastcatalog-api/internal/jobs"
	"github.com/carloseur24/fastcatalog-api/internal/ops"
	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
	"github.com/carloseur24/fastcatalog-api/internal/platform/httpkit"
	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/platform/reqctx"
	"github.com/carloseur24/fastcatalog-api/internal/product"
	"github.com/carloseur24/fastcatalog-api/internal/settings"
	"github.com/carloseur24/fastcatalog-api/internal/shortener"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
	syncsvc "github.com/carloseur24/fastcatalog-api/internal/sync"
)

const sessionCookie = "fc_session"

// Pinger is the subset of the database the readiness probe needs.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Deps are the collaborators the handlers need.
type Deps struct {
	Products     *product.Service
	Settings     *settings.Service
	Billing      *billing.Service
	Stock        *stock.Service
	Sync         *syncsvc.Service
	Shortener    *shortener.Service
	Audit        *audit.Service
	Jobs         *jobs.AdminService
	Ops          *ops.Service
	Logger       *slog.Logger
	DB           Pinger
	Pool         platformpg.DB
	Auth         *auth.Service
	Catalog      *catalog.Cache
	TenantID     uuid.UUID
	TenantSlug   string
	SecureCookie bool
	Limiter      *Limiter
	// TrustedProxies are the only peers allowed to supply X-Forwarded-For or
	// CF-Connecting-IP. Empty means no proxy headers are trusted.
	TrustedProxies []netip.Prefix
}

type server struct {
	deps    Deps
	metrics metrics
}

// newServer applies defaults and returns the server without HTTP middleware.
func newServer(deps Deps) *server {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.Limiter == nil {
		deps.Limiter = NewLimiter(10, 15*time.Minute)
	}
	if deps.Pool != nil {
		if deps.Settings == nil {
			deps.Settings = settings.NewService(deps.Pool)
		}
		if deps.Audit == nil {
			deps.Audit = audit.NewService(deps.Pool)
		}
		if deps.Jobs == nil {
			deps.Jobs = jobs.NewAdminService(deps.Pool)
		}
		if deps.Ops == nil {
			deps.Ops = ops.NewService(deps.Pool)
		}
	}
	if deps.Sync == nil && deps.Billing != nil {
		deps.Sync = syncsvc.NewService(deps.Billing)
	}
	return &server{deps: deps}
}

// New builds the root handler.
func New(deps Deps) http.Handler {
	s := newServer(deps)
	mux := http.NewServeMux()
	for _, rt := range s.routeInventory() {
		mux.Handle(rt.Method+" "+rt.Pattern, withRoute(rt.Pattern, rt.Handler))
	}

	logger := s.deps.Logger
	return withRequestID(logger, deps.TrustedProxies, withRecovery(logger, s.observe(withCSRF(mux))))
}

// requireServices rejects data routes when the billing/stock services were not
// wired. Production and the test harness always wire them.
func (s *server) requireServices(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Billing == nil || s.deps.Stock == nil {
			apierr.Write(w, r, apierr.Unavailable("unavailable", "billing or stock is not configured"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// logger returns the request logger when one is attached.
func (s *server) logger(ctx context.Context) *slog.Logger {
	return reqctx.Logger(ctx, s.deps.Logger)
}

func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := s.deps.DB.Ping(ctx); err != nil {
		s.logger(r.Context()).Warn("readiness probe failed", "error", err)
		httpkit.WriteJSON(w, http.StatusServiceUnavailable, readinessResponse{
			Status: "unavailable", Reason: "database",
		})
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, healthResponse{Status: "ready"})
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth == nil {
		apierr.Write(w, r, apierr.Unavailable("unavailable", "auth is not configured"))
		return
	}

	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}

	email := strings.TrimSpace(body.Email)
	if email == "" || body.Password == "" {
		apierr.Write(w, r, apierr.Validation("bad_request", "email and password are required"))
		return
	}

	ipKey := "ip|" + clientIP(r, s.deps.TrustedProxies)
	accountKey := "acct|" + strings.ToLower(email)
	if !s.deps.Limiter.Allow(ipKey) || !s.deps.Limiter.Allow(accountKey) {
		apierr.Write(w, r, apierr.RateLimited("rate_limited", "too many login attempts"))
		return
	}

	token, principal, err := s.deps.Auth.Login(r.Context(), s.deps.TenantSlug, email, body.Password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			apierr.Write(w, r, apierr.Unauthorized("invalid_credentials", "invalid email or password"))
			return
		}
		s.fail(w, r, "login failed", err)
		return
	}

	s.deps.Limiter.Reset(ipKey)
	s.deps.Limiter.Reset(accountKey)
	s.setSessionCookie(w, token)
	httpkit.WriteJSON(w, http.StatusOK, principal)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil && s.deps.Auth != nil {
		if principal, ok := principalFrom(r.Context()); ok {
			if err := s.deps.Auth.Logout(r.Context(), cookie.Value, principal.TenantID); err != nil {
				s.logger(r.Context()).Warn("logout failed", "error", err)
			}
		}
	}

	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is configurable for local HTTP; HttpOnly and SameSite are always set.
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.deps.SecureCookie,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) me(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFrom(r.Context())
	if !ok {
		apierr.Write(w, r, apierr.Unauthorized("unauthorized", "no principal"))
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, principal)
}

func (s *server) adminPing(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFrom(r.Context())
	httpkit.WriteJSON(w, http.StatusOK, adminPingResponse{
		TenantID: principal.TenantID, Role: principal.Role.String(),
	})
}

func (s *server) setSessionCookie(w http.ResponseWriter, token string) {
	ttl := 12 * time.Hour
	if s.deps.Auth != nil {
		ttl = s.deps.Auth.SessionTTL()
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is configurable for local HTTP; HttpOnly and SameSite are always set.
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.deps.SecureCookie,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

type principalKey struct{}

func withPrincipal(ctx context.Context, principal auth.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, principal)
}

func principalFrom(ctx context.Context) (auth.Principal, bool) {
	principal, ok := ctx.Value(principalKey{}).(auth.Principal)
	return principal, ok
}

func (s *server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err != nil || cookie.Value == "" {
			apierr.Write(w, r, apierr.Unauthorized("unauthorized", "missing session"))
			return
		}

		if s.deps.Auth == nil {
			apierr.Write(w, r, apierr.Unavailable("unavailable", "auth is not configured"))
			return
		}

		principal, err := s.deps.Auth.Authenticate(r.Context(), cookie.Value)
		if err != nil {
			if errors.Is(err, auth.ErrUnauthorized) {
				apierr.Write(w, r, apierr.Unauthorized("unauthorized", "invalid or expired session"))
				return
			}
			s.fail(w, r, "session lookup failed", err)
			return
		}

		if !s.tenantAllowed(w, r, principal) {
			return
		}
		ctx := reqctx.WithTenant(withPrincipal(r.Context(), principal), principal.TenantID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *server) requirePermission(permission auth.Permission, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFrom(r.Context())
		if !ok {
			apierr.Write(w, r, apierr.Unauthorized("unauthorized", "no principal"))
			return
		}
		if !principal.Role.Can(permission) {
			apierr.Write(w, r, apierr.Forbidden("forbidden", "role does not allow this action"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAppToken authenticates a server-to-server application with a scoped
// bearer token. The tenant always comes from the token row, never from a header.
func (s *server) requireAppToken(scope string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || strings.TrimSpace(raw) == "" {
			apierr.Write(w, r, apierr.Unauthorized("unauthorized", "missing application token"))
			return
		}

		if s.deps.Auth == nil {
			apierr.Write(w, r, apierr.Unavailable("unavailable", "auth is not configured"))
			return
		}

		token, err := s.deps.Auth.AuthenticateAPIToken(r.Context(), strings.TrimSpace(raw))
		if err != nil {
			if errors.Is(err, auth.ErrUnauthorized) {
				apierr.Write(w, r, apierr.Unauthorized("unauthorized", "invalid or expired application token"))
				return
			}
			s.fail(w, r, "application token lookup failed", err)
			return
		}

		if !token.HasScope(scope) {
			apierr.Write(w, r, apierr.Forbidden("forbidden", "application token lacks the "+scope+" scope"))
			return
		}
		if s.deps.TenantID != uuid.Nil && token.TenantID != s.deps.TenantID {
			apierr.Write(w, r, apierr.Forbidden("forbidden", "application tenant does not match this deployment"))
			return
		}

		// Data handlers read the tenant (and audit identity) from the principal.
		// The synthetic viewer role is never used for a permission check: this
		// route calls requireAppToken directly, and the token's scope is the gate.
		ctx := reqctx.WithTenant(r.Context(), token.TenantID)
		ctx = withPrincipal(ctx, auth.Principal{
			TenantID: token.TenantID,
			Email:    "app:" + token.Name,
			Role:     auth.RoleViewer,
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// tenantAllowed enforces the single-tenant deployment guard. A zero configured
// tenant means multi-tenant mode (tests and future hosts).
func (s *server) tenantAllowed(w http.ResponseWriter, r *http.Request, principal auth.Principal) bool {
	if s.deps.TenantID != uuid.Nil && principal.TenantID != s.deps.TenantID {
		apierr.Write(w, r, apierr.Forbidden("forbidden", "principal tenant does not match this deployment"))
		return false
	}
	return true
}

// sameOrigin accepts requests without browser origin headers (non-browser
// clients) and rejects any Origin/Referer that does not match the host.
func sameOrigin(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		return hostMatches(origin, r.Host)
	}
	if referer := r.Header.Get("Referer"); referer != "" {
		return hostMatches(referer, r.Host)
	}
	return true
}

func hostMatches(raw, host string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(parsed.Host, host)
}

// withCSRF rejects unsafe browser requests whose Origin/Referer does not match
// the host. Safe methods and non-browser clients (no origin headers) pass.
func withCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if !sameOrigin(r) {
			apierr.Write(w, r, apierr.Forbidden("csrf", "origin does not match host"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request, trusted []netip.Prefix) string {
	remote := remoteIP(r)
	if !isTrustedProxy(remote, trusted) {
		return remote
	}
	if forwarded := r.Header.Get("CF-Connecting-IP"); forwarded != "" {
		if ip, err := netip.ParseAddr(strings.TrimSpace(forwarded)); err == nil {
			return ip.String()
		}
	}
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		// The rightmost address is the one appended by the nearest trusted
		// proxy; any entries to its left are client-supplied and untrusted.
		parts := strings.Split(forwarded, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			if ip, err := netip.ParseAddr(strings.TrimSpace(parts[i])); err == nil {
				return ip.String()
			}
		}
	}
	return remote
}

func sanitizeRequestID(raw string) string {
	if raw == "" || len(raw) > 128 {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' {
			continue
		}
		return ""
	}
	return raw
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func isTrustedProxy(raw string, trusted []netip.Prefix) bool {
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return false
	}
	for _, prefix := range trusted {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func withRoute(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(reqctx.WithRoute(r.Context(), route)))
	})
}

func withRecovery(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				reqctx.Logger(r.Context(), logger).Error("panic recovered",
					"panic", recovered, "path", r.URL.Path)
				apierr.Write(w, r, apierr.Internal("internal error", nil))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func withRequestID(logger *slog.Logger, trusted []netip.Prefix, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := sanitizeRequestID(r.Header.Get("X-Request-Id"))
		if requestID == "" {
			requestID = uuid.NewString()
		}
		w.Header().Set("X-Request-Id", requestID)

		requestLogger := logger.With("request_id", requestID)
		ctx := reqctx.With(r.Context(), reqctx.Info{
			RequestID: requestID,
			Route:     r.URL.Path,
			Logger:    requestLogger,
			IP:        clientIP(r, trusted),
		})

		started := time.Now()
		served := r.WithContext(ctx)
		next.ServeHTTP(w, served)
		requestLogger.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"route", reqctx.From(served.Context()).Route,
			"duration_ms", time.Since(started).Milliseconds(),
		)
	})
}
