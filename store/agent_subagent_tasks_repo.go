package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AgentSubagentTaskRecord 描述知微台子代理 DAG 任务节点持久化记录（对应 agent_subagent_tasks）。
type AgentSubagentTaskRecord struct {
	TaskID           string          `json:"task_id"`
	SessionID        string          `json:"session_id"`
	TurnID           string          `json:"turn_id"`
	ParentTaskID     string          `json:"parent_task_id,omitempty"`
	OwnerUserID      string          `json:"owner_user_id,omitempty"`
	SubagentType     string          `json:"subagent_type"`
	DependsOnJSON    json.RawMessage `json:"depends_on"`
	Status           string          `json:"status"`
	EvidenceRefsJSON json.RawMessage `json:"evidence_refs"`
	UsageJSON        json.RawMessage `json:"usage"`
	ArtifactKey      string          `json:"artifact_key,omitempty"`
	ErrorMsg         string          `json:"error_msg,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// AgentEvidenceReviewRecord 描述知微台证据核验评审记录（对应 agent_evidence_reviews）。
type AgentEvidenceReviewRecord struct {
	ReviewID         string          `json:"review_id"`
	SessionID        string          `json:"session_id"`
	TurnID           string          `json:"turn_id"`
	OwnerUserID      string          `json:"owner_user_id,omitempty"`
	TargetKind       string          `json:"target_kind"`
	ContentSHA256    string          `json:"content_sha256"`
	Verdict          string          `json:"verdict"`
	FindingsJSON     json.RawMessage `json:"findings"`
	EvidenceRefsJSON json.RawMessage `json:"evidence_refs"`
	Revision         int64           `json:"revision"`
	CreatedAt        time.Time       `json:"created_at"`
}

// AgentSubagentTasksRepository 定义子代理任务与证据核验评审的持久化契约。
type AgentSubagentTasksRepository interface {
	GetSubagentTask(ctx context.Context, taskID string) (*AgentSubagentTaskRecord, error)
	UpsertSubagentTask(ctx context.Context, rec *AgentSubagentTaskRecord) (*AgentSubagentTaskRecord, error)
	ListSubagentTasksBySession(ctx context.Context, sessionID, turnID string, limit int) ([]AgentSubagentTaskRecord, error)

	CreateEvidenceReview(ctx context.Context, rec *AgentEvidenceReviewRecord) (*AgentEvidenceReviewRecord, error)
	ListEvidenceReviewsBySession(ctx context.Context, sessionID, turnID string, limit int) ([]AgentEvidenceReviewRecord, error)
	GetLatestEvidenceReview(ctx context.Context, sessionID, turnID, targetKind string) (*AgentEvidenceReviewRecord, error)
}

// PostgresAgentSubagentTasksRepo 基于 PostgreSQL 的 AgentSubagentTasksRepository 实现。
type PostgresAgentSubagentTasksRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentSubagentTasksRepo 创建 PostgreSQL 子代理任务与评审仓库实例。
func NewPostgresAgentSubagentTasksRepo(pg *PostgresStore) *PostgresAgentSubagentTasksRepo {
	return &PostgresAgentSubagentTasksRepo{pg: pg}
}

func normalizeJSONArrayText(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "[]", nil
	}
	if !json.Valid(trimmed) {
		return "", fmt.Errorf("%w: invalid JSON array", ErrValidation)
	}
	if trimmed[0] != '[' {
		return "", fmt.Errorf("%w: expected JSON array", ErrValidation)
	}
	return string(trimmed), nil
}

func normalizeJSONObjectText(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}", nil
	}
	if !json.Valid(trimmed) {
		return "", fmt.Errorf("%w: invalid JSON object", ErrValidation)
	}
	if trimmed[0] != '{' {
		return "", fmt.Errorf("%w: expected JSON object", ErrValidation)
	}
	return string(trimmed), nil
}

func (r *PostgresAgentSubagentTasksRepo) requireDB() error {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return errors.New("postgres store 未初始化")
	}
	return nil
}

// GetSubagentTask 按 task_id 查询单个子代理任务记录。
func (r *PostgresAgentSubagentTasksRepo) GetSubagentTask(ctx context.Context, taskID string) (*AgentSubagentTaskRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return nil, fmt.Errorf("%w: task_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var rec AgentSubagentTaskRecord
	var depsText, refsText, usageText string
	err := r.pg.db.QueryRowContext(qCtx,
		`SELECT task_id, session_id, turn_id, parent_task_id, owner_user_id, subagent_type,
		        depends_on_json::text, status, evidence_refs_json::text, usage_json::text,
		        artifact_key, error_msg, created_at, updated_at
		 FROM agent_subagent_tasks
		 WHERE task_id = $1`, tid).
		Scan(&rec.TaskID, &rec.SessionID, &rec.TurnID, &rec.ParentTaskID, &rec.OwnerUserID, &rec.SubagentType,
			&depsText, &rec.Status, &refsText, &usageText,
			&rec.ArtifactKey, &rec.ErrorMsg, &rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		return nil, wrapDBError(err)
	}
	rec.DependsOnJSON = json.RawMessage(defaultStr(depsText, "[]"))
	rec.EvidenceRefsJSON = json.RawMessage(defaultStr(refsText, "[]"))
	rec.UsageJSON = json.RawMessage(defaultStr(usageText, "{}"))
	rec.CreatedAt = rec.CreatedAt.UTC()
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	return &rec, nil
}

// UpsertSubagentTask 幂等创建或更新子代理任务节点（拒绝跨 session/turn/owner 覆盖现有 task_id）。
func (r *PostgresAgentSubagentTasksRepo) UpsertSubagentTask(ctx context.Context, rec *AgentSubagentTaskRecord) (*AgentSubagentTaskRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	if rec == nil || strings.TrimSpace(rec.TaskID) == "" || strings.TrimSpace(rec.SessionID) == "" || strings.TrimSpace(rec.TurnID) == "" || strings.TrimSpace(rec.SubagentType) == "" {
		return nil, fmt.Errorf("%w: task_id, session_id, turn_id and subagent_type are required", ErrValidation)
	}
	depsText, err := normalizeJSONArrayText(rec.DependsOnJSON)
	if err != nil {
		return nil, err
	}
	refsText, err := normalizeJSONArrayText(rec.EvidenceRefsJSON)
	if err != nil {
		return nil, err
	}
	usageText, err := normalizeJSONObjectText(rec.UsageJSON)
	if err != nil {
		return nil, err
	}
	status := strings.TrimSpace(rec.Status)
	if status == "" {
		status = "queued"
	}
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	createdAt := rec.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = now
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var saved AgentSubagentTaskRecord
	var outDeps, outRefs, outUsage string
	err = r.pg.db.QueryRowContext(qCtx,
		`INSERT INTO agent_subagent_tasks (
		     task_id, session_id, turn_id, parent_task_id, owner_user_id, subagent_type,
		     depends_on_json, status, evidence_refs_json, usage_json, artifact_key, error_msg,
		     created_at, updated_at
		 ) VALUES (
		     $1, $2, $3, $4, $5, $6,
		     $7::jsonb, $8, $9::jsonb, $10::jsonb, $11, $12,
		     $13, $14
		 )
		 ON CONFLICT (task_id) DO UPDATE SET
		     parent_task_id = CASE WHEN EXCLUDED.parent_task_id <> '' THEN EXCLUDED.parent_task_id ELSE agent_subagent_tasks.parent_task_id END,
		     subagent_type = EXCLUDED.subagent_type,
		     depends_on_json = EXCLUDED.depends_on_json,
		     status = EXCLUDED.status,
		     evidence_refs_json = EXCLUDED.evidence_refs_json,
		     usage_json = EXCLUDED.usage_json,
		     artifact_key = CASE WHEN EXCLUDED.artifact_key <> '' THEN EXCLUDED.artifact_key ELSE agent_subagent_tasks.artifact_key END,
		     error_msg = EXCLUDED.error_msg,
		     updated_at = EXCLUDED.updated_at
		 WHERE agent_subagent_tasks.session_id = EXCLUDED.session_id
		   AND agent_subagent_tasks.turn_id = EXCLUDED.turn_id
		   AND agent_subagent_tasks.owner_user_id = EXCLUDED.owner_user_id
		   AND agent_subagent_tasks.status NOT IN ('completed', 'failed', 'cancelled')
		 RETURNING task_id, session_id, turn_id, parent_task_id, owner_user_id, subagent_type,
		           depends_on_json::text, status, evidence_refs_json::text, usage_json::text,
		           artifact_key, error_msg, created_at, updated_at`,
		strings.TrimSpace(rec.TaskID), strings.TrimSpace(rec.SessionID), strings.TrimSpace(rec.TurnID),
		strings.TrimSpace(rec.ParentTaskID), strings.TrimSpace(rec.OwnerUserID), strings.TrimSpace(rec.SubagentType),
		depsText, status, refsText, usageText, strings.TrimSpace(rec.ArtifactKey), rec.ErrorMsg,
		createdAt, now,
	).Scan(&saved.TaskID, &saved.SessionID, &saved.TurnID, &saved.ParentTaskID, &saved.OwnerUserID, &saved.SubagentType,
		&outDeps, &saved.Status, &outRefs, &outUsage,
		&saved.ArtifactKey, &saved.ErrorMsg, &saved.CreatedAt, &saved.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConflict
		}
		return nil, wrapDBError(err)
	}
	saved.DependsOnJSON = json.RawMessage(defaultStr(outDeps, "[]"))
	saved.EvidenceRefsJSON = json.RawMessage(defaultStr(outRefs, "[]"))
	saved.UsageJSON = json.RawMessage(defaultStr(outUsage, "{}"))
	saved.CreatedAt = saved.CreatedAt.UTC()
	saved.UpdatedAt = saved.UpdatedAt.UTC()
	return &saved, nil
}

// ListSubagentTasksBySession 按会话（及可选 turn_id）查询子代理任务列表（永不返回 nil 切片）。
func (r *PostgresAgentSubagentTasksRepo) ListSubagentTasksBySession(ctx context.Context, sessionID, turnID string, limit int) ([]AgentSubagentTaskRecord, error) {
	if err := r.requireDB(); err != nil {
		return []AgentSubagentTaskRecord{}, err
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []AgentSubagentTaskRecord{}, fmt.Errorf("%w: session_id is required", ErrValidation)
	}
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	clauses := []string{"session_id = $1"}
	args := []any{sid}
	if tid := strings.TrimSpace(turnID); tid != "" {
		args = append(args, tid)
		clauses = append(clauses, fmt.Sprintf("turn_id = $%d", len(args)))
	}
	args = append(args, limit)
	query := `SELECT task_id, session_id, turn_id, parent_task_id, owner_user_id, subagent_type,
	                 depends_on_json::text, status, evidence_refs_json::text, usage_json::text,
	                 artifact_key, error_msg, created_at, updated_at
	          FROM agent_subagent_tasks
	          WHERE ` + strings.Join(clauses, " AND ") + `
	          ORDER BY created_at DESC, task_id ASC
	          LIMIT $` + fmt.Sprintf("%d", len(args))

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentSubagentTaskRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentSubagentTaskRecord, 0)
	for rows.Next() {
		var rec AgentSubagentTaskRecord
		var depsText, refsText, usageText string
		if serr := rows.Scan(&rec.TaskID, &rec.SessionID, &rec.TurnID, &rec.ParentTaskID, &rec.OwnerUserID, &rec.SubagentType,
			&depsText, &rec.Status, &refsText, &usageText,
			&rec.ArtifactKey, &rec.ErrorMsg, &rec.CreatedAt, &rec.UpdatedAt); serr != nil {
			return []AgentSubagentTaskRecord{}, wrapDBError(serr)
		}
		rec.DependsOnJSON = json.RawMessage(defaultStr(depsText, "[]"))
		rec.EvidenceRefsJSON = json.RawMessage(defaultStr(refsText, "[]"))
		rec.UsageJSON = json.RawMessage(defaultStr(usageText, "{}"))
		rec.CreatedAt = rec.CreatedAt.UTC()
		rec.UpdatedAt = rec.UpdatedAt.UTC()
		out = append(out, rec)
	}
	return out, wrapDBError(rows.Err())
}

// CreateEvidenceReview 插入一条证据核验评审记录（按 session_id + turn_id + target_kind 单调递增 revision）。
func (r *PostgresAgentSubagentTasksRepo) CreateEvidenceReview(ctx context.Context, rec *AgentEvidenceReviewRecord) (*AgentEvidenceReviewRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	if rec == nil || strings.TrimSpace(rec.ReviewID) == "" || strings.TrimSpace(rec.SessionID) == "" || strings.TrimSpace(rec.TurnID) == "" {
		return nil, fmt.Errorf("%w: review_id, session_id and turn_id are required", ErrValidation)
	}
	findingsText, err := normalizeJSONArrayText(rec.FindingsJSON)
	if err != nil {
		return nil, err
	}
	refsText, err := normalizeJSONArrayText(rec.EvidenceRefsJSON)
	if err != nil {
		return nil, err
	}
	createdAt := rec.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var saved AgentEvidenceReviewRecord
	var outFindings, outRefs string
	err = r.pg.db.QueryRowContext(qCtx,
		`INSERT INTO agent_evidence_reviews (
		     review_id, session_id, turn_id, owner_user_id, target_kind,
		     content_sha256, verdict, findings_json, evidence_refs_json, revision, created_at
		 ) VALUES (
		     $1, $2::varchar, $3::varchar, $4, $5::varchar,
		     $6, $7, $8::jsonb, $9::jsonb,
		     COALESCE((SELECT MAX(revision) FROM agent_evidence_reviews WHERE session_id = $2 AND turn_id = $3 AND target_kind = $5), 0) + 1,
		     $10
		 )
		 RETURNING review_id, session_id, turn_id, owner_user_id, target_kind,
		           content_sha256, verdict, findings_json::text, evidence_refs_json::text, revision, created_at`,
		strings.TrimSpace(rec.ReviewID), strings.TrimSpace(rec.SessionID), strings.TrimSpace(rec.TurnID),
		strings.TrimSpace(rec.OwnerUserID), strings.TrimSpace(rec.TargetKind),
		strings.ToLower(strings.TrimSpace(rec.ContentSHA256)), strings.ToLower(strings.TrimSpace(rec.Verdict)),
		findingsText, refsText, createdAt,
	).Scan(&saved.ReviewID, &saved.SessionID, &saved.TurnID, &saved.OwnerUserID, &saved.TargetKind,
		&saved.ContentSHA256, &saved.Verdict, &outFindings, &outRefs, &saved.Revision, &saved.CreatedAt)
	if err != nil {
		return nil, wrapDBError(err)
	}
	saved.ContentSHA256 = strings.TrimSpace(saved.ContentSHA256)
	saved.FindingsJSON = json.RawMessage(defaultStr(outFindings, "[]"))
	saved.EvidenceRefsJSON = json.RawMessage(defaultStr(outRefs, "[]"))
	saved.CreatedAt = saved.CreatedAt.UTC()
	return &saved, nil
}

// ListEvidenceReviewsBySession 按会话（及可选 turn_id）查询评审记录列表（最新在前，永不返回 nil 切片）。
func (r *PostgresAgentSubagentTasksRepo) ListEvidenceReviewsBySession(ctx context.Context, sessionID, turnID string, limit int) ([]AgentEvidenceReviewRecord, error) {
	if err := r.requireDB(); err != nil {
		return []AgentEvidenceReviewRecord{}, err
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []AgentEvidenceReviewRecord{}, fmt.Errorf("%w: session_id is required", ErrValidation)
	}
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	clauses := []string{"session_id = $1"}
	args := []any{sid}
	if tid := strings.TrimSpace(turnID); tid != "" {
		args = append(args, tid)
		clauses = append(clauses, fmt.Sprintf("turn_id = $%d", len(args)))
	}
	args = append(args, limit)
	query := `SELECT review_id, session_id, turn_id, owner_user_id, target_kind,
	                 content_sha256, verdict, findings_json::text, evidence_refs_json::text, revision, created_at
	          FROM agent_evidence_reviews
	          WHERE ` + strings.Join(clauses, " AND ") + `
	          ORDER BY revision DESC, created_at DESC, review_id DESC
	          LIMIT $` + fmt.Sprintf("%d", len(args))

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentEvidenceReviewRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentEvidenceReviewRecord, 0)
	for rows.Next() {
		var rec AgentEvidenceReviewRecord
		var outFindings, outRefs string
		if serr := rows.Scan(&rec.ReviewID, &rec.SessionID, &rec.TurnID, &rec.OwnerUserID, &rec.TargetKind,
			&rec.ContentSHA256, &rec.Verdict, &outFindings, &outRefs, &rec.Revision, &rec.CreatedAt); serr != nil {
			return []AgentEvidenceReviewRecord{}, wrapDBError(serr)
		}
		rec.ContentSHA256 = strings.TrimSpace(rec.ContentSHA256)
		rec.FindingsJSON = json.RawMessage(defaultStr(outFindings, "[]"))
		rec.EvidenceRefsJSON = json.RawMessage(defaultStr(outRefs, "[]"))
		rec.CreatedAt = rec.CreatedAt.UTC()
		out = append(out, rec)
	}
	return out, wrapDBError(rows.Err())
}

// GetLatestEvidenceReview 返回指定 session_id + turn_id（及可选 target_kind）的最新一条评审记录。
func (r *PostgresAgentSubagentTasksRepo) GetLatestEvidenceReview(ctx context.Context, sessionID, turnID, targetKind string) (*AgentEvidenceReviewRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return nil, fmt.Errorf("%w: session_id and turn_id are required", ErrValidation)
	}
	clauses := []string{"session_id = $1", "turn_id = $2"}
	args := []any{sid, tid}
	if tk := strings.TrimSpace(targetKind); tk != "" {
		args = append(args, tk)
		clauses = append(clauses, fmt.Sprintf("target_kind = $%d", len(args)))
	}
	query := `SELECT review_id, session_id, turn_id, owner_user_id, target_kind,
	                 content_sha256, verdict, findings_json::text, evidence_refs_json::text, revision, created_at
	          FROM agent_evidence_reviews
	          WHERE ` + strings.Join(clauses, " AND ") + `
	          ORDER BY revision DESC, created_at DESC, review_id DESC
	          LIMIT 1`

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var rec AgentEvidenceReviewRecord
	var outFindings, outRefs string
	err := r.pg.db.QueryRowContext(qCtx, query, args...).
		Scan(&rec.ReviewID, &rec.SessionID, &rec.TurnID, &rec.OwnerUserID, &rec.TargetKind,
			&rec.ContentSHA256, &rec.Verdict, &outFindings, &outRefs, &rec.Revision, &rec.CreatedAt)
	if err != nil {
		return nil, wrapDBError(err)
	}
	rec.ContentSHA256 = strings.TrimSpace(rec.ContentSHA256)
	rec.FindingsJSON = json.RawMessage(defaultStr(outFindings, "[]"))
	rec.EvidenceRefsJSON = json.RawMessage(defaultStr(outRefs, "[]"))
	rec.CreatedAt = rec.CreatedAt.UTC()
	return &rec, nil
}

func defaultStr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
