-- 017_agent_session_entries.sql: Stateless HA Pi agent session entries storage (append-only tree entries keyed by session_id + entry_id)

CREATE TABLE IF NOT EXISTS agent_session_entries (
    session_id    VARCHAR(128) NOT NULL,
    user_id       VARCHAR(128) NOT NULL DEFAULT '',
    entry_id      VARCHAR(128) NOT NULL,
    parent_id     VARCHAR(128) NOT NULL DEFAULT '',
    seq           INTEGER NOT NULL,
    entry_type    VARCHAR(64) NOT NULL,
    payload_jsonb JSONB NOT NULL,
    created_at    TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    PRIMARY KEY (session_id, entry_id)
);

CREATE INDEX IF NOT EXISTS idx_agent_session_entries_sess_seq
    ON agent_session_entries (session_id, seq);
