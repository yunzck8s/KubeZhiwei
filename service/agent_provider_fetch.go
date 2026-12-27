package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ===== 一键获取模型列表：按模板显式映射各供应商的列表接口 =====
//
// 各列表接口只返回模型 id（ollama 另有参数规模），均不含 context_window / effort 档位，
// 元数据一律走 knownAgentModelMeta 已知表，未命中给默认值（见 enrichFetchedModel）。

const (
	// AgentFetchedModelDefaultContextWindow 拉取模型未命中已知表时的默认上下文窗口
	AgentFetchedModelDefaultContextWindow = 65536
	// agentFetchTimeout 拉取模型列表的上游请求超时
	agentFetchTimeout = 10 * time.Second
)

var (
	agentSSRFAllowLoopbackInTest = true
	errAgentSSRFBlocked          = errors.New("安全策略拦截：禁止访问受限内网、回环或元数据地址")
	errAgentRedirectBlocked      = errors.New("重定向策略拦截")
)

func isAgentPrivateOrReservedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsPrivate() {
		return true
	}
	// CGNAT 100.64.0.0/10（含阿里云元数据 100.100.100.200）
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}

func validateAgentDialIP(ip net.IP, allowPrivate, allowLoopback bool) error {
	if ip == nil {
		return fmt.Errorf("%w: 无法解析目标 IP", errAgentSSRFBlocked)
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return fmt.Errorf("%w: %s", errAgentSSRFBlocked, ip.String())
	}
	if strings.EqualFold(ip.String(), "fd00:ec2::254") || ip.String() == "100.100.100.200" {
		return fmt.Errorf("%w: %s", errAgentSSRFBlocked, ip.String())
	}
	if ip.IsLoopback() {
		if allowLoopback {
			return nil
		}
		return fmt.Errorf("%w: %s", errAgentSSRFBlocked, ip.String())
	}
	if !allowPrivate && isAgentPrivateOrReservedIP(ip) {
		return fmt.Errorf("%w: %s", errAgentSSRFBlocked, ip.String())
	}
	return nil
}

func newAgentSafeHTTPTransport(allowPrivate bool, allowLoopbackFn func() bool, responseHeaderTimeout time.Duration) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			allowLoopback := allowLoopbackFn != nil && allowLoopbackFn()
			return validateAgentDialIP(net.ParseIP(strings.Trim(host, "[]")), allowPrivate, allowLoopback)
		},
	}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
	// A forward proxy resolves the destination itself, outside the dialer's IP checks.
	if allowPrivate {
		transport.Proxy = http.ProxyFromEnvironment
	}
	return transport
}

func newAgentSafeHTTPTransportForProvider(ownerScope, template string, responseHeaderTimeout time.Duration) *http.Transport {
	scope := strings.TrimSpace(ownerScope)
	isPersonal := scope == AgentProviderOwnerScopePersonal
	allowPrivate := !isPersonal
	allowOllamaLoopback := !isPersonal && strings.TrimSpace(template) == AgentTemplateOllama
	return newAgentSafeHTTPTransport(allowPrivate, func() bool {
		return allowOllamaLoopback || (!isPersonal && testing.Testing() && agentSSRFAllowLoopbackInTest)
	}, responseHeaderTimeout)
}

func rejectPersonalAgentRedirect(*http.Request, []*http.Request) error {
	return fmt.Errorf("%w: 个人供应商不支持重定向", errAgentRedirectBlocked)
}

func newAgentHTTPClientForProvider(ownerScope, template string, responseHeaderTimeout time.Duration, platformRedirect func(*http.Request, []*http.Request) error) *http.Client {
	checkRedirect := platformRedirect
	if strings.TrimSpace(ownerScope) == AgentProviderOwnerScopePersonal {
		checkRedirect = rejectPersonalAgentRedirect
	}
	return &http.Client{
		Transport:     newAgentSafeHTTPTransportForProvider(ownerScope, template, responseHeaderTimeout),
		CheckRedirect: checkRedirect,
	}
}

