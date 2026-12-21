-- +goose Up

-- Per-image crop/filter metadata, keyed by Drive file id. Mirrors the Firestore
-- product field of the same name (`docs/agent/PRODUCT-IMAGES.md` in the
-- storefront) so the API can serve everything the owner's image editor writes.
--
-- Shape: {"<driveFileId>": {"crop": {...}, "filters": {...}, "hiResFileId"?: "..."}}
-- Stored as JSONB (not a product_images column) for the same reason the
-- Firestore document uses a map: the entry is authored per Drive file id even
-- before that file is part of the ordered gallery.
ALTER TABLE products
    ADD COLUMN image_adjustments jsonb NOT NULL DEFAULT '{}'::jsonb;

-- The ordered gallery already lives in product_images. These two columns keep
-- the rest of the Firestore `media[]` entry (a video poster and alt text) so the
-- public read can rebuild the exact shape the storefront renders.
ALTER TABLE product_images ADD COLUMN poster_url text;
ALTER TABLE product_images ADD COLUMN alt text;

-- +goose Down

ALTER TABLE product_images DROP COLUMN IF EXISTS alt;
ALTER TABLE product_images DROP COLUMN IF EXISTS poster_url;
ALTER TABLE products DROP COLUMN IF EXISTS image_adjustments;
