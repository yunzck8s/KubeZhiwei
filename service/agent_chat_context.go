package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func emitCommittedModelBinding(sess *AgentSession, creds *AgentCredentials, savedSub *store.AgentSessionSubagentBinding, subagent *SidecarSubagentConfig, emit func(string, json.RawMessage)) {
	binding := map[string]any{
		"session_id":  sess.ID,
		"provider_id": creds.ProviderID,
		"model":       creds.Model,
		"effort":      creds.Effort,
	}
	if subagent != nil && subagent.Enabled != nil {
		binding["subagent_enabled"] = *subagent.Enabled
	} else if savedSub != nil && savedSub.Enabled != nil {
		binding["subagent_enabled"] = *savedSub.Enabled
	}
	if savedSub != nil {
		binding["subagent_provider_id"] = savedSub.ProviderID
		binding["subagent_model_id"] = savedSub.ModelID
		binding["subagent_effort"] = savedSub.Effort
	} else if sess.SubagentProviderID != "" && sess.SubagentModelID != "" {
		binding["subagent_provider_id"] = sess.SubagentProviderID
		binding["subagent_model_id"] = sess.SubagentModelID
		binding["subagent_effort"] = sess.SubagentEffort
	}
	raw, _ := json.Marshal(binding)
	emit("model_binding_committed", raw)
}

func formatQuotaExceedMessage(reason string) string {
	switch strings.TrimSpace(reason) {
	case "pool_quota_exceeded":
		return "供应商共享总配额池已耗尽，无法继续使用该模型，请切换其他模型或联系管理员调整"
	case "user_quota_exceeded":
		return "您在该供应商下的共享个人额度已用尽，请切换其他模型或联系归属者/管理员调整"
	default:
		return "当前模型可用额度不足，无法继续对话，请切换其他模型"
	}
}

func emitPreTurnQuotaExhausted(sessionID, turnID, providerID, providerName, reason string, st *UserQuotaStatus, emit func(string, json.RawMessage)) {
	if emit == nil {
		return
	}
	if reason == "" && st != nil {
		reason = st.Reason
	}
	payload := buildQuotaAlertPayload(&LLMRouteEntry{
		SessionID: sessionID,
		TurnID:    turnID,
	}, providerID, formatQuotaExceedMessage(reason), st)
	if strings.TrimSpace(providerName) != "" {
		payload["provider_name"] = strings.TrimSpace(providerName)
	}
	if raw, err := json.Marshal(payload); err == nil {
		emit("quota_exhausted", raw)
	}
}

func (s *AgentService) buildLLMRouterURL(turnToken string) string {
	if s != nil && s.cfg != nil && strings.TrimSpace(s.cfg.LLMRouterBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(s.cfg.LLMRouterBaseURL), "/") + "/api/agent/internal/llm-router/" + turnToken
	}
	host := "127.0.0.1"
	if rt := GetHARuntime(); rt != nil && strings.TrimSpace(rt.PodIP) != "" {
		host = strings.TrimSpace(rt.PodIP)
	} else if envIP := strings.TrimSpace(os.Getenv("POD_IP")); envIP != "" {
		host = envIP
	}
	port := "19090"
	if addr := strings.TrimSpace(config.ListenAddr); addr != "" {
		if idx := strings.LastIndex(addr, ":"); idx >= 0 && idx+1 < len(addr) {
			port = addr[idx+1:]
		}
	}
	return fmt.Sprintf("http://%s/api/agent/internal/llm-router/%s", net.JoinHostPort(host, port), turnToken)
}

func isNativeAnthropicEndpoint(baseURL, template string) bool {
	u := strings.TrimSpace(baseURL)
	if u == "" {
		return strings.EqualFold(strings.TrimSpace(template), "anthropic")
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	return host == "api.anthropic.com" || strings.HasSuffix(host, ".anthropic.com")
}

func (s *AgentService) buildForkedParentContextPrompt(ctx context.Context, parentSessionID string) string {
	parentID := strings.TrimSpace(parentSessionID)
	if s == nil || parentID == "" {
		return ""
	}
	msgCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := s.SessionMessagesAuthorized(msgCtx, parentID, SessionMessagesAuth{InternalPurpose: "fork_parent_context"})
	if err != nil || len(raw) == 0 {
		return ""
	}
	var payload struct {
		Messages []struct {
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"messages"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.Messages) == 0 {
		return ""
	}
	var bodyBuilder strings.Builder
	for _, m := range payload.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		text := strings.TrimSpace(m.Text)
		if text == "" {
			continue
		}
		roleLabel := "用户"
		if m.Role == "assistant" {
			roleLabel = "助手"
		}
		bodyBuilder.WriteString("- [")
		bodyBuilder.WriteString(roleLabel)
		bodyBuilder.WriteString("]: ")
		bodyBuilder.WriteString(text)
		bodyBuilder.WriteString("\n")
	}
	header := fmt.Sprintf("## 继承自系统巡检/告警会话的上下文（父会话 %s）\n", parentID)
	body := strings.TrimSpace(bodyBuilder.String())
	if body == "" {
		return ""
	}
	const maxTotalBytes = 6144
	if len(header)+len(body) <= maxTotalBytes {
		return header + body
	}
	const midSep = "\n...(已截断)（仅保留首尾上下文）...\n"
	avail := maxTotalBytes - len(header) - len(midSep)
	if avail <= 0 {
		return truncateUTF8Head(header+body, maxTotalBytes)
	}
	headBytes := avail / 3
	tailBytes := avail - headBytes
	head := truncateUTF8Head(body, headBytes)
	tail := truncateUTF8Tail(body, tailBytes)
	return header + head + midSep + tail
}

func truncateUTF8Head(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

func truncateUTF8Tail(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return strings.TrimSpace(s[start:])
}

const memoryPromptGuardrailHeader = "优先级：用户本轮最新指令 > 本会话上下文 > Layer 3 个人记忆 > Layer 2 全局排障经验（Layer 1 平台规范不可覆盖）\nLayer 2 全局排障经验仅作待核验线索，须对照实时状态验证"

func formatThreeLayerMemoryPrompt(m *ThreeLayerMemoryContext) string {
	prompt, _ := formatThreeLayerMemoryPromptWithRecalls(m, nil)
	return prompt
}

func formatThreeLayerMemoryPromptWithRecalls(m *ThreeLayerMemoryContext, scores map[string]ScoredExperience) (string, []store.TurnMemoryRecallItem) {
	if m == nil {
		return "", nil
	}
	var sections []string
	var recalls []store.TurnMemoryRecallItem

	// Layer 1: CLAUDE.md <= 8 KiB
	if policy := m.PlatformPolicy; strings.TrimSpace(policy) != "" && len(policy) <= Layer1PolicyMaxBytes {
		sections = append(sections, "## Layer 1：平台运维硬规则\n"+policy)
	}
	appendMemorySections(m, scores, &sections, &recalls)
	if len(sections) == 0 {
		return "", nil
	}
	if len(recalls) > 0 {
		return memoryPromptGuardrailHeader + "\n\n" + strings.Join(sections, "\n\n"), recalls
	}
	return strings.Join(sections, "\n\n"), nil
}
