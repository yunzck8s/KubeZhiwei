package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// MarketStackInstance 应用市场多组件 Stack 部署实例记录（对应 market_stack_instances 表）
type MarketStackInstance struct {
	ID             string          `json:"id"`
	Cluster        string          `json:"cluster"`
	Namespace      string          `json:"namespace"`
	InstanceName   string          `json:"instance_name"`
	AppID          string          `json:"app_id"`
	ChartVersionID string          `json:"chart_version_id"`
	ChartVersion   string          `json:"chart_version"`
	Params         json.RawMessage `json:"params"`
	Status         string          `json:"status"` // installing | deployed | upgrading | rolling_back | failed | uninstalling | uninstalled
	CurrentStep    string          `json:"current_step,omitempty"`
	LastTaskID     string          `json:"last_task_id,omitempty"`
	LastError      string          `json:"last_error,omitempty"`
	CreatedBy      string          `json:"created_by"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// MarketStackStepRun 应用市场 Stack 实例单步执行记录（对应 market_stack_step_runs 表）
type MarketStackStepRun struct {
	ID              string          `json:"id"`
	InstanceID      string          `json:"instance_id"`
	TaskID          string          `json:"task_id,omitempty"`
	StepID          string          `json:"step_id"`
	StepOrder       int             `json:"step_order"`
	StepType        string          `json:"step_type"` // helm | kustomize | manifests
	TargetNamespace string          `json:"target_namespace,omitempty"`
	ReleaseName     string          `json:"release_name,omitempty"`
	Revision        int             `json:"revision"`
	Status          string          `json:"status"` // pending | running | succeeded | failed | skipped
	AppliedObjects  json.RawMessage `json:"applied_objects"`
	LogText         string          `json:"log_text,omitempty"`
	ErrorText       string          `json:"error_text,omitempty"`
	StartedAt       *time.Time      `json:"started_at,omitempty"`
	FinishedAt      *time.Time      `json:"finished_at,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

const (
	colsStackInstances = `id, cluster, namespace, instance_name, app_id, chart_version_id, chart_version, params_json, status, current_step, last_task_id, last_error, created_by, created_at, updated_at`
	colsStackStepRuns  = `id, instance_id, task_id, step_id, step_order, step_type, target_namespace, release_name, revision, status, applied_objects_json, log_text, error_text, started_at, finished_at, created_at, updated_at`
)

func defaultJSONArray(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage(`[]`)
	}
	return json.RawMessage(trimmed)
}

// TouchUploadBundleHeartbeat 续期处于 parsing 状态的离线包解析心跳并记录持有 Pod
func (r *PostgresMarketRepo) TouchUploadBundleHeartbeat(ctx context.Context, id, ownerPod string) error {
	trimmedID := strings.TrimSpace(id)
	if trimmedID == "" {
		return fmt.Errorf("%w: upload bundle id is required", ErrValidation)
	}
	pod := strings.TrimSpace(ownerPod)
	now := time.Now().UTC()
	return r.execMarket(ctx, true,
		`UPDATE market_upload_bundles SET owner_pod = CASE WHEN $1 <> '' THEN $1 ELSE owner_pod END, heartbeat_at = $2, updated_at = $2 WHERE id = $3 AND status = 'parsing' AND (owner_pod = '' OR $1 = '' OR owner_pod = $1)`,
		pod, now, trimmedID,
	)
}