// FetchAgentProviderModels 按供应商模板调用对应列表接口，返回补全元数据后的模型清单。
// p 为表单当前值即可（不要求已持久化）。订阅制套餐无列表接口时返回说明错误。
func FetchAgentProviderModels(p AgentProvider) ([]AgentModel, error) {
	base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	if err := validateAgentProviderBaseURL(base); err != nil {
		return nil, err
	}

	switch p.Template {
	case AgentTemplateBailianPayg:
		origin, err := agentURLOrigin(base)
		if err != nil {
			return nil, err
		}
		return fetchBailianModels(origin, p)

	case AgentTemplateOllama:
		// 原生接口：GET {base}/api/tags → {models:[{name, details:{parameter_size}}]}
		var out struct {
			Models []struct {
				Name    string `json:"name"`
				Details struct {
					ParameterSize string `json:"parameter_size"`
				} `json:"details"`
			} `json:"models"`
		}
		// ollama 本身不校验鉴权；带上配置的认证头以兼容前置代理
		if err := fetchAgentModelsJSON(base+"/api/tags", p, &out); err != nil {
			return nil, err
		}
		models := make([]AgentModel, 0, len(out.Models))
		for _, m := range out.Models {
			note := ""
			if m.Details.ParameterSize != "" {
				note = "参数规模 " + m.Details.ParameterSize
			}
			models = append(models, enrichFetchedModel(AgentModel{ID: m.Name, Label: m.Name, Note: note}))
		}
		return models, nil

	case AgentTemplateDeepseek:
		// OpenAI 风格：GET {origin}/models，Bearer 鉴权（注意不是模板里的 x-api-key）
		origin, err := agentURLOrigin(base)
		if err != nil {
			return nil, err
		}
		return fetchOpenAIStyleModels(origin+"/models", p)

	case AgentTemplateKimiPlatform:
		// OpenAI 风格：GET {origin}/v1/models，Bearer 鉴权
		origin, err := agentURLOrigin(base)
		if err != nil {
			return nil, err
		}
		return fetchOpenAIStyleModels(origin+"/v1/models", p)

	case AgentTemplateGLMPlatform:
		// 智谱开放平台：GET {origin}/api/paas/v4/models，Bearer 鉴权
		origin, err := agentURLOrigin(base)
		if err != nil {
			return nil, err
		}
		return fetchOpenAIStyleModels(origin+"/api/paas/v4/models", p)

	case AgentTemplateMinimaxCoding, AgentTemplateMinimaxPlatform:
		// MiniMax Anthropic 兼容端点仅支持 Authorization: Bearer（拒绝 x-api-key）
		p.AuthStyle = AgentAuthAuthToken
		return fetchAnthropicStyleModels(base, p)

	case AgentTemplateVLLM, AgentTemplateOneAPI, AgentTemplateQwenOpenAI, AgentTemplateDeepseekOpenAI:
		return fetchOpenAIStyleModels(openAIModelsURL(base), p)

	case AgentTemplateCustom:
		switch NormalizeAgentAPIProtocol(p.APIProtocol) {
		case AgentAPIProtocolOpenAICompletions, AgentAPIProtocolOpenAIResponses:
			return fetchOpenAIStyleModels(openAIModelsURL(base), p)
		case AgentAPIProtocolGoogleGenerativeAI:
			return fetchGeminiModels(base, p)
		default:
			// Anthropic 标准：GET {base}/v1/models，按配置的鉴权方式带认证头
			return fetchAnthropicStyleModels(base, p)
		}

	case AgentTemplateBailianTokenPlan, AgentTemplateBailianCodingPlan:
		return nil, errString("百炼套餐无在线模型列表接口，模板已预置套餐内支持的模型，可直接选用或手动添加")
	case AgentTemplateKimiCoding:
		return nil, errString("Kimi 会员订阅暂无在线模型列表接口，请直接选用预置模型或手动添加")
	case AgentTemplateGLMCoding:
		return nil, errString("智谱订阅套餐暂无在线模型列表接口，模板已预置模型，可直接选用或手动添加")
	default:
		return nil, errString("供应商模板非法: " + p.Template)
	}
}

