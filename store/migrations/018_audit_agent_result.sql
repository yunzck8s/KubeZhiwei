ALTER TABLE audit_agent_logs ADD COLUMN IF NOT EXISTS duration_recorded BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE audit_agent_logs ADD COLUMN IF NOT EXISTS is_error BOOLEAN NULL;
ALTER TABLE audit_agent_logs ADD COLUMN IF NOT EXISTS parent_tool_use_id TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_agent_logs ADD COLUMN IF NOT EXISTS audit_event_id VARCHAR(128) NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS uniq_aal_audit_event_id ON audit_agent_logs (audit_event_id) WHERE audit_event_id <> '';
