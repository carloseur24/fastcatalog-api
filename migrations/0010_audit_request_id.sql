-- +goose Up

ALTER TABLE audit_log ADD COLUMN request_id text;
CREATE INDEX audit_log_tenant_request_idx
    ON audit_log (tenant_id, request_id) WHERE request_id IS NOT NULL;

-- +goose Down

DROP INDEX IF EXISTS audit_log_tenant_request_idx;
ALTER TABLE audit_log DROP COLUMN IF EXISTS request_id;
