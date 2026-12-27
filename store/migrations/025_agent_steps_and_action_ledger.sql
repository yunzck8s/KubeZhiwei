-- 025_agent_steps_and_action_ledger.sql: P3 step-level durability, per-request LLM billing dedupe, and external action ledger

CREATE TABLE IF NOT EXISTS agent_turn_steps (
    session_id       VARCHAR(128) NOT NULL,
    turn_id          VARCHAR(128) NOT NULL,
    step_id          VARCHAR(128) NOT NULL,
    sdk_session_id   VARCHAR(128) NOT NULL DEFAULT '',
    owner_user_id    VARCHAR(128) NOT NULL DEFAULT '',
    lease_generation BIGINT NOT NULL DEFAULT 1,
    status           VARCHAR(32) NOT NULL DEFAULT 'committed',
    final_entry_id   VARCHAR(128) NOT NULL DEFAULT '',
    last_entry_seq   INT NOT NULL DEFAULT 0,
    payload_sha256   CHAR(64) NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    PRIMARY KEY (session_id, turn_id, step_id)
);

CREATE INDEX IF NOT EXISTS idx_atsteps_sdk_session_turn
    ON agent_turn_steps (sdk_session_id, turn_id);

CREATE TABLE IF NOT EXISTS agent_model_requests (
    request_id  VARCHAR(128) PRIMARY KEY,
    session_id  VARCHAR(128) NOT NULL,
    turn_id     VARCHAR(128) NOT NULL,
    task_id     VARCHAR(128) NOT NULL DEFAULT '',
    role_kind   VARCHAR(32) NOT NULL DEFAULT 'main',
    provider_id VARCHAR(128) NOT NULL DEFAULT '',
    model       VARCHAR(128) NOT NULL DEFAULT '',
    status      VARCHAR(32) NOT NULL DEFAULT 'pending',
    usage_json  JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_amreq_turn_task
    ON agent_model_requests (turn_id, task_id);

CREATE TABLE IF NOT EXISTS agent_external_actions (
    action_id      VARCHAR(128) PRIMARY KEY,
    session_id     VARCHAR(128) NOT NULL,
    turn_id        VARCHAR(128) NOT NULL,
    run_id         VARCHAR(128) NOT NULL DEFAULT '',
    owner_user_id  VARCHAR(128) NOT NULL DEFAULT '',
    action_kind    VARCHAR(64) NOT NULL,
    target_summary VARCHAR(256) NOT NULL DEFAULT '',
    params_sha256  CHAR(64) NOT NULL DEFAULT '',
    approval_ref   VARCHAR(128) NOT NULL DEFAULT '',
    status         VARCHAR(32) NOT NULL DEFAULT 'prepared',
    receipt_json   JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_msg      TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_aea_session_turn_created
    ON agent_external_actions (session_id, turn_id, created_at DESC);

CREATE UNIQUE INDEX IF NOT EXISTS uniq_aea_run_dedup
    ON agent_external_actions (run_id, action_kind, target_summary, params_sha256)
    WHERE run_id <> '';
