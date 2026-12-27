-- 010_market_stack_and_async_parse.sql: Add async upload bundle parse heartbeat fields, stack package metadata on chart versions, and market_stack_instances / market_stack_step_runs tables

ALTER TABLE market_upload_bundles ADD COLUMN IF NOT EXISTS parse_stage VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE market_upload_bundles ADD COLUMN IF NOT EXISTS progress_pct INT NOT NULL DEFAULT 0;
ALTER TABLE market_upload_bundles ADD COLUMN IF NOT EXISTS owner_pod VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE market_upload_bundles ADD COLUMN IF NOT EXISTS heartbeat_at TIMESTAMPTZ(3) NULL;
CREATE INDEX IF NOT EXISTS idx_mub_parsing_hb ON market_upload_bundles (heartbeat_at) WHERE status = 'parsing';

ALTER TABLE market_chart_versions ADD COLUMN IF NOT EXISTS package_kind VARCHAR(32) NOT NULL DEFAULT 'helm';
ALTER TABLE market_chart_versions ADD COLUMN IF NOT EXISTS stack_spec_json JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE market_chart_versions ADD COLUMN IF NOT EXISTS stack_assets_key VARCHAR(512) NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS market_stack_instances (
    id VARCHAR(64) PRIMARY KEY,
    cluster VARCHAR(128) NOT NULL,
    namespace VARCHAR(128) NOT NULL,
    instance_name VARCHAR(128) NOT NULL,
    app_id VARCHAR(64) NOT NULL,
    chart_version_id VARCHAR(64) NOT NULL DEFAULT '',
    chart_version VARCHAR(64) NOT NULL DEFAULT '',
    params_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    status VARCHAR(32) NOT NULL DEFAULT 'installing',
    current_step VARCHAR(128) NOT NULL DEFAULT '',
    last_task_id VARCHAR(64) NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    created_by VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT uniq_msi_cluster_ns_inst UNIQUE (cluster, namespace, instance_name)
);
CREATE INDEX IF NOT EXISTS idx_msi_app ON market_stack_instances (app_id);
CREATE INDEX IF NOT EXISTS idx_msi_cluster_ns ON market_stack_instances (cluster, namespace);

CREATE TABLE IF NOT EXISTS market_stack_step_runs (
    id VARCHAR(64) PRIMARY KEY,
    instance_id VARCHAR(64) NOT NULL REFERENCES market_stack_instances(id) ON DELETE CASCADE,
    task_id VARCHAR(64) NOT NULL DEFAULT '',
    step_id VARCHAR(128) NOT NULL,
    step_order INT NOT NULL DEFAULT 0,
    step_type VARCHAR(32) NOT NULL DEFAULT 'helm',
    target_namespace VARCHAR(128) NOT NULL DEFAULT '',
    release_name VARCHAR(128) NOT NULL DEFAULT '',
    revision INT NOT NULL DEFAULT 0,
    status VARCHAR(32) NOT NULL DEFAULT 'pending',
    applied_objects_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    log_text TEXT NOT NULL DEFAULT '',
    error_text TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ(3) NULL,
    finished_at TIMESTAMPTZ(3) NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT uniq_mssr_inst_step UNIQUE (instance_id, step_id)
);
CREATE INDEX IF NOT EXISTS idx_mssr_inst_order ON market_stack_step_runs (instance_id, step_order);
