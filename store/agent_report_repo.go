package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const reportSelectColumns = `SELECT id, fingerprint, starts_at, alertname, severity, cluster, namespace, labels_json, annotations_json, status, report_md, session_id, provider_name, model, effort, input_tokens, output_tokens, cost_usd, error_text, occurrences, last_occur_at, resolved_at, follow_ups_json, remediation_actions_json, owner_pod, heartbeat_at, created_at, finished_at FROM agent_alert_reports`

const reportSummarySelectColumns = `SELECT id, fingerprint, starts_at, alertname, severity, cluster, namespace, labels_json, annotations_json, status, session_id, provider_name, model, effort, input_tokens, output_tokens, cost_usd, error_text, occurrences, last_occur_at, resolved_at, jsonb_array_length(COALESCE(NULLIF(follow_ups_json,'')::jsonb, '[]'::jsonb)) AS follow_up_count, remediation_actions_json, owner_pod, heartbeat_at, created_at, finished_at FROM agent_alert_reports`

const executingRemediationJSONClause = `COALESCE(NULLIF(remediation_actions_json,'')::jsonb, '[]'::jsonb) @> '[{"status":"executing"}]'::jsonb`

func populateReportJSONFields(rep *AgentAlertReportRecord, labelsJSON, annJSON, followJSON, remedJSON string, hasFollowJSON bool) {
	rep.Labels = make(map[string]string)
	if strings.TrimSpace(labelsJSON) != "" {
		_ = json.Unmarshal([]byte(labelsJSON), &rep.Labels)
		if rep.Labels == nil {
			rep.Labels = make(map[string]string)
		}
	}
	rep.Annotations = make(map[string]string)
	if strings.TrimSpace(annJSON) != "" {
		_ = json.Unmarshal([]byte(annJSON), &rep.Annotations)
		if rep.Annotations == nil {
			rep.Annotations = make(map[string]string)
		}
	}
	rep.FollowUps = []AgentFollowUp{}
	if hasFollowJSON && strings.TrimSpace(followJSON) != "" {
		_ = json.Unmarshal([]byte(followJSON), &rep.FollowUps)
		if rep.FollowUps == nil {
			rep.FollowUps = []AgentFollowUp{}
		}
		rep.FollowUpCount = len(rep.FollowUps)
	}
	if strings.TrimSpace(remedJSON) == "" {
		rep.RemediationActions = json.RawMessage("[]")
	} else {
		rep.RemediationActions = json.RawMessage(remedJSON)
	}
}

func scanAgentReport(row interface{ Scan(dest ...any) error }) (*AgentAlertReportRecord, error) {
	var rep AgentAlertReportRecord
	var labelsJSON, annJSON, followJSON, remedJSON string
	var hb, finished sql.NullTime
	if err := row.Scan(
		&rep.ID, &rep.Fingerprint, &rep.StartsAt, &rep.AlertName, &rep.Severity, &rep.Cluster, &rep.Namespace,
		&labelsJSON, &annJSON, &rep.Status, &rep.ReportMD, &rep.SessionID, &rep.ProviderName, &rep.Model, &rep.Effort,
		&rep.InputTokens, &rep.OutputTokens, &rep.CostUSD, &rep.Error, &rep.Occurrences, &rep.LastOccurAt, &rep.ResolvedAt,
		&followJSON, &remedJSON, &rep.OwnerPod, &hb, &rep.CreatedAt, &finished,
	); err != nil {
		return nil, wrapDBError(err)
	}
	populateReportJSONFields(&rep, labelsJSON, annJSON, followJSON, remedJSON, true)
	if hb.Valid {
		t := hb.Time.UTC()
		rep.HeartbeatAt = &t
	}
	if finished.Valid {
		t := finished.Time.UTC()
		rep.FinishedAt = &t
	}
	return &rep, nil
}

