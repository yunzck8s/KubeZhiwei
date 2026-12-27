package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrReconcileTargetNotFound 表示待对账的目标记录（session / report / schedule_run）尚不存在或已被删除，事务已回滚。
var ErrReconcileTargetNotFound = errors.New("usage reconciliation target not found")

const (
	// AgentUsageTargetSession 会话累计用量对账目标类型
	AgentUsageTargetSession = "session"
	// AgentUsageTargetReport 告警分诊报告用量对账目标类型
	AgentUsageTargetReport = "report"
	// AgentUsageTargetScheduleRun 定时巡检运行记录用量对账目标类型
	AgentUsageTargetScheduleRun = "schedule_run"

	agentUsageFXRateUSDTOCNY = 7.2
)

// AgentUsageReconcilerRepository 可选扩展契约：基于 PostgreSQL 事务执行持久化幂等步级用量对账。
type AgentUsageReconcilerRepository interface {
	ApplyUsageLedgerDeltaTx(ctx context.Context, targetKind, targetID, turnID, ledgerID string, deltaIn, deltaOut int64, deltaCostUSD float64) (bool, error)
	ReconcileUnappliedLedgerForTurn(ctx context.Context, targetKind, targetID, turnID string) (int, error)
}

// AgentUsageOutboxSweeperRepository 可选扩展契约：周期扫描并补齐 pending 状态的用量对账 outbox 记录。
type AgentUsageOutboxSweeperRepository interface {
	SweepPendingUsageReconciliations(ctx context.Context, batchLimit int) (applied, failed int, err error)
}

func convertLedgerCurrencyToUSD(amount float64, currency string) float64 {
	if amount == 0 {
		return 0
	}
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if cur == AgentQuotaCurrencyUSD {
		return amount
	}
	return amount / agentUsageFXRateUSDTOCNY
}

