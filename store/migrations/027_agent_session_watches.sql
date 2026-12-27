-- 027_agent_session_watches.sql: Bounded /watch monitor schedules and unique-claim round executions

CREATE TABLE IF NOT EXISTS agent_session_watches (
    watch_id         VARCHAR(64) PRIMARY KEY,
    session_id       VARCHAR(128) NOT NULL,
    owner_user_id    VARCHAR(128) NOT NULL,
    cluster          VARCHAR(128) NOT NULL DEFAULT '',
    prompt           TEXT NOT NULL,
    interval_sec     INT NOT NULL DEFAULT 120,
    max_rounds       INT NOT NULL DEFAULT 5,
    completed_rounds INT NOT NULL DEFAULT 0,
    max_cost_usd     DOUBLE PRECISION NOT NULL DEFAULT 0,
    spent_cost_usd   DOUBLE PRECISION NOT NULL DEFAULT 0,
    stop_condition   TEXT NOT NULL DEFAULT '',
    status           VARCHAR(32) NOT NULL DEFAULT 'active',
    expires_at       TIMESTAMPTZ(3) NOT NULL,
    next_run_at      TIMESTAMPTZ(3) NOT NULL,
    stop_reason      VARCHAR(128) NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_agent_session_watches_status_next
    ON agent_session_watches (status, next_run_at);

CREATE INDEX IF NOT EXISTS idx_agent_session_watches_owner_sess
    ON agent_session_watches (owner_user_id, session_id);

CREATE TABLE IF NOT EXISTS agent_session_watch_rounds (
    watch_id    VARCHAR(64) NOT NULL,
    round_no    INT NOT NULL,
    lease_owner VARCHAR(128) NOT NULL DEFAULT '',
    status      VARCHAR(32) NOT NULL DEFAULT 'running',
    summary     TEXT NOT NULL DEFAULT '',
    sampled_at  TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    cost_usd    DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ(3),
    PRIMARY KEY (watch_id, round_no)
);
