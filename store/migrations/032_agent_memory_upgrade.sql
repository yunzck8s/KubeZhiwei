-- 032_agent_memory_upgrade.sql: Memory V3 upgrade — personal memory auto-write/extract prefs,
-- experience verification/quarantine lifecycle columns, and per-turn memory recall provenance table.

ALTER TABLE user_ai_preferences
    ADD COLUMN IF NOT EXISTS memory_auto_write BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS post_turn_extract_enabled BOOLEAN NOT NULL DEFAULT TRUE;

ALTER TABLE agent_troubleshooting_experiences
    ADD COLUMN IF NOT EXISTS verified_at TIMESTAMPTZ(3),
    ADD COLUMN IF NOT EXISTS quarantined_at TIMESTAMPTZ(3),
    ADD COLUMN IF NOT EXISTS quarantine_reason TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS agent_turn_memory_recalls (
    session_id VARCHAR(64) NOT NULL,
    turn_id VARCHAR(64) NOT NULL,
    user_id VARCHAR(64) NOT NULL DEFAULT '',
    recalls_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    saved_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (session_id, turn_id)
);

CREATE INDEX IF NOT EXISTS idx_atmr_session_created ON agent_turn_memory_recalls (session_id, created_at DESC);
