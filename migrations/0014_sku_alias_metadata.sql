-- +goose Up

-- Firestore `sku_aliases/{oldSku}` records both the old public segment and
-- whether it was an old SKU or an old slug (`kind`). The Go product writer
-- only records SKU renames, but the migration must preserve the full source
-- document shape from current production data.
ALTER TABLE sku_aliases
    ADD COLUMN kind text NOT NULL DEFAULT 'sku'
    CHECK (kind IN ('sku', 'slug'));

CREATE INDEX sku_aliases_tenant_product_idx ON sku_aliases (tenant_id, product_id);

-- +goose Down

DROP INDEX IF EXISTS sku_aliases_tenant_product_idx;
ALTER TABLE sku_aliases DROP COLUMN IF EXISTS kind;
