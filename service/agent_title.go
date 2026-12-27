package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== 会话标题智能总结与存量自动回填 =====

const (
	agentTitleHTTPTimeout    = 18 * time.Second
	agentTitleRetryCooldown  = 10 * time.Minute
	agentTitleBackfillBatch  = 50
	agentTitleBackfillPacing = 250 * time.Millisecond
)

const agentTitleSystemPrompt = `你是 Kubernetes 智能运维平台的会话标题提炼器。请把给定的对话提炼为一个简练、准确的中文技术标题。
严格遵守以下规则：
1. 长度控制在 6 到 16 个字（保留关键英文组件/服务/命名空间/告警名，如 MQ、Pod、OOM、order-svc、InstanceDown）；
2. 直击核心排查对象或意图，删掉“你去看下/帮我看看/请问/我有个”等口语赘词；
3. 只输出标题纯文本本身，严禁带引号、书名号、句末标点、Markdown 符号、换行或“标题：”前缀。`

// agentTitleHTTPClient 复用直连 LLM 客户端实例，保留包级变量以兼容单测 swapHTTPTransport 注入。
var agentTitleHTTPClient = agentDirectHTTPClient

func stripAttachmentNote(s string) string {
	if idx := strings.Index(s, "[已上传附件至工作区："); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

// sanitizeGeneratedTitle 清洗模型输出，剥离常见的引号、前缀、Markdown 标记与句末标点
func sanitizeGeneratedTitle(raw string) string {
	var firstLine string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			firstLine = line
			break
		}
	}
	if firstLine == "" {
		return ""
	}
	t := strings.TrimLeft(firstLine, "#*-•> \t")
	for _, prefix := range []string{
		"会话标题：", "会话标题:", "对话标题：", "对话标题:",
		"标题：", "标题:", "主题：", "主题:", "总结：", "总结:",
		"Title:", "title:",
	} {
		if strings.HasPrefix(t, prefix) {
			t = strings.TrimSpace(strings.TrimPrefix(t, prefix))
		}
	}
	const quoteChars = "\"'`“”‘’「」『』《》 \t"
	const trailPunct = "。！!？?，,；;：:…~～. \t"
	for i := 0; i < 3; i++ {
		t = strings.Trim(t, quoteChars)
		t = strings.TrimRight(t, trailPunct)
	}
	for _, pair := range [][2]string{{"【", "】"}, {"[", "]"}, {"（", "）"}, {"(", ")"}} {
		if strings.HasPrefix(t, pair[0]) && strings.HasSuffix(t, pair[1]) {
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(t, pair[0]), pair[1]))
			if inner != "" && !strings.Contains(inner, pair[0]) && !strings.Contains(inner, pair[1]) {
				t = inner
			}
		}
	}
	t = collapseWhitespace(t)
	runes := []rune(t)
	if len(runes) < 2 {
		return ""
	}
	if len(runes) > 24 {
		return string(runes[:22]) + "…"
	}
	return t
}

// summarizeSessionTitleViaLLM 直接调用 Anthropic 兼容 /v1/messages 生成会话标题（兼容 SSE 流式与 JSON 响应）
func summarizeSessionTitleViaLLM(ctx context.Context, creds *AgentCredentials, userMsg, assistantMsg string) (string, error) {
	if creds == nil {
		return "", errString("未提供可用模型凭据")
	}
	userSnippet := truncatePlainRunes(collapseWhitespace(stripAttachmentNote(userMsg)), 500)
	if userSnippet == "" {
		return "", errString("用户提问内容为空")
	}
	promptBody := "用户提问：" + userSnippet
	if assistantSnippet := truncatePlainRunes(collapseWhitespace(assistantMsg), 400); assistantSnippet != "" {
		promptBody += "\n助手回复摘要：" + assistantSnippet
	}

	rawText, err := CallAnthropicDirect(ctx, creds, DirectLLMRequest{
		SystemPrompt: agentTitleSystemPrompt,
		UserPrompt:   promptBody,
		MaxTokens:    1536,
		Timeout:      agentTitleHTTPTimeout,
		HTTPClient:   agentTitleHTTPClient,
	})
	if err != nil {
		return "", err
	}
	cleaned := sanitizeGeneratedTitle(rawText)
	if cleaned == "" {
		return "", errString("模型未返回有效标题文本")
	}
	return cleaned, nil
}

