package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
)

var (
	reviewTargetKindPattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	reviewSHA256Pattern     = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
	validReviewVerdicts     = map[string]bool{
		"pass":         true,
		"revise":       true,
		"insufficient": true,
	}
	// ErrEvidenceReviewValidation 表示评审请求参数无效（HTTP 400）。
	ErrEvidenceReviewValidation = errors.New("证据核验评审参数无效")
)

// EvidenceGateError 表示提交门禁因缺少有效证据核验而 fail-closed 拦截。
type EvidenceGateError struct {
	Code string
	Msg  string
}

func (e *EvidenceGateError) Error() string {
	if e == nil {
		return ""
	}
	return e.Msg
}

// EvidenceReviewSHA256Hex 计算用于评审绑定与门禁校验的内容 SHA-256（小写十六进制，去首尾空白）。
func EvidenceReviewSHA256Hex(content string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(sum[:])
}

// EvidenceReviewCreateRequest 是 POST /api/agent/internal/evidence-reviews 的请求体。
type EvidenceReviewCreateRequest struct {
	ReviewID      string   `json:"review_id,omitempty"`
	SessionID     string   `json:"session_id"`
	TurnID        string   `json:"turn_id"`
	OwnerUserID   string   `json:"owner_user_id,omitempty"`
	TargetKind    string   `json:"target_kind"`
	ContentSHA256 string   `json:"content_sha256"`
	Verdict       string   `json:"verdict"`
	Findings      []string `json:"findings,omitempty"`
	EvidenceRefs  []string `json:"evidence_refs,omitempty"`
}

// AgentEvidenceReviewService 管理证据核验评审持久化与强制提交门禁校验。
type AgentEvidenceReviewService struct {
	tasks   *AgentSubagentTaskService
	plugins *AgentPluginSettingsService
}

// NewAgentEvidenceReviewService 创建证据核验评审服务实例。
func NewAgentEvidenceReviewService(tasks *AgentSubagentTaskService, plugins *AgentPluginSettingsService) *AgentEvidenceReviewService {
	return &AgentEvidenceReviewService{tasks: tasks, plugins: plugins}
}

// IsMandatoryEnabled 当 plugin_id="evidence-verifier" 启用且 config.mandatory==true 时返回 true。
func (s *AgentEvidenceReviewService) IsMandatoryEnabled(ctx context.Context) bool {
	required, err := s.mandatoryPolicy(ctx)
	return required || err != nil
}

func (s *AgentEvidenceReviewService) mandatoryPolicy(ctx context.Context) (bool, error) {
	unavailable := &EvidenceGateError{Code: "evidence_policy_unavailable", Msg: "证据复核策略不可用，已保留草稿并阻止提交"}
	if s == nil || s.plugins == nil {
		return false, unavailable
	}
	list, err := s.plugins.ListPlugins(ctx)
	if err != nil || list == nil {
		return false, unavailable
	}
	for _, p := range list.Plugins {
		if p.PluginID != AgentPluginIDEvidenceVerifier {
			continue
		}
		if !p.Enabled {
			return false, nil
		}
		mandatory, ok := p.Config["mandatory"].(bool)
		if !ok && p.Config["mandatory"] != nil {
			return false, unavailable
		}
		return mandatory, nil
	}
	return false, unavailable
}

