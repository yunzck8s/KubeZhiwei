-- 009_market_variants_and_runtime.sql: Add market_apps.runtime_type and chart version/release binding variant support

ALTER TABLE market_apps ADD COLUMN IF NOT EXISTS runtime_type VARCHAR(32) NOT NULL DEFAULT 'k8s';
CREATE INDEX IF NOT EXISTS idx_market_apps_runtime_type ON market_apps (runtime_type);

ALTER TABLE market_chart_versions ADD COLUMN IF NOT EXISTS variant VARCHAR(64) NOT NULL DEFAULT 'default';
ALTER TABLE market_chart_versions DROP CONSTRAINT IF EXISTS uniq_mcv_app_version;
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'uniq_mcv_app_version_variant'
          AND conrelid = 'market_chart_versions'::regclass
    ) THEN
        ALTER TABLE market_chart_versions
            ADD CONSTRAINT uniq_mcv_app_version_variant UNIQUE (app_id, version, variant);
    END IF;
END
$$;
CREATE INDEX IF NOT EXISTS idx_mcv_app_ver_variant ON market_chart_versions (app_id, version, variant);

ALTER TABLE market_release_bindings ADD COLUMN IF NOT EXISTS variant VARCHAR(64) NOT NULL DEFAULT 'default';