// ResolveForModelFetch 在「编辑已有供应商」且表单未重填接口密钥时，安全复用已落盘的真实密钥。
// 仅当接口地址未跨域名变更（或同属百炼 *.aliyuncs.com / MiniMax 官方国内与国际站域名）时自动回填密钥，防止修改域名后将原密钥发往无关第三方站点。
func (s *AgentProviderStore) ResolveForModelFetch(in AgentProvider) (AgentProvider, error) {
	in.APIKey = strings.TrimSpace(in.APIKey)
	id := strings.TrimSpace(in.ID)
	if in.APIKey != "" || id == "" {
		return in, nil
	}
	saved, err := s.Get(id)
	if err != nil {
		return in, err
	}
	if strings.TrimSpace(in.Template) == "" {
		in.Template = saved.Template
	}
	if strings.TrimSpace(in.BaseURL) == "" {
		in.BaseURL = saved.BaseURL
	}
	if strings.TrimSpace(in.APIProtocol) == "" {
		in.APIProtocol = saved.APIProtocol
	}
	if strings.TrimSpace(in.AuthStyle) == "" {
		in.AuthStyle = saved.AuthStyle
	}
	if strings.TrimSpace(in.OwnerScope) == "" {
		in.OwnerScope = saved.OwnerScope
	}
	if strings.ContainsAny(in.BaseURL, "{}") {
		return in, nil
	}
	newOrigin, err := agentURLOrigin(strings.TrimSpace(in.BaseURL))
	if err != nil {
		return in, err
	}
	oldOrigin, oldErr := agentURLOrigin(strings.TrimSpace(saved.BaseURL))
	sameOrigin := oldErr == nil && strings.EqualFold(newOrigin, oldOrigin)
	bailianOfficial := saved.Template == AgentTemplateBailianPayg &&
		in.Template == AgentTemplateBailianPayg &&
		isOfficialBailianOrigin(newOrigin)
	minimaxOfficial := (saved.Template == AgentTemplateMinimaxCoding || saved.Template == AgentTemplateMinimaxPlatform) &&
		saved.Template == in.Template &&
		isOfficialMinimaxOrigin(newOrigin)
	if !sameOrigin && !bailianOfficial && !minimaxOfficial {
		return in, errString("修改接口域名后请重新填写接口密钥")
	}
	in.APIKey = saved.APIKey
	return in, nil
}

func isOfficialBailianOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "aliyuncs.com" || strings.HasSuffix(host, ".aliyuncs.com")
}

func isOfficialMinimaxOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	port := u.Port()
	if port != "" && port != "443" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.minimaxi.com" || host == "api.minimax.io"
}

const (
	bailianModelsPageSize  = 100
	bailianModelsMaxPages  = 5
	bailianModelsBaseQuery = "/api/v1/models?capabilities=TG&capabilities=Reasoning&features=function-calling&supports=inference&language=zh-CN"
)

type bailianRawModelItem struct {
	Model     string `json:"model"`
	Name      string `json:"name"`
	ModelInfo struct {
		ContextWindow           int `json:"context_window"`
		MaxInputTokens          int `json:"max_input_tokens"`
		ReasoningMaxInputTokens int `json:"reasoning_max_input_tokens"`
	} `json:"model_info"`
	InferenceOfflineInfo *struct {
		OfflineTime string `json:"offline_time"`
	} `json:"inference_offline_info"`
}

func isBailianModelOffline(rawOfflineTime string, now time.Time) bool {
	s := strings.TrimSpace(rawOfflineTime)
	if s == "" {
		return false
	}
	cst := time.FixedZone("CST", 8*3600)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return now.After(t)
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, cst); err == nil {
		return now.After(t)
	}
	if t, err := time.ParseInLocation("2006-01-02", s, cst); err == nil {
		return now.After(t.Add(24 * time.Hour))
	}
	return false
}