// RecordReview 校验并持久化一条证据核验评审记录。
func (s *AgentEvidenceReviewService) RecordReview(ctx context.Context, req EvidenceReviewCreateRequest) (*store.AgentEvidenceReviewRecord, error) {
	if s == nil || s.tasks == nil {
		return nil, errors.New("证据核验评审服务未初始化")
	}
	sessionID := strings.TrimSpace(req.SessionID)
	turnID := strings.TrimSpace(req.TurnID)
	if sessionID == "" || turnID == "" {
		return nil, fmt.Errorf("%w: session_id 与 turn_id 不能为空", ErrEvidenceReviewValidation)
	}
	targetKind := strings.ToLower(strings.TrimSpace(req.TargetKind))
	if targetKind == "" {
		targetKind = "conclusion"
	}
	if !reviewTargetKindPattern.MatchString(targetKind) {
		return nil, fmt.Errorf("%w: 非法 target_kind %q", ErrEvidenceReviewValidation, req.TargetKind)
	}
	sha := strings.ToLower(strings.TrimSpace(req.ContentSHA256))
	if !reviewSHA256Pattern.MatchString(sha) {
		return nil, fmt.Errorf("%w: content_sha256 必须为 64 位十六进制字符串", ErrEvidenceReviewValidation)
	}
	verdict := strings.ToLower(strings.TrimSpace(req.Verdict))
	if !validReviewVerdicts[verdict] {
		return nil, fmt.Errorf("%w: verdict 必须是 pass/revise/insufficient", ErrEvidenceReviewValidation)
	}
	reviewID := strings.TrimSpace(req.ReviewID)
	if reviewID == "" {
		reviewID = "evr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
	} else if len(reviewID) > 64 {
		return nil, fmt.Errorf("%w: review_id 超过 64 字符", ErrEvidenceReviewValidation)
	}
	ownerUserID := strings.TrimSpace(req.OwnerUserID)
	if s.tasks.sessions != nil {
		if sess := s.tasks.sessions.Get(sessionID); sess != nil && strings.TrimSpace(sess.OwnerUserID) != "" {
			if ownerUserID != "" && ownerUserID != strings.TrimSpace(sess.OwnerUserID) {
				return nil, fmt.Errorf("%w: owner_user_id 与会话归属不一致", ErrSubagentTaskConflict)
			}
			ownerUserID = strings.TrimSpace(sess.OwnerUserID)
		}
	}
	// 若当前会话存在活跃回合，拒绝伪造其他 turn_id 写入评审记录（允许已结束回合的异步补报）。
	if Turns != nil {
		if live := Turns.Get(sessionID); live != nil && !live.Done() {
			if liveTID := strings.TrimSpace(live.TurnID()); liveTID != "" && liveTID != turnID {
				return nil, fmt.Errorf("%w: turn_id 与当前活跃回合不匹配", ErrSubagentTaskConflict)
			}
		}
	}
	findings := sanitizeStringList(req.Findings, 64, 1024)
	for i := range findings {
		findings[i] = SanitizeAuditText(findings[i])
	}
	refs := sanitizeStringList(req.EvidenceRefs, 64, 128)
	findingsJSON, _ := json.Marshal(findings)
	refsJSON, _ := json.Marshal(refs)
	rec := store.AgentEvidenceReviewRecord{
		ReviewID:         reviewID,
		SessionID:        sessionID,
		TurnID:           turnID,
		OwnerUserID:      ownerUserID,
		TargetKind:       targetKind,
		ContentSHA256:    sha,
		Verdict:          verdict,
		FindingsJSON:     findingsJSON,
		EvidenceRefsJSON: refsJSON,
		CreatedAt:        s.tasks.nowFn(),
	}

	if repo := s.tasks.activeRepo(); repo != nil {
		return repo.CreateEvidenceReview(ctx, &rec)
	}

	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	var maxRev int64
	for _, cur := range s.tasks.reviews {
		if cur.SessionID == rec.SessionID && cur.TurnID == rec.TurnID && cur.TargetKind == rec.TargetKind && cur.Revision > maxRev {
			maxRev = cur.Revision
		}
	}
	rec.Revision = maxRev + 1
	s.tasks.reviews = append(s.tasks.reviews, rec)
	if err := s.tasks.saveStandaloneLocked(); err != nil {
		s.tasks.reviews = s.tasks.reviews[:len(s.tasks.reviews)-1]
		return nil, err
	}
	cp := rec
	return &cp, nil
}

