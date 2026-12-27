-- 030_audit_actor_attribution.sql: Additive audit actor attribution and agent trace columns

ALTER TABLE audit_platform_logs
  ADD COLUMN IF NOT EXISTS actor_type  VARCHAR(32)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS via_agent   BOOLEAN      NOT NULL DEFAULT FALSE,
  ADD COLUMN IF NOT EXISTS session_id  VARCHAR(64)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS turn_id     VARCHAR(64)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS tool_use_id VARCHAR(128) NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS tool_name   VARCHAR(128) NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_audit_platform_session_ts ON audit_platform_logs (session_id, ts);
CREATE INDEX IF NOT EXISTS idx_audit_platform_user_via_ts ON audit_platform_logs (user_id, via_agent, ts);

ALTER TABLE audit_agent_logs
  ADD COLUMN IF NOT EXISTS actor_type       VARCHAR(32)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS via_agent        BOOLEAN      NOT NULL DEFAULT TRUE,
  ADD COLUMN IF NOT EXISTS turn_id          VARCHAR(64)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS tool_use_id      VARCHAR(128) NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS source_ip        VARCHAR(64)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS cluster          VARCHAR(128) NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS target_kind      VARCHAR(64)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS target_namespace VARCHAR(128) NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS target_name      VARCHAR(255) NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_audit_agent_turn_ts ON audit_agent_logs (turn_id, ts);
CREATE INDEX IF NOT EXISTS idx_audit_agent_tool_use ON audit_agent_logs (tool_use_id);

ALTER TABLE audit_host_logs
  ADD COLUMN IF NOT EXISTS actor_type    VARCHAR(32)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS via_agent     BOOLEAN      NOT NULL DEFAULT FALSE,
  ADD COLUMN IF NOT EXISTS turn_id       VARCHAR(64)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS tool_use_id   VARCHAR(128) NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS ssh_user      VARCHAR(64)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS risk_tier     VARCHAR(32)  NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS approval_mode VARCHAR(32)  NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_audit_host_session_ts ON audit_host_logs (session_id, ts);