// fetchBailianModels 拉取阿里云百炼模型广场接口（支持自动翻页、业务错误识别与已下线模型过滤）并按百炼输入上限校准上下文窗口
func fetchBailianModels(origin string, src AgentProvider) ([]AgentModel, error) {
	p := AgentProvider{
		AuthStyle:  AgentAuthAuthToken,
		APIKey:     src.APIKey,
		OwnerScope: src.OwnerScope,
		Template:   src.Template,
	}
	bailianKnown := bailianAgentModelMeta()
	globalKnown := knownAgentModelMeta()
	now := time.Now()

	var rawItems []bailianRawModelItem
	seenRaw := map[string]struct{}{}
	fetchedRaw := 0

	for pageNo := 1; pageNo <= bailianModelsMaxPages; pageNo++ {
		var out struct {
			Success *bool  `json:"success"`
			Code    string `json:"code"`
			Message string `json:"message"`
			Output  struct {
				Total  int                   `json:"total"`
				Models []bailianRawModelItem `json:"models"`
			} `json:"output"`
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		reqURL := fmt.Sprintf("%s%s&page_no=%d&page_size=%d", origin, bailianModelsBaseQuery, pageNo, bailianModelsPageSize)
		if err := fetchAgentModelsJSON(reqURL, p, &out); err != nil {
			return nil, err
		}
		if (out.Success != nil && !*out.Success) || (out.Code != "" && out.Code != "200" && out.Code != "0") {
			msg := strings.TrimSpace(out.Message)
			if msg == "" {
				msg = "未知上游错误"
			}
			if out.Code != "" {
				return nil, fmt.Errorf("百炼接口返回错误 (%s): %s", out.Code, msg)
			}
			return nil, fmt.Errorf("百炼接口返回失败: %s", msg)
		}

		if pageNo == 1 && len(out.Output.Models) == 0 && len(out.Data) > 0 {
			models := make([]AgentModel, 0, len(out.Data))
			for _, d := range out.Data {
				id := strings.TrimSpace(d.ID)
				if id == "" {
					continue
				}
				if bm, ok := bailianKnown[id]; ok {
					models = append(models, bm)
					continue
				}
				models = append(models, enrichFetchedModel(AgentModel{ID: id, Label: id}))
			}
			return models, nil
		}

		newRawInPage := 0
		for _, item := range out.Output.Models {
			id := strings.TrimSpace(item.Model)
			if id == "" {
				continue
			}
			if _, exists := seenRaw[id]; exists {
				continue
			}
			seenRaw[id] = struct{}{}
			newRawInPage++
			rawItems = append(rawItems, item)
		}
		fetchedRaw += len(out.Output.Models)
		if len(out.Output.Models) == 0 || newRawInPage == 0 || out.Output.Total <= 0 || fetchedRaw >= out.Output.Total {
			break
		}
	}

	models := make([]AgentModel, 0, len(rawItems))
	for _, item := range rawItems {
		if item.InferenceOfflineInfo != nil && isBailianModelOffline(item.InferenceOfflineInfo.OfflineTime, now) {
			continue
		}
		id := strings.TrimSpace(item.Model)
		label := strings.TrimSpace(item.Name)
		if label == "" {
			label = id
		}
		if bm, ok := bailianKnown[id]; ok {
			models = append(models, AgentModel{
				ID:            id,
				Label:         label,
				ContextWindow: bm.ContextWindow,
				EffortLevels:  bm.EffortLevels,
				Note:          bm.Note,
			})
			continue
		}
		ctxWin := 0
		switch {
		case item.ModelInfo.ReasoningMaxInputTokens > 0:
			ctxWin = item.ModelInfo.ReasoningMaxInputTokens
		case item.ModelInfo.MaxInputTokens > 0:
			ctxWin = item.ModelInfo.MaxInputTokens
		case item.ModelInfo.ContextWindow > 0:
			ctxWin = item.ModelInfo.ContextWindow
		}
		var efforts []string
		var note string
		if km, ok := globalKnown[id]; ok {
			if ctxWin <= 0 {
				ctxWin = km.ContextWindow
			}
			efforts = km.EffortLevels
			note = km.Note
		} else if item.ModelInfo.ReasoningMaxInputTokens > 0 {
			efforts = []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}
		} else {
			efforts = []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}
		}
		if ctxWin <= 0 {
			ctxWin = AgentFetchedModelDefaultContextWindow
		}
		models = append(models, AgentModel{
			ID:            id,
			Label:         label,
			ContextWindow: ctxWin,
			EffortLevels:  efforts,
			Note:          note,
		})
	}
	return models, nil
}

