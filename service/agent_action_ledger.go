package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

const (
	ActionKindWeComNotify = "send_wecom_notification"
	ActionKindRemediation = "remediation"
	ActionKindK8sWrite    = "k8s_write"
	ActionKindHostExec    = "host_exec"
)

var (
	// ErrExternalActionUnknownNoAutoRetry 表示动作处于 unknown 或 manual_review，严禁自动重发。
	ErrExternalActionUnknownNoAutoRetry = errors.New("external action status is unknown or manual_review; automatic retry forbidden")
	// ErrExternalActionInProgress 表示相同外部动作正在执行中，拒绝并发重复执行。
	ErrExternalActionInProgress = errors.New("external action is already executing")
	// ErrApprovalRefAlreadyConsumed 表示单次审批引用已被消费，禁止跨恢复继承或复用。
	ErrApprovalRefAlreadyConsumed = errors.New("single-use approval reference already consumed")
)

// allowedActionTransitions 定义严格外部动作状态机合法边：
// prepared -> executing -> succeeded | failed | unknown -> reconciled | manual_review
var allowedActionTransitions = map[string][]string{
	store.AgentExternalActionStatusExecuting:    {store.AgentExternalActionStatusPrepared},
	store.AgentExternalActionStatusSucceeded:    {store.AgentExternalActionStatusExecuting},
	store.AgentExternalActionStatusFailed:       {store.AgentExternalActionStatusPrepared, store.AgentExternalActionStatusExecuting},
	store.AgentExternalActionStatusUnknown:      {store.AgentExternalActionStatusExecuting},
	store.AgentExternalActionStatusReconciled:   {store.AgentExternalActionStatusUnknown},
	store.AgentExternalActionStatusManualReview: {store.AgentExternalActionStatusPrepared, store.AgentExternalActionStatusUnknown},
}

// IsValidActionTransition 判断外部动作状态机转换是否合法。
func IsValidActionTransition(from, to string) bool {
	sources, ok := allowedActionTransitions[strings.ToLower(strings.TrimSpace(to))]
	if !ok {
		return false
	}
	f := strings.ToLower(strings.TrimSpace(from))
	for _, s := range sources {
		if s == f {
			return true
		}
	}
	return false
}

// PrepareExternalActionInput 准备登记一条外部动作的输入（敏感参数仅传摘要，绝不落原文）。
type PrepareExternalActionInput struct {
	ActionID        string `json:"action_id,omitempty"`
	SessionID       string `json:"session_id"`
	TurnID          string `json:"turn_id"`
	RunID           string `json:"run_id,omitempty"`
	OwnerUserID     string `json:"owner_user_id,omitempty"`
	ActionKind      string `json:"action_kind"`
	TargetSummary   string `json:"target_summary,omitempty"`
	ParamsSHA256    string `json:"params_sha256,omitempty"`
	ApprovalRef     string `json:"approval_ref,omitempty"`
	LeaseGeneration int64  `json:"lease_generation,omitempty"`
}

// TransitionExternalActionInput 推进外部动作状态机的输入。
type TransitionExternalActionInput struct {
	ActionID        string          `json:"action_id"`
	NextStatus      string          `json:"status"`
	Receipt         json.RawMessage `json:"receipt,omitempty"`
	ErrorMsg        string          `json:"error_msg,omitempty"`
	LeaseGeneration int64           `json:"lease_generation,omitempty"`
}

// ReconcileActionInput 对 unknown 状态的自愈/K8s 写动作执行实时状态回读对账或转人工复核。
type ReconcileActionInput struct {
	ActionID         string
	ReadLiveState    func(ctx context.Context) (confirmed bool, receipt json.RawMessage, err error)
	FreshApprovalRef string
}

// AgentActionLedgerService 外部动作账本服务（支持 HA PostgreSQL 与单机内存回退）。
type AgentActionLedgerService struct {
	repo store.AgentReliabilityRepository

	mu                 sync.Mutex
	actions            map[string]*store.AgentExternalActionRecord
	runDedupIndex      map[string]string
	unknownGuard       map[string]string
	consumedApprovals  map[string]string
	receiptPersistHook func(actionID string) error
}

// NewAgentActionLedgerService 创建外部动作账本服务。
func NewAgentActionLedgerService(repo store.AgentReliabilityRepository) *AgentActionLedgerService {
	return &AgentActionLedgerService{
		repo:              repo,
		actions:           make(map[string]*store.AgentExternalActionRecord),
		runDedupIndex:     make(map[string]string),
		unknownGuard:      make(map[string]string),
		consumedApprovals: make(map[string]string),
	}
}

