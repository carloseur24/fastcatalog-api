package httpapi

import (
	"errors"
	"net/http"

	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
	"github.com/carloseur24/fastcatalog-api/internal/platform/httpkit"
	"github.com/carloseur24/fastcatalog-api/internal/shortener"
)

func (s *server) shortenerService(w http.ResponseWriter, r *http.Request) (*shortener.Service, bool) {
	if s.deps.Shortener == nil {
		apierr.Write(w, r, apierr.Unavailable("unavailable", "shortener service is not configured"))
		return nil, false
	}
	return s.deps.Shortener, true
}

func (s *server) shortenerError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, shortener.ErrNotFound):
		apierr.Write(w, r, apierr.NotFound("not_found", "short link not found"))
	case errors.Is(err, shortener.ErrInvalidURL),
		errors.Is(err, shortener.ErrURLTooLong),
		errors.Is(err, shortener.ErrRecursiveURL),
		errors.Is(err, shortener.ErrInvalidSlug):
		apierr.Write(w, r, apierr.Validation("bad_request", err.Error()))
	default:
		s.logger(r.Context()).Error("shortener error", "error", err)
		apierr.Write(w, r, apierr.Internal("unexpected error", err))
	}
}

func (s *server) createShortLink(w http.ResponseWriter, r *http.Request) {
	var input shortener.CreateLinkInput
	if err := httpkit.DecodeJSON(w, r, &input); err != nil {
		apierr.Write(w, r, err)
		return
	}

	service, ok := s.shortenerService(w, r)
	if !ok {
		return
	}

	tenantID := s.tenantID(r)
	created, err := service.Shorten(r.Context(), tenantID, input, r.Host)
	if err != nil {
		s.shortenerError(w, r, err)
		return
	}

	httpkit.WriteJSON(w, http.StatusCreated, created)
}

func (s *server) redirectShortLink(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if slug == "" {
		apierr.Write(w, r, apierr.NotFound("not_found", "short link not found"))
		return
	}

	service, ok := s.shortenerService(w, r)
	if !ok {
		return
	}

	link, err := service.Resolve(r.Context(), slug)
	if err != nil {
		s.shortenerError(w, r, err)
		return
	}

	http.Redirect(w, r, link.OriginalURL, http.StatusFound)
}
