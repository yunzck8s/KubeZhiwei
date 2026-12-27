-- 023_agent_memory_search_and_lifecycle.sql: Hybrid memory search (tsvector + optional pg_trgm),
-- lifecycle metadata, reference events, personal memory inbox, dream consolidation runs,
-- and opt-in user_ai_preferences.dream_enabled.

ALTER TABLE agent_troubleshooting_experiences
    ADD COLUMN IF NOT EXISTS search_tsv TSVECTOR,
    ADD COLUMN IF NOT EXISTS content_hash CHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_referenced_at TIMESTAMPTZ(3),
    ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ(3),
    ADD COLUMN IF NOT EXISTS confidence REAL NOT NULL DEFAULT 1.0,
    ADD COLUMN IF NOT EXISTS source_kind VARCHAR(32) NOT NULL DEFAULT 'manual';

ALTER TABLE agent_personal_memories
    ADD COLUMN IF NOT EXISTS search_tsv TSVECTOR,
    ADD COLUMN IF NOT EXISTS content_hash CHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_referenced_at TIMESTAMPTZ(3),
    ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ(3),
    ADD COLUMN IF NOT EXISTS confidence REAL NOT NULL DEFAULT 1.0,
    ADD COLUMN IF NOT EXISTS source_kind VARCHAR(32) NOT NULL DEFAULT 'manual';

ALTER TABLE user_ai_preferences
    ADD COLUMN IF NOT EXISTS dream_enabled BOOLEAN NOT NULL DEFAULT FALSE;

CREATE OR REPLACE FUNCTION kubea_jsonb_tags_text(tags JSONB) RETURNS TEXT AS $$
SELECT COALESCE(
    CASE
        WHEN tags IS NOT NULL AND jsonb_typeof(tags) = 'array' THEN
            (SELECT string_agg(elem, ' ') FROM jsonb_array_elements_text(tags) AS elem)
        ELSE ''
    END,
    ''
);
$$ LANGUAGE sql IMMUTABLE;

CREATE OR REPLACE FUNCTION kubea_experience_sync_search_fields() RETURNS trigger AS $$
BEGIN
    NEW.search_tsv :=
        setweight(to_tsvector('simple', COALESCE(NEW.title, '')), 'A') ||
        setweight(to_tsvector('simple', COALESCE(NEW.cluster_scope, '') || ' ' || COALESCE(NEW.category, '') || ' ' || kubea_jsonb_tags_text(NEW.tags_json)), 'B') ||
        setweight(to_tsvector('simple', COALESCE(NEW.symptoms, '') || ' ' || COALESCE(NEW.root_cause, '') || ' ' || COALESCE(NEW.resolution, '')), 'C');
    IF TG_OP = 'INSERT' OR NEW.content_hash = '' OR
       NEW.title IS DISTINCT FROM OLD.title OR
       NEW.symptoms IS DISTINCT FROM OLD.symptoms OR
       NEW.root_cause IS DISTINCT FROM OLD.root_cause OR
       NEW.resolution IS DISTINCT FROM OLD.resolution THEN
        NEW.content_hash := encode(sha256(convert_to(
            lower(btrim(COALESCE(NEW.title, ''))) || E'\n' ||
            lower(btrim(COALESCE(NEW.symptoms, ''))) || E'\n' ||
            lower(btrim(COALESCE(NEW.root_cause, ''))) || E'\n' ||
            lower(btrim(COALESCE(NEW.resolution, ''))),
            'UTF8'
        )), 'hex');
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS kubea_experience_search_tsv ON agent_troubleshooting_experiences;
CREATE TRIGGER kubea_experience_search_tsv
    BEFORE INSERT OR UPDATE OF title, category, symptoms, root_cause, resolution, cluster_scope, tags_json
    ON agent_troubleshooting_experiences
    FOR EACH ROW EXECUTE FUNCTION kubea_experience_sync_search_fields();

CREATE OR REPLACE FUNCTION kubea_personal_memory_sync_search_fields() RETURNS trigger AS $$
BEGIN
    NEW.search_tsv :=
        setweight(to_tsvector('simple', COALESCE(NEW.title, '')), 'A') ||
        setweight(to_tsvector('simple', COALESCE(NEW.kind, '') || ' ' || kubea_jsonb_tags_text(NEW.tags_json)), 'B') ||
        setweight(to_tsvector('simple', COALESCE(NEW.content, '')), 'C');
    IF TG_OP = 'INSERT' OR NEW.content_hash = '' OR
       NEW.title IS DISTINCT FROM OLD.title OR
       NEW.content IS DISTINCT FROM OLD.content THEN
        NEW.content_hash := encode(sha256(convert_to(
            lower(btrim(COALESCE(NEW.title, ''))) || E'\n' ||
            lower(btrim(COALESCE(NEW.content, ''))),
            'UTF8'
        )), 'hex');
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS kubea_personal_memory_search_tsv ON agent_personal_memories;
CREATE TRIGGER kubea_personal_memory_search_tsv
    BEFORE INSERT OR UPDATE OF kind, title, content, tags_json
    ON agent_personal_memories
    FOR EACH ROW EXECUTE FUNCTION kubea_personal_memory_sync_search_fields();

