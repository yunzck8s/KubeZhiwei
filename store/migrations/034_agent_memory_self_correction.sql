-- Existing writes keep the global sequence and trigger installed by 034.
-- NULL user_edited means legacy, conservatively treated as protected.
ALTER TABLE agent_personal_memories
    ADD COLUMN IF NOT EXISTS status VARCHAR(24) NOT NULL DEFAULT 'active',
    ADD COLUMN IF NOT EXISTS entity_key VARCHAR(160) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cluster_scope VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS namespace_scope VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS user_edited BOOLEAN,
    ADD COLUMN IF NOT EXISTS last_verified_at TIMESTAMPTZ(3),
    ADD COLUMN IF NOT EXISTS valid_to TIMESTAMPTZ(3),
    ADD COLUMN IF NOT EXISTS conflict_note JSONB,
    ADD COLUMN IF NOT EXISTS source_session_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_turn_id VARCHAR(64) NOT NULL DEFAULT '';

CREATE UNIQUE INDEX IF NOT EXISTS uniq_agpmem_current_fact
    ON agent_personal_memories (user_id, cluster_scope, namespace_scope, entity_key)
    WHERE status IN ('active','contested') AND entity_key <> '';

CREATE INDEX IF NOT EXISTS idx_agpmem_user_state
    ON agent_personal_memories (user_id, status, updated_at DESC, id ASC);

CREATE TABLE IF NOT EXISTS agent_personal_memory_revisions (
    memory_id VARCHAR(64) NOT NULL REFERENCES agent_personal_memories(id) ON DELETE CASCADE,
    user_id VARCHAR(64) NOT NULL,
    revision BIGINT NOT NULL,
    parent_revision BIGINT NOT NULL DEFAULT 0,
    operation_id VARCHAR(160) NOT NULL,
    op VARCHAR(32) NOT NULL,
    actor_kind VARCHAR(32) NOT NULL,
    before_json JSONB,
    after_json JSONB NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    evidence_summary TEXT NOT NULL DEFAULT '',
    session_id VARCHAR(64) NOT NULL DEFAULT '',
    turn_id VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    PRIMARY KEY (memory_id, revision)
);
CREATE INDEX IF NOT EXISTS idx_agpmem_revision_source
    ON agent_personal_memory_revisions (user_id, session_id, turn_id);
CREATE INDEX IF NOT EXISTS idx_agpmem_revision_operation
    ON agent_personal_memory_revisions (user_id, operation_id);

-- Operation receipts outlive hard deletion. They never contain plaintext.
CREATE TABLE IF NOT EXISTS agent_memory_operations (
    user_id VARCHAR(64) NOT NULL,
    operation_id VARCHAR(160) NOT NULL,
    request_hash CHAR(64) NOT NULL,
    memory_id VARCHAR(64) NOT NULL,
    revision BIGINT NOT NULL,
    result_code VARCHAR(32) NOT NULL,
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, operation_id)
);

CREATE TABLE IF NOT EXISTS agent_personal_memory_tombstones (
    user_id VARCHAR(128) NOT NULL,
    cluster_scope VARCHAR(128) NOT NULL DEFAULT '',
    namespace_scope VARCHAR(128) NOT NULL DEFAULT '',
    content_hash CHAR(64) NOT NULL,
    entity_hash VARCHAR(64) NOT NULL DEFAULT '',
    source_hash VARCHAR(64) NOT NULL DEFAULT '',
    deleted_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, cluster_scope, namespace_scope, content_hash, entity_hash, source_hash)
);

-- Capture existing rejections. The cutover also checks rejections made by older writers.
INSERT INTO agent_personal_memory_tombstones (user_id, content_hash, deleted_at)
    SELECT user_id, content_hash, updated_at
    FROM agent_personal_memory_inbox
    WHERE status = 'rejected'
    ON CONFLICT DO NOTHING;