func scanAgentReportSummary(row interface{ Scan(dest ...any) error }) (*AgentAlertReportRecord, error) {
	var rep AgentAlertReportRecord
	var labelsJSON, annJSON, remedJSON string
	var hb, finished sql.NullTime
	if err := row.Scan(
		&rep.ID, &rep.Fingerprint, &rep.StartsAt, &rep.AlertName, &rep.Severity, &rep.Cluster, &rep.Namespace,
		&labelsJSON, &annJSON, &rep.Status, &rep.SessionID, &rep.ProviderName, &rep.Model, &rep.Effort,
		&rep.InputTokens, &rep.OutputTokens, &rep.CostUSD, &rep.Error, &rep.Occurrences, &rep.LastOccurAt, &rep.ResolvedAt,
		&rep.FollowUpCount, &remedJSON, &rep.OwnerPod, &hb, &rep.CreatedAt, &finished,
	); err != nil {
		return nil, wrapDBError(err)
	}
	populateReportJSONFields(&rep, labelsJSON, annJSON, "", remedJSON, false)
	if hb.Valid {
		t := hb.Time.UTC()
		rep.HeartbeatAt = &t
	}
	if finished.Valid {
		t := finished.Time.UTC()
		rep.FinishedAt = &t
	}
	return &rep, nil
}

func (r *PostgresAgentRepo) ListReports(ctx context.Context, cluster, namespace string, limit int) ([]AgentAlertReportRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	clauses := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if c := strings.TrimSpace(cluster); c != "" {
		args = append(args, c)
		clauses = append(clauses, fmt.Sprintf(`cluster = $%d`, len(args)))
	}
	if ns := strings.TrimSpace(namespace); ns != "" {
		args = append(args, ns)
		clauses = append(clauses, fmt.Sprintf(`namespace = $%d`, len(args)))
	}
	query := reportSelectColumns
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	query += ` ORDER BY created_at DESC, id ASC`
	if limit > 0 {
		args = append(args, limit)
		query += fmt.Sprintf(` LIMIT $%d`, len(args))
	}

	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentAlertReportRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentAlertReportRecord, 0)
	for rows.Next() {
		rep, serr := scanAgentReport(rows)
		if serr != nil {
			return []AgentAlertReportRecord{}, serr
		}
		out = append(out, *rep)
	}
	return out, wrapDBError(rows.Err())
}

