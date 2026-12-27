CREATE TABLE IF NOT EXISTS agent_subagent_tasks (
    task_id VARCHAR(128) PRIMARY KEY,
    session_id VARCHAR(128) NOT NULL,
    turn_id VARCHAR(128) NOT NULL,
    parent_task_id VARCHAR(128) NOT NULL DEFAULT '',
    owner_user_id VARCHAR(128) NOT NULL DEFAULT '',
    subagent_type VARCHAR(64) NOT NULL,
    depends_on_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    status VARCHAR(32) NOT NULL DEFAULT 'queued',
    evidence_refs_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    usage_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    artifact_key VARCHAR(128) NOT NULL DEFAULT '',
    error_msg TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_ast_session_turn ON agent_subagent_tasks (session_id, turn_id);
CREATE INDEX IF NOT EXISTS idx_ast_owner_session ON agent_subagent_tasks (owner_user_id, session_id);

CREATE TABLE IF NOT EXISTS agent_evidence_reviews (
    review_id VARCHAR(64) PRIMARY KEY,
    session_id VARCHAR(128) NOT NULL,
    turn_id VARCHAR(128) NOT NULL,
    owner_user_id VARCHAR(128) NOT NULL DEFAULT '',
    target_kind VARCHAR(32) NOT NULL,
    content_sha256 CHAR(64) NOT NULL,
    verdict VARCHAR(32) NOT NULL,
    findings_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    evidence_refs_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    revision BIGINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_aer_session_turn_created ON agent_evidence_reviews (session_id, turn_id, created_at DESC);

ALTER TABLE agent_usage_ledger ADD COLUMN IF NOT EXISTS task_id VARCHAR(128) NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_agusage_turn_task ON agent_usage_ledger (turn_id, task_id);
