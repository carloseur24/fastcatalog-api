-- +goose Up

ALTER TABLE products
    ADD COLUMN condition jsonb NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN facts jsonb NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN listing jsonb NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN availability text CHECK (availability IN ('disponible', 'reservado', 'proximamente')),
    ADD COLUMN warranty_days integer,
    ADD COLUMN entry_date text;

-- +goose Down

ALTER TABLE products
    DROP COLUMN IF EXISTS entry_date,
    DROP COLUMN IF EXISTS warranty_days,
    DROP COLUMN IF EXISTS availability,
    DROP COLUMN IF EXISTS listing,
    DROP COLUMN IF EXISTS facts,
    DROP COLUMN IF EXISTS condition;
