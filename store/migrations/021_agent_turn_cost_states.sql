ALTER TABLE agent_usage_ledger ADD COLUMN IF NOT EXISTS priced BOOLEAN NULL;
CREATE INDEX IF NOT EXISTS idx_agusage_session_turn ON agent_usage_ledger (session_id, turn_id, created_at);
CREATE TABLE IF NOT EXISTS agent_turn_cost_states (
    session_id VARCHAR(64) NOT NULL,
    turn_id VARCHAR(64) NOT NULL,
    expected_steps INT NOT NULL,
    write_failed BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    PRIMARY KEY (session_id, turn_id)
);
CREATE INDEX IF NOT EXISTS idx_aupr_pending_retry ON agent_usage_pending_reconciliations (attempts, created_at, target_kind, target_id, ledger_id) WHERE status = 'pending';
