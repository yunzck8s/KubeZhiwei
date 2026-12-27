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

func (r *PostgresAgentRepo) ListSchedules(ctx context.Context) ([]AgentScheduleRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, name, description, builtin, enabled, cron_expr, timezone, prompt, provider_id, model_id, effort, generate_html_report, notify_mode, wecom_targets_json, allow_wecom_tool, max_turns, timeout_minutes, created_at, updated_at
		 FROM agent_schedules ORDER BY builtin DESC, created_at ASC, id ASC`,
	)
	if err != nil {
		return []AgentScheduleRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentScheduleRecord, 0)
	for rows.Next() {
		s, serr := scanSchedule(rows)
		if serr != nil {
			return []AgentScheduleRecord{}, serr
		}
		out = append(out, *s)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentRepo) GetSchedule(ctx context.Context, id string) (*AgentScheduleRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanSchedule(r.pg.DB().QueryRowContext(qCtx,
		`SELECT id, name, description, builtin, enabled, cron_expr, timezone, prompt, provider_id, model_id, effort, generate_html_report, notify_mode, wecom_targets_json, allow_wecom_tool, max_turns, timeout_minutes, created_at, updated_at
		 FROM agent_schedules WHERE id = $1`,
		strings.TrimSpace(id),
	))
}

func scanSchedule(row interface{ Scan(dest ...any) error }) (*AgentScheduleRecord, error) {
	var s AgentScheduleRecord
	var targetsJSON string
	var createdAt, updatedAt time.Time
	if err := row.Scan(
		&s.ID, &s.Name, &s.Description, &s.Builtin, &s.Enabled, &s.Cron, &s.Timezone, &s.Prompt,
		&s.ProviderID, &s.ModelID, &s.Effort, &s.GenerateHTMLReport, &s.NotifyMode, &targetsJSON,
		&s.AllowWeComTool, &s.MaxTurns, &s.TimeoutMinutes, &createdAt, &updatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	s.WeComTargets = []string{}
	if strings.TrimSpace(targetsJSON) != "" {
		_ = json.Unmarshal([]byte(targetsJSON), &s.WeComTargets)
		if s.WeComTargets == nil {
			s.WeComTargets = []string{}
		}
	}
	s.CreatedAt = formatRFC3339UTC(createdAt)
	s.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &s, nil
}

func (r *PostgresAgentRepo) UpsertSchedule(ctx context.Context, s *AgentScheduleRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertScheduleWithExec(qCtx, r.pg.DB(), s)
}

func (r *PostgresAgentRepo) upsertScheduleWithExec(ctx context.Context, exec sqlExecutor, s *AgentScheduleRecord) error {
	if s == nil || strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.Cron) == "" {
		return fmt.Errorf("%w: schedule name and cron are required", ErrValidation)
	}
	if strings.TrimSpace(s.ID) == "" {
		s.ID = "sched-" + uuid.NewString()[:8]
	}
	if strings.TrimSpace(s.Timezone) == "" {
		s.Timezone = "Asia/Shanghai"
	}
	if strings.TrimSpace(s.NotifyMode) == "" {
		s.NotifyMode = "auto_report"
	}
	if s.MaxTurns <= 0 {
		s.MaxTurns = 16
	}
	if s.TimeoutMinutes <= 0 {
		s.TimeoutMinutes = 10
	}
	s.WeComTargets = nonNilStrings(s.WeComTargets)
	targetsRaw, _ := json.Marshal(s.WeComTargets)
	createdAt := parseFlexibleTime(s.CreatedAt)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(s.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(s.UpdatedAt)
	}

	_, err := exec.ExecContext(ctx,
		`INSERT INTO agent_schedules (id, name, description, builtin, enabled, cron_expr, timezone, prompt, provider_id, model_id, effort, generate_html_report, notify_mode, wecom_targets_json, allow_wecom_tool, max_turns, timeout_minutes, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
		 ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, enabled=EXCLUDED.enabled, cron_expr=EXCLUDED.cron_expr, timezone=EXCLUDED.timezone, prompt=EXCLUDED.prompt, provider_id=EXCLUDED.provider_id, model_id=EXCLUDED.model_id, effort=EXCLUDED.effort, generate_html_report=EXCLUDED.generate_html_report, notify_mode=EXCLUDED.notify_mode, wecom_targets_json=EXCLUDED.wecom_targets_json, allow_wecom_tool=EXCLUDED.allow_wecom_tool, max_turns=EXCLUDED.max_turns, timeout_minutes=EXCLUDED.timeout_minutes, updated_at=EXCLUDED.updated_at`,
		s.ID, strings.TrimSpace(s.Name), s.Description, s.Builtin, s.Enabled, s.Cron, s.Timezone, s.Prompt,
		s.ProviderID, s.ModelID, s.Effort, s.GenerateHTMLReport, s.NotifyMode, string(targetsRaw),
		s.AllowWeComTool, s.MaxTurns, s.TimeoutMinutes, createdAt, updatedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	s.CreatedAt = formatRFC3339UTC(createdAt)
	s.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

func (r *PostgresAgentRepo) SetScheduleEnabled(ctx context.Context, id string, enabled bool) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_schedules SET enabled=$1, updated_at=$2 WHERE id=$3`,
		enabled, time.Now().UTC(), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentRepo) DeleteSchedule(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var builtin bool
	if err := r.pg.DB().QueryRowContext(qCtx, `SELECT builtin FROM agent_schedules WHERE id = $1`, strings.TrimSpace(id)).Scan(&builtin); err != nil {
		return wrapDBError(err)
	}
	if builtin {
		return fmt.Errorf("%w: cannot delete builtin schedule %s", ErrBuiltinImmutable, id)
	}
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_schedules WHERE id = $1 AND builtin = FALSE`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

const scheduleRunSelectColumns = `SELECT id, schedule_id, schedule_name, trigger_type, status, health_level, session_id, report_file, report_object_key, report_html, has_html_report, summary_markdown, wecom_status, wecom_detail, provider_name, model_id, input_tokens, output_tokens, cost_usd, error_text, owner_pod, heartbeat_at, started_at, finished_at, duration_ms FROM agent_schedule_runs`

const scheduleRunSummaryColumnList = `id, schedule_id, schedule_name, trigger_type, status, health_level, session_id, report_file, report_object_key, has_html_report, summary_markdown, wecom_status, wecom_detail, provider_name, model_id, input_tokens, output_tokens, cost_usd, error_text, owner_pod, heartbeat_at, started_at, finished_at, duration_ms`

const scheduleRunSummaryColumns = `SELECT ` + scheduleRunSummaryColumnList + ` FROM agent_schedule_runs`

func scanScheduleRun(row interface{ Scan(dest ...any) error }) (*AgentScheduleRunRecord, error) {
	var run AgentScheduleRunRecord
	var hb, finished sql.NullTime
	if err := row.Scan(
		&run.ID, &run.ScheduleID, &run.ScheduleName, &run.Trigger, &run.Status, &run.HealthLevel,
		&run.SessionID, &run.ReportFile, &run.ReportObjectKey, &run.ReportHTML, &run.HasHTMLReport,
		&run.SummaryMarkdown, &run.WeComStatus, &run.WeComDetail, &run.ProviderName, &run.ModelID,
		&run.InputTokens, &run.OutputTokens, &run.CostUSD, &run.Error, &run.OwnerPod, &hb,
		&run.StartedAt, &finished, &run.DurationMs,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if hb.Valid {
		t := hb.Time.UTC()
		run.HeartbeatAt = &t
	}
	if finished.Valid {
		t := finished.Time.UTC()
		run.FinishedAt = &t
	}
	return &run, nil
}

func scanScheduleRunSummary(row interface{ Scan(dest ...any) error }) (*AgentScheduleRunRecord, error) {
	var run AgentScheduleRunRecord
	var hb, finished sql.NullTime
	if err := row.Scan(
		&run.ID, &run.ScheduleID, &run.ScheduleName, &run.Trigger, &run.Status, &run.HealthLevel,
		&run.SessionID, &run.ReportFile, &run.ReportObjectKey, &run.HasHTMLReport,
		&run.SummaryMarkdown, &run.WeComStatus, &run.WeComDetail, &run.ProviderName, &run.ModelID,
		&run.InputTokens, &run.OutputTokens, &run.CostUSD, &run.Error, &run.OwnerPod, &hb,
		&run.StartedAt, &finished, &run.DurationMs,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if hb.Valid {
		t := hb.Time.UTC()
		run.HeartbeatAt = &t
	}
	if finished.Valid {
		t := finished.Time.UTC()
		run.FinishedAt = &t
	}
	return &run, nil
}

func normalizeScheduleRunDefaults(run *AgentScheduleRunRecord) {
	if strings.TrimSpace(run.ID) == "" {
		run.ID = "sr-" + uuid.NewString()[:8]
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	if strings.TrimSpace(run.HealthLevel) == "" {
		run.HealthLevel = "unknown"
	}
	if strings.TrimSpace(run.WeComStatus) == "" {
		run.WeComStatus = "skipped"
	}
}

func insertScheduleRunWithExec(ctx context.Context, exec sqlExecutor, run *AgentScheduleRunRecord) error {
	normalizeScheduleRunDefaults(run)
	_, err := exec.ExecContext(ctx,
		`INSERT INTO agent_schedule_runs (id, schedule_id, schedule_name, trigger_type, status, health_level, session_id, report_file, report_object_key, report_html, has_html_report, summary_markdown, wecom_status, wecom_detail, provider_name, model_id, input_tokens, output_tokens, cost_usd, error_text, owner_pod, heartbeat_at, started_at, finished_at, duration_ms)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)`,
		run.ID, run.ScheduleID, run.ScheduleName, run.Trigger, run.Status, run.HealthLevel,
		run.SessionID, run.ReportFile, run.ReportObjectKey, run.ReportHTML, run.HasHTMLReport,
		run.SummaryMarkdown, run.WeComStatus, run.WeComDetail, run.ProviderName, run.ModelID,
		run.InputTokens, run.OutputTokens, run.CostUSD, run.Error, run.OwnerPod, run.HeartbeatAt,
		run.StartedAt.UTC(), run.FinishedAt, run.DurationMs,
	)
	return wrapDBError(err)
}

func (r *PostgresAgentRepo) upsertScheduleRunWithExec(ctx context.Context, exec sqlExecutor, run *AgentScheduleRunRecord) error {
	if run == nil || strings.TrimSpace(run.ScheduleID) == "" {
		return fmt.Errorf("%w: schedule_id is required", ErrValidation)
	}
	normalizeScheduleRunDefaults(run)
	_, err := exec.ExecContext(ctx,
		`INSERT INTO agent_schedule_runs (id, schedule_id, schedule_name, trigger_type, status, health_level, session_id, report_file, report_object_key, report_html, has_html_report, summary_markdown, wecom_status, wecom_detail, provider_name, model_id, input_tokens, output_tokens, cost_usd, error_text, owner_pod, heartbeat_at, started_at, finished_at, duration_ms)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)
		 ON CONFLICT (id) DO UPDATE SET status=EXCLUDED.status, health_level=EXCLUDED.health_level, session_id=EXCLUDED.session_id, report_file=EXCLUDED.report_file, report_object_key=EXCLUDED.report_object_key, report_html=EXCLUDED.report_html, has_html_report=EXCLUDED.has_html_report, summary_markdown=EXCLUDED.summary_markdown, wecom_status=EXCLUDED.wecom_status, wecom_detail=EXCLUDED.wecom_detail, provider_name=EXCLUDED.provider_name, model_id=EXCLUDED.model_id, input_tokens=EXCLUDED.input_tokens, output_tokens=EXCLUDED.output_tokens, cost_usd=EXCLUDED.cost_usd, error_text=EXCLUDED.error_text, owner_pod=EXCLUDED.owner_pod, heartbeat_at=EXCLUDED.heartbeat_at, finished_at=EXCLUDED.finished_at, duration_ms=EXCLUDED.duration_ms`,
		run.ID, run.ScheduleID, run.ScheduleName, run.Trigger, run.Status, run.HealthLevel,
		run.SessionID, run.ReportFile, run.ReportObjectKey, run.ReportHTML, run.HasHTMLReport,
		run.SummaryMarkdown, run.WeComStatus, run.WeComDetail, run.ProviderName, run.ModelID,
		run.InputTokens, run.OutputTokens, run.CostUSD, run.Error, run.OwnerPod, run.HeartbeatAt,
		run.StartedAt.UTC(), run.FinishedAt, run.DurationMs,
	)
	return wrapDBError(err)
}

func (r *PostgresAgentRepo) CreateScheduleRun(ctx context.Context, run *AgentScheduleRunRecord) error {
	if run == nil || strings.TrimSpace(run.ScheduleID) == "" {
		return fmt.Errorf("%w: schedule_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return insertScheduleRunWithExec(qCtx, r.pg.DB(), run)
}

// CreateScheduleRunIfIdle 在锁住目标任务行的事务内校验无活跃 running 实例后原子插入运行记录（配合部分唯一索引 uniq_srun_active_sched 拦截并发重入）。
func (r *PostgresAgentRepo) CreateScheduleRunIfIdle(ctx context.Context, rec *AgentScheduleRunRecord) error {
	if rec == nil || strings.TrimSpace(rec.ScheduleID) == "" {
		return fmt.Errorf("%w: schedule_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	schedID := strings.TrimSpace(rec.ScheduleID)
	var lockedID string
	if err := tx.QueryRowContext(qCtx, `SELECT id FROM agent_schedules WHERE id = $1 FOR UPDATE`, schedID).Scan(&lockedID); err != nil {
		return wrapDBError(err)
	}
	var running int
	if err := tx.QueryRowContext(qCtx, `SELECT COUNT(1) FROM agent_schedule_runs WHERE schedule_id = $1 AND status = 'running'`, schedID).Scan(&running); err != nil {
		return wrapDBError(err)
	}
	if running > 0 {
		return fmt.Errorf("%w: schedule %s already has a running execution", ErrConflict, schedID)
	}
	if err := insertScheduleRunWithExec(qCtx, tx, rec); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *PostgresAgentRepo) UpdateScheduleRun(ctx context.Context, run *AgentScheduleRunRecord) error {
	if run == nil || strings.TrimSpace(run.ID) == "" {
		return fmt.Errorf("%w: schedule run id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_schedule_runs
		 SET status=$1, health_level=$2, session_id=$3, report_file=$4, report_object_key=$5, report_html=$6, has_html_report=$7, summary_markdown=$8, wecom_status=$9, wecom_detail=$10, provider_name=$11, model_id=$12, input_tokens=$13, output_tokens=$14, cost_usd=$15, error_text=$16, owner_pod=$17, heartbeat_at=$18, finished_at=$19, duration_ms=$20
		 WHERE id=$21 AND (status <> 'canceled' OR $1='canceled')`,
		run.Status, run.HealthLevel, run.SessionID, run.ReportFile, run.ReportObjectKey, run.ReportHTML,
		run.HasHTMLReport, run.SummaryMarkdown, run.WeComStatus, run.WeComDetail, run.ProviderName,
		run.ModelID, run.InputTokens, run.OutputTokens, run.CostUSD, run.Error, run.OwnerPod,
		run.HeartbeatAt, run.FinishedAt, run.DurationMs, run.ID,
	)
	return checkRowsAffected(res, err)
}

