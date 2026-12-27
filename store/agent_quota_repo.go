package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Quota mode / period / currency constants
const (
	AgentQuotaModeCost           = "cost"
	AgentQuotaModeWeightedTokens = "weighted_tokens"
	AgentQuotaModeTurns          = "turns"
	AgentQuotaModeUnlimited      = "unlimited"

	AgentQuotaPeriodTotal     = "total"
	AgentQuotaPeriodDaily     = "daily"
	AgentQuotaPeriodWeekly    = "weekly"
	AgentQuotaPeriodMonthly   = "monthly"
	AgentQuotaPeriodRolling5h = "rolling_5h"

	AgentQuotaCurrencyCNY = "CNY"
	AgentQuotaCurrencyUSD = "USD"

	DefaultQuotaOutputWeight = 4.0
)

// AgentProviderQuotaPoolRecord 供应商级共享总配额池持久化实体
type AgentProviderQuotaPoolRecord struct {
	ProviderID   string  `json:"provider_id"`
	QuotaMode    string  `json:"quota_mode"`
	Currency     string  `json:"currency"`
	QuotaLimit   float64 `json:"quota_limit"`
	Period       string  `json:"period"`
	OutputWeight float64 `json:"output_weight"`
	Enabled      bool    `json:"enabled"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

// AgentProviderShareRecord 供应商面向用户或全员(*)的共享配额规则实体
type AgentProviderShareRecord struct {
	ID           string  `json:"id"`
	ProviderID   string  `json:"provider_id"`
	TargetUserID string  `json:"target_user_id"`
	QuotaMode    string  `json:"quota_mode"`
	Currency     string  `json:"currency"`
	QuotaLimit   float64 `json:"quota_limit"`
	Period       string  `json:"period"`
	OutputWeight float64 `json:"output_weight"`
	Enabled      bool    `json:"enabled"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

// AgentUsageLedgerRecord 步级 LLM 用量与费用账本实体
type AgentUsageLedgerRecord struct {
	Priced           *bool     `json:"priced,omitempty"`
	ID               string    `json:"id"`
	ProviderID       string    `json:"provider_id"`
	ProviderOwnerID  string    `json:"provider_owner_id"`
	CallerUserID     string    `json:"caller_user_id"`
	SessionID        string    `json:"session_id"`
	TurnID           string    `json:"turn_id"`
	TaskID           string    `json:"task_id,omitempty"`
	RoleKind         string    `json:"role_kind"` // main | subagent | investigate | schedule
	ModelID          string    `json:"model_id"`
	InputTokens      int64     `json:"input_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	WeightedTokens   float64   `json:"weighted_tokens"`
	CostAmount       float64   `json:"cost_amount"`
	CostCurrency     string    `json:"cost_currency"`
	StepCount        int       `json:"step_count"`
	CreatedAt        time.Time `json:"created_at"`
}

// AgentUsageAggregate 配额校验与分享分析聚合统计
type AgentUsageAggregate struct {
	CallerUserID     string  `json:"caller_user_id,omitempty"`
	InputTokens      int64   `json:"input_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	WeightedTokens   float64 `json:"weighted_tokens"`
	CostAmount       float64 `json:"cost_amount"`
	CostCurrency     string  `json:"cost_currency,omitempty"`
	CostCNY          float64 `json:"cost_cny,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
	StepCount        int64   `json:"step_count"`
	TurnCount        int64   `json:"turn_count"`
}

// AgentUsageReconcileTarget 步级用量账本需要同步累加的持久化目标。
type AgentUsageReconcileTarget struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// AgentUsageLedgerOutboxRepository 可选扩展契约：单 PostgreSQL 事务内原子写入账本与待对账 outbox 记录。
type AgentUsageLedgerOutboxRepository interface {
	InsertUsageLedgerWithOutboxTx(ctx context.Context, rec *AgentUsageLedgerRecord, targets []AgentUsageReconcileTarget, deltaIn, deltaOut int64, costUSD float64) (bool, error)
}

// AgentQuotaRepository 配额池、用户共享规则与步级用量账本持久化契约
type AgentQuotaRepository interface {
	GetQuotaPool(ctx context.Context, providerID string) (*AgentProviderQuotaPoolRecord, error)
	UpsertQuotaPool(ctx context.Context, pool *AgentProviderQuotaPoolRecord) error
	DeleteQuotaPool(ctx context.Context, providerID string) error

	ListProviderShares(ctx context.Context, providerID string) ([]AgentProviderShareRecord, error)
	ListSharesForUser(ctx context.Context, userID string) ([]AgentProviderShareRecord, error)
	GetProviderShare(ctx context.Context, providerID, targetUserID string) (*AgentProviderShareRecord, error)
	UpsertProviderShare(ctx context.Context, share *AgentProviderShareRecord) error
	DeleteProviderShare(ctx context.Context, providerID, targetUserID string) error
	DeleteSharesByProvider(ctx context.Context, providerID string) error
	ReplaceProviderSharingTx(ctx context.Context, providerID string, pool *AgentProviderQuotaPoolRecord, replaceShares bool, shares []AgentProviderShareRecord) error

	InsertUsageLedgerIdempotent(ctx context.Context, rec *AgentUsageLedgerRecord) (bool, error)
	SumUsage(ctx context.Context, providerID, callerUserID string, since *time.Time) (*AgentUsageAggregate, error)
	SumUsageExcluding(ctx context.Context, providerID, excludeCallerUserID, excludeCallerPrefix string, since *time.Time) (*AgentUsageAggregate, error)
	AggregateUsageByCaller(ctx context.Context, providerID string, since *time.Time) ([]AgentUsageAggregate, error)
	ListUsageLedger(ctx context.Context, providerID, callerUserID string, since *time.Time, limit int) ([]AgentUsageLedgerRecord, error)
}

// PostgresAgentQuotaRepo 基于 PostgreSQL 的 AgentQuotaRepository 实现
type PostgresAgentQuotaRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentQuotaRepo 创建 PostgreSQL 配额与用量账本仓库实例
func NewPostgresAgentQuotaRepo(pg *PostgresStore) *PostgresAgentQuotaRepo {
	return &PostgresAgentQuotaRepo{pg: pg}
}

func normalizeQuotaSpecFields(mode, currency, period string, weight float64) (string, string, string, float64) {
	m := strings.TrimSpace(mode)
	if m == "" {
		m = AgentQuotaModeUnlimited
	}
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if cur != AgentQuotaCurrencyUSD {
		cur = AgentQuotaCurrencyCNY
	}
	per := strings.TrimSpace(period)
	if per == "" {
		per = AgentQuotaPeriodMonthly
	}
	if weight <= 0 {
		weight = DefaultQuotaOutputWeight
	}
	return m, cur, per, weight
}

func (r *PostgresAgentQuotaRepo) GetQuotaPool(ctx context.Context, providerID string) (*AgentProviderQuotaPoolRecord, error) {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return nil, fmt.Errorf("%w: provider_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var rec AgentProviderQuotaPoolRecord
	var createdAt, updatedAt time.Time
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT provider_id, quota_mode, currency, quota_limit, period, output_weight, enabled, created_at, updated_at
		 FROM agent_provider_quota_pools WHERE provider_id = $1`,
		pid,
	).Scan(&rec.ProviderID, &rec.QuotaMode, &rec.Currency, &rec.QuotaLimit, &rec.Period, &rec.OutputWeight, &rec.Enabled, &createdAt, &updatedAt)
	if err != nil {
		return nil, wrapDBError(err)
	}
	rec.CreatedAt = formatRFC3339UTC(createdAt)
	rec.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &rec, nil
}

