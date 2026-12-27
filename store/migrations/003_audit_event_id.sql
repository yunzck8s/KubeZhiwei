ALTER TABLE audit_platform_logs ADD COLUMN IF NOT EXISTS event_id VARCHAR(64) NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uniq_apl_event_id ON audit_platform_logs (event_id);
ALTER TABLE audit_agent_logs ADD COLUMN IF NOT EXISTS event_id VARCHAR(64) NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uniq_aal_event_id ON audit_agent_logs (event_id);
