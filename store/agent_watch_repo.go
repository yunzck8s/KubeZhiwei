package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	WatchRoundLeaseTTL        = 3 * time.Minute
	WatchStatusActive         = "active"
	WatchStatusCompleted      = "completed"
	WatchStatusCancelled      = "cancelled"
	WatchStatusExpired        = "expired"
	WatchStatusStoppedBudget  = "stopped_budget"
	WatchStatusStoppedRevoked = "stopped_revoked"
	WatchStatusStoppedError   = "stopped_error"

	WatchRoundRunning     = "running"
	WatchRoundCompleted   = "completed"
	WatchRoundSkippedBusy = "skipped_busy"
	WatchRoundFailed      = "failed"
	WatchRoundCancelled   = "cancelled"
)

// AgentSessionWatchRecord 描述有界 /watch 监测任务（对应 agent_session_watches）。
type AgentSessionWatchRecord struct {
	WatchID         string    `json:"watch_id"`
	SessionID       string    `json:"session_id"`
	OwnerUserID     string    `json:"owner_user_id"`
	Cluster         string    `json:"cluster,omitempty"`
	Prompt          string    `json:"prompt"`
	IntervalSec     int       `json:"interval_sec"`
	MaxRounds       int       `json:"max_rounds"`
	CompletedRounds int       `json:"completed_rounds"`
	MaxCostUSD      float64   `json:"max_cost_usd"`
	SpentCostUSD    float64   `json:"spent_cost_usd"`
	StopCondition   string    `json:"stop_condition,omitempty"`
	Status          string    `json:"status"`
	ExpiresAt       time.Time `json:"expires_at"`
	NextRunAt       time.Time `json:"next_run_at"`
	StopReason      string    `json:"stop_reason,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// AgentSessionWatchRoundRecord 描述单轮监测执行记录（主键 (watch_id, round_no) 保证唯一认领零重叠）。
type AgentSessionWatchRoundRecord struct {
	WatchID    string     `json:"watch_id"`
	RoundNo    int        `json:"round_no"`
	LeaseOwner string     `json:"lease_owner,omitempty"`
	Status     string     `json:"status"`
	Summary    string     `json:"summary,omitempty"`
	SampledAt  time.Time  `json:"sampled_at"`
	CostUSD    float64    `json:"cost_usd"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// WatchRoundSettlement 将轮次结果和下一次调度作为同一个持久化单元。
type WatchRoundSettlement struct {
	WatchID     string
	RoundNo     int
	LeaseOwner  string
	RoundStatus string
	Summary     string
	CostUSD     float64
	FinishedAt  time.Time
	NextRunAt   time.Time
	NextStatus  string
	StopReason  string
}

func (r WatchRoundSettlement) CompletedDelta() int {
	if r.RoundStatus == WatchRoundCompleted {
		return 1
	}
	return 0
}

// AgentWatchRepository 定义有界 /watch 监测任务的持久化契约。
type AgentWatchRepository interface {
	CreateWatch(ctx context.Context, rec *AgentSessionWatchRecord) (*AgentSessionWatchRecord, error)
	GetWatch(ctx context.Context, watchID string) (*AgentSessionWatchRecord, error)
	ListWatchesBySession(ctx context.Context, sessionID, ownerUserID string, limit int) ([]AgentSessionWatchRecord, error)
	ListDueWatches(ctx context.Context, now time.Time, limit int) ([]AgentSessionWatchRecord, error)
	CountActiveWatchesByOwner(ctx context.Context, ownerUserID string) (int, error)
	ClaimWatchRound(ctx context.Context, watchID string, roundNo int, leaseOwner string, scheduledAt, now time.Time) (bool, error)
	SettleWatchRound(ctx context.Context, result WatchRoundSettlement) error
	AdvanceWatchAfterRound(ctx context.Context, watchID string, completedDelta int, costDelta float64, nextRunAt time.Time, nextStatus, stopReason string, updatedAt time.Time) (*AgentSessionWatchRecord, error)
	CancelWatch(ctx context.Context, watchID, ownerUserID, reason string, now time.Time) (*AgentSessionWatchRecord, error)
	ListWatchRounds(ctx context.Context, watchID string, limit int) ([]AgentSessionWatchRoundRecord, error)
}

// PostgresAgentWatchRepo 基于 PostgreSQL 18 的 AgentWatchRepository 实现。
type PostgresAgentWatchRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentWatchRepo 创建 PostgreSQL /watch 仓储实例。
func NewPostgresAgentWatchRepo(pg *PostgresStore) *PostgresAgentWatchRepo {
	return &PostgresAgentWatchRepo{pg: pg}
}

const watchSelectColumns = `SELECT watch_id, session_id, owner_user_id, cluster, prompt,
	interval_sec, max_rounds, completed_rounds, max_cost_usd, spent_cost_usd,
	stop_condition, status, expires_at, next_run_at, stop_reason, created_at, updated_at`

func scanWatchRecord(row interface{ Scan(dest ...any) error }) (*AgentSessionWatchRecord, error) {
	var rec AgentSessionWatchRecord
	if err := row.Scan(
		&rec.WatchID, &rec.SessionID, &rec.OwnerUserID, &rec.Cluster, &rec.Prompt,
		&rec.IntervalSec, &rec.MaxRounds, &rec.CompletedRounds, &rec.MaxCostUSD, &rec.SpentCostUSD,
		&rec.StopCondition, &rec.Status, &rec.ExpiresAt, &rec.NextRunAt, &rec.StopReason,
		&rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	rec.ExpiresAt = rec.ExpiresAt.UTC()
	rec.NextRunAt = rec.NextRunAt.UTC()
	rec.CreatedAt = rec.CreatedAt.UTC()
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	return &rec, nil
}

func scanWatchRoundRecord(row interface{ Scan(dest ...any) error }) (*AgentSessionWatchRoundRecord, error) {
	var rec AgentSessionWatchRoundRecord
	var finished sql.NullTime
	if err := row.Scan(
		&rec.WatchID, &rec.RoundNo, &rec.LeaseOwner, &rec.Status, &rec.Summary,
		&rec.SampledAt, &rec.CostUSD, &rec.CreatedAt, &finished,
	); err != nil {
		return nil, wrapDBError(err)
	}
	rec.SampledAt = rec.SampledAt.UTC()
	rec.CreatedAt = rec.CreatedAt.UTC()
	if finished.Valid {
		t := finished.Time.UTC()
		rec.FinishedAt = &t
	}
	return &rec, nil
}

func (r *PostgresAgentWatchRepo) CreateWatch(ctx context.Context, rec *AgentSessionWatchRecord) (*AgentSessionWatchRecord, error) {
	if rec == nil {
		return nil, fmt.Errorf("%w: watch record is required", ErrValidation)
	}
	wid := strings.TrimSpace(rec.WatchID)
	sid := strings.TrimSpace(rec.SessionID)
	uid := strings.TrimSpace(rec.OwnerUserID)
	prompt := strings.TrimSpace(rec.Prompt)
	if wid == "" || sid == "" || uid == "" || prompt == "" {
		return nil, fmt.Errorf("%w: watch_id, session_id, owner_user_id and prompt are required", ErrValidation)
	}
	if len(wid) > 64 || len(sid) > 128 || len(uid) > 128 {
		return nil, fmt.Errorf("%w: identifier exceeds column limit", ErrValidation)
	}
	status := strings.TrimSpace(rec.Status)
	if status == "" {
		status = WatchStatusActive
	}
	now := rec.CreatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	updated := rec.UpdatedAt.UTC()
	if updated.IsZero() {
		updated = now
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	return scanWatchRecord(r.pg.DB().QueryRowContext(qCtx,
		`INSERT INTO agent_session_watches (
			watch_id, session_id, owner_user_id, cluster, prompt,
			interval_sec, max_rounds, completed_rounds, max_cost_usd, spent_cost_usd,
			stop_condition, status, expires_at, next_run_at, stop_reason, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		RETURNING watch_id, session_id, owner_user_id, cluster, prompt,
		          interval_sec, max_rounds, completed_rounds, max_cost_usd, spent_cost_usd,
		          stop_condition, status, expires_at, next_run_at, stop_reason, created_at, updated_at`,
		wid, sid, uid, strings.TrimSpace(rec.Cluster), prompt,
		rec.IntervalSec, rec.MaxRounds, rec.CompletedRounds, rec.MaxCostUSD, rec.SpentCostUSD,
		strings.TrimSpace(rec.StopCondition), status, rec.ExpiresAt.UTC(), rec.NextRunAt.UTC(),
		strings.TrimSpace(rec.StopReason), now, updated,
	))
}

func (r *PostgresAgentWatchRepo) GetWatch(ctx context.Context, watchID string) (*AgentSessionWatchRecord, error) {
	wid := strings.TrimSpace(watchID)
	if wid == "" {
		return nil, fmt.Errorf("%w: watch_id is required", ErrValidation)
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	return scanWatchRecord(r.pg.DB().QueryRowContext(qCtx,
		watchSelectColumns+` FROM agent_session_watches WHERE watch_id = $1`,
		wid,
	))
}

func (r *PostgresAgentWatchRepo) ListWatchesBySession(ctx context.Context, sessionID, ownerUserID string, limit int) ([]AgentSessionWatchRecord, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, fmt.Errorf("%w: session_id is required", ErrValidation)
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var rows *sql.Rows
	var err error
	if uid := strings.TrimSpace(ownerUserID); uid != "" {
		rows, err = r.pg.DB().QueryContext(qCtx,
			watchSelectColumns+` FROM agent_session_watches WHERE session_id = $1 AND owner_user_id = $2 ORDER BY created_at DESC, watch_id DESC LIMIT $3`,
			sid, uid, limit,
		)
	} else {
		rows, err = r.pg.DB().QueryContext(qCtx,
			watchSelectColumns+` FROM agent_session_watches WHERE session_id = $1 ORDER BY created_at DESC, watch_id DESC LIMIT $2`,
			sid, limit,
		)
	}
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentSessionWatchRecord, 0)
	for rows.Next() {
		rec, err := scanWatchRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDBError(err)
	}
	return out, nil
}

func (r *PostgresAgentWatchRepo) ListDueWatches(ctx context.Context, now time.Time, limit int) ([]AgentSessionWatchRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	rows, err := r.pg.DB().QueryContext(qCtx,
		watchSelectColumns+` FROM agent_session_watches WHERE status = $1 AND (next_run_at <= $2 OR expires_at <= $2) ORDER BY next_run_at ASC, watch_id ASC LIMIT $3`,
		WatchStatusActive, now.UTC(), limit,
	)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentSessionWatchRecord, 0)
	for rows.Next() {
		rec, err := scanWatchRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDBError(err)
	}
	return out, nil
}

func (r *PostgresAgentWatchRepo) CountActiveWatchesByOwner(ctx context.Context, ownerUserID string) (int, error) {
	uid := strings.TrimSpace(ownerUserID)
	if uid == "" {
		return 0, fmt.Errorf("%w: owner_user_id is required", ErrValidation)
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return 0, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var count int
	if err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT COUNT(1) FROM agent_session_watches WHERE owner_user_id = $1 AND status = $2`,
		uid, WatchStatusActive,
	).Scan(&count); err != nil {
		return 0, wrapDBError(err)
	}
	return count, nil
}

func (r *PostgresAgentWatchRepo) ClaimWatchRound(ctx context.Context, watchID string, roundNo int, leaseOwner string, scheduledAt, now time.Time) (bool, error) {
	wid := strings.TrimSpace(watchID)
	if wid == "" || roundNo < 1 {
		return false, fmt.Errorf("%w: watch_id and round_no >= 1 are required", ErrValidation)
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return false, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO agent_session_watch_rounds (watch_id, round_no, lease_owner, status, summary, sampled_at, cost_usd, created_at)
		 SELECT watch_id, $2, $3, $4, '', $5, 0, $5 FROM (
		   SELECT watch_id FROM agent_session_watches
		   WHERE watch_id = $1 AND status = 'active' AND next_run_at = $6 AND next_run_at <= $5 AND expires_at > $5
		   FOR UPDATE
		 ) AS due
		 ON CONFLICT (watch_id, round_no) DO UPDATE
		 SET lease_owner = EXCLUDED.lease_owner, sampled_at = EXCLUDED.sampled_at
		 WHERE agent_session_watch_rounds.status = 'running'
		   AND agent_session_watch_rounds.sampled_at <= $7`,
		wid, roundNo, strings.TrimSpace(leaseOwner), WatchRoundRunning, ts, scheduledAt.UTC(), ts.Add(-WatchRoundLeaseTTL),
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, wrapDBError(err)
	}
	return affected == 1, nil
}

// SettleWatchRound 与认领保持相同的加锁顺序。过期属主无法重复结算，取消优先于下一轮调度。
func (r *PostgresAgentWatchRepo) SettleWatchRound(ctx context.Context, result WatchRoundSettlement) error {
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `WITH locked AS (
		SELECT watch_id FROM agent_session_watches WHERE watch_id=$1 FOR UPDATE
	), finished AS (
		UPDATE agent_session_watch_rounds SET status=$4,summary=$5,cost_usd=$6,finished_at=$7
		WHERE watch_id IN (SELECT watch_id FROM locked) AND round_no=$2 AND lease_owner=$3 AND status='running'
		RETURNING watch_id
	)
	UPDATE agent_session_watches SET
		completed_rounds=completed_rounds+$8, spent_cost_usd=spent_cost_usd+$6,
		next_run_at=CASE WHEN status='active' THEN $9 ELSE next_run_at END,
		status=CASE WHEN status='active' THEN $10 ELSE status END,
		stop_reason=CASE WHEN status='active' THEN $11 ELSE stop_reason END,
		updated_at=$7
	WHERE watch_id IN (SELECT watch_id FROM finished)`,
		result.WatchID, result.RoundNo, result.LeaseOwner, result.RoundStatus, result.Summary, result.CostUSD,
		result.FinishedAt.UTC(), result.CompletedDelta(), result.NextRunAt.UTC(), result.NextStatus, result.StopReason)
	if err != nil {
		return wrapDBError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapDBError(err)
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

func (r *PostgresAgentWatchRepo) AdvanceWatchAfterRound(ctx context.Context, watchID string, completedDelta int, costDelta float64, nextRunAt time.Time, nextStatus, stopReason string, updatedAt time.Time) (*AgentSessionWatchRecord, error) {
	wid := strings.TrimSpace(watchID)
	if wid == "" {
		return nil, fmt.Errorf("%w: watch_id is required", ErrValidation)
	}
	status := strings.TrimSpace(nextStatus)
	if status == "" {
		status = WatchStatusActive
	}
	upd := updatedAt.UTC()
	if upd.IsZero() {
		upd = time.Now().UTC()
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	// Only transition status when currently active so a concurrent CancelWatch is never overwritten.
	rec, err := scanWatchRecord(r.pg.DB().QueryRowContext(qCtx,
		`UPDATE agent_session_watches
		 SET completed_rounds = completed_rounds + $1,
		     spent_cost_usd = spent_cost_usd + $2,
		     next_run_at = CASE WHEN status = 'active' THEN $3 ELSE next_run_at END,
		     status = CASE WHEN status = 'active' THEN $4 ELSE status END,
		     stop_reason = CASE WHEN status = 'active' AND $5 <> '' THEN $5 ELSE stop_reason END,
		     updated_at = $6
		 WHERE watch_id = $7
		 RETURNING watch_id, session_id, owner_user_id, cluster, prompt,
		           interval_sec, max_rounds, completed_rounds, max_cost_usd, spent_cost_usd,
		           stop_condition, status, expires_at, next_run_at, stop_reason, created_at, updated_at`,
		completedDelta, costDelta, nextRunAt.UTC(), status, strings.TrimSpace(stopReason), upd, wid,
	))
	if err != nil {
		return nil, err
	}
	return rec, nil
}

func (r *PostgresAgentWatchRepo) CancelWatch(ctx context.Context, watchID, ownerUserID, reason string, now time.Time) (*AgentSessionWatchRecord, error) {
	wid := strings.TrimSpace(watchID)
	uid := strings.TrimSpace(ownerUserID)
	if wid == "" || uid == "" {
		return nil, fmt.Errorf("%w: watch_id and owner_user_id are required", ErrValidation)
	}
	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	rec, err := scanWatchRecord(r.pg.DB().QueryRowContext(qCtx,
		`UPDATE agent_session_watches
		 SET status = CASE WHEN status = 'active' THEN 'cancelled' ELSE status END,
		     stop_reason = CASE WHEN status = 'active' THEN $1 ELSE stop_reason END,
		     updated_at = CASE WHEN status = 'active' THEN $2 ELSE updated_at END
		 WHERE watch_id = $3 AND owner_user_id = $4
		 RETURNING watch_id, session_id, owner_user_id, cluster, prompt,
		           interval_sec, max_rounds, completed_rounds, max_cost_usd, spent_cost_usd,
		           stop_condition, status, expires_at, next_run_at, stop_reason, created_at, updated_at`,
		strings.TrimSpace(reason), ts, wid, uid,
	))
	if err != nil {
		return nil, err
	}
	return rec, nil
}

func (r *PostgresAgentWatchRepo) ListWatchRounds(ctx context.Context, watchID string, limit int) ([]AgentSessionWatchRoundRecord, error) {
	wid := strings.TrimSpace(watchID)
	if wid == "" {
		return nil, fmt.Errorf("%w: watch_id is required", ErrValidation)
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT watch_id, round_no, lease_owner, status, summary, sampled_at, cost_usd, created_at, finished_at
		 FROM agent_session_watch_rounds
		 WHERE watch_id = $1
		 ORDER BY round_no DESC
		 LIMIT $2`,
		wid, limit,
	)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentSessionWatchRoundRecord, 0)
	for rows.Next() {
		rec, err := scanWatchRoundRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDBError(err)
	}
	return out, nil
}
