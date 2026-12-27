-- 008_app_market_task_heartbeat.sql: Add release task heartbeat_at column, stale-reaper index, and extend active-release partial unique index to include queued tasks

ALTER TABLE market_release_tasks ADD COLUMN IF NOT EXISTS owner_pod VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE market_release_tasks ADD COLUMN IF NOT EXISTS heartbeat_at TIMESTAMPTZ(3) NULL;
CREATE INDEX IF NOT EXISTS idx_mrt_status_hb ON market_release_tasks (status, heartbeat_at);
DROP INDEX IF EXISTS uniq_mrt_active_release;
CREATE UNIQUE INDEX uniq_mrt_active_release ON market_release_tasks (cluster, namespace, release_name) WHERE status IN ('pending', 'queued', 'running');
