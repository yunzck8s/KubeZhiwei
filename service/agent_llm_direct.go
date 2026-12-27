package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	directLLMDefaultMaxTokens = 2048
	directLLMDefaultTimeout   = 25 * time.Second
	directLLMMaxReadBytes     = 512 << 10
	directLLMUserAgent        = "claude-cli/1.0.0 (external, cli)"
	directLLMAnthropicVersion = "2023-06-01"
)

var errDirectLLMEmptyText = errString("模型未返回有效文本内容")

type directLLMStatusError struct {
	StatusCode int
	Snippet    string
}

func (e *directLLMStatusError) Error() string {
	return fmt.Sprintf("大模型直连上游返回 %d: %s", e.StatusCode, e.Snippet)
}

func isRetryableDirectLLMError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, errAgentRedirectBlocked) {
		return false
	}
	if errors.Is(err, errDirectLLMEmptyText) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var statusErr *directLLMStatusError
	if errors.As(err, &statusErr) {
		switch statusErr.StatusCode {
		case http.StatusTooManyRequests:
			lower := strings.ToLower(statusErr.Snippet)
			for _, hard := range []string{"insufficient_quota", "quota_exceeded", "billing", "credit", "exceeded your current"} {
				if strings.Contains(lower, hard) {
					return false
				}
			}
			return true
		case http.StatusRequestTimeout,
			http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func summarizeDirectLLMError(err error) string {
	if err == nil {
		return "none"
	}
	var statusErr *directLLMStatusError
	if errors.As(err, &statusErr) {
		return fmt.Sprintf("status=%d", statusErr.StatusCode)
	}
	switch {
	case errors.Is(err, errDirectLLMEmptyText):
		return "empty_text"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	case errors.Is(err, errAgentRedirectBlocked):
		return "redirect_blocked"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	if err.Error() == "invalid extraction result" {
		return "parse"
	}
	return "other"
}

// agentDirectHTTPClient 供直连 Anthropic /v1/messages 请求复用连接池；超时由每次请求的 context 控制。
var agentDirectHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSHandshakeTimeout:   6 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
	},
}

var agentPersonalDirectHTTPClient = newAgentHTTPClientForProvider(AgentProviderOwnerScopePersonal, "", 30*time.Second, nil)

// DirectLLMRequest 描述标题、日志摘要等不经过对话回合的轻量模型请求。
type DirectLLMRequest struct {
	onUsage      func(input, output int64)
	onStopReason func(string)
	SystemPrompt string
	UserPrompt   string
	MaxTokens    int
	Timeout      time.Duration
	APIProtocol  string       // 可选覆盖凭据协议
	HTTPClient   *http.Client // 可覆盖平台供应商的客户端。
}

func truncatePlainRunes(s string, max int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= max {
		return string(runes)
	}
	return string(runes[:max])
}

func normalizeAnthropicMessagesURL(baseURL string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return "", errString("供应商接口地址为空")
	}
	base = strings.TrimSuffix(base, "/v1")
	return base + "/v1/messages", nil
}

func normalizeOpenAIChatCompletionsURL(baseURL string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return "", errString("供应商接口地址为空")
	}
	if strings.HasSuffix(base, "/v1") || strings.HasSuffix(base, "/compatible-mode/v1") || strings.HasSuffix(base, "/v4") {
		return base + "/chat/completions", nil
	}
	return base + "/v1/chat/completions", nil
}

func resolveDirectLLMProtocol(creds *AgentCredentials, req DirectLLMRequest) string {
	if p := strings.TrimSpace(req.APIProtocol); p != "" {
		return NormalizeAgentAPIProtocol(p)
	}
	if creds != nil && strings.TrimSpace(creds.APIProtocol) != "" {
		return NormalizeAgentAPIProtocol(creds.APIProtocol)
	}
	return AgentAPIProtocolAnthropicMessages
}

func normalizeAnthropicModelID(model string) string {
	m := strings.TrimSpace(model)
	if strings.HasSuffix(strings.ToLower(m), "[1m]") {
		m = strings.TrimSpace(m[:len(m)-4])
	}
	return m
}

