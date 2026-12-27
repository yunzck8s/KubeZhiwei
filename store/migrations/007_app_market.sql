-- 007_app_market.sql: KubeZhiwei App Market schema (9 tables covering catalog apps, chart versions, image artifacts, chunked upload bundles/sessions, cluster registries, image sync records, release bindings & release tasks)

CREATE TABLE IF NOT EXISTS market_apps (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    slug VARCHAR(128) NOT NULL,
    name VARCHAR(128) NOT NULL,
    display_name VARCHAR(255) NOT NULL DEFAULT '',
    category VARCHAR(64) NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    icon_url TEXT NOT NULL DEFAULT '',
    home_url VARCHAR(512) NOT NULL DEFAULT '',
    source_type VARCHAR(32) NOT NULL DEFAULT 'upload',
    latest_version VARCHAR(64) NOT NULL DEFAULT '',
    default_namespace VARCHAR(128) NOT NULL DEFAULT '',
    labels_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    status VARCHAR(32) NOT NULL DEFAULT 'active',
    created_by VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT uniq_market_apps_slug UNIQUE (slug)
);
CREATE INDEX IF NOT EXISTS idx_market_apps_category ON market_apps (category);
CREATE INDEX IF NOT EXISTS idx_market_apps_status_upd ON market_apps (status, updated_at DESC);

