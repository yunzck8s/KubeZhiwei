-- 015_zhiwei_session_subagent_flag.sql: Explicit 3-state session subagent_enabled flag, clear platform owner_user_id, and purge stale wildcard shares on non-all_users providers

ALTER TABLE agent_sessions
    ADD COLUMN IF NOT EXISTS subagent_enabled BOOLEAN;

UPDATE agent_providers
SET owner_user_id = ''
WHERE owner_scope = 'platform' AND owner_user_id <> '';

DELETE FROM agent_provider_shares AS s
USING agent_providers AS p
WHERE s.provider_id = p.id
  AND s.target_user_id = '*'
  AND p.share_mode IN ('private', 'specific_users');
