-- 011_market_storage_and_lifecycle.sql: Add image archive lifecycle columns, tar key index, and raw bundle cleanup timestamp

ALTER TABLE market_image_artifacts
    ADD COLUMN IF NOT EXISTS tar_status VARCHAR(32) NOT NULL DEFAULT 'stored',
    ADD COLUMN IF NOT EXISTS tar_evicted_at TIMESTAMPTZ(3) NULL,
    ADD COLUMN IF NOT EXISTS last_used_at TIMESTAMPTZ(3) NULL,
    ADD COLUMN IF NOT EXISTS index_digest VARCHAR(128) NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_mia_tar_key_status ON market_image_artifacts (tar_object_key, tar_status);

ALTER TABLE market_upload_bundles
    ADD COLUMN IF NOT EXISTS raw_object_cleaned_at TIMESTAMPTZ(3) NULL;