CREATE TABLE IF NOT EXISTS market_chart_versions (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    app_id VARCHAR(64) NOT NULL,
    version VARCHAR(64) NOT NULL,
    app_version VARCHAR(64) NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    digest VARCHAR(128) NOT NULL DEFAULT '',
    chart_object_key VARCHAR(512) NOT NULL DEFAULT '',
    chart_size BIGINT NOT NULL DEFAULT 0,
    values_yaml TEXT NOT NULL DEFAULT '',
    values_schema_json TEXT NOT NULL DEFAULT '',
    readme_md TEXT NOT NULL DEFAULT '',
    chart_meta_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    images_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    upload_bundle_id VARCHAR(64) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'ready',
    created_by VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT fk_mcv_app FOREIGN KEY (app_id) REFERENCES market_apps(id) ON DELETE CASCADE,
    CONSTRAINT uniq_mcv_app_version UNIQUE (app_id, version)
);
CREATE INDEX IF NOT EXISTS idx_mcv_app_created ON market_chart_versions (app_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_mcv_bundle ON market_chart_versions (upload_bundle_id);

CREATE TABLE IF NOT EXISTS market_image_artifacts (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    app_id VARCHAR(64) NOT NULL DEFAULT '',
    chart_version_id VARCHAR(64) NOT NULL,
    source_image VARCHAR(512) NOT NULL,
    registry_repo VARCHAR(255) NOT NULL DEFAULT '',
    image_tag VARCHAR(128) NOT NULL DEFAULT '',
    digest VARCHAR(128) NOT NULL DEFAULT '',
    arch VARCHAR(32) NOT NULL DEFAULT '',
    os VARCHAR(32) NOT NULL DEFAULT 'linux',
    tar_object_key VARCHAR(512) NOT NULL DEFAULT '',
    tar_size BIGINT NOT NULL DEFAULT 0,
    status VARCHAR(32) NOT NULL DEFAULT 'ready',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT fk_mia_chart_ver FOREIGN KEY (chart_version_id) REFERENCES market_chart_versions(id) ON DELETE CASCADE,
    CONSTRAINT uniq_mia_cv_image_arch UNIQUE (chart_version_id, source_image, arch)
);
CREATE INDEX IF NOT EXISTS idx_mia_cv ON market_image_artifacts (chart_version_id);
CREATE INDEX IF NOT EXISTS idx_mia_app ON market_image_artifacts (app_id);

CREATE TABLE IF NOT EXISTS market_upload_bundles (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    file_name VARCHAR(255) NOT NULL,
    file_size BIGINT NOT NULL DEFAULT 0,
    sha256 VARCHAR(128) NOT NULL DEFAULT '',
    object_key VARCHAR(512) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'pending',
    manifest_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_text TEXT NOT NULL DEFAULT '',
    uploaded_by VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    completed_at TIMESTAMPTZ(3) NULL
);
CREATE INDEX IF NOT EXISTS idx_mub_status_created ON market_upload_bundles (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_mub_sha256 ON market_upload_bundles (sha256);

CREATE TABLE IF NOT EXISTS market_upload_sessions (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    bundle_id VARCHAR(64) NOT NULL DEFAULT '',
    file_name VARCHAR(255) NOT NULL,
    total_size BIGINT NOT NULL DEFAULT 0,
    chunk_size BIGINT NOT NULL DEFAULT 0,
    total_parts INT NOT NULL DEFAULT 0,
    uploaded_parts_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    uploaded_bytes BIGINT NOT NULL DEFAULT 0,
    sha256 VARCHAR(128) NOT NULL DEFAULT '',
    staging_prefix VARCHAR(512) NOT NULL DEFAULT '',
    target_object_key VARCHAR(512) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'active',
    error_text TEXT NOT NULL DEFAULT '',
    created_by VARCHAR(64) NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ(3) NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mus_status_upd ON market_upload_sessions (status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_mus_bundle ON market_upload_sessions (bundle_id);

CREATE TABLE IF NOT EXISTS cluster_registries (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    cluster VARCHAR(128) NOT NULL DEFAULT '',
    name VARCHAR(128) NOT NULL,
    registry_type VARCHAR(32) NOT NULL DEFAULT 'harbor',
    endpoint VARCHAR(512) NOT NULL,
    project VARCHAR(128) NOT NULL DEFAULT 'kubernetes',
    username VARCHAR(128) NOT NULL DEFAULT '',
    password_enc TEXT NOT NULL DEFAULT '',
    insecure_tls BOOLEAN NOT NULL DEFAULT FALSE,
    ca_cert_pem TEXT NOT NULL DEFAULT '',
    host_alias_ip VARCHAR(64) NOT NULL DEFAULT '',
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    status VARCHAR(32) NOT NULL DEFAULT 'unknown',
    last_checked_at TIMESTAMPTZ(3) NULL,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT uniq_cluster_registry_cluster_ep UNIQUE (cluster, endpoint, project)
);
CREATE INDEX IF NOT EXISTS idx_cr_cluster ON cluster_registries (cluster);
CREATE INDEX IF NOT EXISTS idx_cr_default ON cluster_registries (is_default);

CREATE TABLE IF NOT EXISTS market_image_sync_records (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    artifact_id VARCHAR(64) NOT NULL,
    chart_version_id VARCHAR(64) NOT NULL DEFAULT '',
    registry_id VARCHAR(64) NOT NULL,
    cluster VARCHAR(128) NOT NULL DEFAULT '',
    target_image VARCHAR(512) NOT NULL,
    digest VARCHAR(128) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'pending',
    progress_pct INT NOT NULL DEFAULT 0,
    error_text TEXT NOT NULL DEFAULT '',
    synced_at TIMESTAMPTZ(3) NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT fk_misr_artifact FOREIGN KEY (artifact_id) REFERENCES market_image_artifacts(id) ON DELETE CASCADE,
    CONSTRAINT fk_misr_registry FOREIGN KEY (registry_id) REFERENCES cluster_registries(id) ON DELETE CASCADE,
    CONSTRAINT uniq_misr_artifact_registry UNIQUE (artifact_id, registry_id)
);
CREATE INDEX IF NOT EXISTS idx_misr_cv_reg ON market_image_sync_records (chart_version_id, registry_id);
CREATE INDEX IF NOT EXISTS idx_misr_status ON market_image_sync_records (status, updated_at DESC);

CREATE TABLE IF NOT EXISTS market_release_bindings (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    cluster VARCHAR(128) NOT NULL,
    namespace VARCHAR(128) NOT NULL,
    release_name VARCHAR(128) NOT NULL,
    app_id VARCHAR(64) NOT NULL,
    chart_version_id VARCHAR(64) NOT NULL DEFAULT '',
    chart_name VARCHAR(128) NOT NULL DEFAULT '',
    chart_version VARCHAR(64) NOT NULL DEFAULT '',
    registry_id VARCHAR(64) NOT NULL DEFAULT '',
    values_yaml TEXT NOT NULL DEFAULT '',
    revision INT NOT NULL DEFAULT 1,
    status VARCHAR(32) NOT NULL DEFAULT 'deployed',
    last_task_id VARCHAR(64) NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    created_by VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT uniq_mrb_cluster_ns_rel UNIQUE (cluster, namespace, release_name)
);
CREATE INDEX IF NOT EXISTS idx_mrb_app ON market_release_bindings (app_id);
CREATE INDEX IF NOT EXISTS idx_mrb_cluster_ns ON market_release_bindings (cluster, namespace);

CREATE TABLE IF NOT EXISTS market_release_tasks (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    binding_id VARCHAR(64) NOT NULL DEFAULT '',
    cluster VARCHAR(128) NOT NULL,
    namespace VARCHAR(128) NOT NULL,
    release_name VARCHAR(128) NOT NULL,
    app_id VARCHAR(64) NOT NULL DEFAULT '',
    chart_version_id VARCHAR(64) NOT NULL DEFAULT '',
    target_version VARCHAR(64) NOT NULL DEFAULT '',
    action VARCHAR(32) NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'pending',
    values_yaml TEXT NOT NULL DEFAULT '',
    revision INT NOT NULL DEFAULT 0,
    log_text TEXT NOT NULL DEFAULT '',
    error_text TEXT NOT NULL DEFAULT '',
    operator_id VARCHAR(64) NOT NULL DEFAULT '',
    operator_name VARCHAR(128) NOT NULL DEFAULT '',
    owner_pod VARCHAR(255) NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ(3) NULL,
    finished_at TIMESTAMPTZ(3) NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mrt_rel_created ON market_release_tasks (cluster, namespace, release_name, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_mrt_binding ON market_release_tasks (binding_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_mrt_status ON market_release_tasks (status, updated_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS uniq_mrt_active_release ON market_release_tasks (cluster, namespace, release_name) WHERE status IN ('pending', 'running');
