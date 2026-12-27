package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrStepPayloadConflict 表示同一 (session_id, turn_id, step_id) 收到不同载荷摘要的重复提交。
	ErrStepPayloadConflict = errors.New("step payload conflict")
	// ErrStaleLeaseGeneration 表示写入/提交携带过期的租约代次，已被更高代次属主围栏拒绝。
	ErrStaleLeaseGeneration = errors.New("stale lease generation")
	// ErrInvalidActionTransition 表示外部动作状态机转换非法。
	ErrInvalidActionTransition = errors.New("invalid external action status transition")
)

const (
	AgentTurnStepStatusCommitted   = "committed"
	AgentTurnStepStatusInterrupted = "interrupted"
	AgentTurnStepStatusFinal       = "final"

	AgentModelRequestStatusPending = "pending"
	AgentModelRequestStatusSettled = "settled"
	AgentModelRequestStatusFailed  = "failed"

	AgentExternalActionStatusPrepared     = "prepared"
	AgentExternalActionStatusExecuting    = "executing"
	AgentExternalActionStatusSucceeded    = "succeeded"
	AgentExternalActionStatusFailed       = "failed"
	AgentExternalActionStatusUnknown      = "unknown"
	AgentExternalActionStatusReconciled   = "reconciled"
	AgentExternalActionStatusManualReview = "manual_review"
)

