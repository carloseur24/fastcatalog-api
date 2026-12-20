-- +goose Up

ALTER TABLE invoices ADD COLUMN clock_skew_seconds integer;

-- Leases created before this migration had no expiry; give them one so the
-- reclaim job has something to act on.
UPDATE folio_ranges
   SET expires_at = now() + interval '7 days'
 WHERE status = 'active' AND expires_at IS NULL;

INSERT INTO job_schedules (id, tenant_id, name, cron, timezone, job_type, payload)
VALUES
    (gen_random_uuid(), '00000000-0000-0000-0000-000000000001', 'folios-reclaim',
     '15 4 * * *', 'America/Caracas', 'folios.reclaim', '{}'::jsonb)
ON CONFLICT (tenant_id, name) DO NOTHING;

-- +goose Down

DELETE FROM job_schedules
 WHERE tenant_id = '00000000-0000-0000-0000-000000000001' AND name = 'folios-reclaim';
ALTER TABLE invoices DROP COLUMN clock_skew_seconds;
