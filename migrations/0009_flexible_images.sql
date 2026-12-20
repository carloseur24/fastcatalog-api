-- +goose Up

ALTER TABLE product_images ALTER COLUMN drive_file_id DROP NOT NULL;
ALTER TABLE product_images ADD COLUMN url text;
ALTER TABLE product_images ADD COLUMN media_type text NOT NULL DEFAULT 'image';
ALTER TABLE product_images ADD CONSTRAINT product_images_source_check
    CHECK (drive_file_id IS NOT NULL OR url IS NOT NULL);
CREATE UNIQUE INDEX product_images_product_url_key
    ON product_images (product_id, url) WHERE url IS NOT NULL;

-- +goose Down

DROP INDEX IF EXISTS product_images_product_url_key;
ALTER TABLE product_images DROP CONSTRAINT IF EXISTS product_images_source_check;
ALTER TABLE product_images DROP COLUMN IF EXISTS media_type;
ALTER TABLE product_images DROP COLUMN IF EXISTS url;
UPDATE product_images SET drive_file_id = '' WHERE drive_file_id IS NULL;
ALTER TABLE product_images ALTER COLUMN drive_file_id SET NOT NULL;
