CREATE INDEX IF NOT EXISTS idx_agprov_shares_target ON agent_provider_shares (target_user_id);

ALTER TABLE agent_troubleshooting_experiences ADD COLUMN IF NOT EXISTS revision BIGINT NOT NULL DEFAULT 1;

CREATE OR REPLACE FUNCTION kubea_bump_experience_revision() RETURNS trigger AS $$
BEGIN
    NEW.revision := OLD.revision + 1;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER kubea_experience_revision
    BEFORE UPDATE OF title, category, symptoms, root_cause, resolution, cluster_scope, tags_json, status, author_user_id
    ON agent_troubleshooting_experiences
    FOR EACH ROW EXECUTE FUNCTION kubea_bump_experience_revision();
