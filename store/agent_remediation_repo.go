package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func (r *PostgresAgentRepo) RecordRemediationExec(ctx context.Context, entry AgentRemediationExecRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.recordRemediationExecWithExec(qCtx, r.pg.DB(), entry)
}

func (r *PostgresAgentRepo) recordRemediationExecWithExec(ctx context.Context, exec sqlExecutor, entry AgentRemediationExecRecord) error {
	if strings.TrimSpace(entry.OwnerKey) == "" {
		return fmt.Errorf("%w: remediation owner_key is required", ErrValidation)
	}
	execAt := entry.ExecutedAt
	if execAt.IsZero() {
		execAt = time.Now().UTC()
	}
	_, err := exec.ExecContext(ctx,
		`INSERT INTO agent_remediation_exec_log (owner_key, cluster, namespace, executed_at) VALUES ($1, $2, $3, $4)`,
		strings.TrimSpace(entry.OwnerKey), strings.TrimSpace(entry.Cluster), strings.TrimSpace(entry.Namespace), execAt.UTC(),
	)
	return wrapDBError(err)
}

const remediationQuotaLockName = "kubea_remediation_quota"

// TryReserveRemediationQuota 在 PostgreSQL 事务级咨询锁（pg_advisory_xact_lock）下原子校验小时上限与单负载冷却窗并占位自愈执行记录。
func (r *PostgresAgentRepo) TryReserveRemediationQuota(ctx context.Context, ownerKey, cluster, namespace string, maxPerHour int, cooldown time.Duration, now time.Time) (int64, string, error) {
	trimmedOwner := strings.TrimSpace(ownerKey)
	if trimmedOwner == "" {
		return 0, "", fmt.Errorf("%w: remediation owner_key is required", ErrValidation)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return 0, "", wrapDBError(err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(qCtx, `SET LOCAL lock_timeout = '10s'`); err != nil {
		return 0, "", wrapDBError(err)
	}
	if _, err := tx.ExecContext(qCtx, `SELECT pg_advisory_xact_lock($1)`, advisoryLockKey(remediationQuotaLockName)); err != nil {
		return 0, "", wrapDBError(err)
	}

	if maxPerHour > 0 {
		var hourlyCount int
		if err := tx.QueryRowContext(qCtx,
			`SELECT COUNT(1) FROM agent_remediation_exec_log WHERE executed_at >= $1`,
			now.Add(-time.Hour),
		).Scan(&hourlyCount); err != nil {
			return 0, "", wrapDBError(err)
		}
		if hourlyCount >= maxPerHour {
			return 0, "hourly_limit", nil
		}
	}
	if cooldown > 0 {
		var cooldownCount int
		if err := tx.QueryRowContext(qCtx,
			`SELECT COUNT(1) FROM agent_remediation_exec_log WHERE owner_key = $1 AND executed_at >= $2`,
			trimmedOwner, now.Add(-cooldown),
		).Scan(&cooldownCount); err != nil {
			return 0, "", wrapDBError(err)
		}
		if cooldownCount > 0 {
			return 0, "workload_cooldown", nil
		}
	}

	var id int64
	if err := tx.QueryRowContext(qCtx,
		`INSERT INTO agent_remediation_exec_log (owner_key, cluster, namespace, executed_at) VALUES ($1, $2, $3, $4) RETURNING id`,
		trimmedOwner, strings.TrimSpace(cluster), strings.TrimSpace(namespace), now,
	).Scan(&id); err != nil {
		return 0, "", wrapDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return 0, "", err
	}
	return id, "", nil
}

func (r *PostgresAgentRepo) DeleteRemediationExecByID(ctx context.Context, id int64) error {
	if id <= 0 {
		return nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_remediation_exec_log WHERE id = $1`, id)
	return wrapDBError(err)
}

func (r *PostgresAgentRepo) ListRemediationExecSince(ctx context.Context, since time.Time) ([]AgentRemediationExecRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, owner_key, cluster, namespace, executed_at FROM agent_remediation_exec_log WHERE executed_at >= $1 ORDER BY executed_at DESC`,
		since.UTC(),
	)
	if err != nil {
		return []AgentRemediationExecRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentRemediationExecRecord, 0)
	for rows.Next() {
		var rec AgentRemediationExecRecord
		if err := rows.Scan(&rec.ID, &rec.OwnerKey, &rec.Cluster, &rec.Namespace, &rec.ExecutedAt); err != nil {
			return []AgentRemediationExecRecord{}, wrapDBError(err)
		}
		out = append(out, rec)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentRepo) PruneRemediationExecBefore(ctx context.Context, before time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_remediation_exec_log WHERE executed_at < $1`, before.UTC())
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}