-- Backfill search_tsv and content_hash without touching any column watched by kubea_experience_revision.
UPDATE agent_troubleshooting_experiences
SET search_tsv =
        setweight(to_tsvector('simple', COALESCE(title, '')), 'A') ||
        setweight(to_tsvector('simple', COALESCE(cluster_scope, '') || ' ' || COALESCE(category, '') || ' ' || kubea_jsonb_tags_text(tags_json)), 'B') ||
        setweight(to_tsvector('simple', COALESCE(symptoms, '') || ' ' || COALESCE(root_cause, '') || ' ' || COALESCE(resolution, '')), 'C'),
    content_hash = encode(sha256(convert_to(
        lower(btrim(COALESCE(title, ''))) || E'\n' ||
        lower(btrim(COALESCE(symptoms, ''))) || E'\n' ||
        lower(btrim(COALESCE(root_cause, ''))) || E'\n' ||
        lower(btrim(COALESCE(resolution, ''))),
        'UTF8'
    )), 'hex')
WHERE search_tsv IS NULL OR content_hash = '';

UPDATE agent_personal_memories
SET search_tsv =
        setweight(to_tsvector('simple', COALESCE(title, '')), 'A') ||
        setweight(to_tsvector('simple', COALESCE(kind, '') || ' ' || kubea_jsonb_tags_text(tags_json)), 'B') ||
        setweight(to_tsvector('simple', COALESCE(content, '')), 'C'),
    content_hash = encode(sha256(convert_to(
        lower(btrim(COALESCE(title, ''))) || E'\n' ||
        lower(btrim(COALESCE(content, ''))),
        'UTF8'
    )), 'hex')
WHERE search_tsv IS NULL OR content_hash = '';

CREATE INDEX IF NOT EXISTS idx_agexp_search_tsv ON agent_troubleshooting_experiences USING GIN (search_tsv);
CREATE INDEX IF NOT EXISTS idx_agexp_tags_json ON agent_troubleshooting_experiences USING GIN (tags_json);
CREATE INDEX IF NOT EXISTS idx_agexp_expires_at ON agent_troubleshooting_experiences (expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_agexp_content_hash ON agent_troubleshooting_experiences (content_hash) WHERE content_hash <> '';

CREATE INDEX IF NOT EXISTS idx_agpmem_search_tsv ON agent_personal_memories USING GIN (search_tsv);
CREATE INDEX IF NOT EXISTS idx_agpmem_tags_json ON agent_personal_memories USING GIN (tags_json);
CREATE INDEX IF NOT EXISTS idx_agpmem_expires_at ON agent_personal_memories (expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_agpmem_user_content_hash ON agent_personal_memories (user_id, content_hash) WHERE content_hash <> '';

-- Conditionally enable pg_trgm and create trigram GIN indexes when available and permitted.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'pg_trgm') THEN
        IF NOT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm') THEN
            CREATE EXTENSION pg_trgm;
        END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm') THEN
        CREATE INDEX IF NOT EXISTS idx_agexp_title_trgm ON agent_troubleshooting_experiences USING GIN (title gin_trgm_ops);
        CREATE INDEX IF NOT EXISTS idx_agexp_symptoms_trgm ON agent_troubleshooting_experiences USING GIN (symptoms gin_trgm_ops);
        CREATE INDEX IF NOT EXISTS idx_agpmem_title_trgm ON agent_personal_memories USING GIN (title gin_trgm_ops);
        CREATE INDEX IF NOT EXISTS idx_agpmem_content_trgm ON agent_personal_memories USING GIN (content gin_trgm_ops);
    END IF;
EXCEPTION
    WHEN insufficient_privilege OR undefined_file THEN
        RAISE NOTICE 'pg_trgm unavailable or insufficient privilege; continuing without trigram GIN indexes';
END
$$;

CREATE TABLE IF NOT EXISTS agent_memory_reference_events (
    id VARCHAR(64) PRIMARY KEY,
    experience_id VARCHAR(64) NOT NULL,
    user_id VARCHAR(128) NOT NULL,
    session_id VARCHAR(128) NOT NULL DEFAULT '',
    turn_id VARCHAR(128) NOT NULL DEFAULT '',
    event_type VARCHAR(32) NOT NULL,
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    UNIQUE (experience_id, user_id, turn_id, event_type)
);
CREATE INDEX IF NOT EXISTS idx_amre_exp_created ON agent_memory_reference_events (experience_id, created_at DESC);

CREATE TABLE IF NOT EXISTS agent_personal_memory_inbox (
    id VARCHAR(64) PRIMARY KEY,
    user_id VARCHAR(128) NOT NULL,
    kind VARCHAR(32) NOT NULL DEFAULT 'note',
    title VARCHAR(255) NOT NULL,
    content TEXT NOT NULL,
    tags_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    content_hash CHAR(64) NOT NULL,
    source_session_id VARCHAR(128) NOT NULL DEFAULT '',
    confidence REAL NOT NULL DEFAULT 0.7,
    status VARCHAR(32) NOT NULL DEFAULT 'pending',
    revision BIGINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, content_hash)
);
CREATE INDEX IF NOT EXISTS idx_apmi_user_status_upd ON agent_personal_memory_inbox (user_id, status, updated_at DESC);

CREATE TABLE IF NOT EXISTS agent_memory_dream_runs (
    run_id VARCHAR(64) PRIMARY KEY,
    scope VARCHAR(32) NOT NULL,
    user_id VARCHAR(128) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL,
    scanned_sessions INT NOT NULL DEFAULT 0,
    proposed_count INT NOT NULL DEFAULT 0,
    deduped_count INT NOT NULL DEFAULT 0,
    governance_suggestions_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    started_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ(3),
    error_msg TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_amdr_scope_user_started ON agent_memory_dream_runs (scope, user_id, started_at DESC);