// resolveTitleCredsCandidates 按优先级列出可用于标题总结的候选凭据（按 ProviderID 去重）：
// 按量/本地供应商优先（会话自身 → 对话默认 → 其余已启用），订阅制套餐后置兜底，避免后台批量请求触发套餐频控或合规限制。
func (s *AgentService) resolveTitleCredsCandidates(sess *AgentSession) []*AgentCredentials {
	return ResolveDirectLLMCredentials(s, sess)
}

// summarizeSessionAsync 异步总结单个会话标题；若回合仍在流式进行中则通过 safeEmit 推送 title_updated
func (s *AgentService) summarizeSessionAsync(
	sessionID string,
	creds *AgentCredentials,
	userMsg, assistantMsg string,
	safeEmit func(event string, data json.RawMessage),
) {
	if s == nil || s.Sessions == nil || s.titleSummarizer == nil {
		return
	}
	cur := s.Sessions.Get(sessionID)
	if cur == nil || cur.TitleSource == AgentTitleSourceManual || cur.TitleSource == AgentTitleSourceAI {
		return
	}
	var pool []*AgentCredentials
	if creds != nil && creds.ProviderID != "" && creds.ProviderID != "shell" {
		pool = append(pool, creds)
	}
	for _, c := range s.resolveTitleCredsCandidates(cur) {
		if len(pool) == 0 || pool[0].ProviderID != c.ProviderID {
			pool = append(pool, c)
		}
	}
	var title string
	for _, candidate := range pool {
		got, err := s.titleSummarizer(context.Background(), candidate, userMsg, assistantMsg)
		if err == nil && got != "" {
			title = got
			break
		}
	}
	if title == "" {
		return
	}
	if s.Sessions.SetSmartTitle(sessionID, title, AgentTitleSourceAI) && safeEmit != nil {
		payload, _ := json.Marshal(map[string]string{
			"session_id": sessionID,
			"title":      title,
		})
		safeEmit("title_updated", payload)
	}
}