// CallAnthropicDirect 按供应商协议发送轻量请求，并兼容 SSE 与 JSON 文本响应。
func CallAnthropicDirect(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
	if creds == nil {
		return "", errString("未提供可用模型凭据")
	}
	personal := strings.TrimSpace(creds.OwnerScope) == AgentProviderOwnerScopePersonal
	if personal {
		if err := validateAgentProviderBaseURL(creds.BaseURL); err != nil {
			return "", err
		}
	}
	protocol := resolveDirectLLMProtocol(creds, req)
	model := normalizeAnthropicModelID(creds.Model)
	if model == "" {
		return "", errString("模型名称为空")
	}
	base := strings.TrimRight(strings.TrimSpace(creds.BaseURL), "/")
	if base == "" {
		return "", errString("供应商接口地址为空")
	}
	var endpoint string
	var err error
	switch protocol {
	case AgentAPIProtocolOpenAICompletions:
		endpoint, err = normalizeOpenAIChatCompletionsURL(base)
	case AgentAPIProtocolOpenAIResponses:
		endpoint = strings.TrimSuffix(base, "/v1") + "/v1/responses"
	case AgentAPIProtocolGoogleGenerativeAI:
		endpoint = strings.TrimSuffix(base, "/v1beta") + "/v1beta/models/" + url.PathEscape(strings.TrimPrefix(model, "models/")) + ":generateContent"
	case AgentAPIProtocolAnthropicMessages:
		endpoint, err = normalizeAnthropicMessagesURL(base)
	default:
		return "", errString("不支持的模型协议")
	}
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(req.UserPrompt) == "" {
		return "", errString("用户提示词内容为空")
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = directLLMDefaultMaxTokens
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = directLLMDefaultTimeout
	}
	client := req.HTTPClient
	if personal {
		client = agentPersonalDirectHTTPClient
	} else if client == nil {
		client = agentDirectHTTPClient
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var payload map[string]any
	switch protocol {
	case AgentAPIProtocolOpenAIResponses:
		payload = map[string]any{"model": model, "max_output_tokens": maxTokens, "input": req.UserPrompt, "stream": true, "store": false}
		if strings.TrimSpace(req.SystemPrompt) != "" {
			payload["instructions"] = req.SystemPrompt
		}
	case AgentAPIProtocolGoogleGenerativeAI:
		content := func(text string) map[string]any {
			return map[string]any{"parts": []map[string]string{{"text": text}}}
		}
		payload = map[string]any{
			"contents":         []map[string]any{content(req.UserPrompt)},
			"generationConfig": map[string]int{"maxOutputTokens": maxTokens},
		}
		if strings.TrimSpace(req.SystemPrompt) != "" {
			payload["systemInstruction"] = content(req.SystemPrompt)
		}
	case AgentAPIProtocolOpenAICompletions:
		msgs := make([]map[string]string, 0, 2)
		if strings.TrimSpace(req.SystemPrompt) != "" {
			msgs = append(msgs, map[string]string{"role": "system", "content": req.SystemPrompt})
		}
		msgs = append(msgs, map[string]string{"role": "user", "content": req.UserPrompt})
		payload = map[string]any{
			"model":      model,
			"max_tokens": maxTokens,
			"stream":     true,
			"messages":   msgs,
		}
	default:
		payload = map[string]any{
			"model":      model,
			"max_tokens": maxTokens,
			"stream":     true,
			"messages": []map[string]string{
				{"role": "user", "content": req.UserPrompt},
			},
		}
		if strings.TrimSpace(req.SystemPrompt) != "" {
			payload["system"] = req.SystemPrompt
		}
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
	if protocol == AgentAPIProtocolAnthropicMessages {
		httpReq.Header.Set("anthropic-version", directLLMAnthropicVersion)
		httpReq.Header.Set("User-Agent", directLLMUserAgent)
	}
	setLLMUpstreamAuth(httpReq.Header, protocol, creds)

	resp, err := client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("请求大模型直连接口失败: %w", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, directLLMMaxReadBytes))
	if err != nil {
		return "", fmt.Errorf("读取大模型直连响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := truncatePlainRunes(strings.TrimSpace(string(rawResp)), 200)
		return "", &directLLMStatusError{StatusCode: resp.StatusCode, Snippet: snippet}
	}

	if req.onUsage != nil {
		readDirectUsage(rawResp, req.onUsage)
	}
	if req.onStopReason != nil {
		req.onStopReason(readDirectStopReason(rawResp))
	}
	return parseAnthropicDirectResponse(resp.Header.Get("Content-Type"), rawResp)
}

func readDirectStopReason(raw []byte) string {
	reason := ""
	parse := func(b []byte) {
		var v struct {
			StopReason string `json:"stop_reason"`
			Delta      struct {
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Response struct {
				Status            string `json:"status"`
				IncompleteDetails struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
			} `json:"response"`
		}
		if json.Unmarshal(b, &v) != nil {
			return
		}
		switch {
		case v.Delta.StopReason != "":
			reason = v.Delta.StopReason
		case v.StopReason != "":
			reason = v.StopReason
		case len(v.Choices) > 0 && v.Choices[0].FinishReason != "":
			reason = v.Choices[0].FinishReason
		case v.Response.Status == "incomplete" && v.Response.IncompleteDetails.Reason == "max_output_tokens":
			reason = "max_tokens"
		}
	}
	trimmed := bytes.TrimSpace(raw)
	if json.Valid(trimmed) {
		parse(trimmed)
		return reason
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("data:")) {
			parse(bytes.TrimSpace(line[5:]))
		}
	}
	return reason
}

func parseAnthropicDirectResponse(contentType string, raw []byte) (string, error) {
	var sb strings.Builder
	trimmed := bytes.TrimSpace(raw)
	isSSE := strings.Contains(strings.ToLower(contentType), "text/event-stream") ||
		bytes.HasPrefix(trimmed, []byte("event:")) ||
		bytes.HasPrefix(trimmed, []byte("data:"))

	if isSSE {
		scanner := bufio.NewScanner(bytes.NewReader(raw))
		scanner.Buffer(make([]byte, 0, 16<<10), directLLMMaxReadBytes)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			dataStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if dataStr == "" || dataStr == "[DONE]" {
				continue
			}
			var frame struct {
				Type         string `json:"type"`
				Text         string `json:"text"`
				ContentBlock struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content_block"`
				Delta   json.RawMessage `json:"delta"`
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
				Response *struct {
					Error *struct {
						Message string `json:"message"`
					} `json:"error"`
				} `json:"response"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(dataStr), &frame) != nil {
				continue
			}
			if (frame.Type == "error" || frame.Type == "") && frame.Error != nil && frame.Error.Message != "" {
				return "", errString(frame.Error.Message)
			}
			if frame.Type == "response.failed" && frame.Response != nil && frame.Response.Error != nil && frame.Response.Error.Message != "" {
				return "", errString(frame.Response.Error.Message)
			}
			switch {
			case frame.Type == "content_block_start" && frame.ContentBlock.Type == "text":
				sb.WriteString(frame.ContentBlock.Text)
			case frame.Type == "content_block_delta":
				var delta struct{ Type, Text string }
				if json.Unmarshal(frame.Delta, &delta) == nil && delta.Type == "text_delta" {
					sb.WriteString(delta.Text)
				}
			case frame.Type == "response.output_text.delta":
				var text string
				if json.Unmarshal(frame.Delta, &text) == nil {
					sb.WriteString(text)
				}
			case frame.Type == "response.output_text.done" && sb.Len() == 0 && frame.Text != "":
				sb.WriteString(frame.Text)
			case len(frame.Choices) > 0:
				sb.WriteString(frame.Choices[0].Delta.Content)
			}
		}
		if err := scanner.Err(); err != nil && sb.Len() == 0 {
			return "", fmt.Errorf("解析大模型 SSE 流失败: %w", err)
		}
	}

	if sb.Len() == 0 && len(trimmed) > 0 {
		var msgResp struct {
			Output []struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(trimmed, &msgResp) == nil {
			if msgResp.Error != nil && msgResp.Error.Message != "" {
				return "", errString(msgResp.Error.Message)
			}
			for _, item := range msgResp.Output {
				for _, block := range item.Content {
					if block.Type == "output_text" {
						sb.WriteString(block.Text)
					}
				}
			}
			if len(msgResp.Candidates) > 0 {
				for _, part := range msgResp.Candidates[0].Content.Parts {
					if !part.Thought {
						sb.WriteString(part.Text)
					}
				}
			}
			for _, block := range msgResp.Content {
				if block.Type == "text" || block.Type == "" {
					sb.WriteString(block.Text)
				}
			}
			if sb.Len() == 0 && len(msgResp.Choices) > 0 {
				sb.WriteString(msgResp.Choices[0].Message.Content)
			}
		}
	}

	out := sb.String()
	if strings.TrimSpace(out) == "" {
		return "", errDirectLLMEmptyText
	}
	return out, nil
}

// ResolveDirectLLMCredentials 按优先级列出可用于轻量直连调用的候选凭据（按 ProviderID 去重）：
// 按量/本地供应商优先（会话自身 → 对话默认 → 其余已启用），订阅制套餐后置兜底，避免后台或高频直连请求触发套餐频控。
func ResolveDirectLLMCredentials(s *AgentService, sess *AgentSession) []*AgentCredentials {
	if s == nil || s.Providers == nil {
		return nil
	}
	listed := s.Providers.List()
	tplByID := make(map[string]string, len(listed))
	provByID := make(map[string]AgentProvider, len(listed))
	for _, p := range listed {
		tplByID[p.ID] = p.Template
		provByID[p.ID] = p
	}

	seen := map[string]bool{}
	var preferred []*AgentCredentials
	var deferred []*AgentCredentials
	push := func(c *AgentCredentials) {
		if c == nil || c.ProviderID == "" || c.ProviderID == "shell" || seen[c.ProviderID] {
			return
		}
		seen[c.ProviderID] = true
		if IsSubscriptionAgentTemplate(tplByID[c.ProviderID]) {
			deferred = append(deferred, c)
		} else {
			preferred = append(preferred, c)
		}
	}

	firstEnabledModelID := func(p AgentProvider) string {
		for _, m := range p.Models {
			if !m.DefaultDisabled && strings.TrimSpace(m.ID) != "" {
				return m.ID
			}
		}
		if len(p.Models) > 0 {
			return p.Models[0].ID
		}
		return ""
	}
	modelByID := make(map[string]string, len(listed))
	for _, p := range listed {
		modelByID[p.ID] = firstEnabledModelID(p)
	}

	isDirectCandidateAllowed := func(p AgentProvider, uid, modelID string) bool {
		effUID := strings.TrimSpace(uid)
		if effUID == "" {
			effUID = "system:direct"
		}
		actor := NewProviderAccessActor(effUID)
		qCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		dec, derr := EvaluateProviderAccess(qCtx, s.Quota, &p, actor, modelID)
		if derr != nil || !dec.Allowed {
			return false
		}
		if s.Quota != nil {
			if st, qerr := s.Quota.GetUserQuotaStatus(qCtx, p.ID, effUID); qerr == nil && st != nil && !st.Allowed {
				return false
			}
		}
		return true
	}

	sessOwnerID := ""
	if sess != nil {
		sessOwnerID = strings.TrimSpace(sess.OwnerUserID)
	}
	if sess != nil && sess.ProviderID != "" && sess.ProviderID != "shell" {
		if sp, exists := provByID[sess.ProviderID]; exists {
			candidateModel := strings.TrimSpace(sess.ModelID)
			if candidateModel == "" {
				candidateModel = modelByID[sess.ProviderID]
			}
			canUseSessProv := sp.OwnerScope != AgentProviderOwnerScopePersonal
			if !canUseSessProv && sessOwnerID != "" && !strings.HasPrefix(sessOwnerID, "system:") {
				canUseSessProv = true
			}
			if canUseSessProv && isDirectCandidateAllowed(sp, sessOwnerID, candidateModel) {
				if creds, err := s.Providers.ResolveChat(AgentModelRef{
					ProviderID: sess.ProviderID,
					ModelID:    candidateModel,
					Effort:     AgentEffortLow,
				}); err == nil {
					push(creds)
				} else if mid := modelByID[sess.ProviderID]; mid != "" && mid != candidateModel && isDirectCandidateAllowed(sp, sessOwnerID, mid) {
					if creds, err := s.Providers.ResolveChat(AgentModelRef{
						ProviderID: sess.ProviderID,
						ModelID:    mid,
						Effort:     AgentEffortLow,
					}); err == nil {
						push(creds)
					}
				}
			}
		}
	}
	for _, p := range listed {
		// 全局兜底绝不借用任何用户的个人私有 BYOK 供应商，仅限平台级供应商
		if !p.Enabled || seen[p.ID] || p.OwnerScope == AgentProviderOwnerScopePersonal {
			continue
		}
		mid := modelByID[p.ID]
		if mid == "" || !isDirectCandidateAllowed(p, sessOwnerID, mid) {
			continue
		}
		if creds, err := s.Providers.ResolveChat(AgentModelRef{
			ProviderID: p.ID,
			ModelID:    mid,
			Effort:     AgentEffortLow,
		}); err == nil {
			push(creds)
		}
	}
	return append(preferred, deferred...)
}

// HasDirectLLMCredentials 安全检查全局 Agent 服务是否配置了至少一个可用的轻量直连 LLM 凭据。
func HasDirectLLMCredentials() bool {
	return len(ResolveDirectLLMCredentials(Agent, nil)) > 0
}