// ComputeParamsSHA256 计算外部动作参数的确定性 SHA-256 摘要（绝不存储参数原文）。
func ComputeParamsSHA256(params any) string {
	raw, err := json.Marshal(params)
	if err != nil {
		raw = []byte(fmt.Sprint(params))
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SanitizeActionTargetSummary 清洗并截断目标摘要（去除 webhook key/token/密码，限制 <=256 字符）。
func SanitizeActionTargetSummary(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	clean = wecomSecretQueryRe.ReplaceAllString(clean, "${1}***")
	clean = strings.ReplaceAll(clean, "\r", " ")
	clean = strings.ReplaceAll(clean, "\n", " ")
	if utf8.RuneCountInString(clean) > 256 {
		runes := []rune(clean)
		clean = string(runes[:256])
	}
	return strings.TrimSpace(clean)
}

var sensitiveReceiptKeyTokens = []string{
	"api_key", "apikey", "password", "passwd", "secret", "token", "authorization",
	"webhook_url", "webhook", "private_key", "passphrase", "stringdata", "raw_content",
}

func isSensitiveReceiptKey(k string) bool {
	low := strings.ToLower(strings.TrimSpace(k))
	if low == "key" || low == "data" || low == "content" || low == "body" {
		return true
	}
	for _, tok := range sensitiveReceiptKeyTokens {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func sanitizeReceiptValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveReceiptKey(k) {
				out[k] = "[redacted]"
				continue
			}
			out[k] = sanitizeReceiptValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = sanitizeReceiptValue(item)
		}
		return out
	case string:
		return wecomSecretQueryRe.ReplaceAllString(val, "${1}***")
	default:
		return val
	}
}

// SanitizeActionReceipt 剥离回执中的敏感明文键与查询密钥，确保账本仅保存零明文回执。
func SanitizeActionReceipt(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage(`{}`), nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return nil, fmt.Errorf("%w: receipt must be a valid JSON object", store.ErrValidation)
	}
	sanitized := sanitizeReceiptValue(obj)
	out, err := json.Marshal(sanitized)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}

func buildRunDedupKey(runID, actionKind, targetSummary, paramsSHA string) string {
	return strings.TrimSpace(runID) + "\x00" + strings.TrimSpace(actionKind) + "\x00" +
		strings.TrimSpace(targetSummary) + "\x00" + strings.ToLower(strings.TrimSpace(paramsSHA))
}

func buildDeterministicActionID(in PrepareExternalActionInput, targetSummary, paramsSHA string) string {
	if id := strings.TrimSpace(in.ActionID); id != "" {
		return id
	}
	basis := strings.Join([]string{
		strings.TrimSpace(in.SessionID),
		strings.TrimSpace(in.TurnID),
		strings.TrimSpace(in.RunID),
		strings.TrimSpace(in.ActionKind),
		targetSummary,
		paramsSHA,
	}, "|")
	sum := sha256.Sum256([]byte(basis))
	return "act_" + hex.EncodeToString(sum[:20])
}

// VerifyApprovalRefNotConsumed 校验单次审批引用尚未被任何已执行/已终结动作消费。
func (s *AgentActionLedgerService) VerifyApprovalRefNotConsumed(ctx context.Context, approvalRef string) error {
	ref := strings.TrimSpace(approvalRef)
	if s == nil || ref == "" {
		return nil
	}
	if s.repo != nil {
		used, err := s.repo.HasConsumedApprovalRef(ctx, ref)
		if err != nil {
			return err
		}
		if used {
			return ErrApprovalRefAlreadyConsumed
		}
		return nil
	}
	s.mu.Lock()
	_, used := s.consumedApprovals[ref]
	s.mu.Unlock()
	if used {
		return ErrApprovalRefAlreadyConsumed
	}
	return nil
}

