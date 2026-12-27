-- 016_agent_provider_protocol.sql: Add multi-protocol api_protocol column to agent_providers

ALTER TABLE agent_providers
    ADD COLUMN IF NOT EXISTS api_protocol VARCHAR(32) NOT NULL DEFAULT 'anthropic-messages';
