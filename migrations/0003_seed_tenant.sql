-- +goose Up

INSERT INTO tenants (id, slug, name)
VALUES ('00000000-0000-0000-0000-000000000001', 'fenixsoft', 'Fenixsoft')
ON CONFLICT (id) DO NOTHING;

INSERT INTO tenant_state (tenant_id)
VALUES ('00000000-0000-0000-0000-000000000001')
ON CONFLICT (tenant_id) DO NOTHING;

INSERT INTO tenant_settings (tenant_id, section, value)
VALUES
    ('00000000-0000-0000-0000-000000000001', 'storefront', '{}'::jsonb),
    ('00000000-0000-0000-0000-000000000001', 'billing', '{}'::jsonb)
ON CONFLICT (tenant_id, section) DO NOTHING;

-- +goose Down

DELETE FROM tenant_settings
 WHERE tenant_id = '00000000-0000-0000-0000-000000000001';
DELETE FROM tenant_state
 WHERE tenant_id = '00000000-0000-0000-0000-000000000001';
DELETE FROM tenants
 WHERE id = '00000000-0000-0000-0000-000000000001';
