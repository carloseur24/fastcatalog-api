// Package audit records immutable mutation history for the tenant.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/platform/reqctx"
)

// Entry is one mutation audit record.
type Entry struct {
	TenantID      uuid.UUID
	ActorUserID   *uuid.UUID
	ActorDeviceID *uuid.UUID
	Action        string
	Entity        string
	EntityID      *uuid.UUID
	Before        any
	After         any
	IP            string
	RequestID     string
}

// Record writes an audit row through the provided executor. Callers inside a
// transaction pass the transaction so an audit failure rolls the mutation back.
func Record(ctx context.Context, exec pg.Executor, entry Entry) error {
	if entry.TenantID == uuid.Nil {
		return errors.New("audit entry has no tenant")
	}
	beforeRaw, err := marshal(entry.Before)
	if err != nil {
		return err
	}
	afterRaw, err := marshal(entry.After)
	if err != nil {
		return err
	}
	requestID := entry.RequestID
	if requestID == "" {
		requestID = reqctx.RequestID(ctx)
	}
	ip := entry.IP
	if ip == "" {
		ip = reqctx.From(ctx).IP
	}

	_, err = exec.Exec(ctx, `
		INSERT INTO audit_log (
			id, tenant_id, actor_user_id, actor_device_id, action, entity,
			entity_id, before, after, ip, request_id
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		uuid.New(), entry.TenantID, entry.ActorUserID, entry.ActorDeviceID,
		entry.Action, entry.Entity, entry.EntityID, beforeRaw, afterRaw,
		pg.NullString(ip), pg.NullString(requestID))
	if err != nil {
		return fmt.Errorf("write audit log: %w", err)
	}
	return nil
}

func marshal(value any) ([]byte, error) {
	if value == nil {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode audit value: %w", err)
	}
	return raw, nil
}
