-- 026_agent_session_tree_and_checkpoints.sql: Session tree branching metadata and workspace checkpoints

ALTER TABLE agent_sessions
    ADD COLUMN IF NOT EXISTS active_leaf_entry_id VARCHAR(128);
ALTER TABLE agent_sessions
    ADD COLUMN IF NOT EXISTS branch_revision BIGINT NOT NULL DEFAULT 1;
ALTER TABLE agent_sessions
    ADD COLUMN IF NOT EXISTS branched BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE IF NOT EXISTS agent_workspace_checkpoints (
    checkpoint_id VARCHAR(64) PRIMARY KEY,
    session_id    VARCHAR(128) NOT NULL,
    owner_user_id VARCHAR(128) NOT NULL DEFAULT '',
    entry_id      VARCHAR(128) NOT NULL DEFAULT '',
    source_tool   VARCHAR(64) NOT NULL DEFAULT '',
    partial       BOOLEAN NOT NULL DEFAULT FALSE,
    manifest_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    skipped_json  JSONB NOT NULL DEFAULT '[]'::jsonb,
    total_bytes   BIGINT NOT NULL DEFAULT 0,
    created_at    TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_agent_ws_checkpoints_sess_created
    ON agent_workspace_checkpoints (session_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_agent_ws_checkpoints_owner_sess
    ON agent_workspace_checkpoints (owner_user_id, session_id);
