-- +goose Up

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION bump_catalog_version() RETURNS trigger AS $$
DECLARE
    v_tenant uuid;
BEGIN
    IF TG_OP = 'DELETE' THEN
        v_tenant := OLD.tenant_id;
    ELSE
        v_tenant := NEW.tenant_id;
    END IF;

    UPDATE tenant_state
       SET catalog_version = catalog_version + 1,
           updated_at = now()
     WHERE tenant_id = v_tenant;

    PERFORM pg_notify('catalog_changed', v_tenant::text);
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER products_catalog_version
    AFTER INSERT OR UPDATE OR DELETE ON products
    FOR EACH ROW EXECUTE FUNCTION bump_catalog_version();

CREATE TRIGGER categories_catalog_version
    AFTER INSERT OR UPDATE OR DELETE ON categories
    FOR EACH ROW EXECUTE FUNCTION bump_catalog_version();

CREATE TRIGGER product_images_catalog_version
    AFTER INSERT OR UPDATE OR DELETE ON product_images
    FOR EACH ROW EXECUTE FUNCTION bump_catalog_version();

CREATE TRIGGER stock_movements_catalog_version
    AFTER INSERT OR UPDATE OR DELETE ON stock_movements
    FOR EACH ROW EXECUTE FUNCTION bump_catalog_version();

-- +goose Down

DROP TRIGGER IF EXISTS stock_movements_catalog_version ON stock_movements;
DROP TRIGGER IF EXISTS product_images_catalog_version ON product_images;
DROP TRIGGER IF EXISTS categories_catalog_version ON categories;
DROP TRIGGER IF EXISTS products_catalog_version ON products;
DROP FUNCTION IF EXISTS bump_catalog_version();