func extractFirstTurnSnippets(raw json.RawMessage, fallbackTitle string) (userMsg, assistantMsg string, ruleOnly bool) {
	var payload struct {
		Messages []struct {
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"messages"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &payload) == nil && len(payload.Messages) > 0 {
		var firstAnyUser string
		for i, m := range payload.Messages {
			txt := stripAttachmentNote(m.Text)
			if m.Role != "user" || txt == "" {
				continue
			}
			if firstAnyUser == "" {
				firstAnyUser = txt
			}
			if strings.HasPrefix(txt, "!") || isTrivialGreeting(txt) {
				continue
			}
			userMsg = txt
			fb := strings.TrimSuffix(collapseWhitespace(stripAttachmentNote(fallbackTitle)), "…")
			if fb != "" && !strings.Contains(collapseWhitespace(txt), fb) {
				userMsg = fb + "；" + txt
			}
			for j := i + 1; j < len(payload.Messages); j++ {
				if payload.Messages[j].Role == "assistant" && strings.TrimSpace(payload.Messages[j].Text) != "" {
					assistantMsg = strings.TrimSpace(payload.Messages[j].Text)
					break
				}
			}
			return userMsg, assistantMsg, false
		}
		if firstAnyUser != "" {
			return firstAnyUser, "", true
		}
	}
	fb := stripAttachmentNote(fallbackTitle)
	if strings.HasPrefix(fb, "!") || isTrivialGreeting(fb) {
		return fb, "", true
	}
	return fb, "", false
}

// TriggerTitleBackfill 触发存量未总结会话的后台单协程串行补齐，返回本次待处理会话数
func (s *AgentService) TriggerTitleBackfill(forceRetry bool) int {
	if s == nil || s.Sessions == nil {
		return 0
	}
	if !forceRetry {
		if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
			lctx, lcancel := context.WithTimeout(context.Background(), 2*time.Second)
			ok, err := rt.Redis.AcquireLock(lctx, store.RedisKeyAgentTitleBackfillLock(), uuid.NewString(), 30*time.Second)
			lcancel()
			if err == nil && !ok {
				return 0
			}
		}
	}
	allPending := s.Sessions.PendingTitleSessions(0)
	if len(allPending) == 0 {
		return 0
	}

	now := time.Now()
	s.titleBackfillMu.Lock()
	if s.titleBackfillAttempted == nil {
		s.titleBackfillAttempted = map[string]time.Time{}
	}
	if forceRetry {
		s.titleBackfillAttempted = map[string]time.Time{}
	}
	var candidates []*AgentSession
	for _, sess := range allPending {
		// 纯直通命令或无 SDK transcript 的寒暄直接同步走规则归整，无需排队调模型
		if sess.SdkSessionID == "" && (strings.HasPrefix(strings.TrimSpace(sess.Title), "!") || isTrivialGreeting(sess.Title)) {
			cleaned, _ := CleanInitialTitle(sess.Title, sess.Kind)
			if cleaned != "" {
				s.Sessions.SetSmartTitle(sess.ID, cleaned, AgentTitleSourceRule)
			}
			continue
		}
		if last, ok := s.titleBackfillAttempted[sess.ID]; ok && !forceRetry && now.Sub(last) < agentTitleRetryCooldown {
			continue
		}
		candidates = append(candidates, sess)
		if len(candidates) >= agentTitleBackfillBatch {
			break
		}
	}
	s.titleBackfillMu.Unlock()

	if len(candidates) == 0 || s.titleSummarizer == nil {
		return 0
	}
	if !s.titleBackfillRunning.CompareAndSwap(false, true) {
		return len(candidates)
	}
	if forceRetry {
		if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
			lctx, lcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = rt.Redis.Client().Set(lctx, store.RedisKeyAgentTitleBackfillLock(), uuid.NewString(), 30*time.Second).Err()
			lcancel()
		}
	}

	go func(items []*AgentSession) {
		defer s.titleBackfillRunning.Store(false)
		deadProviders := map[string]bool{}
		for idx, item := range items {
			cur := s.Sessions.Get(item.ID)
			if cur == nil || cur.TitleSource != "" || !isHumanSummarizableSession(cur) {
				continue
			}
			msgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			rawMsgs, _ := s.SessionMessagesAuthorized(msgCtx, cur.ID, SessionMessagesAuth{InternalPurpose: "title_backfill"})
			cancel()

			userSnippet, assistantSnippet, ruleOnly := extractFirstTurnSnippets(rawMsgs, cur.Title)
			if ruleOnly {
				cleaned, _ := CleanInitialTitle(userSnippet, cur.Kind)
				if cleaned != "" {
					s.Sessions.SetSmartTitle(cur.ID, cleaned, AgentTitleSourceRule)
				}
				continue
			}

			credPool := s.resolveTitleCredsCandidates(cur)
			if len(credPool) == 0 {
				s.recordTitleAttempt(cur.ID)
				break
			}

			var title string
			triedAny := false
			for _, creds := range credPool {
				if deadProviders[creds.ProviderID] {
					continue
				}
				triedAny = true
				got, err := s.titleSummarizer(context.Background(), creds, userSnippet, assistantSnippet)
				if err == nil && got != "" {
					title = got
					break
				}
				deadProviders[creds.ProviderID] = true
				if err != nil {
					logger.Warn(fmt.Sprintf("存量会话标题总结供应商不可用(%s/%s): %v", creds.ProviderName, creds.ProviderID, err))
				}
			}

			if !triedAny {
				// 本轮所有已启用 Provider 均已探测不可达，对其余候选统一记入冷却避免刷屏重试
				for _, rest := range items[idx:] {
					s.recordTitleAttempt(rest.ID)
				}
				logger.Warn("存量会话标题总结本轮中止：所有已启用模型端点当前均不可达，已保留规则精简标题")
				break
			}
			if title == "" {
				s.recordTitleAttempt(cur.ID)
				continue
			}
			s.Sessions.SetSmartTitle(cur.ID, title, AgentTitleSourceAI)
			if idx+1 < len(items) {
				time.Sleep(agentTitleBackfillPacing)
			}
		}
	}(candidates)

	return len(candidates)
}

func (s *AgentService) recordTitleAttempt(sessionID string) {
	s.titleBackfillMu.Lock()
	if s.titleBackfillAttempted == nil {
		s.titleBackfillAttempted = map[string]time.Time{}
	}
	s.titleBackfillAttempted[sessionID] = time.Now()
	s.titleBackfillMu.Unlock()
}