// ListReviewsForSession 查询指定会话（及可选 turn_id）的证据核验评审记录（最新在前）。
func (s *AgentEvidenceReviewService) ListReviewsForSession(ctx context.Context, sessionID, turnID string, limit int) ([]store.AgentEvidenceReviewRecord, error) {
	if s == nil || s.tasks == nil {
		return []store.AgentEvidenceReviewRecord{}, nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []store.AgentEvidenceReviewRecord{}, fmt.Errorf("%w: session_id 不能为空", ErrEvidenceReviewValidation)
	}
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	if repo := s.tasks.activeRepo(); repo != nil {
		return repo.ListEvidenceReviewsBySession(ctx, sid, turnID, limit)
	}
	tid := strings.TrimSpace(turnID)
	s.tasks.mu.RLock()
	out := make([]store.AgentEvidenceReviewRecord, 0)
	for _, rec := range s.tasks.reviews {
		if rec.SessionID != sid {
			continue
		}
		if tid != "" && rec.TurnID != tid {
			continue
		}
		out = append(out, rec)
	}
	s.tasks.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Revision != out[j].Revision {
			return out[i].Revision > out[j].Revision
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ReviewID > out[j].ReviewID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *AgentEvidenceReviewService) getLatestReview(ctx context.Context, sessionID, turnID, targetKind string) (*store.AgentEvidenceReviewRecord, error) {
	if repo := s.tasks.activeRepo(); repo != nil {
		return repo.GetLatestEvidenceReview(ctx, sessionID, turnID, targetKind)
	}
	reviews, err := s.ListReviewsForSession(ctx, sessionID, turnID, 200)
	if err != nil {
		return nil, err
	}
	tk := strings.ToLower(strings.TrimSpace(targetKind))
	for i := range reviews {
		if tk == "" || reviews[i].TargetKind == tk {
			return &reviews[i], nil
		}
	}
	return nil, store.ErrNotFound
}

// VerifySubmissionGate 在启用 mandatory 证据核验门禁时 fail-closed 校验最新评审记录。
// 要求 (session_id, turn_id, target_kind) 最新评审存在、content_sha256 完全匹配且 verdict=="pass"。
func (s *AgentEvidenceReviewService) VerifySubmissionGate(ctx context.Context, sessionID, turnID, targetKind, content string) error {
	required, err := s.mandatoryPolicy(ctx)
	if err != nil || !required {
		return err
	}
	return s.requirePassedReview(ctx, sessionID, turnID, targetKind, content)
}

func (s *AgentEvidenceReviewService) requirePassedReview(ctx context.Context, sessionID, turnID, targetKind, content string) error {
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" || s.tasks == nil {
		return &EvidenceGateError{
			Code: "evidence_review_context_missing",
			Msg:  "已开启强制证据核验门禁，但缺少 session_id 或 turn_id，拒绝外部发送",
		}
	}
	tk := strings.ToLower(strings.TrimSpace(targetKind))
	if tk == "" {
		tk = "conclusion"
	}
	wantSHA := EvidenceReviewSHA256Hex(content)
	latest, err := s.getLatestReview(ctx, sid, tid, tk)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &EvidenceGateError{
				Code: "evidence_review_missing",
				Msg:  fmt.Sprintf("已开启强制证据核验门禁，当前内容（target=%s）尚无评审记录，拒绝提交", tk),
			}
		}
		return &EvidenceGateError{
			Code: "evidence_review_unavailable",
			Msg:  "读取证据核验评审状态失败，按 fail-closed 策略拒绝提交",
		}
	}
	if !strings.EqualFold(strings.TrimSpace(latest.ContentSHA256), wantSHA) {
		return &EvidenceGateError{
			Code: "evidence_review_content_mutated",
			Msg:  "内容在证据核验通过后发生变更（content_sha256 不匹配），请重新核验后再提交",
		}
	}
	if latest.Verdict != "pass" {
		return &EvidenceGateError{
			Code: "evidence_review_not_passed",
			Msg:  fmt.Sprintf("证据核验未通过（verdict=%s），拒绝外部发送", latest.Verdict),
		}
	}
	return nil
}

// 每次无人值守任务使用独立会话。重发先定位该会话的原始复核回合，再读取该回合最新版本。
func (s *AgentService) verifyReportDelivery(ctx context.Context, sessionID, turnID, kind, content string) (string, error) {
	if s == nil || (s.EvidenceReviews == nil && s.PluginSettings == nil) {
		return "", nil
	}
	reviews := s.EvidenceReviews
	required, err := reviews.mandatoryPolicy(ctx)
	if err != nil || !required {
		return "", err
	}
	if turnID == "" {
		records, err := reviews.ListReviewsForSession(ctx, sessionID, "", 200)
		if err != nil {
			return "", &EvidenceGateError{Code: "evidence_review_unavailable", Msg: "无法读取报告复核记录，已阻止发送"}
		}
		for _, rec := range records {
			if rec.TargetKind == kind {
				turnID = rec.TurnID
				break
			}
		}
	}
	return turnID, reviews.requirePassedReview(ctx, sessionID, turnID, kind, content)
}

// 归档只保留摘要和 HTML。将渲染内容绑定到已通过的原文，重发时禁止替换摘要或附件。
func scheduleDeliveryContent(title, summary, html string) string {
	raw, _ := json.Marshal([]string{title, summary, html})
	return string(raw)
}

func (s *AgentService) authorizeScheduleReport(ctx context.Context, sessionID, turnID, md, title, summary, html string) error {
	tid, err := s.verifyReportDelivery(ctx, sessionID, turnID, "unattended_report", md)
	if err != nil || tid == "" {
		return err
	}
	_, err = s.EvidenceReviews.RecordReview(ctx, EvidenceReviewCreateRequest{
		SessionID: sessionID, TurnID: tid, TargetKind: "schedule_delivery", Verdict: "pass",
		ContentSHA256: EvidenceReviewSHA256Hex(scheduleDeliveryContent(title, summary, html)),
	})
	if err != nil {
		return &EvidenceGateError{Code: "evidence_review_unavailable", Msg: "无法保存报告复核绑定，已阻止发送"}
	}
	return nil
}
