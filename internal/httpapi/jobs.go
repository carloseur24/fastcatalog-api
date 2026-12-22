package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/jobs"
	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
	"github.com/carloseur24/fastcatalog-api/internal/platform/httpkit"
)

// allowedJobTypes is the registered worker set. Manual enqueues cannot create
// arbitrary queue rows.
var allowedJobTypes = map[string]bool{
	"sheet.import":     true,
	"stock.reconcile":  true,
	"folios.reclaim":   true,
	"cache.purge":      true,
	"images.optimize":  true,
	"google.health":    true,
	"listing.generate": true,
}

// ownerOnlyJobs can mutate the whole catalog or purge caches.
var ownerOnlyJobs = map[string]bool{
	"sheet.import": true,
	"cache.purge":  true,
}

func (s *server) listJobs(w http.ResponseWriter, r *http.Request) {
	result, err := s.deps.Jobs.List(r.Context(), s.tenantID(r), jobs.ListFilter{
		Status: r.URL.Query().Get("status"),
		Type:   r.URL.Query().Get("type"),
		Cursor: r.URL.Query().Get("cursor"),
		Limit:  httpkit.ParseLimit(r.URL.Query().Get("limit"), 50, 500),
	})
	if err != nil {
		s.fail(w, r, "list jobs", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, listResponse[jobs.Job]{
		Items: result.Items, NextCursor: result.NextCursor,
	})
}

func (s *server) getJob(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "job id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	job, err := s.deps.Jobs.Get(r.Context(), s.tenantID(r), id)
	if err != nil {
		s.fail(w, r, "get job", err)
		return
	}
	if job == nil {
		apierr.Write(w, r, apierr.NotFound("not_found", "job not found"))
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, job)
}

func (s *server) enqueueJob(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	if body.Type == "" {
		apierr.Write(w, r, apierr.Validation("bad_request", "type is required"))
		return
	}
	if !allowedJobTypes[body.Type] {
		apierr.Write(w, r, apierr.Validation("bad_request", "unknown job type"))
		return
	}
	if ownerOnlyJobs[body.Type] {
		if principal := s.principal(r); principal.Role != auth.RoleOwner {
			apierr.Write(w, r, apierr.Forbidden("forbidden", "only the owner can enqueue this job"))
			return
		}
	}

	if err := validateJobPayload(body.Type, body.Payload); err != nil {
		apierr.Write(w, r, apierr.Validation("bad_request", err.Error()))
		return
	}
	principal := s.principal(r)
	id, err := s.deps.Jobs.Enqueue(r.Context(), s.tenantID(r), body.Type, body.Payload, &principal.UserID)
	if err != nil {
		s.fail(w, r, "enqueue job", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusCreated, enqueueResponse{ID: id, Type: body.Type})
}

// allowedPayloadKeys lists the payload fields understood by each job type run
// by this service. nil means the type is still executed by an external Node
// script whose schema owns its payload shape (validated there).
var allowedPayloadKeys = map[string]map[string]bool{
	"sheet.import":    {},
	"stock.reconcile": {},
	"folios.reclaim":  {},
	"cache.purge":     {"tags": true},
	"images.optimize": {
		"apply":         true,
		"refresh":       true,
		"prune_orphans": true,
		"pruneOrphans":  true,
		"limit":         true,
		"manifest":      true,
	},
	"google.health":    {},
	"listing.generate": nil,
}

func validateJobPayload(jobType string, raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return errors.New("payload must be a JSON object")
	}
	if allowed, restricted := allowedPayloadKeys[jobType]; restricted && allowed != nil {
		for key := range object {
			if !allowed[key] {
				return errors.New(jobType + " payload does not allow field " + key)
			}
		}
	}
	if jobType == "cache.purge" {
		if tags, ok := object["tags"]; ok {
			list, ok := tags.([]any)
			if !ok {
				return errors.New("cache.purge payload.tags must be an array")
			}
			for _, tag := range list {
				if _, ok := tag.(string); !ok {
					return errors.New("cache.purge payload.tags must contain strings")
				}
			}
		}
	}
	return nil
}

// syncStatus summarises the last imports and any stock drift.
func (s *server) syncStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.deps.Ops.Status(r.Context(), s.tenantID(r), s.deps.Stock)
	if err != nil {
		s.fail(w, r, "sync status", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, status)
}
