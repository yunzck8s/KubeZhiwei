-- Keep the origin of an inbox item when it is promoted to personal memory.
ALTER TABLE agent_personal_memory_inbox
    ADD COLUMN IF NOT EXISTS source_kind VARCHAR(32) NOT NULL DEFAULT 'dream';

-- A new incarnation of the same ID must never match an earlier undo request.
CREATE SEQUENCE IF NOT EXISTS agent_personal_memory_revision_seq;
ALTER TABLE agent_personal_memories
    ADD COLUMN IF NOT EXISTS revision BIGINT NOT NULL DEFAULT nextval('agent_personal_memory_revision_seq');

-- Older writers in a rolling upgrade also invalidate previous revisions.
CREATE OR REPLACE FUNCTION kubea_bump_personal_memory_revision() RETURNS trigger AS $$
BEGIN
    NEW.revision := nextval('agent_personal_memory_revision_seq');
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS kubea_personal_memory_revision ON agent_personal_memories;
CREATE TRIGGER kubea_personal_memory_revision
    BEFORE UPDATE ON agent_personal_memories
    FOR EACH ROW EXECUTE FUNCTION kubea_bump_personal_memory_revision();

-- Install the constraint before removing orphans so new writes cannot race cleanup.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'agent_turn_memory_recalls'::regclass
          AND conname = 'fk_agent_turn_memory_session'
    ) THEN
        ALTER TABLE agent_turn_memory_recalls
            ADD CONSTRAINT fk_agent_turn_memory_session
            FOREIGN KEY (session_id) REFERENCES agent_sessions(id) ON DELETE CASCADE NOT VALID;
    END IF;
END;
$$;

DELETE FROM agent_turn_memory_recalls AS r
WHERE NOT EXISTS (SELECT 1 FROM agent_sessions AS s WHERE s.id = r.session_id);

ALTER TABLE agent_turn_memory_recalls VALIDATE CONSTRAINT fk_agent_turn_memory_session;
