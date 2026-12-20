package httpapi

import (
	"net/http"
	"strings"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/platform/httpkit"
)

// route is one method+path registration in the public HTTP surface.
//
// routeInventory is the single source of truth used by New to register
// handlers. Keeping it as data (instead of inline mux.Handle calls) lets the
// route inventory test and, later, the OpenAPI coverage test compare the
// published contract against what the server actually serves.
type route struct {
	Method  string
	Pattern string
	Handler http.Handler
}

// routeInventory returns every route served by the API, including probes.
func (s *server) routeInventory() []route {
	allow := func(permission auth.Permission, handler http.HandlerFunc) http.Handler {
		return s.requireSession(s.requirePermission(permission, s.requireServices(handler)))
	}
	// allowSessionOrApp keeps the browser contract while letting an application
	// token with an explicit scope call the same handler. The Authorization
	// header selects the app path; everything else keeps the session path.
	allowSessionOrApp := func(permission auth.Permission, scope string, handler http.HandlerFunc) http.Handler {
		session := s.requireSession(s.requirePermission(permission, s.requireServices(handler)))
		app := s.requireAppToken(scope, s.requireServices(handler))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				app.ServeHTTP(w, r)
				return
			}
			session.ServeHTTP(w, r)
		})
	}

	return []route{
		// Probes and process metrics.
		{http.MethodGet, "/healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpkit.WriteJSON(w, http.StatusOK, healthResponse{Status: "ok"})
		})},
		{http.MethodGet, "/readyz", http.HandlerFunc(s.ready)},
		{http.MethodGet, "/metrics", http.HandlerFunc(s.metricsHandler)},

		// Authentication.
		{http.MethodPost, "/v1/auth/login", http.HandlerFunc(s.login)},
		{http.MethodPost, "/v1/auth/logout", s.requireSession(http.HandlerFunc(s.logout))},
		{http.MethodGet, "/v1/auth/me", s.requireSession(http.HandlerFunc(s.me))},
		{http.MethodGet, "/v1/admin/ping", allow(auth.PermissionAdmin, s.adminPing)},

		// Public storefront reads and short links.
		{http.MethodGet, "/s/{slug}", http.HandlerFunc(s.redirectShortLink)},
		{http.MethodGet, "/v1/public/tenant", http.HandlerFunc(s.publicTenant)},
		{http.MethodGet, "/v1/public/version", http.HandlerFunc(s.publicVersion)},
		{http.MethodGet, "/v1/public/categories", http.HandlerFunc(s.publicCategories)},
		{http.MethodGet, "/v1/public/catalog", http.HandlerFunc(s.publicCatalog)},
		{http.MethodGet, "/v1/public/catalog/by-slug/{slug}", http.HandlerFunc(s.publicProductBySlug)},
		{http.MethodGet, "/v1/public/catalog/by-alias/{alias}", http.HandlerFunc(s.publicProductByAlias)},
		{http.MethodGet, "/v1/public/catalog/{sku}", http.HandlerFunc(s.publicProduct)},

		// Products and stock.
		{http.MethodGet, "/v1/products", allow(auth.PermissionProductsRead, s.listProducts)},
		{http.MethodPost, "/v1/products", allow(auth.PermissionProductsWrite, s.createProduct)},
		{http.MethodGet, "/v1/products/{id}", allow(auth.PermissionProductsRead, s.getProduct)},
		{http.MethodPatch, "/v1/products/{id}", allowSessionOrApp(auth.PermissionProductsWrite, auth.ScopeProductsWrite, s.patchProduct)},
		{http.MethodPost, "/v1/products/{id}/price", allow(auth.PermissionProductsWrite, s.updatePrice)},
		{http.MethodPost, "/v1/products/{id}/stock-adjust", allow(auth.PermissionStockAdjust, s.adjustStock)},
		{http.MethodGet, "/v1/stock/movements", allow(auth.PermissionStockRead, s.listMovements)},
		{http.MethodPost, "/v1/short-links", allowSessionOrApp(auth.PermissionProductsRead, auth.ScopeShortLinksWrite, s.createShortLink)},

		// Clients and invoices.
		{http.MethodGet, "/v1/clients", allow(auth.PermissionClientsRead, s.listClients)},
		{http.MethodPost, "/v1/clients", allow(auth.PermissionClientsWrite, s.createClient)},
		{http.MethodGet, "/v1/clients/{id}", allow(auth.PermissionClientsRead, s.getClient)},
		{http.MethodPut, "/v1/clients/{id}", allow(auth.PermissionClientsWrite, s.putClient)},
		{http.MethodPatch, "/v1/clients/{id}", allow(auth.PermissionClientsWrite, s.patchClient)},
		{http.MethodGet, "/v1/invoices", allow(auth.PermissionInvoicesRead, s.listInvoices)},
		{http.MethodPost, "/v1/invoices", allow(auth.PermissionInvoicesWrite, s.createInvoice)},
		{http.MethodGet, "/v1/invoices/{id}", allow(auth.PermissionInvoicesRead, s.getInvoice)},
		{http.MethodPost, "/v1/invoices/{id}/void", allow(auth.PermissionInvoicesVoid, s.voidInvoice)},

		// Folios.
		{http.MethodGet, "/v1/folios/next", allow(auth.PermissionFoliosRead, s.nextFolio)},
		{http.MethodPost, "/v1/folios/lease", allow(auth.PermissionFoliosManage, s.leaseFolios)},
		{http.MethodPost, "/v1/folios/return", allow(auth.PermissionFoliosManage, s.returnFolios)},

		// Settings, audit and jobs.
		{http.MethodGet, "/v1/settings", allow(auth.PermissionSettingsRead, s.getSettings)},
		{http.MethodPatch, "/v1/settings", allow(auth.PermissionSettingsWrite, s.patchSettings)},
		{http.MethodPost, "/v1/settings", allow(auth.PermissionSettingsWrite, s.patchSettings)},
		{http.MethodGet, "/v1/audit", allow(auth.PermissionAuditRead, s.listAudit)},
		{http.MethodGet, "/v1/jobs", allow(auth.PermissionJobsRead, s.listJobs)},
		{http.MethodPost, "/v1/jobs", allow(auth.PermissionJobsManage, s.enqueueJob)},
		{http.MethodGet, "/v1/jobs/{id}", allow(auth.PermissionJobsRead, s.getJob)},
		{http.MethodGet, "/v1/sync/status", allow(auth.PermissionSyncManage, s.syncStatus)},

		// Device authentication and offline sync.
		{http.MethodPost, "/v1/auth/device/register", s.requireSession(s.requirePermission(auth.PermissionDevicesManage, s.requireServices(http.HandlerFunc(s.registerDevice))))},
		{http.MethodPost, "/v1/sync/batch", s.requireDevice(http.HandlerFunc(s.syncBatch))},
		{http.MethodGet, "/v1/sync/catalog", s.requireDevice(http.HandlerFunc(s.syncCatalog))},
		{http.MethodGet, "/v1/sync/catalog-snapshot", s.requireDevice(http.HandlerFunc(s.syncCatalog))},
		{http.MethodPost, "/v1/sync/heartbeat", s.requireDevice(http.HandlerFunc(s.syncHeartbeat))},
	}
}