// AgentTurnStepRecord 描述 P3 步级持久化提交记录（对应 agent_turn_steps）。
type AgentTurnStepRecord struct {
	SessionID       string    `json:"session_id"`
	TurnID          string    `json:"turn_id"`
	StepID          string    `json:"step_id"`
	SdkSessionID    string    `json:"sdk_session_id,omitempty"`
	OwnerUserID     string    `json:"owner_user_id,omitempty"`
	LeaseGeneration int64     `json:"lease_generation"`
	Status          string    `json:"status"`
	FinalEntryID    string    `json:"final_entry_id,omitempty"`
	LastEntrySeq    int       `json:"last_entry_seq"`
	PayloadSHA256   string    `json:"payload_sha256,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// AgentModelRequestRecord 描述跨 Pod 请求级计费去重记录（对应 agent_model_requests）。
type AgentModelRequestRecord struct {
	RequestID  string          `json:"request_id"`
	SessionID  string          `json:"session_id"`
	TurnID     string          `json:"turn_id"`
	TaskID     string          `json:"task_id,omitempty"`
	RoleKind   string          `json:"role_kind"`
	ProviderID string          `json:"provider_id,omitempty"`
	Model      string          `json:"model,omitempty"`
	Status     string          `json:"status"`
	UsageJSON  json.RawMessage `json:"usage"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// AgentExternalActionRecord 描述外部副作用动作账本记录（对应 agent_external_actions，绝不保存敏感明文参数）。
type AgentExternalActionRecord struct {
	ActionID      string          `json:"action_id"`
	SessionID     string          `json:"session_id"`
	TurnID        string          `json:"turn_id"`
	RunID         string          `json:"run_id,omitempty"`
	OwnerUserID   string          `json:"owner_user_id,omitempty"`
	ActionKind    string          `json:"action_kind"`
	TargetSummary string          `json:"target_summary,omitempty"`
	ParamsSHA256  string          `json:"params_sha256,omitempty"`
	ApprovalRef   string          `json:"approval_ref,omitempty"`
	Status        string          `json:"status"`
	ReceiptJSON   json.RawMessage `json:"receipt"`
	ErrorMsg      string          `json:"error_msg,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// AgentReliabilityRepository 定义 P3 步级提交、请求级计费去重与外部动作账本的持久化契约。
type AgentReliabilityRepository interface {
	CommitTurnStep(ctx context.Context, rec *AgentTurnStepRecord) (saved *AgentTurnStepRecord, replayed bool, err error)
	GetTurnStep(ctx context.Context, sessionID, turnID, stepID string) (*AgentTurnStepRecord, error)
	ListTurnSteps(ctx context.Context, sessionID, turnID string) ([]AgentTurnStepRecord, error)
	MaxTurnLeaseGeneration(ctx context.Context, sessionID, turnID string) (int64, error)

	CreateModelRequestIfAbsent(ctx context.Context, rec *AgentModelRequestRecord) (saved *AgentModelRequestRecord, created bool, err error)
	SettleModelRequest(ctx context.Context, requestID, status string, usageJSON json.RawMessage) (saved *AgentModelRequestRecord, transitioned bool, err error)
	GetModelRequest(ctx context.Context, requestID string) (*AgentModelRequestRecord, error)
	ListModelRequestsByTurn(ctx context.Context, turnID, taskID string) ([]AgentModelRequestRecord, error)

	PrepareExternalAction(ctx context.Context, rec *AgentExternalActionRecord) (saved *AgentExternalActionRecord, created bool, err error)
	TransitionExternalAction(ctx context.Context, actionID string, allowedFrom []string, nextStatus string, receiptJSON json.RawMessage, errMsg string) (*AgentExternalActionRecord, error)
	GetExternalAction(ctx context.Context, actionID string) (*AgentExternalActionRecord, error)
	FindExternalActionByRunDedup(ctx context.Context, runID, actionKind, targetSummary, paramsSHA256 string) (*AgentExternalActionRecord, error)
	HasConsumedApprovalRef(ctx context.Context, approvalRef string) (bool, error)
	ListExternalActionsBySession(ctx context.Context, sessionID, turnID string, limit int) ([]AgentExternalActionRecord, error)
}

// PostgresAgentReliabilityRepo 基于 PostgreSQL 18 的 AgentReliabilityRepository 实现。
type PostgresAgentReliabilityRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentReliabilityRepo 创建 P3 可靠性 PostgreSQL 仓储实例。
func NewPostgresAgentReliabilityRepo(pg *PostgresStore) *PostgresAgentReliabilityRepo {
	return &PostgresAgentReliabilityRepo{pg: pg}
}

func (r *PostgresAgentReliabilityRepo) requireDB() error {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return errors.New("postgres store 未初始化")
	}
	return nil
}

func normalizeTurnStepStatus(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return AgentTurnStepStatusCommitted, nil
	}
	switch s {
	case AgentTurnStepStatusCommitted, AgentTurnStepStatusInterrupted, AgentTurnStepStatusFinal:
		return s, nil
	default:
		return "", fmt.Errorf("%w: invalid step status %q", ErrValidation, raw)
	}
}

func normalizeModelRequestStatus(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return AgentModelRequestStatusPending, nil
	}
	switch s {
	case AgentModelRequestStatusPending, AgentModelRequestStatusSettled, AgentModelRequestStatusFailed:
		return s, nil
	default:
		return "", fmt.Errorf("%w: invalid model request status %q", ErrValidation, raw)
	}
}

func normalizeExternalActionStatus(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return AgentExternalActionStatusPrepared, nil
	}
	switch s {
	case AgentExternalActionStatusPrepared,
		AgentExternalActionStatusExecuting,
		AgentExternalActionStatusSucceeded,
		AgentExternalActionStatusFailed,
		AgentExternalActionStatusUnknown,
		AgentExternalActionStatusReconciled,
		AgentExternalActionStatusManualReview:
		return s, nil
	default:
		return "", fmt.Errorf("%w: invalid external action status %q", ErrValidation, raw)
	}
}

func normalizeSHA256Hex(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", nil
	}
	if len(s) != 64 {
		return "", fmt.Errorf("%w: sha256 must be 64 hex chars", ErrValidation)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", fmt.Errorf("%w: sha256 contains non-hex char", ErrValidation)
		}
	}
	return s, nil
}

func isPGUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func scanTurnStepRow(row interface{ Scan(...any) error }) (*AgentTurnStepRecord, error) {
	var rec AgentTurnStepRecord
	if err := row.Scan(
		&rec.SessionID, &rec.TurnID, &rec.StepID, &rec.SdkSessionID, &rec.OwnerUserID,
		&rec.LeaseGeneration, &rec.Status, &rec.FinalEntryID, &rec.LastEntrySeq, &rec.PayloadSHA256,
		&rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	rec.PayloadSHA256 = strings.TrimSpace(rec.PayloadSHA256)
	rec.CreatedAt = rec.CreatedAt.UTC()
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	return &rec, nil
}

func scanModelRequestRow(row interface{ Scan(...any) error }) (*AgentModelRequestRecord, error) {
	var rec AgentModelRequestRecord
	var usageText string
	if err := row.Scan(
		&rec.RequestID, &rec.SessionID, &rec.TurnID, &rec.TaskID, &rec.RoleKind,
		&rec.ProviderID, &rec.Model, &rec.Status, &usageText, &rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	rec.UsageJSON = json.RawMessage(defaultStr(usageText, "{}"))
	rec.CreatedAt = rec.CreatedAt.UTC()
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	return &rec, nil
}

func scanExternalActionRow(row interface{ Scan(...any) error }) (*AgentExternalActionRecord, error) {
	var rec AgentExternalActionRecord
	var receiptText string
	if err := row.Scan(
		&rec.ActionID, &rec.SessionID, &rec.TurnID, &rec.RunID, &rec.OwnerUserID,
		&rec.ActionKind, &rec.TargetSummary, &rec.ParamsSHA256, &rec.ApprovalRef,
		&rec.Status, &receiptText, &rec.ErrorMsg, &rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	rec.ParamsSHA256 = strings.TrimSpace(rec.ParamsSHA256)
	rec.ReceiptJSON = json.RawMessage(defaultStr(receiptText, "{}"))
	rec.CreatedAt = rec.CreatedAt.UTC()
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	return &rec, nil
}

func turnStepPayloadMatches(existing *AgentTurnStepRecord, incoming *AgentTurnStepRecord) bool {
	if existing == nil || incoming == nil {
		return false
	}
	return strings.TrimSpace(existing.PayloadSHA256) == strings.TrimSpace(incoming.PayloadSHA256) &&
		existing.Status == incoming.Status &&
		existing.FinalEntryID == incoming.FinalEntryID &&
		existing.LastEntrySeq == incoming.LastEntrySeq
}

// CommitTurnStep 在单事务内按 (session_id, turn_id, step_id) 幂等提交步骤：
//   - 若当前回合已有更高 lease_generation 的提交，拒绝返回 ErrStaleLeaseGeneration；
//   - 若同主键已存在且载荷一致，返回 (existing, true, nil)；
//   - 若同主键已存在且载荷摘要或终态字段冲突，返回 ErrStepPayloadConflict；
//   - 若回合已存在不同 step_id 的 final 终态记录，拒绝返回 ErrConflict（终态唯一）。
func (r *PostgresAgentReliabilityRepo) CommitTurnStep(ctx context.Context, rec *AgentTurnStepRecord) (*AgentTurnStepRecord, bool, error) {
	return r.CommitTurnStepWithEntries(ctx, rec, nil, nil)
}

// CommitTurnStepWithEntries 在步骤事务中同步写入历史。等待步骤锁或分支锁期间若属主切换，整批回滚。
func (r *PostgresAgentReliabilityRepo) CommitTurnStepWithEntries(ctx context.Context, rec *AgentTurnStepRecord, entries []AgentSessionEntry, verify func(context.Context) error) (*AgentTurnStepRecord, bool, error) {
	if err := r.requireDB(); err != nil {
		return nil, false, err
	}
	if rec == nil || strings.TrimSpace(rec.SessionID) == "" || strings.TrimSpace(rec.TurnID) == "" || strings.TrimSpace(rec.StepID) == "" {
		return nil, false, fmt.Errorf("%w: session_id, turn_id and step_id are required", ErrValidation)
	}
	status, err := normalizeTurnStepStatus(rec.Status)
	if err != nil {
		return nil, false, err
	}
	digest, err := normalizeSHA256Hex(rec.PayloadSHA256)
	if err != nil {
		return nil, false, err
	}
	gen := rec.LeaseGeneration
	if gen <= 0 {
		gen = 1
	}
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	createdAt := rec.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = now
	}
	in := &AgentTurnStepRecord{
		SessionID:       strings.TrimSpace(rec.SessionID),
		TurnID:          strings.TrimSpace(rec.TurnID),
		StepID:          strings.TrimSpace(rec.StepID),
		SdkSessionID:    strings.TrimSpace(rec.SdkSessionID),
		OwnerUserID:     strings.TrimSpace(rec.OwnerUserID),
		LeaseGeneration: gen,
		Status:          status,
		FinalEntryID:    strings.TrimSpace(rec.FinalEntryID),
		LastEntrySeq:    rec.LastEntrySeq,
		PayloadSHA256:   digest,
		CreatedAt:       createdAt,
		UpdatedAt:       now,
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.db.BeginTx(qCtx, nil)
	if err != nil {
		return nil, false, wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	// 同 (session_id, turn_id) 级事务咨询锁，防止并发分叉终态或代次乱序提交
	lockKey := advisoryLockKey("agent_turn_step:" + in.SessionID + ":" + in.TurnID)
	if _, err := tx.ExecContext(qCtx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
		return nil, false, wrapDBError(err)
	}

	var maxGen int64
	if err := tx.QueryRowContext(qCtx,
		`SELECT COALESCE(MAX(lease_generation), 0) FROM agent_turn_steps WHERE session_id = $1 AND turn_id = $2`,
		in.SessionID, in.TurnID,
	).Scan(&maxGen); err != nil {
		return nil, false, wrapDBError(err)
	}
	if maxGen > in.LeaseGeneration {
		return nil, false, ErrStaleLeaseGeneration
	}

	existing, err := scanTurnStepRow(tx.QueryRowContext(qCtx,
		`SELECT session_id, turn_id, step_id, sdk_session_id, owner_user_id,
		        lease_generation, status, final_entry_id, last_entry_seq, payload_sha256,
		        created_at, updated_at
		 FROM agent_turn_steps
		 WHERE session_id = $1 AND turn_id = $2 AND step_id = $3`,
		in.SessionID, in.TurnID, in.StepID,
	))
	if err == nil && existing != nil {
		if turnStepPayloadMatches(existing, in) {
			if err := tx.Commit(); err != nil {
				return nil, false, wrapDBError(err)
			}
			return existing, true, nil
		}
		return nil, false, ErrStepPayloadConflict
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}

	// 检查该回合是否已有不同 step_id 的终态（final / interrupted），防止终态重复写入
	var existingTerminalStep string
	termErr := tx.QueryRowContext(qCtx,
		`SELECT step_id FROM agent_turn_steps
		 WHERE session_id = $1 AND turn_id = $2 AND status IN ('final', 'interrupted')
		 LIMIT 1`,
		in.SessionID, in.TurnID,
	).Scan(&existingTerminalStep)
	if termErr == nil && strings.TrimSpace(existingTerminalStep) != "" {
		return nil, false, fmt.Errorf("%w: turn already has terminal step %s", ErrConflict, existingTerminalStep)
	}
	if termErr != nil && !errors.Is(termErr, sql.ErrNoRows) {
		return nil, false, wrapDBError(termErr)
	}

	saved, err := scanTurnStepRow(tx.QueryRowContext(qCtx,
		`INSERT INTO agent_turn_steps (
		     session_id, turn_id, step_id, sdk_session_id, owner_user_id,
		     lease_generation, status, final_entry_id, last_entry_seq, payload_sha256,
		     created_at, updated_at
		 ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		 RETURNING session_id, turn_id, step_id, sdk_session_id, owner_user_id,
		           lease_generation, status, final_entry_id, last_entry_seq, payload_sha256,
		           created_at, updated_at`,
		in.SessionID, in.TurnID, in.StepID, in.SdkSessionID, in.OwnerUserID,
		in.LeaseGeneration, in.Status, in.FinalEntryID, in.LastEntrySeq, in.PayloadSHA256,
		in.CreatedAt, in.UpdatedAt,
	))
	if err != nil {
		return nil, false, err
	}
	if len(entries) > 0 {
		if verify == nil || in.SdkSessionID == "" {
			return nil, false, ErrValidation
		}
		if err := verify(qCtx); err != nil {
			return nil, false, err
		}
		if err := appendSessionEntriesTx(qCtx, tx, in.SdkSessionID, in.OwnerUserID, entries); err != nil {
			return nil, false, err
		}
		if err := verify(qCtx); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, wrapDBError(err)
	}
	return saved, false, nil
}

// GetTurnStep 按 (session_id, turn_id, step_id) 查询步骤提交记录。
func (r *PostgresAgentReliabilityRepo) GetTurnStep(ctx context.Context, sessionID, turnID, stepID string) (*AgentTurnStepRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanTurnStepRow(r.pg.db.QueryRowContext(qCtx,
		`SELECT session_id, turn_id, step_id, sdk_session_id, owner_user_id,
		        lease_generation, status, final_entry_id, last_entry_seq, payload_sha256,
		        created_at, updated_at
		 FROM agent_turn_steps
		 WHERE session_id = $1 AND turn_id = $2 AND step_id = $3`,
		strings.TrimSpace(sessionID), strings.TrimSpace(turnID), strings.TrimSpace(stepID),
	))
}

// ListTurnSteps 查询指定会话与回合的全部步骤提交记录（按 last_entry_seq/created_at 升序，永不返回 nil）。
func (r *PostgresAgentReliabilityRepo) ListTurnSteps(ctx context.Context, sessionID, turnID string) ([]AgentTurnStepRecord, error) {
	if err := r.requireDB(); err != nil {
		return []AgentTurnStepRecord{}, err
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx,
		`SELECT session_id, turn_id, step_id, sdk_session_id, owner_user_id,
		        lease_generation, status, final_entry_id, last_entry_seq, payload_sha256,
		        created_at, updated_at
		 FROM agent_turn_steps
		 WHERE session_id = $1 AND turn_id = $2
		 ORDER BY last_entry_seq ASC, created_at ASC, step_id ASC`,
		strings.TrimSpace(sessionID), strings.TrimSpace(turnID),
	)
	if err != nil {
		return []AgentTurnStepRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentTurnStepRecord, 0)
	for rows.Next() {
		rec, serr := scanTurnStepRow(rows)
		if serr != nil {
			return []AgentTurnStepRecord{}, serr
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

// MaxTurnLeaseGeneration 返回指定回合已落库步骤中的最高 lease_generation（无记录时返回 0）。
func (r *PostgresAgentReliabilityRepo) MaxTurnLeaseGeneration(ctx context.Context, sessionID, turnID string) (int64, error) {
	if err := r.requireDB(); err != nil {
		return 0, err
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var maxGen int64
	err := r.pg.db.QueryRowContext(qCtx,
		`SELECT COALESCE(MAX(lease_generation), 0) FROM agent_turn_steps WHERE session_id = $1 AND turn_id = $2`,
		strings.TrimSpace(sessionID), strings.TrimSpace(turnID),
	).Scan(&maxGen)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return maxGen, nil
}

// CreateModelRequestIfAbsent 幂等登记模型请求（按 request_id 去重；若归属不同 session/turn 返回 ErrConflict）。
func (r *PostgresAgentReliabilityRepo) CreateModelRequestIfAbsent(ctx context.Context, rec *AgentModelRequestRecord) (*AgentModelRequestRecord, bool, error) {
	if err := r.requireDB(); err != nil {
		return nil, false, err
	}
	if rec == nil || strings.TrimSpace(rec.RequestID) == "" || strings.TrimSpace(rec.SessionID) == "" || strings.TrimSpace(rec.TurnID) == "" {
		return nil, false, fmt.Errorf("%w: request_id, session_id and turn_id are required", ErrValidation)
	}
	status, err := normalizeModelRequestStatus(rec.Status)
	if err != nil {
		return nil, false, err
	}
	usageText, err := normalizeJSONObjectText(rec.UsageJSON)
	if err != nil {
		return nil, false, err
	}
	roleKind := strings.TrimSpace(rec.RoleKind)
	if roleKind == "" {
		roleKind = "main"
	}
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	createdAt := rec.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = now
	}
	reqID := strings.TrimSpace(rec.RequestID)
	sid := strings.TrimSpace(rec.SessionID)
	tid := strings.TrimSpace(rec.TurnID)

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	res, err := r.pg.db.ExecContext(qCtx,
		`INSERT INTO agent_model_requests (
		     request_id, session_id, turn_id, task_id, role_kind,
		     provider_id, model, status, usage_json, created_at, updated_at
		 ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10, $11)
		 ON CONFLICT (request_id) DO NOTHING`,
		reqID, sid, tid, strings.TrimSpace(rec.TaskID), roleKind,
		strings.TrimSpace(rec.ProviderID), strings.TrimSpace(rec.Model), status, usageText, createdAt, now,
	)
	if err != nil {
		return nil, false, wrapDBError(err)
	}
	affected, _ := res.RowsAffected()
	saved, err := r.GetModelRequest(qCtx, reqID)
	if err != nil {
		return nil, false, err
	}
	if affected == 0 {
		if saved.SessionID != sid || saved.TurnID != tid {
			return nil, false, fmt.Errorf("%w: request_id bound to different session or turn", ErrConflict)
		}
		return saved, false, nil
	}
	return saved, true, nil
}

// SettleModelRequest 将 pending 状态的模型请求原子结算为 settled 或 failed（二次调用返回 transitioned=false，防止重复计费）。
func (r *PostgresAgentReliabilityRepo) SettleModelRequest(ctx context.Context, requestID, status string, usageJSON json.RawMessage) (*AgentModelRequestRecord, bool, error) {
	if err := r.requireDB(); err != nil {
		return nil, false, err
	}
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return nil, false, fmt.Errorf("%w: request_id is required", ErrValidation)
	}
	nextStatus, err := normalizeModelRequestStatus(status)
	if err != nil || (nextStatus != AgentModelRequestStatusSettled && nextStatus != AgentModelRequestStatusFailed) {
		return nil, false, fmt.Errorf("%w: settle status must be settled or failed", ErrValidation)
	}
	usageText, err := normalizeJSONObjectText(usageJSON)
	if err != nil {
		return nil, false, err
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	saved, err := scanModelRequestRow(r.pg.db.QueryRowContext(qCtx,
		`UPDATE agent_model_requests
		 SET status = $2, usage_json = $3::jsonb, updated_at = $4
		 WHERE request_id = $1 AND status = 'pending'
		 RETURNING request_id, session_id, turn_id, task_id, role_kind,
		           provider_id, model, status, usage_json::text, created_at, updated_at`,
		reqID, nextStatus, usageText, time.Now().UTC(),
	))
	if err == nil {
		return saved, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}
	existing, getErr := r.GetModelRequest(qCtx, reqID)
	if getErr != nil {
		return nil, false, getErr
	}
	return existing, false, nil
}

// GetModelRequest 按 request_id 查询模型请求记录。
func (r *PostgresAgentReliabilityRepo) GetModelRequest(ctx context.Context, requestID string) (*AgentModelRequestRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanModelRequestRow(r.pg.db.QueryRowContext(qCtx,
		`SELECT request_id, session_id, turn_id, task_id, role_kind,
		        provider_id, model, status, usage_json::text, created_at, updated_at
		 FROM agent_model_requests
		 WHERE request_id = $1`,
		strings.TrimSpace(requestID),
	))
}

// ListModelRequestsByTurn 按 turn_id（及可选 task_id）查询模型请求记录（永不返回 nil）。
func (r *PostgresAgentReliabilityRepo) ListModelRequestsByTurn(ctx context.Context, turnID, taskID string) ([]AgentModelRequestRecord, error) {
	if err := r.requireDB(); err != nil {
		return []AgentModelRequestRecord{}, err
	}
	clauses := []string{"turn_id = $1"}
	args := []any{strings.TrimSpace(turnID)}
	if tk := strings.TrimSpace(taskID); tk != "" {
		args = append(args, tk)
		clauses = append(clauses, fmt.Sprintf("task_id = $%d", len(args)))
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx,
		`SELECT request_id, session_id, turn_id, task_id, role_kind,
		        provider_id, model, status, usage_json::text, created_at, updated_at
		 FROM agent_model_requests
		 WHERE `+strings.Join(clauses, " AND ")+`
		 ORDER BY created_at ASC, request_id ASC`,
		args...,
	)
	if err != nil {
		return []AgentModelRequestRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentModelRequestRecord, 0)
	for rows.Next() {
		rec, serr := scanModelRequestRow(rows)
		if serr != nil {
			return []AgentModelRequestRecord{}, serr
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

// PrepareExternalAction 幂等登记外部动作（按 action_id 及 run_id 非空时的部分唯一索引去重）。
func (r *PostgresAgentReliabilityRepo) PrepareExternalAction(ctx context.Context, rec *AgentExternalActionRecord) (*AgentExternalActionRecord, bool, error) {
	if err := r.requireDB(); err != nil {
		return nil, false, err
	}
	if rec == nil || strings.TrimSpace(rec.ActionID) == "" || strings.TrimSpace(rec.SessionID) == "" || strings.TrimSpace(rec.TurnID) == "" || strings.TrimSpace(rec.ActionKind) == "" {
		return nil, false, fmt.Errorf("%w: action_id, session_id, turn_id and action_kind are required", ErrValidation)
	}
	status, err := normalizeExternalActionStatus(rec.Status)
	if err != nil {
		return nil, false, err
	}
	paramsSHA, err := normalizeSHA256Hex(rec.ParamsSHA256)
	if err != nil {
		return nil, false, err
	}
	receiptText, err := normalizeJSONObjectText(rec.ReceiptJSON)
	if err != nil {
		return nil, false, err
	}
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	createdAt := rec.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = now
	}
	actionID := strings.TrimSpace(rec.ActionID)
	runID := strings.TrimSpace(rec.RunID)
	actionKind := strings.TrimSpace(rec.ActionKind)
	targetSummary := strings.TrimSpace(rec.TargetSummary)

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	saved, err := scanExternalActionRow(r.pg.db.QueryRowContext(qCtx,
		`INSERT INTO agent_external_actions (
		     action_id, session_id, turn_id, run_id, owner_user_id,
		     action_kind, target_summary, params_sha256, approval_ref,
		     status, receipt_json, error_msg, created_at, updated_at
		 ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, $13, $14)
		 RETURNING action_id, session_id, turn_id, run_id, owner_user_id,
		           action_kind, target_summary, params_sha256, approval_ref,
		           status, receipt_json::text, error_msg, created_at, updated_at`,
		actionID, strings.TrimSpace(rec.SessionID), strings.TrimSpace(rec.TurnID), runID, strings.TrimSpace(rec.OwnerUserID),
		actionKind, targetSummary, paramsSHA, strings.TrimSpace(rec.ApprovalRef),
		status, receiptText, rec.ErrorMsg, createdAt, now,
	))
	if err == nil {
		return saved, true, nil
	}
	if isPGUniqueViolation(err) || errors.Is(err, ErrConflict) {
		if existing, gerr := r.GetExternalAction(qCtx, actionID); gerr == nil && existing != nil {
			return existing, false, nil
		}
		if runID != "" {
			if existing, ferr := r.FindExternalActionByRunDedup(qCtx, runID, actionKind, targetSummary, paramsSHA); ferr == nil && existing != nil {
				return existing, false, nil
			}
		}
	}
	return nil, false, err
}

// TransitionExternalAction 按允许源状态集合原子 CAS 推进外部动作状态机。
func (r *PostgresAgentReliabilityRepo) TransitionExternalAction(ctx context.Context, actionID string, allowedFrom []string, nextStatus string, receiptJSON json.RawMessage, errMsg string) (*AgentExternalActionRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	aid := strings.TrimSpace(actionID)
	if aid == "" || len(allowedFrom) == 0 {
		return nil, fmt.Errorf("%w: action_id and allowedFrom are required", ErrValidation)
	}
	next, err := normalizeExternalActionStatus(nextStatus)
	if err != nil {
		return nil, err
	}
	hasReceipt := len(bytesTrimSpace(receiptJSON)) > 0
	receiptText := "{}"
	if hasReceipt {
		receiptText, err = normalizeJSONObjectText(receiptJSON)
		if err != nil {
			return nil, err
		}
	}

	args := []any{aid, next, hasReceipt, receiptText, errMsg, time.Now().UTC()}
	fromPlaceholders := make([]string, 0, len(allowedFrom))
	for _, f := range allowedFrom {
		nf, ferr := normalizeExternalActionStatus(f)
		if ferr != nil {
			return nil, ferr
		}
		args = append(args, nf)
		fromPlaceholders = append(fromPlaceholders, fmt.Sprintf("$%d", len(args)))
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	saved, err := scanExternalActionRow(r.pg.db.QueryRowContext(qCtx,
		`UPDATE agent_external_actions
		 SET status = $2,
		     receipt_json = CASE WHEN $3 THEN $4::jsonb ELSE receipt_json END,
		     error_msg = CASE WHEN $5 <> '' THEN $5 ELSE error_msg END,
		     updated_at = $6
		 WHERE action_id = $1 AND status IN (`+strings.Join(fromPlaceholders, ",")+`)
		 RETURNING action_id, session_id, turn_id, run_id, owner_user_id,
		           action_kind, target_summary, params_sha256, approval_ref,
		           status, receipt_json::text, error_msg, created_at, updated_at`,
		args...,
	))
	if err == nil {
		return saved, nil
	}
	if errors.Is(err, ErrNotFound) {
		if existing, gerr := r.GetExternalAction(qCtx, aid); gerr == nil && existing != nil {
			return nil, fmt.Errorf("%w: cannot transition action %s from %s to %s", ErrInvalidActionTransition, aid, existing.Status, next)
		}
		return nil, ErrNotFound
	}
	return nil, err
}

func bytesTrimSpace(raw json.RawMessage) []byte {
	return []byte(strings.TrimSpace(string(raw)))
}

// GetExternalAction 按 action_id 查询外部动作记录。
func (r *PostgresAgentReliabilityRepo) GetExternalAction(ctx context.Context, actionID string) (*AgentExternalActionRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanExternalActionRow(r.pg.db.QueryRowContext(qCtx,
		`SELECT action_id, session_id, turn_id, run_id, owner_user_id,
		        action_kind, target_summary, params_sha256, approval_ref,
		        status, receipt_json::text, error_msg, created_at, updated_at
		 FROM agent_external_actions
		 WHERE action_id = $1`,
		strings.TrimSpace(actionID),
	))
}

// FindExternalActionByRunDedup 按 (run_id, action_kind, target_summary, params_sha256) 查询去重动作。
func (r *PostgresAgentReliabilityRepo) FindExternalActionByRunDedup(ctx context.Context, runID, actionKind, targetSummary, paramsSHA256 string) (*AgentExternalActionRecord, error) {
	if err := r.requireDB(); err != nil {
		return nil, err
	}
	rid := strings.TrimSpace(runID)
	if rid == "" {
		return nil, ErrNotFound
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanExternalActionRow(r.pg.db.QueryRowContext(qCtx,
		`SELECT action_id, session_id, turn_id, run_id, owner_user_id,
		        action_kind, target_summary, params_sha256, approval_ref,
		        status, receipt_json::text, error_msg, created_at, updated_at
		 FROM agent_external_actions
		 WHERE run_id = $1 AND action_kind = $2 AND target_summary = $3 AND params_sha256 = $4
		 LIMIT 1`,
		rid, strings.TrimSpace(actionKind), strings.TrimSpace(targetSummary), strings.ToLower(strings.TrimSpace(paramsSHA256)),
	))
}

// HasConsumedApprovalRef 检查单次审批引用是否已被任意外部动作消费（禁止跨恢复复用已消费单次审批）。
func (r *PostgresAgentReliabilityRepo) HasConsumedApprovalRef(ctx context.Context, approvalRef string) (bool, error) {
	if err := r.requireDB(); err != nil {
		return false, err
	}
	ref := strings.TrimSpace(approvalRef)
	if ref == "" {
		return false, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var cnt int
	err := r.pg.db.QueryRowContext(qCtx,
		`SELECT COUNT(1) FROM agent_external_actions
		 WHERE approval_ref = $1 AND status IN ('executing', 'succeeded', 'unknown', 'reconciled', 'manual_review')`,
		ref,
	).Scan(&cnt)
	if err != nil {
		return false, wrapDBError(err)
	}
	return cnt > 0, nil
}

// ListExternalActionsBySession 按 session_id（及可选 turn_id）查询外部动作账本（最新在前，永不返回 nil）。
func (r *PostgresAgentReliabilityRepo) ListExternalActionsBySession(ctx context.Context, sessionID, turnID string, limit int) ([]AgentExternalActionRecord, error) {
	if err := r.requireDB(); err != nil {
		return []AgentExternalActionRecord{}, err
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []AgentExternalActionRecord{}, fmt.Errorf("%w: session_id is required", ErrValidation)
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
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx,
		`SELECT action_id, session_id, turn_id, run_id, owner_user_id,
		        action_kind, target_summary, params_sha256, approval_ref,
		        status, receipt_json::text, error_msg, created_at, updated_at
		 FROM agent_external_actions
		 WHERE `+strings.Join(clauses, " AND ")+`
		 ORDER BY created_at DESC, action_id ASC
		 LIMIT $`+fmt.Sprintf("%d", len(args)),
		args...,
	)
	if err != nil {
		return []AgentExternalActionRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentExternalActionRecord, 0)
	for rows.Next() {
		rec, serr := scanExternalActionRow(rows)
		if serr != nil {
			return []AgentExternalActionRecord{}, serr
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}