// ApplyUsageLedgerDeltaTx 在单一 PostgreSQL 事务内写入去重键并原子累加目标表用量。
// 返回 applied=true 表示本次确实应用了增量；若 (target_kind, target_id, ledger_id) 已存在或增量为零则返回 (false, nil)。
func (r *PostgresAgentRepo) ApplyUsageLedgerDeltaTx(ctx context.Context, targetKind, targetID, turnID, ledgerID string, deltaIn, deltaOut int64, deltaCostUSD float64) (bool, error) {
	kind := strings.TrimSpace(targetKind)
	tid := strings.TrimSpace(targetID)
	turn := strings.TrimSpace(turnID)
	led := strings.TrimSpace(ledgerID)
	if kind == "" || tid == "" || led == "" {
		return false, fmt.Errorf("%w: target_kind, target_id and ledger_id are required", ErrValidation)
	}
	switch kind {
	case AgentUsageTargetSession, AgentUsageTargetReport, AgentUsageTargetScheduleRun:
	default:
		return false, fmt.Errorf("%w: unsupported usage reconciliation target_kind %q", ErrValidation, kind)
	}
	if deltaIn == 0 && deltaOut == 0 && deltaCostUSD == 0 {
		return false, nil
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return false, wrapDBError(err)
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	insRes, err := tx.ExecContext(qCtx,
		`INSERT INTO agent_usage_reconciliations (target_kind, target_id, turn_id, ledger_id, input_tokens, output_tokens, cost_usd, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 ON CONFLICT (target_kind, target_id, ledger_id) DO NOTHING`,
		kind, tid, turn, led, deltaIn, deltaOut, deltaCostUSD, now,
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	affected, rerr := insRes.RowsAffected()
	if rerr != nil {
		return false, rerr
	}
	if affected == 0 {
		return false, nil
	}

	var (
		updRes sql.Result
		updErr error
	)
	switch kind {
	case AgentUsageTargetSession:
		updRes, updErr = tx.ExecContext(qCtx,
			`UPDATE agent_sessions
			 SET total_input_tokens = total_input_tokens + $1,
			     total_output_tokens = total_output_tokens + $2,
			     total_cost_usd = total_cost_usd + $3,
			     updated_at = $4
			 WHERE id = $5`,
			deltaIn, deltaOut, deltaCostUSD, now, tid,
		)
	case AgentUsageTargetReport:
		updRes, updErr = tx.ExecContext(qCtx,
			`UPDATE agent_alert_reports
			 SET input_tokens = input_tokens + $1,
			     output_tokens = output_tokens + $2,
			     cost_usd = cost_usd + $3
			 WHERE id = $4`,
			deltaIn, deltaOut, deltaCostUSD, tid,
		)
	case AgentUsageTargetScheduleRun:
		updRes, updErr = tx.ExecContext(qCtx,
			`UPDATE agent_schedule_runs
			 SET input_tokens = input_tokens + $1,
			     output_tokens = output_tokens + $2,
			     cost_usd = cost_usd + $3
			 WHERE id = $4`,
			deltaIn, deltaOut, deltaCostUSD, tid,
		)
	}
	if updErr != nil {
		return false, wrapDBError(updErr)
	}
	updAffected, uerr := updRes.RowsAffected()
	if uerr != nil {
		return false, uerr
	}
	if updAffected == 0 {
		// 目标记录不存在时必须回滚整个事务，严禁提前提交去重行导致后续目标创建后永久漏记。
		return false, fmt.Errorf("%w: %s/%s", ErrReconcileTargetNotFound, kind, tid)
	}
	if _, oerr := tx.ExecContext(qCtx,
		`UPDATE agent_usage_pending_reconciliations
		 SET status = 'applied', applied_at = $1, last_error = ''
		 WHERE target_kind = $2 AND target_id = $3 AND ledger_id = $4 AND status = 'pending'`,
		now, kind, tid, led,
	); oerr != nil {
		return false, wrapDBError(oerr)
	}
	if err := tx.Commit(); err != nil {
		return false, wrapDBError(err)
	}
	return true, nil
}

// SweepPendingUsageReconciliations 优先处理重试次数少的记录，避免失效目标占满整批。
func (r *PostgresAgentRepo) SweepPendingUsageReconciliations(ctx context.Context, batchLimit int) (applied, failed int, err error) {
	if batchLimit <= 0 {
		batchLimit = 100
	} else if batchLimit > 500 {
		batchLimit = 500
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	rows, qerr := r.pg.DB().QueryContext(qCtx,
		`SELECT target_kind, target_id, turn_id, ledger_id, input_tokens, output_tokens, cost_usd
		 FROM agent_usage_pending_reconciliations
		 WHERE status = 'pending'
		 ORDER BY attempts ASC, created_at ASC, target_kind ASC, target_id ASC, ledger_id ASC
		 LIMIT $1`,
		batchLimit,
	)
	if qerr != nil {
		cancel()
		return 0, 0, wrapDBError(qerr)
	}
	type pendingRow struct {
		kind     string
		targetID string
		turnID   string
		ledgerID string
		inTok    int64
		outTok   int64
		costUSD  float64
	}
	var batch []pendingRow
	for rows.Next() {
		var pr pendingRow
		if serr := rows.Scan(&pr.kind, &pr.targetID, &pr.turnID, &pr.ledgerID, &pr.inTok, &pr.outTok, &pr.costUSD); serr != nil {
			rows.Close()
			cancel()
			return 0, 0, wrapDBError(serr)
		}
		batch = append(batch, pr)
	}
	rowsErr := rows.Err()
	rows.Close()
	cancel()
	if rowsErr != nil {
		return 0, 0, wrapDBError(rowsErr)
	}

	for _, pr := range batch {
		if ctx.Err() != nil {
			break
		}
		didApply, aerr := r.ApplyUsageLedgerDeltaTx(ctx, pr.kind, pr.targetID, pr.turnID, pr.ledgerID, pr.inTok, pr.outTok, pr.costUSD)
		if aerr != nil {
			failed++
			errMsg := aerr.Error()
			if len(errMsg) > 512 {
				errMsg = errMsg[:512]
			}
			uCtx, uCancel := r.pg.WithTimeout(ctx)
			_, updateErr := r.pg.DB().ExecContext(uCtx,
				`UPDATE agent_usage_pending_reconciliations
				 SET attempts = attempts + 1, last_error = $1
				 WHERE target_kind = $2 AND target_id = $3 AND ledger_id = $4 AND status = 'pending'`,
				errMsg, pr.kind, pr.targetID, pr.ledgerID,
			)
			uCancel()
			if updateErr != nil {
				return applied, failed, wrapDBError(updateErr)
			}
			continue
		}
		if didApply {
			applied++
			continue
		}
		// 若去重键已存在但 outbox 仍为 pending，补标 applied 避免重复扫描空转。
		uCtx, uCancel := r.pg.WithTimeout(ctx)
		_, updateErr := r.pg.DB().ExecContext(uCtx,
			`UPDATE agent_usage_pending_reconciliations
			 SET status = 'applied', applied_at = $1, last_error = ''
			 WHERE target_kind = $2 AND target_id = $3 AND ledger_id = $4 AND status = 'pending'`,
			time.Now().UTC(), pr.kind, pr.targetID, pr.ledgerID,
		)
		uCancel()
		if updateErr != nil {
			return applied, failed, wrapDBError(updateErr)
		}
	}
	return applied, failed, nil
}

// ReconcileUnappliedLedgerForTurn 从 agent_usage_ledger 回放指定 turn_id 的全部账本记录到目标汇总表（用于重启恢复）。
// 返回本次新应用的账本条数。
func (r *PostgresAgentRepo) ReconcileUnappliedLedgerForTurn(ctx context.Context, targetKind, targetID, turnID string) (int, error) {
	turn := strings.TrimSpace(turnID)
	if turn == "" {
		return 0, fmt.Errorf("%w: turn_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, cost_amount, cost_currency
		 FROM agent_usage_ledger
		 WHERE turn_id = $1
		 ORDER BY created_at ASC, id ASC`,
		turn,
	)
	if err != nil {
		cancel()
		return 0, wrapDBError(err)
	}
	type ledgerDelta struct {
		id       string
		deltaIn  int64
		deltaOut int64
		costUSD  float64
	}
	var items []ledgerDelta
	for rows.Next() {
		var (
			id, currency                               string
			inTok, cacheRead, cacheWrite, outTok int64
			costAmt                                    float64
		)
		if serr := rows.Scan(&id, &inTok, &cacheRead, &cacheWrite, &outTok, &costAmt, &currency); serr != nil {
			rows.Close()
			cancel()
			return 0, wrapDBError(serr)
		}
		items = append(items, ledgerDelta{
			id:       id,
			deltaIn:  inTok + cacheRead + cacheWrite,
			deltaOut: outTok,
			costUSD:  convertLedgerCurrencyToUSD(costAmt, currency),
		})
	}
	rowsErr := rows.Err()
	rows.Close()
	cancel()
	if rowsErr != nil {
		return 0, wrapDBError(rowsErr)
	}

	appliedCount := 0
	for _, it := range items {
		applied, aerr := r.ApplyUsageLedgerDeltaTx(ctx, targetKind, targetID, turn, it.id, it.deltaIn, it.deltaOut, it.costUSD)
		if aerr != nil {
			return appliedCount, aerr
		}
		if applied {
			appliedCount++
		}
	}
	return appliedCount, nil
}
