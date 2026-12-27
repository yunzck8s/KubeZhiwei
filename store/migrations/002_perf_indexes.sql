-- 002_perf_indexes.sql: Additional composite/DESC indexes for alert reports, OOM records, platform audit logs, and agent sessions

CREATE INDEX IF NOT EXISTS idx_rep_session_id ON agent_alert_reports (session_id);
CREATE INDEX IF NOT EXISTS idx_rep_status_created ON agent_alert_reports (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_oom_created ON oom_dump_records (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_apl_user_ts ON audit_platform_logs (user_id, ts DESC);
CREATE INDEX IF NOT EXISTS idx_agsess_kind_upd ON agent_sessions (kind, updated_at DESC);