// UpdateScheduleRunPreservingUsage 更新定时巡检运行记录状态与报告等字段，但保留已由账本事务原子累加的 input_tokens/output_tokens/cost_usd。
func (r *PostgresAgentRepo) UpdateScheduleRunPreservingUsage(ctx context.Context, run *AgentScheduleRunRecord) error {
	if run == nil || strings.TrimSpace(run.ID) == "" {
		return fmt.Errorf("%w: schedule run id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_schedule_runs
		 SET status=$1, health_level=$2, session_id=$3, report_file=$4, report_object_key=$5, report_html=$6, has_html_report=$7, summary_markdown=$8, wecom_status=$9, wecom_detail=$10, provider_name=$11, model_id=$12, error_text=$13, owner_pod=$14, heartbeat_at=$15, finished_at=$16, duration_ms=$17
		 WHERE id=$18 AND (status <> 'canceled' OR $1='canceled')`,
		run.Status, run.HealthLevel, run.SessionID, run.ReportFile, run.ReportObjectKey, run.ReportHTML,
		run.HasHTMLReport, run.SummaryMarkdown, run.WeComStatus, run.WeComDetail, run.ProviderName,
		run.ModelID, run.Error, run.OwnerPod, run.HeartbeatAt, run.FinishedAt, run.DurationMs, strings.TrimSpace(run.ID),
	)
	return checkRowsAffected(res, err)
}

// CancelRunningSchedule 仅更新仍在运行的记录，保留取消期间已到账的用量和报告。
func (r *PostgresAgentRepo) CancelRunningSchedule(ctx context.Context, id string, at time.Time, reason string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_schedule_runs
		 SET status='canceled', error_text=$1, finished_at=$2,
		     duration_ms=GREATEST(0, FLOOR(EXTRACT(EPOCH FROM ($2::timestamptz - started_at))*1000)::bigint)
		 WHERE id=$3 AND status='running'`, reason, at.UTC(), id)
	if err != nil {
		return wrapDBError(err)
	}
	return nil
}

func (r *PostgresAgentRepo) UpdateScheduleRunHeartbeat(ctx context.Context, id, ownerPod string, at time.Time) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_schedule_runs SET owner_pod=$1, heartbeat_at=$2 WHERE id=$3`,
		strings.TrimSpace(ownerPod), at.UTC(), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentRepo) GetScheduleRun(ctx context.Context, id string) (*AgentScheduleRunRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanScheduleRun(r.pg.DB().QueryRowContext(qCtx, scheduleRunSelectColumns+` WHERE id = $1`, strings.TrimSpace(id)))
}

func (r *PostgresAgentRepo) ListScheduleRuns(ctx context.Context, scheduleID, status string, limit int) ([]AgentScheduleRunRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	clauses := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if sid := strings.TrimSpace(scheduleID); sid != "" {
		args = append(args, sid)
		clauses = append(clauses, fmt.Sprintf(`schedule_id = $%d`, len(args)))
	}
	if st := strings.TrimSpace(status); st != "" {
		args = append(args, st)
		clauses = append(clauses, fmt.Sprintf(`status = $%d`, len(args)))
	}
	query := scheduleRunSummaryColumns
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	query += ` ORDER BY started_at DESC, id ASC`
	if limit > 0 {
		args = append(args, limit)
		query += fmt.Sprintf(` LIMIT $%d`, len(args))
	}

	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentScheduleRunRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentScheduleRunRecord, 0)
	for rows.Next() {
		run, serr := scanScheduleRunSummary(rows)
		if serr != nil {
			return []AgentScheduleRunRecord{}, serr
		}
		out = append(out, *run)
	}
	return out, wrapDBError(rows.Err())
}

// LatestRunBySchedule 按任务分组返回最近一次运行摘要（基于 DISTINCT ON + idx_srun_sched_start，省略 report_html）。
func (r *PostgresAgentRepo) LatestRunBySchedule(ctx context.Context) ([]AgentScheduleRunRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT DISTINCT ON (schedule_id) `+scheduleRunSummaryColumnList+` FROM agent_schedule_runs ORDER BY schedule_id, started_at DESC`,
	)
	if err != nil {
		return []AgentScheduleRunRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentScheduleRunRecord, 0)
	for rows.Next() {
		run, serr := scanScheduleRunSummary(rows)
		if serr != nil {
			return []AgentScheduleRunRecord{}, serr
		}
		out = append(out, *run)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentRepo) ReclaimStaleScheduleRuns(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if strings.TrimSpace(errMsg) == "" {
		errMsg = "执行节点心跳超时（定时巡检中断）"
	}
	now := time.Now().UTC()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_schedule_runs
		 SET status='failed', error_text=$1, finished_at=$2
		 WHERE status='running' AND ((heartbeat_at IS NOT NULL AND heartbeat_at < $3) OR (heartbeat_at IS NULL AND started_at < $4))`,
		errMsg, now, staleBefore.UTC(), staleBefore.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

func (r *PostgresAgentRepo) PruneScheduleRunsKeep(ctx context.Context, maxKeep int) (int64, error) {
	if maxKeep <= 0 {
		return 0, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM agent_schedule_runs
		 WHERE id NOT IN (SELECT id FROM agent_schedule_runs ORDER BY started_at DESC, id ASC LIMIT $1)`,
		maxKeep,
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}
