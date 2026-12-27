package service

import (
	"encoding/json"
	"net/http"
	"strings"
)

func classifyLLMRouterEndpoint(req *http.Request, rawSubPath string) (string, string, int, string, string) {
	if strings.Contains(rawSubPath, "..") || strings.ContainsAny(rawSubPath, "\\\x00?#") {
		return "", "", http.StatusBadRequest, "invalid_request_error", "invalid llm router path"
	}
	if req != nil && req.URL != nil {
		if strings.Contains(req.URL.Path, "..") || strings.Contains(req.URL.RawPath, "..") {
			return "", "", http.StatusBadRequest, "invalid_request_error", "invalid llm router path"
		}
	}
	if req == nil || req.Method != http.MethodPost {
		return "", "", http.StatusNotFound, "not_found_error", "unsupported llm router method"
	}
	canon := "/" + strings.TrimLeft(strings.TrimSpace(rawSubPath), "/")
	switch canon {
	case "/v1/messages", "/v1/messages/count_tokens":
		return canon, AgentAPIProtocolAnthropicMessages, 0, "", ""
	case "/v1/chat/completions":
		return canon, AgentAPIProtocolOpenAICompletions, 0, "", ""
	case "/v1/responses":
		return canon, AgentAPIProtocolOpenAIResponses, 0, "", ""
	}
	if rest, ok := strings.CutPrefix(canon, "/v1beta/models/"); ok && rest != "" && !strings.Contains(rest, "/") {
		return canon, AgentAPIProtocolGoogleGenerativeAI, 0, "", ""
	}
	return "", "", http.StatusNotFound, "not_found_error", "unsupported llm router endpoint"
}

func rewriteGeminiModelPath(canonPath, model string) string {
	rest := strings.TrimPrefix(canonPath, "/v1beta/models/")
	if idx := strings.IndexByte(rest, ':'); idx >= 0 {
		return "/v1beta/models/" + model + rest[idx:]
	}
	return "/v1beta/models/" + model
}

func ensureOpenAIStreamIncludeUsage(bodyMap map[string]any) {
	if stream, _ := bodyMap["stream"].(bool); !stream {
		return
	}
	if so, ok := bodyMap["stream_options"].(map[string]any); ok {
		if _, has := so["include_usage"]; !has {
			so["include_usage"] = true
		}
		return
	}
	if bodyMap["stream_options"] == nil {
		bodyMap["stream_options"] = map[string]any{"include_usage": true}
	}
}

// normalizeOpenAIUsage 归一化 OpenAI Completions / Responses 用量，防止缓存命中与推理 Token 双扣。
// promptTokens 已包含 cachedTokens；completionTokens 已包含 reasoning_tokens，绝不重复累加。
func normalizeOpenAIUsage(promptTokens, cachedTokens, completionTokens int64) anthropicUsagePayload {
	if promptTokens < 0 {
		promptTokens = 0
	}
	if cachedTokens < 0 {
		cachedTokens = 0
	}
	if cachedTokens > promptTokens {
		cachedTokens = promptTokens
	}
	if completionTokens < 0 {
		completionTokens = 0
	}
	return anthropicUsagePayload{
		InputTokens:          promptTokens - cachedTokens,
		CacheReadInputTokens: cachedTokens,
		OutputTokens:         completionTokens,
	}
}

// normalizeGeminiUsage 归一化 Google Generative AI usageMetadata，防止缓存命中与思考 Token 双扣。
func normalizeGeminiUsage(promptTokens, cachedTokens, candidatesTokens, thoughtsTokens, totalTokens int64) anthropicUsagePayload {
	if promptTokens < 0 {
		promptTokens = 0
	}
	if cachedTokens < 0 {
		cachedTokens = 0
	}
	if cachedTokens > promptTokens {
		cachedTokens = promptTokens
	}
	if candidatesTokens < 0 {
		candidatesTokens = 0
	}
	if thoughtsTokens < 0 {
		thoughtsTokens = 0
	}
	out := candidatesTokens
	if thoughtsTokens > 0 && !(totalTokens > 0 && promptTokens+candidatesTokens == totalTokens) {
		out += thoughtsTokens
	}
	return anthropicUsagePayload{
		InputTokens:          promptTokens - cachedTokens,
		CacheReadInputTokens: cachedTokens,
		OutputTokens:         out,
	}
}

