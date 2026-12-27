-- 029_agent_turn_durations.sql: Per-turn wall-clock duration from the sidecar done event, read back by the session detail footer

CREATE TABLE IF NOT EXISTS agent_turn_durations (
    session_id  VARCHAR(128) NOT NULL,
    turn_id     VARCHAR(128) NOT NULL,
    duration_ms BIGINT NOT NULL,
    created_at  TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    PRIMARY KEY (session_id, turn_id)
);