func bailianAgentModelMeta() map[string]AgentModel {
	out := map[string]AgentModel{}
	for _, tplID := range []string{AgentTemplateBailianTokenPlan, AgentTemplateBailianCodingPlan, AgentTemplateBailianPayg} {
		t := FindAgentTemplate(tplID)
		if t == nil {
			continue
		}
		for _, m := range t.Models {
			m.DefaultDisabled = false
			if strings.HasPrefix(m.Note, "仅团队版") {
				m.Note = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(m.Note, "仅团队版；"), "仅团队版"))
			}
			out[m.ID] = m
		}
	}
	return out
}

// fetchAnthropicStyleModels 拉取 Anthropic 标准 {data:[{id, display_name}]} 列表
func fetchAnthropicStyleModels(base string, p AgentProvider) ([]AgentModel, error) {
	var out struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := fetchAgentModelsJSON(base+"/v1/models", p, &out); err != nil {
		return nil, err
	}
	models := make([]AgentModel, 0, len(out.Data))
	for _, d := range out.Data {
		id := strings.TrimSpace(d.ID)
		if id == "" {
			continue
		}
		label := strings.TrimSpace(d.DisplayName)
		if label == "" {
			label = id
		}
		models = append(models, enrichFetchedModel(AgentModel{ID: id, Label: label}))
	}
	return models, nil
}

// openAIModelsURL 推导 OpenAI 兼容模型列表地址，避免 /v1/v1/models 重复拼接。
func openAIModelsURL(base string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(trimmed, "/v1") || strings.HasSuffix(trimmed, "/compatible-mode/v1") || strings.HasSuffix(trimmed, "/v4") {
		return trimmed + "/models"
	}
	return trimmed + "/v1/models"
}

// fetchGeminiModels 拉取 Google Generative AI {models:[{name:"models/...", displayName:"..."}]} 列表。
func fetchGeminiModels(base string, src AgentProvider) ([]AgentModel, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	targetURL := trimmed + "/v1beta/models"
	if strings.HasSuffix(trimmed, "/v1beta") {
		targetURL = trimmed + "/models"
	}
	var out struct {
		Models []struct {
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
		} `json:"models"`
	}
	p := src
	p.APIProtocol = AgentAPIProtocolGoogleGenerativeAI
	if err := fetchAgentModelsJSON(targetURL, p, &out); err != nil {
		return nil, err
	}
	models := make([]AgentModel, 0, len(out.Models))
	for _, m := range out.Models {
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.Name), "models/"))
		if id == "" {
			continue
		}
		label := strings.TrimSpace(m.DisplayName)
		if label == "" {
			label = id
		}
		models = append(models, enrichFetchedModel(AgentModel{ID: id, Label: label}))
	}
	return models, nil
}

// fetchOpenAIStyleModels 拉取 OpenAI 风格 {data:[{id}]} 列表（Bearer 鉴权）
func fetchOpenAIStyleModels(targetURL string, src AgentProvider) ([]AgentModel, error) {
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	p := AgentProvider{
		AuthStyle:  AgentAuthAuthToken,
		APIKey:     src.APIKey,
		OwnerScope: src.OwnerScope,
		Template:   src.Template,
	}
	if err := fetchAgentModelsJSON(targetURL, p, &out); err != nil {
		return nil, err
	}
	models := make([]AgentModel, 0, len(out.Data))
	for _, d := range out.Data {
		models = append(models, enrichFetchedModel(AgentModel{ID: d.ID, Label: d.ID}))
	}
	return models, nil
}

