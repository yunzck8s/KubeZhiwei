-- 013_zhiwei_multiuser_quota_memory.sql: Multi-user provider ownership/sharing, hybrid quota pools & ledger, subagent session binding, user preferences, and 3-layer memory/experience tables

ALTER TABLE agent_providers
    ADD COLUMN IF NOT EXISTS owner_user_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS owner_scope VARCHAR(16) NOT NULL DEFAULT 'platform',
    ADD COLUMN IF NOT EXISTS share_mode VARCHAR(32) NOT NULL DEFAULT 'private',
    ADD COLUMN IF NOT EXISTS shared_models_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS model_pricing_json JSONB NOT NULL DEFAULT '{}'::jsonb;

UPDATE agent_providers
SET share_mode = 'all_users'
WHERE owner_scope = 'platform' AND share_mode = 'private';

CREATE INDEX IF NOT EXISTS idx_agprov_owner_scope ON agent_providers (owner_scope, owner_user_id);

CREATE TABLE IF NOT EXISTS agent_provider_quota_pools (
    provider_id VARCHAR(64) NOT NULL PRIMARY KEY,
    quota_mode VARCHAR(32) NOT NULL DEFAULT 'unlimited',
    currency VARCHAR(8) NOT NULL DEFAULT 'CNY',
    quota_limit DOUBLE PRECISION NOT NULL DEFAULT 0,
    period VARCHAR(32) NOT NULL DEFAULT 'monthly',
    output_weight DOUBLE PRECISION NOT NULL DEFAULT 4.0,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_provider_shares (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    provider_id VARCHAR(64) NOT NULL,
    target_user_id VARCHAR(64) NOT NULL,
    quota_mode VARCHAR(32) NOT NULL DEFAULT 'unlimited',
    currency VARCHAR(8) NOT NULL DEFAULT 'CNY',
    quota_limit DOUBLE PRECISION NOT NULL DEFAULT 0,
    period VARCHAR(32) NOT NULL DEFAULT 'monthly',
    output_weight DOUBLE PRECISION NOT NULL DEFAULT 4.0,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_agprov_shares_prov_target ON agent_provider_shares (provider_id, target_user_id);

CREATE TABLE IF NOT EXISTS agent_usage_ledger (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    provider_id VARCHAR(64) NOT NULL,
    provider_owner_id VARCHAR(64) NOT NULL DEFAULT '',
    caller_user_id VARCHAR(64) NOT NULL DEFAULT '',
    session_id VARCHAR(64) NOT NULL DEFAULT '',
    turn_id VARCHAR(64) NOT NULL DEFAULT '',
    role_kind VARCHAR(32) NOT NULL DEFAULT 'main',
    model_id VARCHAR(128) NOT NULL DEFAULT '',
    input_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    weighted_tokens DOUBLE PRECISION NOT NULL DEFAULT 0,
    cost_amount DOUBLE PRECISION NOT NULL DEFAULT 0,
    cost_currency VARCHAR(8) NOT NULL DEFAULT 'CNY',
    step_count INT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agusage_prov_caller_at ON agent_usage_ledger (provider_id, caller_user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_agusage_prov_at ON agent_usage_ledger (provider_id, created_at);

ALTER TABLE agent_sessions
    ADD COLUMN IF NOT EXISTS subagent_provider_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS subagent_provider_name VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS subagent_model_id VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS subagent_effort VARCHAR(32) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS provider_owner_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS model_label VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS forked_from_session_id VARCHAR(64) NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS user_ai_preferences (
    user_id VARCHAR(64) NOT NULL PRIMARY KEY,
    last_provider_id VARCHAR(64) NOT NULL DEFAULT '',
    last_model_id VARCHAR(128) NOT NULL DEFAULT '',
    last_effort VARCHAR(32) NOT NULL DEFAULT '',
    subagent_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    subagent_provider_id VARCHAR(64) NOT NULL DEFAULT '',
    subagent_model_id VARCHAR(128) NOT NULL DEFAULT '',
    subagent_effort VARCHAR(32) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_personal_memories (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    user_id VARCHAR(64) NOT NULL,
    kind VARCHAR(32) NOT NULL DEFAULT 'note',
    title VARCHAR(255) NOT NULL DEFAULT '',
    content TEXT NOT NULL,
    tags_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agpmem_user_kind_upd ON agent_personal_memories (user_id, kind, updated_at);

CREATE TABLE IF NOT EXISTS agent_troubleshooting_experiences (
    id VARCHAR(64) NOT NULL PRIMARY KEY,
    title VARCHAR(255) NOT NULL,
    category VARCHAR(64) NOT NULL DEFAULT '',
    symptoms TEXT NOT NULL,
    root_cause TEXT NOT NULL,
    resolution TEXT NOT NULL,
    cluster_scope VARCHAR(128) NOT NULL DEFAULT '',
    tags_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    status VARCHAR(32) NOT NULL DEFAULT 'draft',
    author_user_id VARCHAR(64) NOT NULL DEFAULT '',
    author_name VARCHAR(128) NOT NULL DEFAULT '',
    source_session_id VARCHAR(64) NOT NULL DEFAULT '',
    hit_count INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ(3) NOT NULL,
    updated_at TIMESTAMPTZ(3) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agexp_status_cat_upd ON agent_troubleshooting_experiences (status, category, updated_at);
