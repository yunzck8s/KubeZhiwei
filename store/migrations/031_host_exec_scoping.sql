-- 031_host_exec_scoping.sql: Host cluster/sensitivity/readonly-credential scoping and binding host_scope_json

ALTER TABLE host_assets
  ADD COLUMN IF NOT EXISTS cluster_name           VARCHAR(128) NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS sensitivity            VARCHAR(32)  NOT NULL DEFAULT 'standard',
  ADD COLUMN IF NOT EXISTS readonly_credential_id VARCHAR(64)  NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_host_assets_cluster ON host_assets (cluster_name);

ALTER TABLE user_role_bindings
  ADD COLUMN IF NOT EXISTS host_scope_json JSONB NOT NULL DEFAULT '{}'::jsonb;
