CREATE TABLE IF NOT EXISTS agent_usage_pending_reconciliations (
    target_kind VARCHAR(32) NOT NULL,
    target_id VARCHAR(64) NOT NULL,
    turn_id VARCHAR(64) NOT NULL,
    ledger_id VARCHAR(64) NOT NULL,
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    status VARCHAR(16) NOT NULL DEFAULT 'pending',
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    applied_at TIMESTAMPTZ(3) NULL,
    PRIMARY KEY (target_kind, target_id, ledger_id)
);
CREATE INDEX IF NOT EXISTS idx_aupr_status_created ON agent_usage_pending_reconciliations (status, created_at);
CREATE INDEX IF NOT EXISTS idx_aupr_turn ON agent_usage_pending_reconciliations (turn_id);