// ListReportSummaries 查询告警分诊报告摘要列表（剥离 report_md 与 follow_ups_json 全文，仅返回 follow_up_count）。
func (r *PostgresAgentRepo) ListReportSummaries(ctx context.Context, filter ReportSummaryFilter) ([]AgentAlertReportRecord, error) {
	clauses := make([]string, 0, 4)
	args := make([]any, 0, 4)
	if st := strings.TrimSpace(filter.Status); st != "" {
		args = append(args, st)
		clauses = append(clauses, fmt.Sprintf(`status = $%d`, len(args)))
	}
	if c := strings.TrimSpace(filter.Cluster); c != "" {
		args = append(args, c)
		if filter.IncludeEmptyCluster {
			clauses = append(clauses, fmt.Sprintf(`(%s = $%d OR %s = '')`, pgTrimSQL(`cluster`), len(args), pgTrimSQL(`cluster`)))
		} else {
			clauses = append(clauses, fmt.Sprintf(`%s = $%d`, pgTrimSQL(`cluster`), len(args)))
		}
	} else if filter.RestrictClusters {
		clean := cleanNonEmptyStrings(filter.AllowedClusters)
		if len(clean) == 0 && !filter.IncludeEmptyCluster {
			return []AgentAlertReportRecord{}, nil
		}
		if len(clean) > 0 {
			placeholders := make([]string, len(clean))
			for i, ac := range clean {
				args = append(args, ac)
				placeholders[i] = fmt.Sprintf(`$%d`, len(args))
			}
			inClause := pgTrimSQL(`cluster`) + ` IN (` + strings.Join(placeholders, `,`) + `)`
			if filter.IncludeEmptyCluster {
				clauses = append(clauses, `(`+inClause+` OR `+pgTrimSQL(`cluster`)+` = '')`)
			} else {
				clauses = append(clauses, inClause)
			}
		} else {
			clauses = append(clauses, pgTrimSQL(`cluster`)+` = ''`)
		}
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if ns := strings.TrimSpace(filter.Namespace); ns != "" {
		args = append(args, ns)
		clauses = append(clauses, fmt.Sprintf(`namespace = $%d`, len(args)))
	}
	if filter.OnlyExecutingRemediation {
		clauses = append(clauses, executingRemediationJSONClause)
	}

	query := reportSummarySelectColumns
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	query += ` ORDER BY created_at DESC, id ASC`
	if filter.Limit > 0 {
		args = append(args, filter.Limit)
		query += fmt.Sprintf(` LIMIT $%d`, len(args))
	}

	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentAlertReportRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentAlertReportRecord, 0)
	for rows.Next() {
		rep, serr := scanAgentReportSummary(rows)
		if serr != nil {
			return []AgentAlertReportRecord{}, serr
		}
		out = append(out, *rep)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentRepo) GetReport(ctx context.Context, id string) (*AgentAlertReportRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanAgentReport(r.pg.DB().QueryRowContext(qCtx, reportSelectColumns+` WHERE id = $1`, strings.TrimSpace(id)))
}

func (r *PostgresAgentRepo) GetReportByKey(ctx context.Context, fingerprint, startsAt string) (*AgentAlertReportRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanAgentReport(r.pg.DB().QueryRowContext(qCtx,
		reportSelectColumns+` WHERE fingerprint = $1 AND starts_at = $2`,
		strings.TrimSpace(fingerprint), strings.TrimSpace(startsAt),
	))
}

// GetLatestReportByAlertName 按 alertname 查询最新一条分诊报告。
func (r *PostgresAgentRepo) GetLatestReportByAlertName(ctx context.Context, alertname string) (*AgentAlertReportRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanAgentReport(r.pg.DB().QueryRowContext(qCtx,
		reportSelectColumns+` WHERE alertname = $1 ORDER BY created_at DESC LIMIT 1`,
		strings.TrimSpace(alertname),
	))
}

// GetReportBySessionID 按 session_id 精确查询关联分诊报告。
func (r *PostgresAgentRepo) GetReportBySessionID(ctx context.Context, sessionID string) (*AgentAlertReportRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanAgentReport(r.pg.DB().QueryRowContext(qCtx,
		reportSelectColumns+` WHERE session_id = $1 ORDER BY created_at DESC LIMIT 1`,
		strings.TrimSpace(sessionID),
	))
}

// IncrementReportOccurrence 原子累加同名告警发生次数并更新最近触发时间。
func (r *PostgresAgentRepo) IncrementReportOccurrence(ctx context.Context, id, lastOccurAt string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_alert_reports SET occurrences = occurrences + 1, last_occur_at = $1 WHERE id = $2`,
		strings.TrimSpace(lastOccurAt), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func marshalAlertReportJSONFields(rep *AgentAlertReportRecord) (labelsRaw, annRaw, followRaw []byte, remedStr string) {
	if rep.Labels == nil {
		rep.Labels = make(map[string]string)
	}
	if rep.Annotations == nil {
		rep.Annotations = make(map[string]string)
	}
	if rep.FollowUps == nil {
		rep.FollowUps = []AgentFollowUp{}
	}
	labelsRaw, _ = json.Marshal(rep.Labels)
	annRaw, _ = json.Marshal(rep.Annotations)
	followRaw, _ = json.Marshal(rep.FollowUps)
	remedStr = strings.TrimSpace(string(rep.RemediationActions))
	if remedStr == "" {
		remedStr = "[]"
	}
	return labelsRaw, annRaw, followRaw, remedStr
}

func (r *PostgresAgentRepo) UpsertReport(ctx context.Context, rep *AgentAlertReportRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertReportWithExec(qCtx, r.pg.DB(), rep)
}

func (r *PostgresAgentRepo) upsertReportWithExec(ctx context.Context, exec sqlExecutor, rep *AgentAlertReportRecord) error {
	if rep == nil || strings.TrimSpace(rep.Fingerprint) == "" {
		return fmt.Errorf("%w: report fingerprint is required", ErrValidation)
	}
	if strings.TrimSpace(rep.ID) == "" {
		rep.ID = "ar-" + uuid.NewString()[:8]
	}
	if rep.CreatedAt.IsZero() {
		rep.CreatedAt = time.Now().UTC()
	}
	if rep.Occurrences <= 0 {
		rep.Occurrences = 1
	}
	rep.Cluster = strings.TrimSpace(rep.Cluster)
	rep.Namespace = strings.TrimSpace(rep.Namespace)
	labelsRaw, annRaw, followRaw, remedStr := marshalAlertReportJSONFields(rep)

	// agent_alert_reports 同时具备 PRIMARY KEY(id) 与 UNIQUE(fingerprint, starts_at)，
	// 显式按 (fingerprint, starts_at) 冲突更新并 RETURNING id，保证并发写入收口到同一主行 ID。
	err := exec.QueryRowContext(ctx,
		`INSERT INTO agent_alert_reports (id, fingerprint, starts_at, alertname, severity, cluster, namespace, labels_json, annotations_json, status, report_md, session_id, provider_name, model, effort, input_tokens, output_tokens, cost_usd, error_text, occurrences, last_occur_at, resolved_at, follow_ups_json, remediation_actions_json, owner_pod, heartbeat_at, created_at, finished_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28)
		 ON CONFLICT (fingerprint, starts_at) DO UPDATE SET alertname=EXCLUDED.alertname, severity=EXCLUDED.severity, cluster=EXCLUDED.cluster, namespace=EXCLUDED.namespace, labels_json=EXCLUDED.labels_json, annotations_json=EXCLUDED.annotations_json, status=EXCLUDED.status, report_md=EXCLUDED.report_md, session_id=EXCLUDED.session_id, provider_name=EXCLUDED.provider_name, model=EXCLUDED.model, effort=EXCLUDED.effort, input_tokens=EXCLUDED.input_tokens, output_tokens=EXCLUDED.output_tokens, cost_usd=EXCLUDED.cost_usd, error_text=EXCLUDED.error_text, occurrences=EXCLUDED.occurrences, last_occur_at=EXCLUDED.last_occur_at, resolved_at=EXCLUDED.resolved_at, follow_ups_json=EXCLUDED.follow_ups_json, remediation_actions_json=EXCLUDED.remediation_actions_json, owner_pod=EXCLUDED.owner_pod, heartbeat_at=EXCLUDED.heartbeat_at, finished_at=EXCLUDED.finished_at
		 RETURNING id`,
		rep.ID, rep.Fingerprint, rep.StartsAt, rep.AlertName, rep.Severity, rep.Cluster, rep.Namespace,
		string(labelsRaw), string(annRaw), rep.Status, rep.ReportMD, rep.SessionID, rep.ProviderName, rep.Model, rep.Effort,
		rep.InputTokens, rep.OutputTokens, rep.CostUSD, rep.Error, rep.Occurrences, rep.LastOccurAt, rep.ResolvedAt,
		string(followRaw), remedStr, rep.OwnerPod, rep.HeartbeatAt, rep.CreatedAt.UTC(), rep.FinishedAt,
	).Scan(&rep.ID)
	return wrapDBError(err)
}

// UpdateReportTx 在单事务 FOR UPDATE 行锁下读取、修改并回写分诊报告，防止跨副本并发覆写自愈动作与跟进记录。
func (r *PostgresAgentRepo) UpdateReportTx(ctx context.Context, reportID string, fn func(*AgentAlertReportRecord) error) (*AgentAlertReportRecord, error) {
	trimmedID := strings.TrimSpace(reportID)
	if trimmedID == "" || fn == nil {
		return nil, fmt.Errorf("%w: report id and callback are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rec, err := scanAgentReport(tx.QueryRowContext(qCtx, reportSelectColumns+` WHERE id = $1 FOR UPDATE`, trimmedID))
	if err != nil {
		return nil, err
	}
	if err := fn(rec); err != nil {
		return nil, err
	}
	rec.Cluster = strings.TrimSpace(rec.Cluster)
	rec.Namespace = strings.TrimSpace(rec.Namespace)
	labelsRaw, annRaw, followRaw, remedStr := marshalAlertReportJSONFields(rec)
	if _, err := tx.ExecContext(qCtx,
		`UPDATE agent_alert_reports
		 SET alertname=$1, severity=$2, cluster=$3, namespace=$4, labels_json=$5, annotations_json=$6, status=$7, report_md=$8, session_id=$9, provider_name=$10, model=$11, effort=$12, input_tokens=$13, output_tokens=$14, cost_usd=$15, error_text=$16, occurrences=$17, last_occur_at=$18, resolved_at=$19, follow_ups_json=$20, remediation_actions_json=$21, owner_pod=$22, heartbeat_at=$23, finished_at=$24
		 WHERE id=$25`,
		rec.AlertName, rec.Severity, rec.Cluster, rec.Namespace,
		string(labelsRaw), string(annRaw), rec.Status, rec.ReportMD, rec.SessionID, rec.ProviderName, rec.Model, rec.Effort,
		rec.InputTokens, rec.OutputTokens, rec.CostUSD, rec.Error, rec.Occurrences, rec.LastOccurAt, rec.ResolvedAt,
		string(followRaw), remedStr, rec.OwnerPod, rec.HeartbeatAt, rec.FinishedAt, trimmedID,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return rec, nil
}

func (r *PostgresAgentRepo) UpdateReportHeartbeat(ctx context.Context, id, ownerPod string, at time.Time) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_alert_reports SET owner_pod=$1, heartbeat_at=$2 WHERE id=$3`,
		strings.TrimSpace(ownerPod), at.UTC(), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

// UpdateReportPreservingUsage 更新分诊报告状态与正文等元信息，但保留已由账本事务原子累加的 input_tokens/output_tokens/cost_usd。
func (r *PostgresAgentRepo) UpdateReportPreservingUsage(ctx context.Context, rep *AgentAlertReportRecord) error {
	if rep == nil || strings.TrimSpace(rep.ID) == "" {
		return fmt.Errorf("%w: report id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_alert_reports
		 SET status=$1, report_md=$2, session_id=CASE WHEN $3 <> '' THEN $3 ELSE session_id END,
		     provider_name=CASE WHEN $4 <> '' THEN $4 ELSE provider_name END,
		     model=CASE WHEN $5 <> '' THEN $5 ELSE model END,
		     effort=CASE WHEN $6 <> '' THEN $6 ELSE effort END,
		     error_text=$7, finished_at=$8
		 WHERE id=$9`,
		rep.Status, rep.ReportMD, rep.SessionID, rep.ProviderName, rep.Model, rep.Effort, rep.Error, rep.FinishedAt, strings.TrimSpace(rep.ID),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentRepo) ReclaimStaleRunningReports(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if strings.TrimSpace(errMsg) == "" {
		errMsg = "执行节点心跳超时（分诊中断）"
	}
	now := time.Now().UTC()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_alert_reports
		 SET status='failed', error_text=$1, finished_at=$2
		 WHERE status='running' AND ((heartbeat_at IS NOT NULL AND heartbeat_at < $3) OR (heartbeat_at IS NULL AND created_at < $4))`,
		errMsg, now, staleBefore.UTC(), staleBefore.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

func (r *PostgresAgentRepo) DeleteReport(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_alert_reports WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentRepo) DeleteReports(ctx context.Context, ids []string) (int64, error) {
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		if t := strings.TrimSpace(id); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return 0, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	placeholders := make([]string, len(clean))
	args := make([]any, len(clean))
	for i, id := range clean {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_alert_reports WHERE id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

// DeleteReportsByStatusSQL 按状态在数据库侧直接删除分诊报告（始终跳过 running 及含 executing 自愈动作的报告）。
func (r *PostgresAgentRepo) DeleteReportsByStatusSQL(ctx context.Context, status string) (int64, error) {
	trimmed := strings.TrimSpace(status)
	if trimmed == "running" {
		return 0, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var (
		res sql.Result
		err error
	)
	if trimmed != "" {
		res, err = r.pg.DB().ExecContext(qCtx,
			`DELETE FROM agent_alert_reports WHERE status = $1 AND status <> 'running' AND NOT (`+executingRemediationJSONClause+`)`,
			trimmed,
		)
	} else {
		res, err = r.pg.DB().ExecContext(qCtx,
			`DELETE FROM agent_alert_reports WHERE status <> 'running' AND NOT (`+executingRemediationJSONClause+`)`,
		)
	}
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

// SweepExpiredReportsSQL 在数据库侧清理 finished_at 早于 cutoff 的终态报告（跳过 running 及含 executing 自愈动作的报告）。
func (r *PostgresAgentRepo) SweepExpiredReportsSQL(ctx context.Context, cutoff time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM agent_alert_reports WHERE status <> 'running' AND finished_at IS NOT NULL AND finished_at < $1 AND NOT (`+executingRemediationJSONClause+`)`,
		cutoff.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}
