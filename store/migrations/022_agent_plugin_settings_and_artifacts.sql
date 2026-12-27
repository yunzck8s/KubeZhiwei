CREATE TABLE IF NOT EXISTS agent_plugin_settings (
    plugin_id VARCHAR(64) PRIMARY KEY,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    config_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    revision BIGINT NOT NULL DEFAULT 1,
    updated_by VARCHAR(128) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS agent_artifact_refs (
    ref_id VARCHAR(64) PRIMARY KEY,
    owner_user_id VARCHAR(128) NOT NULL DEFAULT '',
    session_id VARCHAR(128) NOT NULL,
    branch_id VARCHAR(128) NOT NULL DEFAULT '',
    turn_id VARCHAR(128) NOT NULL DEFAULT '',
    task_id VARCHAR(128) NOT NULL DEFAULT '',
    source_tool VARCHAR(128) NOT NULL,
    kind VARCHAR(64) NOT NULL DEFAULT 'tool_output',
    storage_key VARCHAR(256) NOT NULL,
    sha256 CHAR(64) NOT NULL,
    archived_bytes BIGINT NOT NULL DEFAULT 0,
    original_bytes BIGINT,
    source_truncated BOOLEAN NOT NULL DEFAULT FALSE,
    scope_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    expires_at TIMESTAMPTZ(3) NOT NULL,
    revoked_at TIMESTAMPTZ(3),
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_aar_session_created ON agent_artifact_refs (session_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_aar_owner_session ON agent_artifact_refs (owner_user_id, session_id);
CREATE INDEX IF NOT EXISTS idx_aar_expires_at ON agent_artifact_refs (expires_at);
