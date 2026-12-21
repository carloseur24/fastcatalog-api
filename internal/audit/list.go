package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/platform/keyset"
	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// ListItem is one audit row.
type ListItem struct {
	ID            uuid.UUID       `json:"id"`
	ActorUserID   *uuid.UUID      `json:"actor_user_id"`
	ActorDeviceID *uuid.UUID      `json:"actor_device_id"`
	Action        string          `json:"action"`
	Entity        string          `json:"entity"`
	EntityID      *uuid.UUID      `json:"entity_id"`
	Before        json.RawMessage `json:"before,omitempty"`
	After         json.RawMessage `json:"after,omitempty"`
	IP            string          `json:"ip,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
}

// ListFilter selects a keyset page ordered by created_at and id.
type ListFilter struct {
	Action string
	Entity string
	Cursor string
	Limit  int
}

// ListResult is one page of audit rows.
type ListResult struct {
	Items      []ListItem
	NextCursor string
}

// List reads a tenant-scoped audit page.
func List(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, filter ListFilter) (ListResult, error) {
	if filter.Limit <= 0 {
		filter.Limit = 100
	}
	createdAt, id, hasCursor := decodeCursor(filter.Cursor)
	rows, err := exec.Query(ctx, `
		SELECT id, actor_user_id, actor_device_id, action, entity, entity_id,
		       before, after, COALESCE(ip::text, ''), created_at
		  FROM audit_log
		 WHERE tenant_id = $1
		   AND ($2 = '' OR action = $2)
		   AND ($3 = '' OR entity = $3)
		   AND ($4::timestamptz IS NULL OR (created_at, id) < ($4, $5::uuid))
		 ORDER BY created_at DESC, id DESC
		 LIMIT $6`, tenantID, filter.Action, filter.Entity,
		nullableTime(createdAt, hasCursor), nullableUUID(id, hasCursor), filter.Limit+1)
	if err != nil {
		return ListResult{}, fmt.Errorf("list audit: %w", err)
	}
	defer rows.Close()

	result := ListResult{Items: []ListItem{}}
	for rows.Next() {
		var item ListItem
		if err := rows.Scan(&item.ID, &item.ActorUserID, &item.ActorDeviceID, &item.Action,
			&item.Entity, &item.EntityID, &item.Before, &item.After, &item.IP, &item.CreatedAt); err != nil {
			return ListResult{}, fmt.Errorf("scan audit: %w", err)
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate audit: %w", err)
	}
	if len(result.Items) > filter.Limit {
		result.Items = result.Items[:filter.Limit]
		last := result.Items[len(result.Items)-1]
		result.NextCursor = keyset.Encode(last.CreatedAt.UTC().Format(time.RFC3339Nano), last.ID.String())
	}
	return result, nil
}

func decodeCursor(raw string) (time.Time, uuid.UUID, bool) {
	values, ok := keyset.Decode(raw)
	if !ok || len(values) != 2 {
		return time.Time{}, uuid.Nil, false
	}
	at, err := time.Parse(time.RFC3339Nano, values[0])
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	id, err := uuid.Parse(values[1])
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	return at, id, true
}

func nullableTime(at time.Time, ok bool) any {
	if !ok {
		return nil
	}
	return at
}

func nullableUUID(id uuid.UUID, ok bool) any {
	if !ok {
		return nil
	}
	return id
}