// ReclaimStaleUploadBundles 事务回收心跳超时的 parsing 离线包任务并级联标记关联 assembling 会话为 failed
func (r *PostgresMarketRepo) ReclaimStaleUploadBundles(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	msg := defaultString(errMsg, "离线包解析心跳超时，已被回收标记为失败")
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return 0, wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(qCtx,
		`UPDATE market_upload_bundles
		 SET status = 'failed', error_text = $2, completed_at = now(), updated_at = now()
		 WHERE status = 'parsing' AND COALESCE(heartbeat_at, updated_at, created_at) < $1
		 RETURNING id`,
		staleBefore.UTC(), msg,
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	bundleIDs, err := scanStringIDs(rows)
	if err != nil {
		return 0, err
	}
	if len(bundleIDs) > 0 {
		inClause, idArgs := buildStringInPlaceholders(2, bundleIDs)
		args := append([]any{msg}, idArgs...)
		if _, err := tx.ExecContext(qCtx,
			`UPDATE market_upload_sessions
			 SET status = 'failed', error_text = $1, updated_at = now()
			 WHERE bundle_id IN (`+inClause+`) AND status = 'assembling'`,
			args...,
		); err != nil {
			return 0, wrapDBError(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, wrapDBError(err)
	}
	return int64(len(bundleIDs)), nil
}

// UpdateUploadBundleProgressIfOwned 在持锁 Pod 仍匹配且处于 parsing 状态时原子更新解析阶段、进度与心跳
func (r *PostgresMarketRepo) UpdateUploadBundleProgressIfOwned(ctx context.Context, id, ownerPod, stage string, pct int) (bool, error) {
	trimmedID := strings.TrimSpace(id)
	if trimmedID == "" {
		return false, fmt.Errorf("%w: upload bundle id is required", ErrValidation)
	}
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	pod := strings.TrimSpace(ownerPod)
	now := time.Now().UTC()
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE market_upload_bundles
		 SET owner_pod = CASE WHEN $2 <> '' THEN $2 ELSE owner_pod END,
		     parse_stage = $3, progress_pct = $4, heartbeat_at = $5, updated_at = $5
		 WHERE id = $1 AND status = 'parsing' AND (owner_pod = '' OR $2 = '' OR owner_pod = $2)`,
		trimmedID, pod, strings.TrimSpace(stage), pct, now,
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	return n > 0, wrapDBError(rerr)
}

// CompleteUploadBundleIfOwned 在持锁 Pod 仍匹配且处于 parsing 状态时原子将离线包标记为 parsed
func (r *PostgresMarketRepo) CompleteUploadBundleIfOwned(ctx context.Context, b *MarketUploadBundle, ownerPod string) (bool, error) {
	if b == nil || strings.TrimSpace(b.ID) == "" || strings.TrimSpace(b.FileName) == "" {
		return false, fmt.Errorf("%w: upload bundle id and file_name are required", ErrValidation)
	}
	now := time.Now().UTC()
	b.Status = "parsed"
	b.UpdatedAt = now
	if b.CompletedAt == nil {
		b.CompletedAt = &now
	}
	b.Manifest = defaultJSONObject(b.Manifest)
	pod := strings.TrimSpace(ownerPod)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE market_upload_bundles
		 SET file_name = $3, file_size = $4, sha256 = $5, object_key = $6,
		     status = 'parsed', parse_stage = $7, progress_pct = $8,
		     owner_pod = CASE WHEN $2 <> '' THEN $2 ELSE owner_pod END,
		     heartbeat_at = $9, manifest_json = $10, error_text = $11,
		     updated_at = $9, completed_at = $12
		 WHERE id = $1 AND status = 'parsing' AND (owner_pod = '' OR $2 = '' OR owner_pod = $2)`,
		strings.TrimSpace(b.ID), pod, strings.TrimSpace(b.FileName), b.FileSize,
		strings.TrimSpace(b.SHA256), strings.TrimSpace(b.ObjectKey),
		strings.TrimSpace(b.ParseStage), b.ProgressPct, now,
		string(b.Manifest), b.ErrorText, b.CompletedAt,
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	return n > 0, wrapDBError(rerr)
}

// ReclaimStaleReleaseTasks 事务回收心跳超时发布任务，并同步标记关联 Stack 实例与运行中步骤为 failed
func (r *PostgresMarketRepo) ReclaimStaleReleaseTasks(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	msg := defaultString(errMsg, "发布任务心跳超时，已被回收标记为失败")
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return 0, wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(qCtx,
		`UPDATE market_release_tasks
		 SET status = 'failed', error_text = $2, finished_at = now(), updated_at = now()
		 WHERE status IN ('pending', 'queued', 'running') AND COALESCE(heartbeat_at, updated_at, created_at) < $1
		 RETURNING id`,
		staleBefore.UTC(), msg,
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	taskIDs, err := scanStringIDs(rows)
	if err != nil {
		return 0, err
	}
	if len(taskIDs) > 0 {
		inClause, idArgs := buildStringInPlaceholders(2, taskIDs)
		args := append([]any{msg}, idArgs...)
		if _, err := tx.ExecContext(qCtx,
			`UPDATE market_stack_instances
			 SET status = 'failed', last_error = $1, updated_at = now()
			 WHERE last_task_id IN (`+inClause+`) AND status IN ('installing', 'upgrading')`,
			args...,
		); err != nil {
			return 0, wrapDBError(err)
		}
		if _, err := tx.ExecContext(qCtx,
			`UPDATE market_stack_step_runs
			 SET status = 'failed', error_text = $1, finished_at = now(), updated_at = now()
			 WHERE task_id IN (`+inClause+`) AND status = 'running'`,
			args...,
		); err != nil {
			return 0, wrapDBError(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, wrapDBError(err)
	}
	return int64(len(taskIDs)), nil
}

// ReclaimStaleUninstallingStacks 回收长时间卡在 uninstalling 状态的 Stack 实例并标记为 failed
func (r *PostgresMarketRepo) ReclaimStaleUninstallingStacks(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	msg := defaultString(errMsg, "Stack 卸载超时，已被回收标记为失败")
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE market_stack_instances
		 SET status = 'failed', last_error = $2, updated_at = now()
		 WHERE status = 'uninstalling' AND updated_at < $1`,
		staleBefore.UTC(), msg,
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	return n, wrapDBError(rerr)
}

func scanStringIDs(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrapDBError(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDBError(err)
	}
	return ids, nil
}

func buildStringInPlaceholders(startIdx int, values []string) (string, []any) {
	placeholders := make([]string, 0, len(values))
	args := make([]any, 0, len(values))
	for i, v := range values {
		placeholders = append(placeholders, fmt.Sprintf("$%d", startIdx+i))
		args = append(args, v)
	}
	return strings.Join(placeholders, ","), args
}

func scanStackInstance(s rowScanner) (*MarketStackInstance, error) {
	var inst MarketStackInstance
	var paramsRaw string
	if err := s.Scan(
		&inst.ID, &inst.Cluster, &inst.Namespace, &inst.InstanceName, &inst.AppID,
		&inst.ChartVersionID, &inst.ChartVersion, &paramsRaw, &inst.Status,
		&inst.CurrentStep, &inst.LastTaskID, &inst.LastError, &inst.CreatedBy,
		&inst.CreatedAt, &inst.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	inst.Params = defaultJSONObject(json.RawMessage(paramsRaw))
	return &inst, nil
}

// ListStackInstances 按可选集群、命名空间与 appID 过滤列出 Stack 实例
func (r *PostgresMarketRepo) ListStackInstances(ctx context.Context, cluster, namespace, appID string) ([]MarketStackInstance, error) {
	var where []string
	var args []any
	appendWhereEq(&where, &args, "cluster", cluster)
	appendWhereEq(&where, &args, "namespace", namespace)
	appendWhereEq(&where, &args, "app_id", appID)
	query := "SELECT " + colsStackInstances + " FROM market_stack_instances"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	return queryMarketList(ctx, r, query+" ORDER BY updated_at DESC, id ASC", args, scanStackInstance)
}

// GetStackInstance 按主键 ID 查询 Stack 实例
func (r *PostgresMarketRepo) GetStackInstance(ctx context.Context, id string) (*MarketStackInstance, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsStackInstances+" FROM market_stack_instances WHERE id = $1", []any{strings.TrimSpace(id)}, scanStackInstance)
}

// GetStackInstanceByKey 按 (cluster, namespace, instance_name) 唯一键查询 Stack 实例
func (r *PostgresMarketRepo) GetStackInstanceByKey(ctx context.Context, cluster, namespace, instanceName string) (*MarketStackInstance, error) {
	return queryMarketOne(
		ctx, r,
		"SELECT "+colsStackInstances+" FROM market_stack_instances WHERE cluster = $1 AND namespace = $2 AND instance_name = $3",
		[]any{strings.TrimSpace(cluster), strings.TrimSpace(namespace), strings.TrimSpace(instanceName)},
		scanStackInstance,
	)
}

// UpsertStackInstance 创建或更新 Stack 实例（按 cluster/namespace/instance_name 幂等合并并回填 ID）
func (r *PostgresMarketRepo) UpsertStackInstance(ctx context.Context, inst *MarketStackInstance) error {
	if inst == nil || strings.TrimSpace(inst.Cluster) == "" || strings.TrimSpace(inst.Namespace) == "" || strings.TrimSpace(inst.InstanceName) == "" || strings.TrimSpace(inst.AppID) == "" {
		return fmt.Errorf("%w: cluster, namespace, instance_name and app_id are required", ErrValidation)
	}
	initMarketIDAndTimes(&inst.ID, "msi", &inst.CreatedAt, &inst.UpdatedAt)
	inst.Status = defaultString(inst.Status, "installing")
	inst.Params = defaultJSONObject(inst.Params)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	err := r.pg.DB().QueryRowContext(qCtx,
		`INSERT INTO market_stack_instances (`+colsStackInstances+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		 ON CONFLICT (cluster, namespace, instance_name) DO UPDATE SET app_id=EXCLUDED.app_id, chart_version_id=EXCLUDED.chart_version_id, chart_version=EXCLUDED.chart_version, params_json=EXCLUDED.params_json, status=EXCLUDED.status, current_step=EXCLUDED.current_step, last_task_id=EXCLUDED.last_task_id, last_error=EXCLUDED.last_error, updated_at=EXCLUDED.updated_at RETURNING id`,
		inst.ID, strings.TrimSpace(inst.Cluster), strings.TrimSpace(inst.Namespace), strings.TrimSpace(inst.InstanceName),
		strings.TrimSpace(inst.AppID), strings.TrimSpace(inst.ChartVersionID), strings.TrimSpace(inst.ChartVersion),
		string(inst.Params), inst.Status, strings.TrimSpace(inst.CurrentStep), strings.TrimSpace(inst.LastTaskID),
		inst.LastError, strings.TrimSpace(inst.CreatedBy), inst.CreatedAt.UTC(), inst.UpdatedAt.UTC(),
	).Scan(&inst.ID)
	return wrapDBError(err)
}

// DeleteStackInstance 删除指定 Stack 实例（级联清理步骤执行记录）
func (r *PostgresMarketRepo) DeleteStackInstance(ctx context.Context, id string) error {
	return r.deleteByID(ctx, "market_stack_instances", id)
}

func scanStackStepRun(s rowScanner) (*MarketStackStepRun, error) {
	var step MarketStackStepRun
	var appliedRaw string
	var started, finished sql.NullTime
	if err := s.Scan(
		&step.ID, &step.InstanceID, &step.TaskID, &step.StepID, &step.StepOrder, &step.StepType,
		&step.TargetNamespace, &step.ReleaseName, &step.Revision, &step.Status, &appliedRaw,
		&step.LogText, &step.ErrorText, &started, &finished, &step.CreatedAt, &step.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	step.AppliedObjects = defaultJSONArray(json.RawMessage(appliedRaw))
	step.StartedAt = nullTimePtr(started)
	step.FinishedAt = nullTimePtr(finished)
	return &step, nil
}

// ListStackStepRuns 列出指定 Stack 实例下的全部步骤执行记录（按 step_order 升序）
func (r *PostgresMarketRepo) ListStackStepRuns(ctx context.Context, instanceID string) ([]MarketStackStepRun, error) {
	return queryMarketList(
		ctx, r,
		"SELECT "+colsStackStepRuns+" FROM market_stack_step_runs WHERE instance_id = $1 ORDER BY step_order ASC, id ASC",
		[]any{strings.TrimSpace(instanceID)},
		scanStackStepRun,
	)
}

// UpsertStackStepRun 创建或更新 Stack 步骤执行记录（按 instance_id/step_id 幂等合并并回填 ID）
func (r *PostgresMarketRepo) UpsertStackStepRun(ctx context.Context, step *MarketStackStepRun) error {
	if step == nil || strings.TrimSpace(step.InstanceID) == "" || strings.TrimSpace(step.StepID) == "" {
		return fmt.Errorf("%w: instance_id and step_id are required", ErrValidation)
	}
	initMarketIDAndTimes(&step.ID, "mssr", &step.CreatedAt, &step.UpdatedAt)
	step.StepType = defaultString(step.StepType, "helm")
	step.Status = defaultString(step.Status, "pending")
	step.AppliedObjects = defaultJSONArray(step.AppliedObjects)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	err := r.pg.DB().QueryRowContext(qCtx,
		`INSERT INTO market_stack_step_runs (`+colsStackStepRuns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		 ON CONFLICT (instance_id, step_id) DO UPDATE SET task_id=EXCLUDED.task_id, step_order=EXCLUDED.step_order, step_type=EXCLUDED.step_type, target_namespace=EXCLUDED.target_namespace, release_name=EXCLUDED.release_name, revision=EXCLUDED.revision, status=EXCLUDED.status, applied_objects_json=EXCLUDED.applied_objects_json, log_text=EXCLUDED.log_text, error_text=EXCLUDED.error_text, started_at=EXCLUDED.started_at, finished_at=EXCLUDED.finished_at, updated_at=EXCLUDED.updated_at RETURNING id`,
		step.ID, strings.TrimSpace(step.InstanceID), strings.TrimSpace(step.TaskID), strings.TrimSpace(step.StepID),
		step.StepOrder, step.StepType, strings.TrimSpace(step.TargetNamespace), strings.TrimSpace(step.ReleaseName),
		step.Revision, step.Status, string(step.AppliedObjects), step.LogText, step.ErrorText,
		step.StartedAt, step.FinishedAt, step.CreatedAt.UTC(), step.UpdatedAt.UTC(),
	).Scan(&step.ID)
	return wrapDBError(err)
}

// DeleteStackStepRun 按主键删除单条 Stack 步骤执行记录
func (r *PostgresMarketRepo) DeleteStackStepRun(ctx context.Context, id string) error {
	return r.deleteByID(ctx, "market_stack_step_runs", id)
}

// StartStackExecutionTx 在单一事务内创建发布任务、合并 Stack 实例与初始化步骤执行记录（任务唯一索引冲突映射为 ErrConflict）
func (r *PostgresMarketRepo) StartStackExecutionTx(ctx context.Context, task *MarketReleaseTask, inst *MarketStackInstance, stepRuns []MarketStackStepRun) error {
	if task == nil || strings.TrimSpace(task.Cluster) == "" || strings.TrimSpace(task.Namespace) == "" || strings.TrimSpace(task.ReleaseName) == "" || strings.TrimSpace(task.Action) == "" {
		return fmt.Errorf("%w: task cluster, namespace, release_name and action are required", ErrValidation)
	}
	if inst == nil || strings.TrimSpace(inst.Cluster) == "" || strings.TrimSpace(inst.Namespace) == "" || strings.TrimSpace(inst.InstanceName) == "" || strings.TrimSpace(inst.AppID) == "" {
		return fmt.Errorf("%w: stack instance cluster, namespace, instance_name and app_id are required", ErrValidation)
	}
	initMarketIDAndTimes(&task.ID, "mrt", &task.CreatedAt, &task.UpdatedAt)
	task.Status = defaultString(task.Status, "pending")
	if !isValidReleaseTaskStatus(task.Status) {
		return fmt.Errorf("%w: invalid release task status %q", ErrValidation, task.Status)
	}
	initMarketIDAndTimes(&inst.ID, "msi", &inst.CreatedAt, &inst.UpdatedAt)
	inst.Status = defaultString(inst.Status, "installing")
	inst.Params = defaultJSONObject(inst.Params)
	if strings.TrimSpace(inst.LastTaskID) == "" {
		inst.LastTaskID = task.ID
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(qCtx,
		`INSERT INTO market_release_tasks (`+colsReleaseTasks+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`,
		task.ID, strings.TrimSpace(task.BindingID), strings.TrimSpace(task.Cluster), strings.TrimSpace(task.Namespace), strings.TrimSpace(task.ReleaseName), strings.TrimSpace(task.AppID), strings.TrimSpace(task.ChartVersionID), strings.TrimSpace(task.TargetVersion), strings.TrimSpace(task.Action), task.Status, task.ValuesYAML, task.Revision, task.LogText, task.ErrorText, strings.TrimSpace(task.OperatorID), strings.TrimSpace(task.OperatorName), strings.TrimSpace(task.OwnerPod), task.HeartbeatAt, task.StartedAt, task.FinishedAt, task.CreatedAt.UTC(), task.UpdatedAt.UTC(),
	); err != nil {
		return wrapDBError(err)
	}

	if err := tx.QueryRowContext(qCtx,
		`INSERT INTO market_stack_instances (`+colsStackInstances+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		 ON CONFLICT (cluster, namespace, instance_name) DO UPDATE SET app_id=EXCLUDED.app_id, chart_version_id=EXCLUDED.chart_version_id, chart_version=EXCLUDED.chart_version, params_json=EXCLUDED.params_json, status=EXCLUDED.status, current_step=EXCLUDED.current_step, last_task_id=EXCLUDED.last_task_id, last_error=EXCLUDED.last_error, updated_at=EXCLUDED.updated_at RETURNING id`,
		inst.ID, strings.TrimSpace(inst.Cluster), strings.TrimSpace(inst.Namespace), strings.TrimSpace(inst.InstanceName),
		strings.TrimSpace(inst.AppID), strings.TrimSpace(inst.ChartVersionID), strings.TrimSpace(inst.ChartVersion),
		string(inst.Params), inst.Status, strings.TrimSpace(inst.CurrentStep), strings.TrimSpace(inst.LastTaskID),
		inst.LastError, strings.TrimSpace(inst.CreatedBy), inst.CreatedAt.UTC(), inst.UpdatedAt.UTC(),
	).Scan(&inst.ID); err != nil {
		return wrapDBError(err)
	}

	for i := range stepRuns {
		step := &stepRuns[i]
		if strings.TrimSpace(step.StepID) == "" {
			return fmt.Errorf("%w: instance_id and step_id are required", ErrValidation)
		}
		step.InstanceID = inst.ID
		if strings.TrimSpace(step.TaskID) == "" {
			step.TaskID = task.ID
		}
		initMarketIDAndTimes(&step.ID, "mssr", &step.CreatedAt, &step.UpdatedAt)
		step.StepType = defaultString(step.StepType, "helm")
		step.Status = defaultString(step.Status, "pending")
		step.AppliedObjects = defaultJSONArray(step.AppliedObjects)
		if err := tx.QueryRowContext(qCtx,
			`INSERT INTO market_stack_step_runs (`+colsStackStepRuns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
			 ON CONFLICT (instance_id, step_id) DO UPDATE SET task_id=EXCLUDED.task_id, step_order=EXCLUDED.step_order, step_type=EXCLUDED.step_type, target_namespace=EXCLUDED.target_namespace, release_name=EXCLUDED.release_name, revision=EXCLUDED.revision, status=EXCLUDED.status, applied_objects_json=EXCLUDED.applied_objects_json, log_text=EXCLUDED.log_text, error_text=EXCLUDED.error_text, started_at=EXCLUDED.started_at, finished_at=EXCLUDED.finished_at, updated_at=EXCLUDED.updated_at RETURNING id`,
			step.ID, strings.TrimSpace(step.InstanceID), strings.TrimSpace(step.TaskID), strings.TrimSpace(step.StepID),
			step.StepOrder, step.StepType, strings.TrimSpace(step.TargetNamespace), strings.TrimSpace(step.ReleaseName),
			step.Revision, step.Status, string(step.AppliedObjects), step.LogText, step.ErrorText,
			step.StartedAt, step.FinishedAt, step.CreatedAt.UTC(), step.UpdatedAt.UTC(),
		).Scan(&step.ID); err != nil {
			return wrapDBError(err)
		}
	}

	return wrapDBError(tx.Commit())
}