ALTER TABLE user_ai_preferences
    ADD COLUMN IF NOT EXISTS auto_memory_enabled BOOLEAN,
    ADD COLUMN IF NOT EXISTS hygiene_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS memory_revision BIGINT NOT NULL DEFAULT 1;

-- Inherit consent once. A subsequent 034 writer may revoke it, never grant it.
UPDATE user_ai_preferences
    SET auto_memory_enabled = memory_auto_write AND post_turn_extract_enabled
    WHERE auto_memory_enabled IS NULL;
ALTER TABLE user_ai_preferences
    ALTER COLUMN auto_memory_enabled SET DEFAULT FALSE,
    ALTER COLUMN auto_memory_enabled SET NOT NULL;

CREATE OR REPLACE FUNCTION kubea_legacy_memory_preferences() RETURNS trigger AS $$
BEGIN
    IF NEW.memory_revision = OLD.memory_revision AND
       (NEW.memory_auto_write, NEW.post_turn_extract_enabled, NEW.dream_enabled)
       IS DISTINCT FROM (OLD.memory_auto_write, OLD.post_turn_extract_enabled, OLD.dream_enabled) THEN
        NEW.auto_memory_enabled := OLD.auto_memory_enabled AND NEW.memory_auto_write AND NEW.post_turn_extract_enabled;
        IF OLD.dream_enabled AND NOT NEW.dream_enabled THEN
            NEW.hygiene_enabled := FALSE;
        END IF;
        NEW.memory_revision := OLD.memory_revision + 1;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE TRIGGER kubea_legacy_memory_preferences
    BEFORE UPDATE OF memory_auto_write, post_turn_extract_enabled, dream_enabled ON user_ai_preferences
    FOR EACH ROW EXECUTE FUNCTION kubea_legacy_memory_preferences();

CREATE TABLE IF NOT EXISTS agent_memory_session_policies (
    session_id VARCHAR(64) NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    user_id VARCHAR(128) NOT NULL,
    memory_disabled BOOLEAN NOT NULL DEFAULT FALSE,
    policy_revision BIGINT NOT NULL DEFAULT 1,
    PRIMARY KEY (session_id, user_id)
);

ALTER TABLE agent_turn_memory_recalls
    ADD COLUMN IF NOT EXISTS policy_revision BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS preference_revision BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS platform_revision BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS memory_disabled BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN IF NOT EXISTS allow_consolidation BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE agent_memory_reference_events
    ADD COLUMN IF NOT EXISTS experience_revision BIGINT,
    ADD COLUMN IF NOT EXISTS renewed BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE agent_troubleshooting_experiences
    ADD COLUMN IF NOT EXISTS namespace_scope VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS applicability TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS verification_steps TEXT NOT NULL DEFAULT '';

CREATE OR REPLACE TRIGGER kubea_experience_revision
    BEFORE UPDATE OF title, category, symptoms, root_cause, resolution, cluster_scope,
        tags_json, status, author_user_id, namespace_scope, applicability, verification_steps
    ON agent_troubleshooting_experiences
    FOR EACH ROW EXECUTE FUNCTION kubea_bump_experience_revision();

UPDATE agent_troubleshooting_experiences SET expires_at = NOW() + INTERVAL '90 days'
    WHERE status = 'published' AND expires_at IS NULL;

ALTER TABLE agent_memory_dream_runs
    ADD COLUMN IF NOT EXISTS stats_json JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS agent_memory_rollout (
    singleton BOOLEAN PRIMARY KEY CHECK (singleton),
    mode TEXT NOT NULL CHECK (mode IN ('compat', 'active', 'paused'))
);
INSERT INTO agent_memory_rollout (singleton, mode)
    SELECT TRUE, CASE WHEN EXISTS(SELECT 1 FROM agent_sessions)
        OR EXISTS(SELECT 1 FROM agent_personal_memories)
        OR EXISTS(SELECT 1 FROM agent_personal_memory_inbox)
        THEN 'compat' ELSE 'active' END
    ON CONFLICT DO NOTHING;