// fetchAgentModelsJSON GET url 并按 p 的鉴权方式带认证头，把 JSON 响应解码到 out
func fetchAgentModelsJSON(rawURL string, p AgentProvider, out any) error {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("构造请求失败: %w", err)
	}
	if p.APIKey != "" {
		if NormalizeAgentAPIProtocol(p.APIProtocol) == AgentAPIProtocolGoogleGenerativeAI && p.AuthStyle != AgentAuthAuthToken {
			req.Header.Set("x-goog-api-key", p.APIKey)
		} else if p.AuthStyle == AgentAuthAuthToken {
			req.Header.Set("Authorization", "Bearer "+p.APIKey)
		} else {
			req.Header.Set("x-api-key", p.APIKey)
			req.Header.Set("anthropic-version", "2023-06-01")
		}
	}
	targetScheme := strings.ToLower(strings.TrimSpace(req.URL.Scheme))
	wantHost := normalizeHostPortForScheme(req.URL.Host, targetScheme)
	client := newAgentHTTPClientForProvider(p.OwnerScope, p.Template, agentFetchTimeout,
		func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("%w: 重定向次数超出限制", errAgentRedirectBlocked)
			}
			if r.URL == nil || r.URL.User != nil {
				r.Header.Del("Authorization")
				r.Header.Del("x-api-key")
				r.Header.Del("x-goog-api-key")
				return fmt.Errorf("%w: 禁止包含凭据的重定向目标", errAgentRedirectBlocked)
			}
			nextScheme := strings.ToLower(strings.TrimSpace(r.URL.Scheme))
			if nextScheme != targetScheme || normalizeHostPortForScheme(r.URL.Host, nextScheme) != wantHost {
				r.Header.Del("Authorization")
				r.Header.Del("x-api-key")
				r.Header.Del("x-goog-api-key")
				return fmt.Errorf("%w: 禁止跨源或降级重定向至 %s://%s", errAgentRedirectBlocked, r.URL.Scheme, r.URL.Host)
			}
			return nil
		})
	client.Timeout = agentFetchTimeout
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.Is(err, errAgentSSRFBlocked) || errors.Is(err, errAgentRedirectBlocked) {
			if errors.As(err, &ue) && ue.Err != nil {
				return ue.Err
			}
			return err
		}
		return errors.New("请求上游模型列表接口失败，请检查地址与网络连通性")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		clean := truncateRunes(SanitizeAuditText(strings.TrimSpace(string(snippet))), 200)
		if clean != "" {
			return fmt.Errorf("上游返回 %s: %s", resp.Status, clean)
		}
		return fmt.Errorf("上游返回 %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("解析上游响应失败: %w", err)
	}
	return nil
}

// agentURLOrigin 取接口地址的 scheme://host（应对用户修改地域域名或代理的场景）
func agentURLOrigin(baseURL string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errString("接口地址无法解析: " + baseURL)
	}
	return u.Scheme + "://" + u.Host, nil
}

// enrichFetchedModel 补全拉取模型的元数据：已知表命中用准确值，未命中给默认值
func enrichFetchedModel(m AgentModel) AgentModel {
	if m.Label == "" {
		m.Label = m.ID
	}
	if known, ok := knownAgentModelMeta()[m.ID]; ok {
		m.ContextWindow = known.ContextWindow
		m.EffortLevels = known.EffortLevels
		if known.Note != "" {
			if m.Note != "" {
				m.Note += "；"
			}
			m.Note += known.Note
		}
		return m
	}
	m.ContextWindow = AgentFetchedModelDefaultContextWindow
	m.EffortLevels = []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}
	return m
}

// knownAgentModelMeta 已知模型元数据表（以内置模板的模型数据为种子），按模型标识索引
func knownAgentModelMeta() map[string]AgentModel {
	known := map[string]AgentModel{}
	for _, t := range AgentProviderTemplates() {
		for _, m := range t.Models {
			m.DefaultDisabled = false
			if strings.HasPrefix(m.Note, "仅团队版") {
				m.Note = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(m.Note, "仅团队版；"), "仅团队版"))
			}
			known[m.ID] = m
		}
	}
	return known
}