func (r *PostgresAgentQuotaRepo) UpsertQuotaPool(ctx context.Context, pool *AgentProviderQuotaPoolRecord) error {
	if pool == nil || strings.TrimSpace(pool.ProviderID) == "" {
		return fmt.Errorf("%w: quota pool provider_id is required", ErrValidation)
	}
	pool.ProviderID = strings.TrimSpace(pool.ProviderID)
	pool.QuotaMode, pool.Currency, pool.Period, pool.OutputWeight = normalizeQuotaSpecFields(pool.QuotaMode, pool.Currency, pool.Period, pool.OutputWeight)
	createdAt := parseFlexibleTime(pool.CreatedAt)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(pool.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(pool.UpdatedAt)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO agent_provider_quota_pools (provider_id, quota_mode, currency, quota_limit, period, output_weight, enabled, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (provider_id) DO UPDATE SET quota_mode=EXCLUDED.quota_mode, currency=EXCLUDED.currency, quota_limit=EXCLUDED.quota_limit, period=EXCLUDED.period, output_weight=EXCLUDED.output_weight, enabled=EXCLUDED.enabled, updated_at=EXCLUDED.updated_at`,
		pool.ProviderID, pool.QuotaMode, pool.Currency, pool.QuotaLimit, pool.Period, pool.OutputWeight, pool.Enabled, createdAt, updatedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	pool.CreatedAt = formatRFC3339UTC(createdAt)
	pool.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

func (r *PostgresAgentQuotaRepo) DeleteQuotaPool(ctx context.Context, providerID string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_provider_quota_pools WHERE provider_id = $1`, strings.TrimSpace(providerID))
	return wrapDBError(err)
}

func scanProviderShare(scanner interface{ Scan(dest ...any) error }) (*AgentProviderShareRecord, error) {
	var rec AgentProviderShareRecord
	var createdAt, updatedAt time.Time
	if err := scanner.Scan(&rec.ID, &rec.ProviderID, &rec.TargetUserID, &rec.QuotaMode, &rec.Currency, &rec.QuotaLimit, &rec.Period, &rec.OutputWeight, &rec.Enabled, &createdAt, &updatedAt); err != nil {
		return nil, wrapDBError(err)
	}
	rec.CreatedAt = formatRFC3339UTC(createdAt)
	rec.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &rec, nil
}

const providerShareSelectColumns = `SELECT id, provider_id, target_user_id, quota_mode, currency, quota_limit, period, output_weight, enabled, created_at, updated_at FROM agent_provider_shares`

func (r *PostgresAgentQuotaRepo) ListProviderShares(ctx context.Context, providerID string) ([]AgentProviderShareRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		providerShareSelectColumns+` WHERE provider_id = $1 ORDER BY target_user_id ASC, created_at ASC`,
		strings.TrimSpace(providerID),
	)
	if err != nil {
		return []AgentProviderShareRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentProviderShareRecord, 0)
	for rows.Next() {
		rec, serr := scanProviderShare(rows)
		if serr != nil {
			return []AgentProviderShareRecord{}, serr
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentQuotaRepo) ListSharesForUser(ctx context.Context, userID string) ([]AgentProviderShareRecord, error) {
	uid := strings.TrimSpace(userID)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		providerShareSelectColumns+` WHERE enabled = TRUE AND target_user_id IN ($1, '*') ORDER BY provider_id ASC, target_user_id DESC`,
		uid,
	)
	if err != nil {
		return []AgentProviderShareRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentProviderShareRecord, 0)
	for rows.Next() {
		rec, serr := scanProviderShare(rows)
		if serr != nil {
			return []AgentProviderShareRecord{}, serr
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentQuotaRepo) GetProviderShare(ctx context.Context, providerID, targetUserID string) (*AgentProviderShareRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanProviderShare(r.pg.DB().QueryRowContext(qCtx,
		providerShareSelectColumns+` WHERE provider_id = $1 AND target_user_id = $2`,
		strings.TrimSpace(providerID), strings.TrimSpace(targetUserID),
	))
}

func (r *PostgresAgentQuotaRepo) UpsertProviderShare(ctx context.Context, share *AgentProviderShareRecord) error {
	if share == nil || strings.TrimSpace(share.ProviderID) == "" || strings.TrimSpace(share.TargetUserID) == "" {
		return fmt.Errorf("%w: provider_id and target_user_id are required", ErrValidation)
	}
	if strings.TrimSpace(share.ID) == "" {
		share.ID = "sh-" + uuid.NewString()[:8]
	}
	share.ProviderID = strings.TrimSpace(share.ProviderID)
	share.TargetUserID = strings.TrimSpace(share.TargetUserID)
	share.QuotaMode, share.Currency, share.Period, share.OutputWeight = normalizeQuotaSpecFields(share.QuotaMode, share.Currency, share.Period, share.OutputWeight)
	createdAt := parseFlexibleTime(share.CreatedAt)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(share.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(share.UpdatedAt)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO agent_provider_shares (id, provider_id, target_user_id, quota_mode, currency, quota_limit, period, output_weight, enabled, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		 ON CONFLICT (provider_id, target_user_id) DO UPDATE SET quota_mode=EXCLUDED.quota_mode, currency=EXCLUDED.currency, quota_limit=EXCLUDED.quota_limit, period=EXCLUDED.period, output_weight=EXCLUDED.output_weight, enabled=EXCLUDED.enabled, updated_at=EXCLUDED.updated_at`,
		share.ID, share.ProviderID, share.TargetUserID, share.QuotaMode, share.Currency, share.QuotaLimit, share.Period, share.OutputWeight, share.Enabled, createdAt, updatedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	share.CreatedAt = formatRFC3339UTC(createdAt)
	share.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

func (r *PostgresAgentQuotaRepo) DeleteProviderShare(ctx context.Context, providerID, targetUserID string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM agent_provider_shares WHERE provider_id = $1 AND target_user_id = $2`,
		strings.TrimSpace(providerID), strings.TrimSpace(targetUserID),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentQuotaRepo) DeleteSharesByProvider(ctx context.Context, providerID string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_provider_shares WHERE provider_id = $1`, strings.TrimSpace(providerID))
	return wrapDBError(err)
}

func (r *PostgresAgentQuotaRepo) ReplaceProviderSharingTx(ctx context.Context, providerID string, pool *AgentProviderQuotaPoolRecord, replaceShares bool, shares []AgentProviderShareRecord) error {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return fmt.Errorf("%w: provider_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return wrapDBError(err)
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	if pool != nil {
		pool.ProviderID = pid
		pool.QuotaMode, pool.Currency, pool.Period, pool.OutputWeight = normalizeQuotaSpecFields(pool.QuotaMode, pool.Currency, pool.Period, pool.OutputWeight)
		createdAt := parseFlexibleTime(pool.CreatedAt)
		updatedAt := now
		if strings.TrimSpace(pool.UpdatedAt) != "" {
			updatedAt = parseFlexibleTime(pool.UpdatedAt)
		}
		if _, err := tx.ExecContext(qCtx,
			`INSERT INTO agent_provider_quota_pools (provider_id, quota_mode, currency, quota_limit, period, output_weight, enabled, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			 ON CONFLICT (provider_id) DO UPDATE SET quota_mode=EXCLUDED.quota_mode, currency=EXCLUDED.currency, quota_limit=EXCLUDED.quota_limit, period=EXCLUDED.period, output_weight=EXCLUDED.output_weight, enabled=EXCLUDED.enabled, updated_at=EXCLUDED.updated_at`,
			pool.ProviderID, pool.QuotaMode, pool.Currency, pool.QuotaLimit, pool.Period, pool.OutputWeight, pool.Enabled, createdAt, updatedAt,
		); err != nil {
			return wrapDBError(err)
		}
		pool.CreatedAt = formatRFC3339UTC(createdAt)
		pool.UpdatedAt = formatRFC3339UTC(updatedAt)
	}

	if replaceShares {
		if _, err := tx.ExecContext(qCtx, `DELETE FROM agent_provider_shares WHERE provider_id = $1`, pid); err != nil {
			return wrapDBError(err)
		}
		for i := range shares {
			sh := &shares[i]
			sh.ProviderID = pid
			sh.TargetUserID = strings.TrimSpace(sh.TargetUserID)
			if sh.TargetUserID == "" {
				return fmt.Errorf("%w: provider_id and target_user_id are required", ErrValidation)
			}
			if strings.TrimSpace(sh.ID) == "" {
				sh.ID = "sh-" + uuid.NewString()[:8]
			}
			sh.QuotaMode, sh.Currency, sh.Period, sh.OutputWeight = normalizeQuotaSpecFields(sh.QuotaMode, sh.Currency, sh.Period, sh.OutputWeight)
			createdAt := parseFlexibleTime(sh.CreatedAt)
			updatedAt := now
			if strings.TrimSpace(sh.UpdatedAt) != "" {
				updatedAt = parseFlexibleTime(sh.UpdatedAt)
			}
			if _, err := tx.ExecContext(qCtx,
				`INSERT INTO agent_provider_shares (id, provider_id, target_user_id, quota_mode, currency, quota_limit, period, output_weight, enabled, created_at, updated_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
				 ON CONFLICT (provider_id, target_user_id) DO UPDATE SET quota_mode=EXCLUDED.quota_mode, currency=EXCLUDED.currency, quota_limit=EXCLUDED.quota_limit, period=EXCLUDED.period, output_weight=EXCLUDED.output_weight, enabled=EXCLUDED.enabled, updated_at=EXCLUDED.updated_at`,
				sh.ID, sh.ProviderID, sh.TargetUserID, sh.QuotaMode, sh.Currency, sh.QuotaLimit, sh.Period, sh.OutputWeight, sh.Enabled, createdAt, updatedAt,
			); err != nil {
				return wrapDBError(err)
			}
			sh.CreatedAt = formatRFC3339UTC(createdAt)
			sh.UpdatedAt = formatRFC3339UTC(updatedAt)
		}
	}
	return wrapDBError(tx.Commit())
}

func normalizeUsageLedgerRecord(rec *AgentUsageLedgerRecord) (roleKind, currency string, stepCount int, createdAt time.Time, err error) {
	if rec == nil || strings.TrimSpace(rec.ProviderID) == "" {
		return "", "", 0, time.Time{}, fmt.Errorf("%w: usage ledger provider_id is required", ErrValidation)
	}
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = "ul-" + uuid.NewString()
	}
	roleKind = strings.TrimSpace(rec.RoleKind)
	if roleKind == "" {
		roleKind = "main"
	}
	currency = strings.ToUpper(strings.TrimSpace(rec.CostCurrency))
	if currency == "" {
		currency = AgentQuotaCurrencyCNY
	}
	stepCount = rec.StepCount
	if stepCount <= 0 {
		stepCount = 1
	}
	createdAt = rec.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	} else {
		createdAt = createdAt.UTC()
	}
	return roleKind, currency, stepCount, createdAt, nil
}

const insertUsageLedgerSQL = `INSERT INTO agent_usage_ledger (id, provider_id, provider_owner_id, caller_user_id, session_id, turn_id, task_id, role_kind, model_id, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, weighted_tokens, cost_amount, cost_currency, step_count, created_at, priced)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
		 ON CONFLICT (id) DO NOTHING`

func (r *PostgresAgentQuotaRepo) InsertUsageLedgerIdempotent(ctx context.Context, rec *AgentUsageLedgerRecord) (bool, error) {
	roleKind, currency, stepCount, createdAt, err := normalizeUsageLedgerRecord(rec)
	if err != nil {
		return false, err
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, insertUsageLedgerSQL,
		strings.TrimSpace(rec.ID), strings.TrimSpace(rec.ProviderID), strings.TrimSpace(rec.ProviderOwnerID),
		strings.TrimSpace(rec.CallerUserID), strings.TrimSpace(rec.SessionID), strings.TrimSpace(rec.TurnID),
		strings.TrimSpace(rec.TaskID),
		roleKind, strings.TrimSpace(rec.ModelID),
		rec.InputTokens, rec.CacheReadTokens, rec.CacheWriteTokens, rec.OutputTokens,
		rec.WeightedTokens, rec.CostAmount, currency, stepCount, createdAt, rec.Priced,
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	if rerr != nil {
		return false, rerr
	}
	return n > 0, nil
}

// InsertUsageLedgerWithOutboxTx 在单一 PostgreSQL 事务内原子写入 agent_usage_ledger 与 agent_usage_pending_reconciliations，
// 消除账本提交与对账恢复依据之间的崩溃窗口。若账本 ID 重复则返回 (false, nil) 且不写入 outbox。
func (r *PostgresAgentQuotaRepo) InsertUsageLedgerWithOutboxTx(ctx context.Context, rec *AgentUsageLedgerRecord, targets []AgentUsageReconcileTarget, deltaIn, deltaOut int64, costUSD float64) (bool, error) {
	roleKind, currency, stepCount, createdAt, err := normalizeUsageLedgerRecord(rec)
	if err != nil {
		return false, err
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return false, wrapDBError(err)
	}
	defer tx.Rollback()

	ledID := strings.TrimSpace(rec.ID)
	turnID := strings.TrimSpace(rec.TurnID)
	res, err := tx.ExecContext(qCtx, insertUsageLedgerSQL,
		ledID, strings.TrimSpace(rec.ProviderID), strings.TrimSpace(rec.ProviderOwnerID),
		strings.TrimSpace(rec.CallerUserID), strings.TrimSpace(rec.SessionID), turnID,
		strings.TrimSpace(rec.TaskID),
		roleKind, strings.TrimSpace(rec.ModelID),
		rec.InputTokens, rec.CacheReadTokens, rec.CacheWriteTokens, rec.OutputTokens,
		rec.WeightedTokens, rec.CostAmount, currency, stepCount, createdAt, rec.Priced,
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	if rerr != nil {
		return false, rerr
	}
	if n == 0 {
		return false, nil
	}

	if deltaIn != 0 || deltaOut != 0 || costUSD != 0 {
		seen := make(map[string]struct{}, len(targets))
		for _, tgt := range targets {
			kind := strings.TrimSpace(tgt.Kind)
			tid := strings.TrimSpace(tgt.ID)
			if tid == "" {
				continue
			}
			switch kind {
			case AgentUsageTargetSession, AgentUsageTargetReport, AgentUsageTargetScheduleRun:
			default:
				continue
			}
			key := kind + "\x00" + tid
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			if _, oerr := tx.ExecContext(qCtx,
				`INSERT INTO agent_usage_pending_reconciliations (target_kind, target_id, turn_id, ledger_id, input_tokens, output_tokens, cost_usd, status, attempts, last_error, created_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', 0, '', $8)
				 ON CONFLICT (target_kind, target_id, ledger_id) DO NOTHING`,
				kind, tid, turnID, ledID, deltaIn, deltaOut, costUSD, createdAt,
			); oerr != nil {
				return false, wrapDBError(oerr)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return false, wrapDBError(err)
	}
	return true, nil
}

func (r *PostgresAgentQuotaRepo) SumUsage(ctx context.Context, providerID, callerUserID string, since *time.Time) (*AgentUsageAggregate, error) {
	return r.sumUsageWithClauses(ctx, providerID, callerUserID, "", "", since)
}

func (r *PostgresAgentQuotaRepo) SumUsageExcluding(ctx context.Context, providerID, excludeCallerUserID, excludeCallerPrefix string, since *time.Time) (*AgentUsageAggregate, error) {
	return r.sumUsageWithClauses(ctx, providerID, "", excludeCallerUserID, excludeCallerPrefix, since)
}

func (r *PostgresAgentQuotaRepo) sumUsageWithClauses(ctx context.Context, providerID, callerUserID, excludeCallerUserID, excludeCallerPrefix string, since *time.Time) (*AgentUsageAggregate, error) {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return nil, fmt.Errorf("%w: provider_id is required", ErrValidation)
	}
	clauses := []string{"provider_id = $1"}
	args := []any{pid}
	if uid := strings.TrimSpace(callerUserID); uid != "" {
		args = append(args, uid)
		clauses = append(clauses, fmt.Sprintf("caller_user_id = $%d", len(args)))
	}
	if ex := strings.TrimSpace(excludeCallerUserID); ex != "" {
		args = append(args, ex)
		clauses = append(clauses, fmt.Sprintf("caller_user_id <> $%d", len(args)))
	}
	if pfx := strings.TrimSpace(excludeCallerPrefix); pfx != "" {
		args = append(args, escapeSQLLikePattern(pfx)+"%")
		clauses = append(clauses, fmt.Sprintf(`caller_user_id NOT LIKE $%d ESCAPE '\'`, len(args)))
	}
	if since != nil && !since.IsZero() {
		args = append(args, since.UTC())
		clauses = append(clauses, fmt.Sprintf("created_at >= $%d", len(args)))
	}

	query := `SELECT
		COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(cache_read_tokens), 0),
		COALESCE(SUM(cache_write_tokens), 0),
		COALESCE(SUM(output_tokens), 0),
		COALESCE(SUM(weighted_tokens), 0),
		COALESCE(SUM(cost_amount), 0),
		COALESCE(SUM(CASE WHEN UPPER(cost_currency) = 'USD' THEN cost_amount ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN UPPER(cost_currency) <> 'USD' THEN cost_amount ELSE 0 END), 0),
		COALESCE(SUM(step_count), 0),
		COUNT(DISTINCT CASE WHEN turn_id <> '' THEN turn_id ELSE id END)
	 FROM agent_usage_ledger WHERE ` + strings.Join(clauses, " AND ")

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var agg AgentUsageAggregate
	agg.CallerUserID = strings.TrimSpace(callerUserID)
	err := r.pg.DB().QueryRowContext(qCtx, query, args...).Scan(
		&agg.InputTokens, &agg.CacheReadTokens, &agg.CacheWriteTokens, &agg.OutputTokens,
		&agg.WeightedTokens, &agg.CostAmount, &agg.CostUSD, &agg.CostCNY, &agg.StepCount, &agg.TurnCount,
	)
	if err != nil && err != sql.ErrNoRows {
		return nil, wrapDBError(err)
	}
	return &agg, nil
}

func (r *PostgresAgentQuotaRepo) AggregateUsageByCaller(ctx context.Context, providerID string, since *time.Time) ([]AgentUsageAggregate, error) {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return []AgentUsageAggregate{}, fmt.Errorf("%w: provider_id is required", ErrValidation)
	}
	clauses := []string{"provider_id = $1"}
	args := []any{pid}
	if since != nil && !since.IsZero() {
		args = append(args, since.UTC())
		clauses = append(clauses, fmt.Sprintf("created_at >= $%d", len(args)))
	}
	query := `SELECT
		caller_user_id,
		COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(cache_read_tokens), 0),
		COALESCE(SUM(cache_write_tokens), 0),
		COALESCE(SUM(output_tokens), 0),
		COALESCE(SUM(weighted_tokens), 0),
		COALESCE(SUM(cost_amount), 0),
		COALESCE(MAX(cost_currency), 'CNY'),
		COALESCE(SUM(CASE WHEN UPPER(cost_currency) = 'USD' THEN cost_amount ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN UPPER(cost_currency) <> 'USD' THEN cost_amount ELSE 0 END), 0),
		COALESCE(SUM(step_count), 0),
		COUNT(DISTINCT CASE WHEN turn_id <> '' THEN turn_id ELSE id END)
	 FROM agent_usage_ledger WHERE ` + strings.Join(clauses, " AND ") + ` GROUP BY caller_user_id ORDER BY COALESCE(SUM(cost_amount), 0) DESC, caller_user_id ASC`

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentUsageAggregate{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentUsageAggregate, 0)
	for rows.Next() {
		var agg AgentUsageAggregate
		if serr := rows.Scan(
			&agg.CallerUserID,
			&agg.InputTokens, &agg.CacheReadTokens, &agg.CacheWriteTokens, &agg.OutputTokens,
			&agg.WeightedTokens, &agg.CostAmount, &agg.CostCurrency, &agg.CostUSD, &agg.CostCNY, &agg.StepCount, &agg.TurnCount,
		); serr != nil {
			return []AgentUsageAggregate{}, wrapDBError(serr)
		}
		out = append(out, agg)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentQuotaRepo) ListUsageLedger(ctx context.Context, providerID, callerUserID string, since *time.Time, limit int) ([]AgentUsageLedgerRecord, error) {
	if limit <= 0 {
		limit = 100
	} else if limit > 1000 {
		limit = 1000
	}
	clauses := make([]string, 0, 3)
	args := make([]any, 0, 4)
	if pid := strings.TrimSpace(providerID); pid != "" {
		args = append(args, pid)
		clauses = append(clauses, fmt.Sprintf("provider_id = $%d", len(args)))
	}
	if uid := strings.TrimSpace(callerUserID); uid != "" {
		args = append(args, uid)
		clauses = append(clauses, fmt.Sprintf("caller_user_id = $%d", len(args)))
	}
	if since != nil && !since.IsZero() {
		args = append(args, since.UTC())
		clauses = append(clauses, fmt.Sprintf("created_at >= $%d", len(args)))
	}

	query := `SELECT id, provider_id, provider_owner_id, caller_user_id, session_id, turn_id, task_id, role_kind, model_id, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, weighted_tokens, cost_amount, cost_currency, step_count, created_at FROM agent_usage_ledger`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY created_at DESC, id ASC LIMIT $%d`, len(args))

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentUsageLedgerRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentUsageLedgerRecord, 0)
	for rows.Next() {
		var rec AgentUsageLedgerRecord
		if serr := rows.Scan(
			&rec.ID, &rec.ProviderID, &rec.ProviderOwnerID, &rec.CallerUserID,
			&rec.SessionID, &rec.TurnID, &rec.TaskID, &rec.RoleKind, &rec.ModelID,
			&rec.InputTokens, &rec.CacheReadTokens, &rec.CacheWriteTokens, &rec.OutputTokens,
			&rec.WeightedTokens, &rec.CostAmount, &rec.CostCurrency, &rec.StepCount, &rec.CreatedAt,
		); serr != nil {
			return []AgentUsageLedgerRecord{}, wrapDBError(serr)
		}
		out = append(out, rec)
	}
	return out, wrapDBError(rows.Err())
}

// UpdateSessionSubagent 更新会话绑定的子代理模型、供应商归属及模型显示名
func (r *PostgresAgentRepo) UpdateSessionSubagent(ctx context.Context, id, subProviderID, subProviderName, subModelID, subEffort, providerOwnerID, modelLabel string) error {
	trimmedID := strings.TrimSpace(id)
	if trimmedID == "" {
		return nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_sessions
		 SET subagent_provider_id = $1,
		     subagent_provider_name = $2,
		     subagent_model_id = $3,
		     subagent_effort = $4,
		     provider_owner_id = CASE WHEN $5 <> '' THEN $6 ELSE provider_owner_id END,
		     model_label = CASE WHEN $7 <> '' THEN $8 ELSE model_label END
		 WHERE id = $9`,
		strings.TrimSpace(subProviderID), strings.TrimSpace(subProviderName), strings.TrimSpace(subModelID), strings.TrimSpace(subEffort),
		strings.TrimSpace(providerOwnerID), strings.TrimSpace(providerOwnerID),
		strings.TrimSpace(modelLabel), strings.TrimSpace(modelLabel),
		trimmedID,
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentRepo) CommitSessionBinding(ctx context.Context, id, sdkSessionID, providerID, providerName, modelID, effort string, inTok, outTok int64, cost float64, sub *AgentSessionSubagentBinding) error {
	if sub == nil {
		return r.TouchSessionAfterTurn(ctx, id, sdkSessionID, providerID, providerName, modelID, effort, inTok, outTok, cost)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var subEnabledArg sql.NullBool
	if sub.Enabled != nil {
		subEnabledArg = sql.NullBool{Bool: *sub.Enabled, Valid: true}
	}
	res, err := r.pg.DB().ExecContext(qCtx, `UPDATE agent_sessions
		SET sdk_session_id = COALESCE(NULLIF($1, ''), sdk_session_id),
		    provider_id=$2, provider_name=$3, model_id=$4, effort=$5,
		    total_input_tokens=total_input_tokens+$6, total_output_tokens=total_output_tokens+$7,
		    total_cost_usd=total_cost_usd+$8, updated_at=$9,
		    subagent_provider_id=$10, subagent_provider_name=$11, subagent_model_id=$12, subagent_effort=$13,
		    provider_owner_id=CASE WHEN $14 THEN $15 ELSE COALESCE(NULLIF($15, ''), provider_owner_id) END,
		    model_label=COALESCE(NULLIF($16, ''), model_label),
		    subagent_enabled=COALESCE($17, subagent_enabled)
		WHERE id=$18`,
		sdkSessionID, providerID, providerName, modelID, effort, inTok, outTok, cost, time.Now().UTC(),
		sub.ProviderID, sub.ProviderName, sub.ModelID, sub.Effort,
		sub.ClearMainProviderOwner, sub.MainProviderOwnerID, sub.MainModelLabel, subEnabledArg, id)
	return checkRowsAffected(res, err)
}

// CommitSessionBindingIfOwned 仅当 last_turn_id 为空或等于 expectedTurnID 时原子提交主/子模型绑定与用量。
func (r *PostgresAgentRepo) CommitSessionBindingIfOwned(ctx context.Context, id, sdkSessionID, providerID, providerName, modelID, effort string, inTok, outTok int64, cost float64, sub *AgentSessionSubagentBinding, expectedTurnID string) (bool, error) {
	if sub == nil {
		return r.TouchSessionAfterTurnIfOwned(ctx, id, sdkSessionID, providerID, providerName, modelID, effort, inTok, outTok, cost, expectedTurnID)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var subEnabledArg sql.NullBool
	if sub.Enabled != nil {
		subEnabledArg = sql.NullBool{Bool: *sub.Enabled, Valid: true}
	}
	res, err := r.pg.DB().ExecContext(qCtx, `UPDATE agent_sessions
		SET sdk_session_id = COALESCE(NULLIF($1, ''), sdk_session_id),
		    provider_id=$2, provider_name=$3, model_id=$4, effort=$5,
		    total_input_tokens=total_input_tokens+$6, total_output_tokens=total_output_tokens+$7,
		    total_cost_usd=total_cost_usd+$8, updated_at=$9,
		    subagent_provider_id=$10, subagent_provider_name=$11, subagent_model_id=$12, subagent_effort=$13,
		    provider_owner_id=CASE WHEN $14 THEN $15 ELSE COALESCE(NULLIF($15, ''), provider_owner_id) END,
		    model_label=COALESCE(NULLIF($16, ''), model_label),
		    subagent_enabled=COALESCE($17, subagent_enabled)
		WHERE id=$18 AND (last_turn_id = '' OR last_turn_id = $19)`,
		sdkSessionID, providerID, providerName, modelID, effort, inTok, outTok, cost, time.Now().UTC(),
		sub.ProviderID, sub.ProviderName, sub.ModelID, sub.Effort,
		sub.ClearMainProviderOwner, sub.MainProviderOwnerID, sub.MainModelLabel, subEnabledArg, strings.TrimSpace(id), strings.TrimSpace(expectedTurnID))
	if err != nil {
		return false, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	if rerr != nil {
		return false, rerr
	}
	return n > 0, nil
}