func parseProtocolUsagePacket(protocol, eventName string, raw []byte) (msgID, msgModel string, usage anthropicUsagePayload, terminal bool) {
	switch protocol {
	case AgentAPIProtocolOpenAICompletions:
		var pkt struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage *struct {
				PromptTokens        int64 `json:"prompt_tokens"`
				CompletionTokens    int64 `json:"completion_tokens"`
				PromptTokensDetails struct {
					CachedTokens int64 `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(raw, &pkt) != nil {
			return "", "", usage, false
		}
		if pkt.Usage != nil {
			usage = normalizeOpenAIUsage(pkt.Usage.PromptTokens, pkt.Usage.PromptTokensDetails.CachedTokens, pkt.Usage.CompletionTokens)
		}
		return pkt.ID, pkt.Model, usage, false

	case AgentAPIProtocolOpenAIResponses:
		var pkt struct {
			Type     string `json:"type"`
			ID       string `json:"id"`
			Model    string `json:"model"`
			Response *struct {
				ID    string `json:"id"`
				Model string `json:"model"`
				Usage *struct {
					InputTokens        int64 `json:"input_tokens"`
					OutputTokens       int64 `json:"output_tokens"`
					InputTokensDetails struct {
						CachedTokens int64 `json:"cached_tokens"`
					} `json:"input_tokens_details"`
				} `json:"usage"`
			} `json:"response"`
			Usage *struct {
				InputTokens        int64 `json:"input_tokens"`
				OutputTokens       int64 `json:"output_tokens"`
				InputTokensDetails struct {
					CachedTokens int64 `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(raw, &pkt) != nil {
			return "", "", usage, false
		}
		id, model := pkt.ID, pkt.Model
		u := pkt.Usage
		if pkt.Response != nil {
			if pkt.Response.ID != "" {
				id = pkt.Response.ID
			}
			if pkt.Response.Model != "" {
				model = pkt.Response.Model
			}
			if pkt.Response.Usage != nil {
				u = pkt.Response.Usage
			}
		}
		if u != nil {
			usage = normalizeOpenAIUsage(u.InputTokens, u.InputTokensDetails.CachedTokens, u.OutputTokens)
		}
		return id, model, usage, pkt.Type == "response.completed" || eventName == "response.completed"

	case AgentAPIProtocolGoogleGenerativeAI:
		var pkt struct {
			ResponseID    string `json:"responseId"`
			ModelVersion  string `json:"modelVersion"`
			UsageMetadata *struct {
				PromptTokenCount        int64 `json:"promptTokenCount"`
				CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
				CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
				ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
				TotalTokenCount         int64 `json:"totalTokenCount"`
			} `json:"usageMetadata"`
		}
		if json.Unmarshal(raw, &pkt) != nil {
			return "", "", usage, false
		}
		if m := pkt.UsageMetadata; m != nil {
			usage = normalizeGeminiUsage(m.PromptTokenCount, m.CachedContentTokenCount, m.CandidatesTokenCount, m.ThoughtsTokenCount, m.TotalTokenCount)
		}
		return pkt.ResponseID, pkt.ModelVersion, usage, false

	default:
		var pkt struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			Model   string `json:"model"`
			Message struct {
				ID    string                `json:"id"`
				Model string                `json:"model"`
				Usage anthropicUsagePayload `json:"usage"`
			} `json:"message"`
			Usage anthropicUsagePayload `json:"usage"`
		}
		if json.Unmarshal(raw, &pkt) != nil {
			return "", "", usage, false
		}
		id, model := pkt.ID, pkt.Model
		if pkt.Message.ID != "" {
			id = pkt.Message.ID
		}
		if pkt.Message.Model != "" {
			model = pkt.Message.Model
		}
		usage.mergeMax(pkt.Message.Usage)
		usage.mergeMax(pkt.Usage)
		return id, model, usage, pkt.Type == "message_stop" || eventName == "message_stop"
	}
}
