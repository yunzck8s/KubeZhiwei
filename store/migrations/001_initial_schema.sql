-- 001_initial_schema.sql: KubeZhiwei PostgreSQL 18 initial schema (28 tables across IAM/RBAC, platform state, OOM, AI agent, audit logs, HA fencing & legacy import)

-- ===== IAM & RBAC =====

CREATE TABLE IF NOT EXISTS users (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    username VARCHAR(64) NOT NULL,
    display_name VARCHAR(128) NOT NULL DEFAULT '',
    email VARCHAR(128) NOT NULL DEFAULT '',
    password_hash VARCHAR(255) NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'active',
    is_super_admin BOOLEAN NOT NULL DEFAULT FALSE,
    must_change_password BOOLEAN NOT NULL DEFAULT FALSE,
    token_version BIGINT NOT NULL DEFAULT 1,
    failed_login_count INT NOT NULL DEFAULT 0,
    locked_until TIMESTAMPTZ(3) NULL,
    last_login_at TIMESTAMPTZ(3) NULL,
    last_login_ip VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uniq_users_username_lower ON users (LOWER(username));
CREATE INDEX IF NOT EXISTS idx_users_status ON users (status);

CREATE TABLE IF NOT EXISTS roles (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    code VARCHAR(64) NOT NULL,
    name VARCHAR(128) NOT NULL,
    description VARCHAR(512) NOT NULL DEFAULT '',
    scope_level VARCHAR(32) NOT NULL,
    builtin BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT uniq_roles_code UNIQUE (code)
);
CREATE INDEX IF NOT EXISTS idx_roles_scope ON roles (scope_level);

CREATE TABLE IF NOT EXISTS role_permissions (
    role_id VARCHAR(64) NOT NULL,
    perm_code VARCHAR(128) NOT NULL,
    PRIMARY KEY (role_id, perm_code),
    CONSTRAINT fk_rp_role FOREIGN KEY (role_id) REFERENCES roles(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_rp_perm_code ON role_permissions (perm_code);

CREATE TABLE IF NOT EXISTS user_role_bindings (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    user_id VARCHAR(64) NOT NULL,
    role_id VARCHAR(64) NOT NULL,
    scope_type VARCHAR(32) NOT NULL,
    cluster VARCHAR(128) NOT NULL DEFAULT '',
    all_namespaces BOOLEAN NOT NULL DEFAULT FALSE,
    namespaces_json JSONB NOT NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT fk_urb_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    CONSTRAINT fk_urb_role FOREIGN KEY (role_id) REFERENCES roles(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_urb_user ON user_role_bindings (user_id);
CREATE INDEX IF NOT EXISTS idx_urb_role ON user_role_bindings (role_id);
CREATE INDEX IF NOT EXISTS idx_urb_cluster ON user_role_bindings (cluster);

CREATE TABLE IF NOT EXISTS sessions (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    user_id VARCHAR(64) NOT NULL,
    token_hash CHAR(64) NOT NULL,
    client_ip VARCHAR(64) NOT NULL DEFAULT '',
    user_agent VARCHAR(512) NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ(3) NOT NULL,
    last_seen_at TIMESTAMPTZ(3) NOT NULL,
    revoked_at TIMESTAMPTZ(3) NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT uniq_sessions_token_hash UNIQUE (token_hash),
    CONSTRAINT fk_sessions_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions (user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions (expires_at);

CREATE TABLE IF NOT EXISTS api_tokens (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    user_id VARCHAR(64) NOT NULL,
    name VARCHAR(128) NOT NULL,
    token_prefix VARCHAR(32) NOT NULL DEFAULT '',
    token_hash CHAR(64) NOT NULL,
    expires_at TIMESTAMPTZ(3) NULL,
    last_used_at TIMESTAMPTZ(3) NULL,
    revoked_at TIMESTAMPTZ(3) NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    CONSTRAINT uniq_api_tokens_hash UNIQUE (token_hash),
    CONSTRAINT fk_api_tokens_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_api_tokens_user ON api_tokens (user_id);

-- ===== Platform State & Infrastructure =====

CREATE TABLE IF NOT EXISTS platform_kv_configs (
    config_key VARCHAR(128) NOT NULL PRIMARY KEY,
    config_value TEXT NOT NULL,
    version BIGINT NOT NULL DEFAULT 1,
    updated_by VARCHAR(64) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS host_credentials (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    name VARCHAR(128) NOT NULL,
    username VARCHAR(128) NOT NULL,
    auth_type VARCHAR(32) NOT NULL,
    password_enc TEXT NOT NULL,
    private_key_enc TEXT NOT NULL,
    passphrase_enc TEXT NOT NULL,
    description VARCHAR(512) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS host_assets (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    name VARCHAR(128) NOT NULL,
    ip VARCHAR(128) NOT NULL,
    port INT NOT NULL DEFAULT 22,
    host_group VARCHAR(128) NOT NULL DEFAULT '',
    tags_json JSONB NOT NULL,
    description VARCHAR(512) NOT NULL DEFAULT '',
    k8s_node_name VARCHAR(255) NOT NULL DEFAULT '',
    auth_mode VARCHAR(32) NOT NULL,
    credential_id VARCHAR(64) NOT NULL DEFAULT '',
    username VARCHAR(128) NOT NULL DEFAULT '',
    auth_type VARCHAR(32) NOT NULL DEFAULT '',
    password_enc TEXT NOT NULL,
    private_key_enc TEXT NOT NULL,
    passphrase_enc TEXT NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'unknown',
    last_checked_at VARCHAR(64) NOT NULL DEFAULT '',
    latency_ms BIGINT NOT NULL DEFAULT 0,
    error_msg TEXT NOT NULL,
    system_info_json JSONB NOT NULL,
    version BIGINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_host_ip ON host_assets (ip);
CREATE INDEX IF NOT EXISTS idx_host_cred ON host_assets (credential_id);
CREATE INDEX IF NOT EXISTS idx_host_node ON host_assets (k8s_node_name);

CREATE TABLE IF NOT EXISTS host_quick_commands (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    name VARCHAR(128) NOT NULL,
    category VARCHAR(64) NOT NULL,
    command TEXT NOT NULL,
    description VARCHAR(512) NOT NULL DEFAULT '',
    built_in BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS alert_silences (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    matchers_json JSONB NOT NULL,
    starts_at TIMESTAMPTZ(3) NOT NULL,
    ends_at TIMESTAMPTZ(3) NOT NULL,
    created_by VARCHAR(64) NOT NULL DEFAULT '',
    comment_text VARCHAR(1024) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_silence_ends ON alert_silences (ends_at);

CREATE TABLE IF NOT EXISTS alert_states (
    fingerprint VARCHAR(128) NOT NULL PRIMARY KEY,
    alert_json TEXT NOT NULL,
    first_seen TIMESTAMPTZ(3) NOT NULL,
    last_notified TIMESTAMPTZ(3) NOT NULL,
    notified BOOLEAN NOT NULL DEFAULT FALSE,
    missing_since TIMESTAMPTZ(3) NULL,
    pending_retry BOOLEAN NOT NULL DEFAULT FALSE,
    delivered_channels_json JSONB NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS alert_cycle_sets (
    source_key VARCHAR(128) NOT NULL PRIMARY KEY,
    fingerprints_json TEXT NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS notifiers (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    notifier_type VARCHAR(32) NOT NULL,
    url_enc TEXT NOT NULL,
    remark VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notifier_type ON notifiers (notifier_type);

CREATE TABLE IF NOT EXISTS log_saved_views (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    name VARCHAR(128) NOT NULL,
    description VARCHAR(512) NOT NULL DEFAULT '',
    query TEXT NOT NULL,
    time_range VARCHAR(32) NOT NULL DEFAULT '15m',
    view_mode VARCHAR(32) NOT NULL DEFAULT 'list',
    columns_json JSONB NOT NULL,
    builtin BOOLEAN NOT NULL DEFAULT FALSE,
    updated_by VARCHAR(64) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS oom_dump_records (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    cluster VARCHAR(128) NOT NULL DEFAULT '',
    namespace VARCHAR(128) NOT NULL,
    pod_name VARCHAR(255) NOT NULL,
    pod_uid VARCHAR(128) NOT NULL DEFAULT '',
    container_name VARCHAR(128) NOT NULL DEFAULT '',
    service_name VARCHAR(128) NOT NULL DEFAULT '',
    node_name VARCHAR(255) NOT NULL DEFAULT '',
    dump_type VARCHAR(32) NOT NULL,
    status VARCHAR(32) NOT NULL,
    file_name VARCHAR(255) NOT NULL DEFAULT '',
    object_name VARCHAR(512) NOT NULL DEFAULT '',
    file_size BIGINT NOT NULL DEFAULT 0,
    download_url TEXT NOT NULL,
    error_message TEXT NOT NULL,
    owner_pod VARCHAR(255) NOT NULL DEFAULT '',
    heartbeat_at TIMESTAMPTZ(3) NULL,
    occurred_at TIMESTAMPTZ(3) NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    completed_at TIMESTAMPTZ(3) NULL
);
CREATE INDEX IF NOT EXISTS idx_oom_cluster_ns ON oom_dump_records (cluster, namespace, created_at);
CREATE INDEX IF NOT EXISTS idx_oom_status_hb ON oom_dump_records (status, heartbeat_at);

CREATE TABLE IF NOT EXISTS oom_dump_windows (
    dedup_key VARCHAR(255) NOT NULL PRIMARY KEY,
    dumped_at TIMESTAMPTZ(3) NOT NULL,
    image VARCHAR(512) NOT NULL DEFAULT '',
    failed BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_oom_win_dumped ON oom_dump_windows (dumped_at);

-- ===== AI Agent =====

CREATE TABLE IF NOT EXISTS agent_providers (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    name VARCHAR(128) NOT NULL,
    template VARCHAR(64) NOT NULL,
    logo VARCHAR(128) NOT NULL DEFAULT '',
    base_url VARCHAR(512) NOT NULL,
    auth_style VARCHAR(32) NOT NULL,
    api_key_enc TEXT NOT NULL,
    models_json TEXT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_sessions (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    owner_user_id VARCHAR(64) NOT NULL DEFAULT '',
    sdk_session_id VARCHAR(128) NOT NULL DEFAULT '',
    title VARCHAR(255) NOT NULL DEFAULT '',
    title_source VARCHAR(32) NOT NULL DEFAULT '',
    kind VARCHAR(32) NOT NULL DEFAULT '',
    source_cluster VARCHAR(128) NOT NULL DEFAULT '',
    source_namespace VARCHAR(128) NOT NULL DEFAULT '',
    source_ref VARCHAR(128) NOT NULL DEFAULT '',
    workspace_id VARCHAR(64) NOT NULL DEFAULT '',
    provider_id VARCHAR(64) NOT NULL DEFAULT '',
    provider_name VARCHAR(128) NOT NULL DEFAULT '',
    model_id VARCHAR(128) NOT NULL DEFAULT '',
    effort VARCHAR(32) NOT NULL DEFAULT '',
    total_input_tokens BIGINT NOT NULL DEFAULT 0,
    total_output_tokens BIGINT NOT NULL DEFAULT 0,
    total_cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agsess_owner_upd ON agent_sessions (owner_user_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_agsess_kind ON agent_sessions (kind, updated_at);

CREATE TABLE IF NOT EXISTS agent_alert_reports (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    fingerprint VARCHAR(128) NOT NULL,
    starts_at VARCHAR(64) NOT NULL,
    alertname VARCHAR(255) NOT NULL,
    severity VARCHAR(32) NOT NULL DEFAULT '',
    cluster VARCHAR(128) NOT NULL DEFAULT '',
    namespace VARCHAR(128) NOT NULL DEFAULT '',
    labels_json JSONB NOT NULL,
    annotations_json JSONB NOT NULL,
    status VARCHAR(32) NOT NULL,
    report_md TEXT NOT NULL,
    session_id VARCHAR(64) NOT NULL DEFAULT '',
    provider_name VARCHAR(128) NOT NULL DEFAULT '',
    model VARCHAR(128) NOT NULL DEFAULT '',
    effort VARCHAR(32) NOT NULL DEFAULT '',
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    error_text TEXT NOT NULL,
    occurrences INT NOT NULL DEFAULT 1,
    last_occur_at VARCHAR(64) NOT NULL DEFAULT '',
    resolved_at VARCHAR(64) NOT NULL DEFAULT '',
    follow_ups_json TEXT NOT NULL,
    remediation_actions_json TEXT NOT NULL,
    owner_pod VARCHAR(255) NOT NULL DEFAULT '',
    heartbeat_at TIMESTAMPTZ(3) NULL,
    created_at TIMESTAMPTZ(3) NOT NULL,
    finished_at TIMESTAMPTZ(3) NULL,
    CONSTRAINT uniq_fp_starts UNIQUE (fingerprint, starts_at)
);
CREATE INDEX IF NOT EXISTS idx_rep_created ON agent_alert_reports (created_at);
CREATE INDEX IF NOT EXISTS idx_rep_alertname ON agent_alert_reports (alertname, created_at);
CREATE INDEX IF NOT EXISTS idx_rep_status_hb ON agent_alert_reports (status, heartbeat_at);
CREATE INDEX IF NOT EXISTS idx_rep_cluster_ns ON agent_alert_reports (cluster, namespace, created_at);

CREATE TABLE IF NOT EXISTS agent_remediation_exec_log (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    owner_key VARCHAR(255) NOT NULL,
    cluster VARCHAR(128) NOT NULL DEFAULT '',
    namespace VARCHAR(128) NOT NULL DEFAULT '',
    executed_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_remed_owner_ts ON agent_remediation_exec_log (owner_key, executed_at);
CREATE INDEX IF NOT EXISTS idx_remed_ts ON agent_remediation_exec_log (executed_at);

CREATE TABLE IF NOT EXISTS agent_schedules (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    name VARCHAR(255) NOT NULL,
    description VARCHAR(1024) NOT NULL DEFAULT '',
    builtin BOOLEAN NOT NULL DEFAULT FALSE,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    cron_expr VARCHAR(128) NOT NULL,
    timezone VARCHAR(64) NOT NULL DEFAULT 'Asia/Shanghai',
    prompt TEXT NOT NULL,
    provider_id VARCHAR(64) NOT NULL DEFAULT '',
    model_id VARCHAR(128) NOT NULL DEFAULT '',
    effort VARCHAR(32) NOT NULL DEFAULT '',
    generate_html_report BOOLEAN NOT NULL DEFAULT TRUE,
    notify_mode VARCHAR(32) NOT NULL DEFAULT 'auto_report',
    wecom_targets_json JSONB NOT NULL,
    allow_wecom_tool BOOLEAN NOT NULL DEFAULT FALSE,
    max_turns INT NOT NULL DEFAULT 16,
    timeout_minutes INT NOT NULL DEFAULT 10,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_schedule_runs (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    schedule_id VARCHAR(64) NOT NULL,
    schedule_name VARCHAR(255) NOT NULL,
    trigger_type VARCHAR(32) NOT NULL,
    status VARCHAR(32) NOT NULL,
    health_level VARCHAR(32) NOT NULL DEFAULT 'unknown',
    session_id VARCHAR(64) NOT NULL DEFAULT '',
    report_file VARCHAR(255) NOT NULL DEFAULT '',
    report_object_key VARCHAR(512) NOT NULL DEFAULT '',
    report_html TEXT NOT NULL,
    has_html_report BOOLEAN NOT NULL DEFAULT FALSE,
    summary_markdown TEXT NOT NULL,
    wecom_status VARCHAR(32) NOT NULL DEFAULT 'skipped',
    wecom_detail TEXT NOT NULL,
    provider_name VARCHAR(128) NOT NULL DEFAULT '',
    model_id VARCHAR(128) NOT NULL DEFAULT '',
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    error_text TEXT NOT NULL,
    owner_pod VARCHAR(255) NOT NULL DEFAULT '',
    heartbeat_at TIMESTAMPTZ(3) NULL,
    started_at TIMESTAMPTZ(3) NOT NULL,
    finished_at TIMESTAMPTZ(3) NULL,
    duration_ms BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_srun_sched_start ON agent_schedule_runs (schedule_id, started_at);
CREATE INDEX IF NOT EXISTS idx_srun_status_hb ON agent_schedule_runs (status, heartbeat_at);
CREATE UNIQUE INDEX IF NOT EXISTS uniq_srun_active_sched ON agent_schedule_runs (schedule_id) WHERE status = 'running';

-- ===== Audit, Fencing & Legacy Import =====

CREATE TABLE IF NOT EXISTS audit_platform_logs (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    ts TIMESTAMPTZ(3) NOT NULL,
    user_id VARCHAR(64) NOT NULL DEFAULT '',
    actor VARCHAR(128) NOT NULL DEFAULT '',
    client_ip VARCHAR(64) NOT NULL DEFAULT '',
    method VARCHAR(16) NOT NULL,
    path VARCHAR(512) NOT NULL,
    action VARCHAR(255) NOT NULL DEFAULT '',
    cluster VARCHAR(128) NOT NULL DEFAULT '',
    kind VARCHAR(64) NOT NULL DEFAULT '',
    namespace VARCHAR(128) NOT NULL DEFAULT '',
    name VARCHAR(255) NOT NULL DEFAULT '',
    status INT NOT NULL DEFAULT 200,
    duration_ms BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_apl_ts ON audit_platform_logs (ts);
CREATE INDEX IF NOT EXISTS idx_apl_actor_ts ON audit_platform_logs (actor, ts);
CREATE INDEX IF NOT EXISTS idx_apl_cluster_ts ON audit_platform_logs (cluster, ts);
CREATE INDEX IF NOT EXISTS idx_apl_method_kind ON audit_platform_logs (method, kind, ts);

CREATE TABLE IF NOT EXISTS audit_host_logs (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    ts TIMESTAMPTZ(3) NOT NULL,
    user_id VARCHAR(64) NOT NULL DEFAULT '',
    actor VARCHAR(128) NOT NULL DEFAULT '',
    session_id VARCHAR(64) NOT NULL DEFAULT '',
    client_ip VARCHAR(64) NOT NULL DEFAULT '',
    host_id VARCHAR(64) NOT NULL DEFAULT '',
    host_name VARCHAR(128) NOT NULL DEFAULT '',
    host_ip VARCHAR(128) NOT NULL DEFAULT '',
    ssh_user VARCHAR(128) NOT NULL DEFAULT '',
    action VARCHAR(64) NOT NULL,
    command TEXT NOT NULL,
    risk_level VARCHAR(64) NOT NULL DEFAULT 'normal',
    exit_code INT NOT NULL DEFAULT 0,
    duration_ms BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ahl_ts ON audit_host_logs (ts);
CREATE INDEX IF NOT EXISTS idx_ahl_host_ts ON audit_host_logs (host_id, ts);
CREATE INDEX IF NOT EXISTS idx_ahl_actor_ts ON audit_host_logs (actor, ts);
CREATE INDEX IF NOT EXISTS idx_ahl_risk ON audit_host_logs (risk_level, ts);

CREATE TABLE IF NOT EXISTS audit_agent_logs (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    ts TIMESTAMPTZ(3) NOT NULL,
    user_id VARCHAR(64) NOT NULL DEFAULT '',
    actor VARCHAR(128) NOT NULL DEFAULT '',
    session_id VARCHAR(64) NOT NULL DEFAULT '',
    sdk_session_id VARCHAR(128) NOT NULL DEFAULT '',
    tool_name VARCHAR(128) NOT NULL,
    tool_input_json TEXT NOT NULL,
    duration_ms BIGINT NOT NULL DEFAULT 0,
    decision VARCHAR(32) NOT NULL DEFAULT '',
    reason TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_aal_ts ON audit_agent_logs (ts);
CREATE INDEX IF NOT EXISTS idx_aal_sess_ts ON audit_agent_logs (session_id, ts);
CREATE INDEX IF NOT EXISTS idx_aal_tool ON audit_agent_logs (tool_name, ts);
CREATE INDEX IF NOT EXISTS idx_aal_decision ON audit_agent_logs (decision, ts);

CREATE TABLE IF NOT EXISTS legacy_import_state (
    import_key VARCHAR(128) NOT NULL PRIMARY KEY,
    source_desc VARCHAR(512) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'completed',
    item_count INT NOT NULL DEFAULT 0,
    checksum VARCHAR(64) NOT NULL DEFAULT '',
    imported_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS ha_fencing_epochs (
    scope VARCHAR(64) NOT NULL PRIMARY KEY,
    epoch BIGINT NOT NULL DEFAULT 0,
    holder VARCHAR(128) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ(3) NOT NULL
);
