-- +goose Up

CREATE TABLE short_links (
    id           bigserial PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    slug         text NOT NULL,
    original_url text NOT NULL,
    clicks       bigint NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX short_links_slug_key ON short_links (slug);
CREATE UNIQUE INDEX short_links_tenant_original_url_key ON short_links (tenant_id, original_url);
CREATE INDEX short_links_tenant_created_idx ON short_links (tenant_id, created_at DESC);

-- +goose Down

DROP TABLE IF EXISTS short_links;
