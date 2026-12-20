package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"
)

// contractRoutes is the registered surface as of the current /v1 wire
// contract. Adding or removing a route requires updating this list, which in
// turn forces an explicit decision about the published contract.
var contractRoutes = []string{
	"GET /healthz",
	"GET /metrics",
	"GET /readyz",
	"GET /s/{slug}",
	"GET /v1/admin/ping",
	"GET /v1/audit",
	"GET /v1/auth/me",
	"GET /v1/clients",
	"GET /v1/clients/{id}",
	"GET /v1/folios/next",
	"GET /v1/invoices",
	"GET /v1/invoices/{id}",
	"GET /v1/jobs",
	"GET /v1/jobs/{id}",
	"GET /v1/products",
	"GET /v1/products/{id}",
	"GET /v1/public/catalog",
	"GET /v1/public/catalog/by-alias/{alias}",
	"GET /v1/public/catalog/by-slug/{slug}",
	"GET /v1/public/catalog/{sku}",
	"GET /v1/public/categories",
	"GET /v1/public/tenant",
	"GET /v1/public/version",
	"GET /v1/settings",
	"GET /v1/stock/movements",
	"GET /v1/sync/catalog",
	"GET /v1/sync/catalog-snapshot",
	"GET /v1/sync/status",
	"PATCH /v1/clients/{id}",
	"PATCH /v1/products/{id}",
	"PATCH /v1/settings",
	"POST /v1/auth/device/register",
	"POST /v1/auth/login",
	"POST /v1/auth/logout",
	"POST /v1/clients",
	"POST /v1/folios/lease",
	"POST /v1/folios/return",
	"POST /v1/invoices",
	"POST /v1/invoices/{id}/void",
	"PUT /v1/clients/{id}",
	"POST /v1/jobs",
	"POST /v1/products",
	"POST /v1/products/{id}/price",
	"POST /v1/products/{id}/stock-adjust",
	"POST /v1/settings",
	"POST /v1/short-links",
	"POST /v1/sync/batch",
	"POST /v1/sync/heartbeat",
}

func TestRouteInventoryMatchesContract(t *testing.T) {
	s := newServer(Deps{})

	seen := make(map[string]bool, len(contractRoutes))
	got := make([]string, 0, len(contractRoutes))
	for _, rt := range s.routeInventory() {
		key := rt.Method + " " + rt.Pattern
		if rt.Method == "" || rt.Pattern == "" {
			t.Errorf("route has an empty method or pattern: %+v", rt)
		}
		if rt.Handler == nil {
			t.Errorf("route %s has no handler", key)
		}
		if seen[key] {
			t.Errorf("duplicate route registration: %s", key)
		}
		seen[key] = true
		got = append(got, key)
	}

	want := append([]string(nil), contractRoutes...)
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("route inventory mismatch\n got: %v\nwant: %v", got, want)
	}
}

func TestRouteInventoryIsServedByNew(t *testing.T) {
	handler := testHandler(fakePinger{})

	for _, rt := range newServer(Deps{}).routeInventory() {
		rec := httptestResponse(handler, rt.Method, rt.Pattern)
		// Any response other than the mux's own 404/405 proves the route is
		// wired. Handlers may legitimately answer 401/503 without a database.
		if rec == http.StatusNotFound || rec == http.StatusMethodNotAllowed {
			t.Errorf("%s %s is not served by New (status %d)", rt.Method, rt.Pattern, rec)
		}
	}
}

func httptestResponse(handler http.Handler, method, path string) int {
	req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code
}
