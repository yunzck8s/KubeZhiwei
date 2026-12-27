CREATE TABLE IF NOT EXISTS agent_usage_reconciliations (
    target_kind VARCHAR(32) NOT NULL,
    target_id VARCHAR(64) NOT NULL,
    turn_id VARCHAR(64) NOT NULL,
    ledger_id VARCHAR(64) NOT NULL,
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    PRIMARY KEY (target_kind, target_id, ledger_id)
);
CREATE INDEX IF NOT EXISTS idx_aur_target_turn ON agent_usage_reconciliations (target_kind, target_id, turn_id);
ALTER TABLE agent_sessions ADD COLUMN IF NOT EXISTS last_turn_id VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE agent_sessions ADD COLUMN IF NOT EXISTS last_turn_started_at TIMESTAMPTZ(3) NULL;
