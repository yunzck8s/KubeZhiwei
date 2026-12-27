-- 012_agent_session_context_usage.sql: Persist last context usage snapshot on agent_sessions

ALTER TABLE agent_sessions
    ADD COLUMN IF NOT EXISTS last_context_tokens BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_context_window INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_context_usage_json JSONB NULL;
