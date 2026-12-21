-- +goose Up

CREATE TABLE tenants (
    id         uuid PRIMARY KEY,
    slug       text NOT NULL UNIQUE,
    name       text NOT NULL,
    status     text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tenant_state (
    tenant_id       uuid PRIMARY KEY REFERENCES tenants (id) ON DELETE RESTRICT,
    catalog_version bigint NOT NULL DEFAULT 1,
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tenant_settings (
    tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    section    text NOT NULL,
    value      jsonb NOT NULL DEFAULT '{}'::jsonb,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, section)
);

CREATE TABLE users (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    email         text NOT NULL,
    password_hash text NOT NULL,
    role          text NOT NULL CHECK (role IN ('owner', 'admin', 'cashier', 'viewer')),
    status        text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    last_login_at timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_tenant_email_key ON users (tenant_id, lower(email));
CREATE INDEX users_tenant_role_idx ON users (tenant_id, role);

CREATE TABLE sessions (
    id         uuid PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
    token_hash bytea NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    ip         inet,
    user_agent text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sessions_tenant_expires_idx ON sessions (tenant_id, expires_at);
CREATE INDEX sessions_user_idx ON sessions (user_id);

CREATE TABLE devices (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
    name         text NOT NULL,
    status       text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'revoked')),
    last_seen_at timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX devices_tenant_user_idx ON devices (tenant_id, user_id);
CREATE INDEX devices_tenant_seen_idx ON devices (tenant_id, last_seen_at DESC);

CREATE TABLE device_tokens (
    id         uuid PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    device_id  uuid NOT NULL REFERENCES devices (id) ON DELETE RESTRICT,
    token_hash bytea NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX device_tokens_device_idx ON device_tokens (device_id);
CREATE INDEX device_tokens_tenant_idx ON device_tokens (tenant_id, device_id);

CREATE TABLE categories (
    id              uuid PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    slug            text NOT NULL,
    name            text NOT NULL,
    parent_id       uuid REFERENCES categories (id) ON DELETE RESTRICT,
    drive_folder_id text,
    sort_order      integer NOT NULL DEFAULT 0,
    source          text NOT NULL DEFAULT 'manual',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX categories_tenant_slug_key ON categories (tenant_id, slug);
CREATE INDEX categories_tenant_parent_idx ON categories (tenant_id, parent_id, sort_order);

CREATE TABLE products (
    id               uuid PRIMARY KEY,
    tenant_id        uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    sku              text NOT NULL,
    name             text NOT NULL,
    slug             text,
    catalog_name     text,
    description      text NOT NULL DEFAULT '',
    subcategory      text,
    search_keywords  text[] NOT NULL DEFAULT '{}',
    category_id      uuid REFERENCES categories (id) ON DELETE RESTRICT,
    item_type        text,
    unit             text NOT NULL DEFAULT 'unidad',
    status           text NOT NULL DEFAULT 'active'
                     CHECK (status IN ('active', 'missing_from_source', 'retired', 'draft')),
    legacy_stock_status text,
    quantity         integer NOT NULL DEFAULT 0,
    price_ves_minor  bigint NOT NULL DEFAULT 0,
    price_bcv_minor  bigint NOT NULL DEFAULT 0,
    price_usd_minor  bigint NOT NULL DEFAULT 0,
    supplier         text,
    rating           numeric(3, 2),
    review_count     integer NOT NULL DEFAULT 0,
    superseded_by_id uuid REFERENCES products (id) ON DELETE RESTRICT,
    legacy_id        text,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    retired_at       timestamptz
);
CREATE UNIQUE INDEX products_tenant_sku_active_key
    ON products (tenant_id, sku) WHERE status <> 'retired';
CREATE UNIQUE INDEX products_tenant_legacy_key
    ON products (tenant_id, legacy_id) WHERE legacy_id IS NOT NULL;
CREATE INDEX products_tenant_status_category_idx ON products (tenant_id, status, category_id);
CREATE INDEX products_tenant_updated_idx ON products (tenant_id, updated_at DESC);
CREATE INDEX products_tenant_slug_idx ON products (tenant_id, slug);

CREATE TABLE product_skus (
    id         uuid PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    product_id uuid NOT NULL REFERENCES products (id) ON DELETE RESTRICT,
    sku        text NOT NULL,
    valid_from timestamptz NOT NULL DEFAULT now(),
    valid_to   timestamptz
);
CREATE UNIQUE INDEX product_skus_product_sku_key ON product_skus (product_id, sku);
CREATE INDEX product_skus_tenant_sku_idx ON product_skus (tenant_id, sku);

CREATE TABLE sku_aliases (
    id         uuid PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    alias_sku  text NOT NULL,
    product_id uuid NOT NULL REFERENCES products (id) ON DELETE RESTRICT,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX sku_aliases_tenant_alias_key ON sku_aliases (tenant_id, alias_sku);

CREATE TABLE product_images (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    product_id    uuid NOT NULL REFERENCES products (id) ON DELETE RESTRICT,
    drive_file_id text NOT NULL,
    role          text NOT NULL DEFAULT 'gallery' CHECK (role IN ('primary', 'gallery')),
    sort_order    integer NOT NULL DEFAULT 0,
    renditions    jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX product_images_product_file_key ON product_images (product_id, drive_file_id);
CREATE INDEX product_images_tenant_idx ON product_images (tenant_id);
CREATE INDEX product_images_product_sort_idx ON product_images (product_id, sort_order);

CREATE TABLE clients (
    id              uuid PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    id_number       text,
    name            text NOT NULL,
    phone           text,
    address         text,
    email           text,
    notes           text,
    last_invoice_at timestamptz,
    invoice_count   integer NOT NULL DEFAULT 0,
    legacy_id       text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX clients_tenant_id_number_key
    ON clients (tenant_id, id_number) WHERE id_number IS NOT NULL AND id_number <> '';
CREATE UNIQUE INDEX clients_tenant_legacy_key
    ON clients (tenant_id, legacy_id) WHERE legacy_id IS NOT NULL;
CREATE INDEX clients_tenant_name_idx ON clients (tenant_id, name);

CREATE TABLE folio_ranges (
    id          uuid PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    device_id   uuid REFERENCES devices (id) ON DELETE RESTRICT,
    start_folio integer NOT NULL CHECK (start_folio > 0),
    end_folio   integer NOT NULL,
    next_folio  integer NOT NULL,
    status      text NOT NULL DEFAULT 'active'
                CHECK (status IN ('active', 'exhausted', 'returned', 'reclaimed')),
    leased_at   timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    returned_at timestamptz,
    CONSTRAINT folio_ranges_bounds CHECK (end_folio >= start_folio),
    CONSTRAINT folio_ranges_next_bounds CHECK (next_folio BETWEEN start_folio AND end_folio + 1)
);
CREATE INDEX folio_ranges_tenant_device_idx ON folio_ranges (tenant_id, device_id, status);
CREATE INDEX folio_ranges_tenant_expires_idx
    ON folio_ranges (tenant_id, expires_at) WHERE status = 'active';

CREATE TABLE invoices (
    id                uuid PRIMARY KEY,
    tenant_id         uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    folio             integer NOT NULL,
    folio_range_id    uuid REFERENCES folio_ranges (id) ON DELETE RESTRICT,
    device_id         uuid REFERENCES devices (id) ON DELETE RESTRICT,
    user_id           uuid REFERENCES users (id) ON DELETE RESTRICT,
    client_id         uuid REFERENCES clients (id) ON DELETE RESTRICT,
    client_snapshot   jsonb NOT NULL DEFAULT '{}'::jsonb,
    receipt_snapshot  jsonb NOT NULL DEFAULT '{}'::jsonb,
    currency          text NOT NULL DEFAULT 'USD' CHECK (currency IN ('USD', 'VES')),
    subtotal_minor    bigint NOT NULL,
    total_minor       bigint NOT NULL,
    rate_snapshot     numeric(18, 6),
    issued_at         timestamptz NOT NULL,
    received_at       timestamptz NOT NULL DEFAULT now(),
    status            text NOT NULL DEFAULT 'issued' CHECK (status IN ('draft', 'issued', 'void')),
    legacy_status     text,
    sync_error        text,
    stock_status      text NOT NULL DEFAULT 'pending',
    oversold          boolean NOT NULL DEFAULT false,
    pdf_drive_file_id text,
    pdf_status        text,
    idempotency_key   text NOT NULL,
    legacy_id         text,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX invoices_tenant_folio_key ON invoices (tenant_id, folio);
CREATE UNIQUE INDEX invoices_tenant_idempotency_key ON invoices (tenant_id, idempotency_key);
CREATE UNIQUE INDEX invoices_tenant_legacy_key
    ON invoices (tenant_id, legacy_id) WHERE legacy_id IS NOT NULL;
CREATE INDEX invoices_tenant_issued_idx ON invoices (tenant_id, issued_at DESC);
CREATE INDEX invoices_tenant_device_idx ON invoices (tenant_id, device_id, issued_at DESC);
CREATE INDEX invoices_client_idx ON invoices (client_id);

CREATE TABLE invoice_lines (
    id               uuid PRIMARY KEY,
    tenant_id        uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    invoice_id       uuid NOT NULL REFERENCES invoices (id) ON DELETE RESTRICT,
    position         integer NOT NULL,
    product_id       uuid REFERENCES products (id) ON DELETE RESTRICT,
    sku              text,
    name_snapshot    text NOT NULL,
    unit_price_minor bigint NOT NULL,
    qty              integer NOT NULL CHECK (qty > 0),
    line_total_minor bigint NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX invoice_lines_invoice_position_key ON invoice_lines (invoice_id, position);
CREATE INDEX invoice_lines_tenant_idx ON invoice_lines (tenant_id);
CREATE INDEX invoice_lines_product_idx ON invoice_lines (product_id);

CREATE TABLE stock_movements (
    id              uuid PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    product_id      uuid NOT NULL REFERENCES products (id) ON DELETE RESTRICT,
    delta           integer NOT NULL CHECK (delta <> 0),
    before          integer NOT NULL,
    after           integer NOT NULL,
    reason          text NOT NULL,
    actor_label     text,
    actor_user_id   uuid REFERENCES users (id) ON DELETE RESTRICT,
    actor_device_id uuid REFERENCES devices (id) ON DELETE RESTRICT,
    invoice_id      uuid REFERENCES invoices (id) ON DELETE RESTRICT,
    external_ref    text,
    status          text NOT NULL DEFAULT 'applied'
                    CHECK (status IN ('pending', 'applied', 'failed')),
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX stock_movements_tenant_ref_key
    ON stock_movements (tenant_id, external_ref) WHERE external_ref IS NOT NULL;
CREATE INDEX stock_movements_tenant_product_idx
    ON stock_movements (tenant_id, product_id, created_at DESC);
CREATE INDEX stock_movements_invoice_idx ON stock_movements (invoice_id);

CREATE TABLE price_changes (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    product_id    uuid NOT NULL REFERENCES products (id) ON DELETE RESTRICT,
    before_usd_minor bigint NOT NULL,
    after_usd_minor  bigint NOT NULL,
    before           jsonb NOT NULL DEFAULT '{}'::jsonb,
    after            jsonb NOT NULL DEFAULT '{}'::jsonb,
    actor_user_id uuid REFERENCES users (id) ON DELETE RESTRICT,
    actor_label   text,
    source        text NOT NULL DEFAULT 'admin',
    legacy_id     text,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX price_changes_tenant_product_idx
    ON price_changes (tenant_id, product_id, created_at DESC);
CREATE UNIQUE INDEX price_changes_tenant_legacy_key
    ON price_changes (tenant_id, legacy_id) WHERE legacy_id IS NOT NULL;

CREATE TABLE jobs (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    type         text NOT NULL,
    payload      jsonb NOT NULL DEFAULT '{}'::jsonb,
    status       text NOT NULL DEFAULT 'queued'
                 CHECK (status IN ('queued', 'running', 'done', 'failed', 'dead')),
    attempts     integer NOT NULL DEFAULT 0,
    max_attempts integer NOT NULL DEFAULT 5,
    run_after    timestamptz NOT NULL DEFAULT now(),
    lease_until  timestamptz,
    locked_by    text,
    last_error   text,
    result       jsonb,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX jobs_claim_idx ON jobs (status, run_after) WHERE status IN ('queued', 'running');
CREATE INDEX jobs_tenant_created_idx ON jobs (tenant_id, created_at DESC);

CREATE TABLE job_schedules (
    id          uuid PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    name        text NOT NULL,
    cron        text NOT NULL,
    timezone    text NOT NULL DEFAULT 'America/Caracas',
    job_type    text NOT NULL,
    payload     jsonb NOT NULL DEFAULT '{}'::jsonb,
    enabled     boolean NOT NULL DEFAULT true,
    last_run_at timestamptz,
    next_run_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX job_schedules_tenant_name_key ON job_schedules (tenant_id, name);
CREATE INDEX job_schedules_next_idx ON job_schedules (enabled, next_run_at);

CREATE TABLE source_connections (
    id                    uuid PRIMARY KEY,
    tenant_id             uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    kind                  text NOT NULL CHECK (kind IN ('google_sheets', 'excel_upload', 'manual')),
    config                jsonb NOT NULL DEFAULT '{}'::jsonb,
    credentials_encrypted bytea,
    status                text NOT NULL DEFAULT 'active'
                          CHECK (status IN ('active', 'error', 'disabled')),
    last_sync_at          timestamptz,
    last_error            text,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX source_connections_tenant_kind_idx ON source_connections (tenant_id, kind);

CREATE TABLE sync_runs (
    id                   uuid PRIMARY KEY,
    tenant_id            uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    source_connection_id uuid REFERENCES source_connections (id) ON DELETE RESTRICT,
    status               text NOT NULL DEFAULT 'running'
                         CHECK (status IN ('running', 'ok', 'stalled', 'failed')),
    rows_seen            integer NOT NULL DEFAULT 0,
    rows_created         integer NOT NULL DEFAULT 0,
    rows_updated         integer NOT NULL DEFAULT 0,
    rows_missing         integer NOT NULL DEFAULT 0,
    rows_failed          integer NOT NULL DEFAULT 0,
    breaker_tripped      boolean NOT NULL DEFAULT false,
    report               jsonb,
    started_at           timestamptz NOT NULL DEFAULT now(),
    finished_at          timestamptz
);
CREATE INDEX sync_runs_tenant_started_idx ON sync_runs (tenant_id, started_at DESC);

CREATE TABLE source_snapshots (
    id          uuid PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    sync_run_id uuid NOT NULL REFERENCES sync_runs (id) ON DELETE RESTRICT,
    content_hash text NOT NULL,
    row_count   integer NOT NULL,
    raw         jsonb,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX source_snapshots_run_idx ON source_snapshots (sync_run_id);
CREATE INDEX source_snapshots_tenant_idx ON source_snapshots (tenant_id, created_at DESC);

CREATE TABLE idempotency_keys (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    key          text NOT NULL,
    request_hash text NOT NULL,
    response     jsonb,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX idempotency_keys_tenant_key_key ON idempotency_keys (tenant_id, key);
CREATE INDEX idempotency_keys_created_idx ON idempotency_keys (created_at);

CREATE TABLE audit_log (
    id              uuid PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    actor_user_id   uuid REFERENCES users (id) ON DELETE RESTRICT,
    actor_device_id uuid REFERENCES devices (id) ON DELETE RESTRICT,
    action          text NOT NULL,
    entity          text NOT NULL,
    entity_id       uuid,
    before          jsonb,
    after           jsonb,
    ip              inet,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_log_tenant_created_idx ON audit_log (tenant_id, created_at DESC);
CREATE INDEX audit_log_entity_idx ON audit_log (entity, entity_id);

CREATE TABLE migration_runs (
    id          uuid PRIMARY KEY,
    phase       text NOT NULL,
    status      text NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'ok', 'failed')),
    counts      jsonb,
    checksums   jsonb,
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
);

-- +goose Down

DROP TABLE IF EXISTS migration_runs;
DROP TABLE IF EXISTS audit_log;
DROP TABLE IF EXISTS idempotency_keys;
DROP TABLE IF EXISTS source_snapshots;
DROP TABLE IF EXISTS sync_runs;
DROP TABLE IF EXISTS source_connections;
DROP TABLE IF EXISTS job_schedules;
DROP TABLE IF EXISTS jobs;
DROP TABLE IF EXISTS price_changes;
DROP TABLE IF EXISTS stock_movements;
DROP TABLE IF EXISTS invoice_lines;
DROP TABLE IF EXISTS invoices;
DROP TABLE IF EXISTS folio_ranges;
DROP TABLE IF EXISTS clients;
DROP TABLE IF EXISTS product_images;
DROP TABLE IF EXISTS sku_aliases;
DROP TABLE IF EXISTS product_skus;
DROP TABLE IF EXISTS products;
DROP TABLE IF EXISTS categories;
DROP TABLE IF EXISTS device_tokens;
DROP TABLE IF EXISTS devices;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS users;
DROP TABLE IF EXISTS tenant_settings;
DROP TABLE IF EXISTS tenant_state;
DROP TABLE IF EXISTS tenants;
