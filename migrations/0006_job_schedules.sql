-- +goose Up

INSERT INTO job_schedules (id, tenant_id, name, cron, timezone, job_type, payload)
VALUES
    (gen_random_uuid(), '00000000-0000-0000-0000-000000000001', 'sheet-import',
     '0 8,11,14,17,20 * * 1-5', 'America/Caracas', 'sheet.import', '{}'::jsonb),
    (gen_random_uuid(), '00000000-0000-0000-0000-000000000001', 'optimize-images',
     '30 8,11,14,17,20 * * 1-5', 'America/Caracas', 'images.optimize', '{}'::jsonb),
    (gen_random_uuid(), '00000000-0000-0000-0000-000000000001', 'google-health',
     '0 7 * * *', 'America/Caracas', 'google.health', '{}'::jsonb),
    (gen_random_uuid(), '00000000-0000-0000-0000-000000000001', 'stock-reconcile',
     '0 23 * * *', 'America/Caracas', 'stock.reconcile', '{}'::jsonb)
ON CONFLICT (tenant_id, name) DO NOTHING;

-- +goose Down

DELETE FROM job_schedules
 WHERE tenant_id = '00000000-0000-0000-0000-000000000001'
   AND name IN ('sheet-import', 'optimize-images', 'google-health', 'stock-reconcile');