// Prepare 在执行外部动作前登记 prepared 记录；命中同 action_id 或同 run 去重键时返回既有记录与 created=false。
func (s *AgentActionLedgerService) Prepare(ctx context.Context, in PrepareExternalActionInput) (*store.AgentExternalActionRecord, bool, error) {
	if s == nil {
		return nil, false, errors.New("action ledger service 未初始化")
	}
	sid := strings.TrimSpace(in.SessionID)
	tid := strings.TrimSpace(in.TurnID)
	kind := strings.TrimSpace(in.ActionKind)
	if sid == "" || tid == "" || kind == "" {
		return nil, false, fmt.Errorf("%w: session_id, turn_id and action_kind are required", store.ErrValidation)
	}
	if in.LeaseGeneration > 0 {
		if err := VerifyTurnLeaseGeneration(ctx, sid, tid, in.LeaseGeneration); err != nil {
			return nil, false, err
		}
	}
	targetSummary := SanitizeActionTargetSummary(in.TargetSummary)
	paramsSHA := strings.ToLower(strings.TrimSpace(in.ParamsSHA256))
	actionID := buildDeterministicActionID(in, targetSummary, paramsSHA)
	runID := strings.TrimSpace(in.RunID)
	approvalRef := strings.TrimSpace(in.ApprovalRef)

	// 若动作已落入本进程 unknown 保护表，立即禁止重复准备/重发
	s.mu.Lock()
	if reason, blocked := s.unknownGuard[actionID]; blocked {
		s.mu.Unlock()
		return &store.AgentExternalActionRecord{
			ActionID:      actionID,
			SessionID:     sid,
			TurnID:        tid,
			RunID:         runID,
			ActionKind:    kind,
			TargetSummary: targetSummary,
			ParamsSHA256:  paramsSHA,
			Status:        store.AgentExternalActionStatusUnknown,
			ErrorMsg:      reason,
		}, false, nil
	}
	s.mu.Unlock()

	rec := &store.AgentExternalActionRecord{
		ActionID:      actionID,
		SessionID:     sid,
		TurnID:        tid,
		RunID:         runID,
		OwnerUserID:   strings.TrimSpace(in.OwnerUserID),
		ActionKind:    kind,
		TargetSummary: targetSummary,
		ParamsSHA256:  paramsSHA,
		ApprovalRef:   approvalRef,
		Status:        store.AgentExternalActionStatusPrepared,
		ReceiptJSON:   json.RawMessage(`{}`),
	}

	if s.repo != nil {
		// 先检查单次审批引用是否已被其他动作消费（同 action_id 重入允许读取原记录）
		if approvalRef != "" {
			if existing, gerr := s.repo.GetExternalAction(ctx, actionID); gerr == nil && existing != nil {
				return existing, false, nil
			}
			if err := s.VerifyApprovalRefNotConsumed(ctx, approvalRef); err != nil {
				return nil, false, err
			}
		}
		return s.repo.PrepareExternalAction(ctx, rec)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.actions[actionID]; ok {
		cp := *existing
		return &cp, false, nil
	}
	if runID != "" {
		dk := buildRunDedupKey(runID, kind, targetSummary, paramsSHA)
		if existingID, ok := s.runDedupIndex[dk]; ok {
			if existing, exists := s.actions[existingID]; exists {
				cp := *existing
				return &cp, false, nil
			}
		}
	}
	if approvalRef != "" {
		if _, used := s.consumedApprovals[approvalRef]; used {
			return nil, false, ErrApprovalRefAlreadyConsumed
		}
	}
	now := time.Now().UTC()
	rec.CreatedAt = now
	rec.UpdatedAt = now
	cp := *rec
	s.actions[actionID] = &cp
	if runID != "" {
		s.runDedupIndex[buildRunDedupKey(runID, kind, targetSummary, paramsSHA)] = actionID
	}
	out := cp
	return &out, true, nil
}

// Transition 按严格状态机推进外部动作状态，并清洗回执去除敏感明文。
func (s *AgentActionLedgerService) Transition(ctx context.Context, in TransitionExternalActionInput) (*store.AgentExternalActionRecord, error) {
	if s == nil {
		return nil, errors.New("action ledger service 未初始化")
	}
	aid := strings.TrimSpace(in.ActionID)
	next := strings.ToLower(strings.TrimSpace(in.NextStatus))
	allowedFrom, ok := allowedActionTransitions[next]
	if aid == "" || !ok {
		return nil, fmt.Errorf("%w: invalid action_id or target status %q", store.ErrValidation, in.NextStatus)
	}
	sanitizedReceipt, err := SanitizeActionReceipt(in.Receipt)
	if err != nil {
		return nil, err
	}
	cleanErrMsg := SanitizeActionTargetSummary(in.ErrorMsg)

	if in.LeaseGeneration > 0 {
		existing, gerr := s.Get(ctx, aid)
		if gerr != nil {
			return nil, gerr
		}
		if ferr := VerifyTurnLeaseGeneration(ctx, existing.SessionID, existing.TurnID, in.LeaseGeneration); ferr != nil {
			return nil, ferr
		}
	}

	if next == store.AgentExternalActionStatusSucceeded {
		s.mu.Lock()
		hook := s.receiptPersistHook
		s.mu.Unlock()
		if hook != nil {
			if herr := hook(aid); herr != nil {
				return nil, herr
			}
		}
	}

	if s.repo != nil {
		updated, terr := s.repo.TransitionExternalAction(ctx, aid, allowedFrom, next, sanitizedReceipt, cleanErrMsg)
		if terr == nil {
			if next == store.AgentExternalActionStatusUnknown {
				s.mu.Lock()
				s.unknownGuard[aid] = cleanErrMsg
				s.mu.Unlock()
			} else if next == store.AgentExternalActionStatusReconciled || next == store.AgentExternalActionStatusManualReview {
				s.mu.Lock()
				delete(s.unknownGuard, aid)
				s.mu.Unlock()
			}
		}
		return updated, terr
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	existing, exists := s.actions[aid]
	if !exists {
		return nil, store.ErrNotFound
	}
	if !IsValidActionTransition(existing.Status, next) {
		return nil, fmt.Errorf("%w: cannot transition action %s from %s to %s", store.ErrInvalidActionTransition, aid, existing.Status, next)
	}
	existing.Status = next
	if len(in.Receipt) > 0 {
		existing.ReceiptJSON = sanitizedReceipt
	}
	if cleanErrMsg != "" {
		existing.ErrorMsg = cleanErrMsg
	}
	existing.UpdatedAt = time.Now().UTC()
	if existing.ApprovalRef != "" && next == store.AgentExternalActionStatusExecuting {
		s.consumedApprovals[existing.ApprovalRef] = aid
	}
	if next == store.AgentExternalActionStatusUnknown {
		s.unknownGuard[aid] = cleanErrMsg
	} else if next == store.AgentExternalActionStatusReconciled || next == store.AgentExternalActionStatusManualReview {
		delete(s.unknownGuard, aid)
	}
	cp := *existing
	return &cp, nil
}

// Get 按 action_id 查询外部动作记录。
func (s *AgentActionLedgerService) Get(ctx context.Context, actionID string) (*store.AgentExternalActionRecord, error) {
	if s == nil {
		return nil, errors.New("action ledger service 未初始化")
	}
	aid := strings.TrimSpace(actionID)
	if aid == "" {
		return nil, fmt.Errorf("%w: action_id is required", store.ErrValidation)
	}
	if s.repo != nil {
		return s.repo.GetExternalAction(ctx, aid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.actions[aid]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *rec
	return &cp, nil
}

// ListBySession 按 session_id（及可选 turn_id）列出外部动作账本记录。
func (s *AgentActionLedgerService) ListBySession(ctx context.Context, sessionID, turnID string, limit int) ([]store.AgentExternalActionRecord, error) {
	if s == nil {
		return []store.AgentExternalActionRecord{}, errors.New("action ledger service 未初始化")
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []store.AgentExternalActionRecord{}, fmt.Errorf("%w: session_id is required", store.ErrValidation)
	}
	if s.repo != nil {
		return s.repo.ListExternalActionsBySession(ctx, sid, turnID, limit)
	}
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	tid := strings.TrimSpace(turnID)
	s.mu.Lock()
	out := make([]store.AgentExternalActionRecord, 0)
	for _, rec := range s.actions {
		if rec.SessionID != sid {
			continue
		}
		if tid != "" && rec.TurnID != tid {
			continue
		}
		out = append(out, *rec)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ActionID < out[j].ActionID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// FinalizeWeComSucceeded 在企微发送成功后落库 succeeded 回执；
// 若回执写入失败，强制转入 unknown 状态（并在内存加锁防重发），严禁自动重发。
func (s *AgentActionLedgerService) FinalizeWeComSucceeded(ctx context.Context, actionID string, receipt map[string]any) (*store.AgentExternalActionRecord, error) {
	return s.finalizeSucceeded(ctx, actionID, receipt)
}

func (s *AgentActionLedgerService) finalizeSucceeded(ctx context.Context, actionID string, receipt map[string]any) (*store.AgentExternalActionRecord, error) {
	raw, _ := json.Marshal(receipt)
	rec, err := s.Transition(ctx, TransitionExternalActionInput{
		ActionID:   actionID,
		NextStatus: store.AgentExternalActionStatusSucceeded,
		Receipt:    raw,
	})
	if err == nil {
		return rec, nil
	}
	// 发送已成功但回执写库失败：标记为 unknown，禁止自动重发
	reason := "post-send receipt write failed: " + SanitizeActionTargetSummary(err.Error())
	logger.Warn(fmt.Sprintf("agent action-ledger: 外部动作已执行但回执写入失败，标记为 unknown action=%s", actionID))
	s.mu.Lock()
	s.unknownGuard[strings.TrimSpace(actionID)] = reason
	s.mu.Unlock()
	uCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	unk, uerr := s.Transition(uCtx, TransitionExternalActionInput{
		ActionID:   actionID,
		NextStatus: store.AgentExternalActionStatusUnknown,
		ErrorMsg:   reason,
	})
	if uerr == nil && unk != nil {
		return unk, fmt.Errorf("%w: %s", ErrExternalActionUnknownNoAutoRetry, reason)
	}
	return &store.AgentExternalActionRecord{
		ActionID: strings.TrimSpace(actionID),
		Status:   store.AgentExternalActionStatusUnknown,
		ErrorMsg: reason,
	}, fmt.Errorf("%w: %s", ErrExternalActionUnknownNoAutoRetry, reason)
}

// ReconcileOrMarkManualReview 对自愈/K8s 写动作执行实时状态回读对账：
//   - 绝不继承或复用已消费的单次审批引用；
//   - 若动作仍停留在 executing，先转为 unknown；
//   - 调用 ReadLiveState 直读实时 K8s API（非缓存）：确认已落地 -> reconciled，无法确认或出错 -> manual_review。
func (s *AgentActionLedgerService) ReconcileOrMarkManualReview(ctx context.Context, in ReconcileActionInput) (*store.AgentExternalActionRecord, error) {
	if s == nil {
		return nil, errors.New("action ledger service 未初始化")
	}
	aid := strings.TrimSpace(in.ActionID)
	if aid == "" {
		return nil, fmt.Errorf("%w: action_id is required", store.ErrValidation)
	}
	rec, err := s.Get(ctx, aid)
	if err != nil {
		return nil, err
	}
	// 严禁复用已消费的单次审批引用
	if fresh := strings.TrimSpace(in.FreshApprovalRef); fresh != "" {
		if fresh == strings.TrimSpace(rec.ApprovalRef) {
			return nil, ErrApprovalRefAlreadyConsumed
		}
		if err := s.VerifyApprovalRefNotConsumed(ctx, fresh); err != nil {
			return nil, err
		}
	}
	if rec.Status == store.AgentExternalActionStatusSucceeded ||
		rec.Status == store.AgentExternalActionStatusReconciled ||
		rec.Status == store.AgentExternalActionStatusManualReview {
		return rec, nil
	}
	if rec.Status == store.AgentExternalActionStatusExecuting {
		rec, err = s.Transition(ctx, TransitionExternalActionInput{
			ActionID:   aid,
			NextStatus: store.AgentExternalActionStatusUnknown,
			ErrorMsg:   "execution outcome unconfirmed before reconcile",
		})
		if err != nil {
			return nil, err
		}
	}
	if rec.Status != store.AgentExternalActionStatusUnknown {
		return nil, fmt.Errorf("%w: action %s in status %s cannot be reconciled", store.ErrInvalidActionTransition, aid, rec.Status)
	}
	if in.ReadLiveState == nil {
		return s.Transition(ctx, TransitionExternalActionInput{
			ActionID:   aid,
			NextStatus: store.AgentExternalActionStatusManualReview,
			ErrorMsg:   "live state reader unavailable; manual review required (consumed approval not inherited)",
		})
	}
	confirmed, liveReceipt, readErr := in.ReadLiveState(ctx)
	if readErr != nil || !confirmed {
		msg := "live target state unconfirmed; manual review required (consumed approval not inherited)"
		if readErr != nil {
			msg = "live state probe failed (" + SanitizeActionTargetSummary(readErr.Error()) + "); manual review required"
		}
		return s.Transition(ctx, TransitionExternalActionInput{
			ActionID:   aid,
			NextStatus: store.AgentExternalActionStatusManualReview,
			Receipt:    liveReceipt,
			ErrorMsg:   msg,
		})
	}
	return s.Transition(ctx, TransitionExternalActionInput{
		ActionID:   aid,
		NextStatus: store.AgentExternalActionStatusReconciled,
		Receipt:    liveReceipt,
	})
}

// buildWeComTargetSummary 生成脱敏的企微目标摘要（按 ID 排序，不含原始 webhook key）。
func buildWeComTargetSummary(targets []WeComTarget) string {
	parts := make([]string, 0, len(targets))
	for _, t := range targets {
		id := strings.TrimSpace(t.ID)
		if id == "" {
			id = strings.TrimSpace(t.MaskedURL)
		}
		if id != "" {
			parts = append(parts, id)
		}
	}
	sort.Strings(parts)
	return SanitizeActionTargetSummary(strings.Join(parts, ","))
}
