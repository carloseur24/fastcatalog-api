-- +goose Up

-- A slug is public identity: one canonical value per tenant, and an old value
-- must never silently become a different product. Normalize the obvious empty
-- values first, then resolve duplicates before the unique index is created.
UPDATE products SET slug = NULL WHERE slug = '';

-- +goose StatementBegin
DO $$
DECLARE
    rec       RECORD;
    candidate text;
    suffix    text;
    counter   integer;
BEGIN
    FOR rec IN
        SELECT id, tenant_id, slug
          FROM products
         WHERE slug IS NOT NULL
         ORDER BY tenant_id, slug, created_at, id
    LOOP
        candidate := rec.slug;
        counter := 1;
        WHILE EXISTS (
            SELECT 1
              FROM products p
             WHERE p.tenant_id = rec.tenant_id
               AND p.slug = candidate
               AND p.id <> rec.id
        ) LOOP
            counter := counter + 1;
            suffix := '-' || counter::text;
            candidate := left(rec.slug, greatest(1, 80 - length(suffix))) || suffix;
        END LOOP;
        IF candidate <> rec.slug THEN
            UPDATE products SET slug = candidate WHERE id = rec.id;
        END IF;
    END LOOP;
END $$;
-- +goose StatementEnd

-- The old index was non-unique and unused by the read path. The partial unique
-- index reserves a slug even for retired products: reuse would make an old URL
-- point at a different product. NULL slugs remain allowed until a writer fills
-- them.
DROP INDEX IF EXISTS products_tenant_slug_idx;
CREATE UNIQUE INDEX products_tenant_slug_key
    ON products (tenant_id, slug)
 WHERE slug IS NOT NULL;

CREATE TABLE product_slug_aliases (
    id         uuid PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    slug       text NOT NULL,
    product_id uuid NOT NULL REFERENCES products (id) ON DELETE RESTRICT,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX product_slug_aliases_tenant_slug_key
    ON product_slug_aliases (tenant_id, slug);
CREATE INDEX product_slug_aliases_tenant_product_idx
    ON product_slug_aliases (tenant_id, product_id);

-- Enforce the policy at the database boundary so every writer (admin API,
-- importer, Firestore migrator, a future job) records the old slug and cannot
-- hand a reserved alias to a new canonical product.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION guard_product_slug() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.slug IS DISTINCT FROM NEW.slug
       AND OLD.slug IS NOT NULL
       AND OLD.slug <> '' THEN
        INSERT INTO product_slug_aliases (id, tenant_id, slug, product_id)
        VALUES (gen_random_uuid(), OLD.tenant_id, OLD.slug, OLD.id)
        ON CONFLICT (tenant_id, slug) DO NOTHING;
    END IF;

    IF NEW.slug IS NOT NULL AND NEW.slug <> '' THEN
        IF EXISTS (
            SELECT 1
              FROM product_slug_aliases a
             WHERE a.tenant_id = NEW.tenant_id
               AND a.slug = NEW.slug
               AND a.product_id <> NEW.id
        ) THEN
            RAISE EXCEPTION 'slug % is already an alias for another product', NEW.slug
                USING ERRCODE = '23505',
                      CONSTRAINT = 'product_slug_aliases_tenant_slug_key';
        END IF;
    END IF;

    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER products_slug_guard
    BEFORE INSERT OR UPDATE OF slug ON products
    FOR EACH ROW EXECUTE FUNCTION guard_product_slug();

CREATE TRIGGER product_slug_aliases_catalog_version
    AFTER INSERT OR UPDATE OR DELETE ON product_slug_aliases
    FOR EACH ROW EXECUTE FUNCTION bump_catalog_version();

-- +goose Down

DROP TRIGGER IF EXISTS product_slug_aliases_catalog_version ON product_slug_aliases;
DROP TRIGGER IF EXISTS products_slug_guard ON products;
DROP FUNCTION IF EXISTS guard_product_slug();
DROP TABLE IF EXISTS product_slug_aliases;
DROP INDEX IF EXISTS products_tenant_slug_key;
CREATE INDEX products_tenant_slug_idx ON products (tenant_id, slug);

-- The dedupe pass is intentionally not reversed: restoring duplicate slugs
-- would break the invariant the migration exists to create.
