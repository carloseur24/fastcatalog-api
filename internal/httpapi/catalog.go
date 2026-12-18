package httpapi

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/catalog"
	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
	"github.com/carloseur24/fastcatalog-api/internal/platform/httpkit"
)

// publicSnapshot returns the cached snapshot or a problem response.
func (s *server) publicSnapshot(w http.ResponseWriter, r *http.Request) (*catalog.Snapshot, bool) {
	if s.deps.Catalog == nil || s.deps.TenantID == uuid.Nil {
		apierr.Write(w, r, apierr.Unavailable("unavailable", "catalog is not configured"))
		return nil, false
	}

	snapshot, err := s.deps.Catalog.Get(r.Context(), s.deps.TenantID)
	if err != nil {
		s.logger(r.Context()).Error("load catalog snapshot", "error", err)
		apierr.Write(w, r, apierr.Internal("catalog unavailable", err))
		return nil, false
	}
	return snapshot, true
}

func setPublicCache(w http.ResponseWriter, version int64) string {
	etag := fmt.Sprintf(`W/"v%d"`, version)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, s-maxage=60, stale-while-revalidate=600")
	return etag
}

func notModified(r *http.Request, etag string) bool {
	return r.Header.Get("If-None-Match") == etag
}

func (s *server) publicTenant(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.publicSnapshot(w, r)
	if !ok {
		return
	}
	etag := setPublicCache(w, snapshot.Version)
	if notModified(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, snapshot.Tenant)
}

func (s *server) publicVersion(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.publicSnapshot(w, r)
	if !ok {
		return
	}
	etag := setPublicCache(w, snapshot.Version)
	if notModified(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, versionResponse{Version: snapshot.Version})
}

func (s *server) publicCategories(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.publicSnapshot(w, r)
	if !ok {
		return
	}
	etag := setPublicCache(w, snapshot.Version)
	if notModified(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, publicCategoriesResponse{
		Version: snapshot.Version, Items: snapshot.Categories,
	})
}

func (s *server) publicCatalog(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.publicSnapshot(w, r)
	if !ok {
		return
	}

	etag := setPublicCache(w, snapshot.Version)
	if notModified(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	query := r.URL.Query()
	limit, _ := strconv.Atoi(query.Get("limit"))
	filtered := snapshot.Filter(query.Get("category"), query.Get("q"))
	items, next := catalog.Page(filtered, query.Get("cursor"), limit)

	httpkit.WriteJSON(w, http.StatusOK, publicCatalogResponse{
		Version: snapshot.Version, Total: len(filtered), Items: items, NextCursor: next,
	})
}

func (s *server) publicProduct(w http.ResponseWriter, r *http.Request) {
	s.publicProductLookup(w, r, "sku", func(snapshot *catalog.Snapshot, value string) (catalog.Product, bool) {
		return snapshot.ProductBySKU(value)
	})
}

func (s *server) publicProductBySlug(w http.ResponseWriter, r *http.Request) {
	s.publicProductLookup(w, r, "slug", func(snapshot *catalog.Snapshot, value string) (catalog.Product, bool) {
		return snapshot.ProductBySlug(value)
	})
}

func (s *server) publicProductByAlias(w http.ResponseWriter, r *http.Request) {
	s.publicProductLookup(w, r, "alias", func(snapshot *catalog.Snapshot, value string) (catalog.Product, bool) {
		return snapshot.ProductByAlias(value)
	})
}

func (s *server) publicProductLookup(
	w http.ResponseWriter,
	r *http.Request,
	param string,
	lookup func(*catalog.Snapshot, string) (catalog.Product, bool),
) {
	snapshot, ok := s.publicSnapshot(w, r)
	if !ok {
		return
	}

	etag := setPublicCache(w, snapshot.Version)
	if notModified(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	product, found := lookup(snapshot, r.PathValue(param))
	if !found {
		apierr.Write(w, r, apierr.NotFound("not_found", "product not found"))
		return
	}
	// Additive header for non-storefront clients; the body is always the current
	// canonical product so a JSON API never answers with an HTTP redirect.
	if product.Slug != "" {
		w.Header().Set("X-Canonical-Slug", product.Slug)
	}
	httpkit.WriteJSON(w, http.StatusOK, product)
}
