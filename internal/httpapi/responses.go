package httpapi

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/catalog"
	syncsvc "github.com/carloseur24/fastcatalog-api/internal/sync"
)

type healthResponse struct {
	Status string `json:"status"`
}

type readinessResponse struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type versionResponse struct {
	Version int64 `json:"version"`
}

type deviceRegistrationResponse struct {
	DeviceID   uuid.UUID `json:"device_id"`
	Token      string    `json:"token"`
	FolioStart int       `json:"folio_start"`
	FolioEnd   int       `json:"folio_end"`
}

type adminPingResponse struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Role     string    `json:"role"`
}

type listResponse[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
}

type nextFolioResponse struct {
	NextFolio int `json:"next_folio"`
}

type leaseResponse struct {
	StartFolio int `json:"start_folio"`
	EndFolio   int `json:"end_folio"`
}

type stockAdjustResponse struct {
	ProductID uuid.UUID `json:"product_id"`
	Before    int       `json:"before"`
	After     int       `json:"after"`
}

type enqueueResponse struct {
	ID   uuid.UUID `json:"id"`
	Type string    `json:"type"`
}

type syncCatalogResponse struct {
	Version     int64             `json:"version"`
	GeneratedAt time.Time         `json:"generated_at"`
	Products    []catalog.Product `json:"products"`
}

type heartbeatResponse struct {
	ServerTime time.Time  `json:"server_time"`
	DeviceID   *uuid.UUID `json:"device_id"`
}

type syncBatchResponse struct {
	Results []syncsvc.Result `json:"results"`
}

type publicCatalogResponse struct {
	Version    int64             `json:"version"`
	Total      int               `json:"total"`
	Items      []catalog.Product `json:"items"`
	NextCursor string            `json:"next_cursor"`
}

type publicCategoriesResponse struct {
	Version int64              `json:"version"`
	Items   []catalog.Category `json:"items"`
}

type sectionsResponse struct {
	Sections map[string]json.RawMessage `json:"sections"`
}

type settingResponse struct {
	Section string          `json:"section"`
	Value   json.RawMessage `json:"value"`
}
