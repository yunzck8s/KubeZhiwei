package service

import (
	"fmt"
	"net/url"
	"strings"
)

// ===== AI agent 的 LLM provider 模型与内置模板 =====
//
// 已核实的端点事实（2026-08-18，见 docs/ai-agent-design.md §4）：
//   - DeepSeek 按量：https://api.deepseek.com/anthropic，x-api-key 鉴权，模型名自动映射
//   - Kimi Code 订阅：https://api.kimi.com/coding/，x-api-key 鉴权，模型按会员档位
//   - Kimi 开放平台按量：https://api.moonshot.cn/anthropic，ANTHROPIC_AUTH_TOKEN（Bearer）鉴权
//   - Ollama 本地/自建：http://<host>:11434（官方 Anthropic 兼容层），鉴权不校验、token 占位即可
// 两个 Kimi 端点鉴权方式不同，必须拆成两个模板，不能合并。
//   - GLM Coding 套餐（2026-08-28 官方文档）：https://open.bigmodel.cn/api/anthropic，
//     ANTHROPIC_AUTH_TOKEN（Bearer）鉴权；glm-5.3 强制深度思考且 reasoning_effort 支持 low/high/max，
//     glm-5.2 加 [1m] 后缀开 1M 上下文
//   - MiniMax M Plan 订阅 / 开放平台按量：https://api.minimaxi.com/anthropic（国内）或
//     https://api.minimax.io/anthropic（国际），强制 ANTHROPIC_AUTH_TOKEN（Bearer）鉴权（拒绝 x-api-key）

// AgentProvider 模板类型
const (
	AgentTemplateBailianTokenPlan  = "bailian-token-plan"  // 阿里云百炼 Token Plan
	AgentTemplateBailianPayg       = "bailian-payg"        // 阿里云百炼按量计费
	AgentTemplateBailianCodingPlan = "bailian-coding-plan" // 阿里云百炼 Coding Plan
	AgentTemplateDeepseek          = "deepseek"            // DeepSeek 官方按量接口
	AgentTemplateKimiCoding        = "kimi-coding"         // Kimi 会员订阅（频控窗口）
	AgentTemplateKimiPlatform      = "kimi-platform"       // Kimi 开放平台按量接口
	AgentTemplateCustom            = "custom"              // 自定义兼容接口
	AgentTemplateOllama            = "ollama"              // Ollama 本地/自建
	AgentTemplateGLMCoding         = "glm-coding"          // 智谱 GLM 订阅套餐
	AgentTemplateGLMPlatform       = "glm-platform"        // 智谱 GLM 开放平台按量接口
	AgentTemplateMinimaxCoding     = "minimax-coding"      // MiniMax 订阅套餐（M Plan）
	AgentTemplateMinimaxPlatform   = "minimax-platform"    // MiniMax 开放平台按量接口
	AgentTemplateVLLM              = "vllm"                // vLLM OpenAI 兼容自建服务
	AgentTemplateOneAPI            = "oneapi"              // OneAPI / NewAPI OpenAI 兼容网关
	AgentTemplateQwenOpenAI        = "qwen-openai"         // 阿里云百炼 Qwen OpenAI 兼容按量接口
	AgentTemplateDeepseekOpenAI    = "deepseek-openai"     // DeepSeek 官方 OpenAI 兼容按量接口
)

// AgentProvider 上游接口协议（Phase 2 多协议支持）
const (
	AgentAPIProtocolAnthropicMessages  = "anthropic-messages"
	AgentAPIProtocolOpenAICompletions  = "openai-completions"
	AgentAPIProtocolOpenAIResponses    = "openai-responses"
	AgentAPIProtocolGoogleGenerativeAI = "google-generative-ai"
)

// NormalizeAgentAPIProtocol 归一化供应商 API 协议（留空回退至 anthropic-messages）。
func NormalizeAgentAPIProtocol(proto string) string {
	p := strings.ToLower(strings.TrimSpace(proto))
	if p == "" {
		return AgentAPIProtocolAnthropicMessages
	}
	return p
}

// ValidateAgentAPIProtocol 校验供应商 API 协议取值合法性。
func ValidateAgentAPIProtocol(proto string) error {
	switch NormalizeAgentAPIProtocol(proto) {
	case AgentAPIProtocolAnthropicMessages,
		AgentAPIProtocolOpenAICompletions,
		AgentAPIProtocolOpenAIResponses,
		AgentAPIProtocolGoogleGenerativeAI:
		return nil
	default:
		return errString("不支持的接口协议: " + strings.TrimSpace(proto))
	}
}

// IsSubscriptionAgentTemplate 判断是否为含频控窗口或合规限制的订阅制套餐模板
func IsSubscriptionAgentTemplate(tpl string) bool {
	switch tpl {
	case AgentTemplateBailianTokenPlan, AgentTemplateBailianCodingPlan, AgentTemplateKimiCoding, AgentTemplateGLMCoding, AgentTemplateMinimaxCoding:
		return true
	default:
		return false
	}
}

// Agent 鉴权方式
const (
	AgentAuthAPIKey    = "api_key"    // x-api-key 头
	AgentAuthAuthToken = "auth_token" // Authorization: Bearer 头
)

// Agent 思考强度档位（UI 四档；按模型能力降级）
const (
	AgentEffortLow    = "low"
	AgentEffortMedium = "medium"
	AgentEffortHigh   = "high"
	AgentEffortMax    = "max"
)

// AgentModel 一个供应商下的可选模型
type AgentModel struct {
	ID              string   `json:"id"`                         // 发给端点的模型标识（如 k3[1m]、deepseek-v4-pro）
	Label           string   `json:"label"`                      // 显示名
	ContextWindow   int      `json:"context_window"`             // 上下文窗口（决定压缩触发水位，配错会过早压缩或超限）
	EffortLevels    []string `json:"effort_levels"`              // 支持的思考档位（low/medium/high/max 子集）
	Note            string   `json:"note,omitempty"`             // 约束说明（如「仅团队版」「强制思考」）
	DefaultDisabled bool     `json:"default_disabled,omitempty"` // 新建供应商时是否默认不勾选（如百炼 Token Plan 团队版独享模型）
}

// AgentProvider 归属作用域与共享模式常量
const (
	AgentProviderOwnerScopePlatform = "platform"
	AgentProviderOwnerScopePersonal = "personal"

	AgentProviderShareModePrivate       = "private"
	AgentProviderShareModeAllUsers      = "all_users"
	AgentProviderShareModeSpecificUsers = "specific_users"
)

// AgentProvider 一个大模型供应商配置（支持平台级与个人级归属、受控共享与自定义单价）
type AgentProvider struct {
	ID           string                     `json:"id"`
	Name         string                     `json:"name"`
	Template     string                     `json:"template"`
	Logo         string                     `json:"logo,omitempty"` // 品牌图标标识；"none" 表示显式无图标
	BaseURL      string                     `json:"base_url"`
	APIProtocol  string                     `json:"api_protocol,omitempty"`
	AuthStyle    string                     `json:"auth_style"`
	APIKey       string                     `json:"api_key,omitempty"` // 持久化用；接口回显一律掩码或非归属剥离
	Models       []AgentModel               `json:"models"`
	Enabled      bool                       `json:"enabled"`
	OwnerUserID  string                     `json:"owner_user_id,omitempty"`
	OwnerScope   string                     `json:"owner_scope,omitempty"`  // platform | personal
	ShareMode    string                     `json:"share_mode,omitempty"`   // private | all_users | specific_users
	SharedModels []string                   `json:"shared_models,omitempty"`
	ModelPricing map[string]AgentModelPrice `json:"model_pricing,omitempty"`
	CreatedAt    string                     `json:"created_at"`
	UpdatedAt    string                     `json:"updated_at"`
}

func cloneAgentModels(in []AgentModel) []AgentModel {
	if in == nil {
		return []AgentModel{}
	}
	models := make([]AgentModel, len(in))
	for i, m := range in {
		if m.EffortLevels == nil {
			m.EffortLevels = []string{}
		} else {
			m.EffortLevels = append([]string(nil), m.EffortLevels...)
		}
		models[i] = m
	}
	return models
}

func cloneModelPricing(in map[string]AgentModelPrice) map[string]AgentModelPrice {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]AgentModelPrice, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Masked 返回接口密钥掩码后的副本（供归属者或管理员接口回显，同时确保嵌套切片不为 nil）
func (p AgentProvider) Masked() AgentProvider {
	p.APIKey = MaskAgentAPIKey(p.APIKey)
	p.APIProtocol = NormalizeAgentAPIProtocol(p.APIProtocol)
	p.Models = cloneAgentModels(p.Models)
	if p.SharedModels == nil {
		p.SharedModels = []string{}
	} else {
		p.SharedModels = append([]string(nil), p.SharedModels...)
	}
	p.ModelPricing = cloneModelPricing(p.ModelPricing)
	return p
}

// RedactedForNonOwner 返回面向非归属者的安全副本：彻底剥离 APIKey 与敏感 BaseURL，保留 api_protocol 元数据并按 shared_models 过滤可用模型。
func (p AgentProvider) RedactedForNonOwner() AgentProvider {
	p.APIKey = ""
	p.BaseURL = ""
	p.APIProtocol = NormalizeAgentAPIProtocol(p.APIProtocol)
	models := cloneAgentModels(p.Models)
	if len(p.SharedModels) > 0 {
		allowed := make(map[string]struct{}, len(p.SharedModels))
		for _, mid := range p.SharedModels {
			if t := strings.TrimSpace(mid); t != "" {
				allowed[t] = struct{}{}
			}
		}
		filtered := make([]AgentModel, 0, len(models))
		for _, m := range models {
			if _, ok := allowed[m.ID]; ok {
				filtered = append(filtered, m)
			}
		}
		p.Models = filtered
	} else {
		p.Models = models
	}
	if p.SharedModels == nil {
		p.SharedModels = []string{}
	} else {
		p.SharedModels = append([]string(nil), p.SharedModels...)
	}
	p.ModelPricing = cloneModelPricing(p.ModelPricing)
	return p
}

// MaskAgentAPIKey 掩码接口密钥：保留前 3 后 4，如 sk-a****wxyz
func MaskAgentAPIKey(key string) string {
	if key == "" {
		return ""
	}
	if len(key) <= 8 {
		return "****"
	}
	return key[:3] + "****" + key[len(key)-4:]
}

// FindModel 按模型标识查找模型
func (p *AgentProvider) FindModel(modelID string) *AgentModel {
	for i := range p.Models {
		if p.Models[i].ID == modelID {
			return &p.Models[i]
		}
	}
	return nil
}

// AgentProviderTemplate 内置模板（界面按 vendor 聚合并预填；管理员只需填写密钥与勾选模型）
type AgentProviderTemplate struct {
	Template        string       `json:"template"`
	Vendor          string       `json:"vendor"`            // bailian | kimi | glm | minimax | deepseek | ollama | custom
	VendorName      string       `json:"vendor_name"`       // 阿里云百炼 | Kimi | 智谱 GLM | MiniMax | DeepSeek | Ollama | 自定义
	VendorSummary   string       `json:"vendor_summary"`    // 供应商卡片单行短简介（≤18字）
	PlanName        string       `json:"plan_name"`         // 二级方案名称（如 Token Plan / 按量计费 / Coding Plan）
	DefaultLogo     string       `json:"default_logo"`      // 默认品牌图标标识（custom 为 "none"）
	EditableBaseURL bool         `json:"editable_base_url"` // 是否开放接口地址编辑（bailian-payg / minimax / ollama / custom）
	CanFetchModels  bool         `json:"can_fetch_models"`  // 是否支持在线拉取模型列表
	Name            string       `json:"name"`
	BaseURL         string       `json:"base_url"`
	APIProtocol     string       `json:"api_protocol,omitempty"`
	AuthStyle       string       `json:"auth_style"`
	Models          []AgentModel `json:"models"`
	Doc             string       `json:"doc"` // 单行精炼注意事项（≤45字）
}

func glmBuiltinModels() []AgentModel {
	allEfforts := []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}
	return []AgentModel{
		{ID: "glm-5.3", Label: "GLM 5.3（旗舰）", ContextWindow: 204800, EffortLevels: allEfforts, Note: "强制深度思考，四档思考强度原生支持"},
		{ID: "glm-5.3[1m]", Label: "GLM 5.3（1M 上下文）", ContextWindow: 1048576, EffortLevels: append([]string(nil), allEfforts...), Note: "1M 长上下文窗口"},
		{ID: "glm-5.3-flash", Label: "GLM 5.3 Flash（高性价比）", ContextWindow: 204800, EffortLevels: append([]string(nil), allEfforts...), Note: "原生多模态，高吞吐低消耗"},
		{ID: "glm-5.3-flash[1m]", Label: "GLM 5.3 Flash（1M 上下文）", ContextWindow: 1048576, EffortLevels: append([]string(nil), allEfforts...), Note: "1M 长上下文窗口"},
		{ID: "glm-5.2", Label: "GLM 5.2", ContextWindow: 204800, EffortLevels: append([]string(nil), allEfforts...)},
		{ID: "glm-5.2[1m]", Label: "GLM 5.2（1M 上下文）", ContextWindow: 1048576, EffortLevels: append([]string(nil), allEfforts...), Note: "1M 长上下文窗口"},
		{ID: "glm-4.5-air", Label: "GLM 4.5 Air（轻量）", ContextWindow: 131072, EffortLevels: append([]string(nil), allEfforts...), Note: "低延迟，适合摘要与快答"},
	}
}

func minimaxBuiltinModels() []AgentModel {
	allEfforts := []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}
	return []AgentModel{
		{ID: "MiniMax-M4", Label: "MiniMax M4（旗舰）", ContextWindow: 1000000, EffortLevels: allEfforts, Note: "旗舰推理与编程模型"},
		{ID: "MiniMax-M3.1-Flash", Label: "MiniMax M3.1 Flash（高性价比）", ContextWindow: 1000000, EffortLevels: append([]string(nil), allEfforts...), Note: "高吞吐低延迟"},
		{ID: "MiniMax-M3", Label: "MiniMax M3", ContextWindow: 1000000, EffortLevels: append([]string(nil), allEfforts...)},
		{ID: "MiniMax-M2.7", Label: "MiniMax M2.7", ContextWindow: 204800, EffortLevels: append([]string(nil), allEfforts...), DefaultDisabled: true},
		{ID: "MiniMax-M2.5", Label: "MiniMax M2.5", ContextWindow: 196608, EffortLevels: append([]string(nil), allEfforts...), DefaultDisabled: true},
	}
}

// AgentProviderTemplates 内置模板清单
func AgentProviderTemplates() []AgentProviderTemplate {
	const (
		bailianSummary = "通义千问与主流模型全家桶"
		kimiSummary    = "月之暗面长上下文与编程模型"
		glmSummary     = "智谱清言旗舰推理与编程模型"
		minimaxSummary = "MiniMax 旗舰推理与编程模型"
	)
	tpls := []AgentProviderTemplate{
		{
			Template:        AgentTemplateBailianTokenPlan,
			Vendor:          "bailian",
			VendorName:      "阿里云百炼",
			VendorSummary:   bailianSummary,
			PlanName:        "Token Plan",
			DefaultLogo:     "bailian",
			EditableBaseURL: false,
			CanFetchModels:  false,
			Name:            "阿里云百炼（Token Plan）",
			BaseURL:         "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic",
			AuthStyle:       AgentAuthAuthToken,
			Models: []AgentModel{
				{ID: "auto", Label: "Auto 智能路由", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "按任务复杂度自动匹配模型"},
				{ID: "qwen3.8-max", Label: "Qwen3.8 Max", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "旗舰推理模型"},
				{ID: "qwen3.8-flash", Label: "Qwen3.8 Flash", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "轻量高速模型"},
				{ID: "qwen3.7-max", Label: "Qwen3.7 Max", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "qwen3.7-plus", Label: "Qwen3.7 Plus", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "qwen3.6-flash", Label: "Qwen3.6 Flash", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}},
				{ID: "deepseek-v4-pro", Label: "DeepSeek V4 Pro", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "glm-5.3", Label: "GLM 5.3", ContextWindow: 202752, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "qwen3.6-plus", Label: "Qwen3.6 Plus", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "仅团队版", DefaultDisabled: true},
				{ID: "kimi-k2.7-code", Label: "Kimi K2.7 Code", ContextWindow: 262144, EffortLevels: []string{AgentEffortHigh, AgentEffortMax}, Note: "仅团队版；强制思考", DefaultDisabled: true},
				{ID: "kimi-k2.5", Label: "Kimi K2.5", ContextWindow: 262144, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "仅团队版", DefaultDisabled: true},
				{ID: "glm-5", Label: "GLM 5", ContextWindow: 202752, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "仅团队版", DefaultDisabled: true},
				{ID: "MiniMax-M2.5", Label: "MiniMax M2.5", ContextWindow: 196608, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "仅团队版", DefaultDisabled: true},
			},
			Doc: "使用百炼 Token Plan 专属密钥，按套餐额度抵扣，勿与按量密钥混用。",
		},
		{
			Template:        AgentTemplateBailianPayg,
			Vendor:          "bailian",
			VendorName:      "阿里云百炼",
			VendorSummary:   bailianSummary,
			PlanName:        "按量计费",
			DefaultLogo:     "bailian",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "阿里云百炼（按量计费）",
			BaseURL:         "https://dashscope.aliyuncs.com/apps/anthropic",
			AuthStyle:       AgentAuthAuthToken,
			Models: []AgentModel{
				{ID: "qwen3.8-max", Label: "Qwen3.8 Max", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "旗舰推理模型"},
				{ID: "qwen3.8-flash", Label: "Qwen3.8 Flash", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "轻量高速模型"},
				{ID: "qwen3.7-max", Label: "Qwen3.7 Max", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "qwen3.7-plus", Label: "Qwen3.7 Plus", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "qwen3.6-plus", Label: "Qwen3.6 Plus", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "qwen3.6-flash", Label: "Qwen3.6 Flash", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}},
				{ID: "deepseek-v4-pro", Label: "DeepSeek V4 Pro", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "glm-5.3", Label: "GLM 5.3", ContextWindow: 202752, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "kimi-k2.5", Label: "Kimi K2.5", ContextWindow: 262144, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "MiniMax-M2.5", Label: "MiniMax M2.5", ContextWindow: 196608, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
			},
			Doc: "使用百炼通用密钥（sk- 开头），可修改为业务空间或海外地域地址。",
		},
		{
			Template:        AgentTemplateBailianCodingPlan,
			Vendor:          "bailian",
			VendorName:      "阿里云百炼",
			VendorSummary:   bailianSummary,
			PlanName:        "Coding Plan",
			DefaultLogo:     "bailian",
			EditableBaseURL: false,
			CanFetchModels:  false,
			Name:            "阿里云百炼（Coding Plan）",
			BaseURL:         "https://coding.dashscope.aliyuncs.com/apps/anthropic",
			AuthStyle:       AgentAuthAuthToken,
			Models: []AgentModel{
				{ID: "qwen3.7-plus", Label: "Qwen3.7 Plus", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "qwen3.6-plus", Label: "Qwen3.6 Plus", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "qwen3.5-plus", Label: "Qwen3.5 Plus", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "kimi-k2.5", Label: "Kimi K2.5", ContextWindow: 262144, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "glm-5", Label: "GLM 5", ContextWindow: 202752, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "MiniMax-M2.5", Label: "MiniMax M2.5", ContextWindow: 196608, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
			},
			Doc: "使用百炼 Coding Plan 专属密钥（sk-sp- 开头），仅支持套餐内编程模型。",
		},
		{
			Template:        AgentTemplateKimiCoding,
			Vendor:          "kimi",
			VendorName:      "Kimi",
			VendorSummary:   kimiSummary,
			PlanName:        "会员订阅",
			DefaultLogo:     "kimi",
			EditableBaseURL: false,
			CanFetchModels:  false,
			Name:            "Kimi（会员订阅）",
			BaseURL:         "https://api.kimi.com/coding/",
			AuthStyle:       AgentAuthAPIKey,
			Models: []AgentModel{
				{ID: "kimi-for-coding", Label: "Kimi for Coding", ContextWindow: 262144, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "全档位可用"},
				{ID: "k3-256k", Label: "Kimi K3（256K）", ContextWindow: 262144, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "中高级会员可用"},
				{ID: "k3[1m]", Label: "Kimi K3（1M 上下文）", ContextWindow: 1048576, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "中高级会员可用；额度消耗约为两倍"},
				{ID: "kimi-for-coding-highspeed", Label: "Kimi for Coding 高速版", ContextWindow: 262144, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "高级会员可用；输出更快"},
			},
			Doc: "会员订阅含周期频控窗口，不建议用于后台自动告警分析。",
		},
		{
			Template:        AgentTemplateKimiPlatform,
			Vendor:          "kimi",
			VendorName:      "Kimi",
			VendorSummary:   kimiSummary,
			PlanName:        "按量计费",
			DefaultLogo:     "kimi",
			EditableBaseURL: false,
			CanFetchModels:  true,
			Name:            "Kimi（开放平台按量）",
			BaseURL:         "https://api.moonshot.cn/anthropic",
			AuthStyle:       AgentAuthAuthToken,
			Models: []AgentModel{
				{ID: "kimi-k3[1m]", Label: "Kimi K3（1M）", ContextWindow: 1048576, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "默认开启思考"},
				{ID: "kimi-k2.6", Label: "Kimi K2.6", ContextWindow: 262144, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}, Note: "思考可选，适合低延迟任务"},
				{ID: "kimi-k2.7-code", Label: "Kimi K2.7 Code", ContextWindow: 262144, EffortLevels: []string{AgentEffortHigh, AgentEffortMax}, Note: "强制思考，低档不可用"},
			},
			Doc: "开放平台按量计费（令牌鉴权，与 Kimi 会员订阅密钥不通用）。",
		},
		{
			Template:        AgentTemplateGLMCoding,
			Vendor:          "glm",
			VendorName:      "智谱 GLM",
			VendorSummary:   glmSummary,
			PlanName:        "订阅套餐",
			DefaultLogo:     "glm",
			EditableBaseURL: false,
			CanFetchModels:  false,
			Name:            "智谱 GLM（订阅套餐）",
			BaseURL:         "https://open.bigmodel.cn/api/anthropic",
			AuthStyle:       AgentAuthAuthToken,
			Models:          glmBuiltinModels(),
			Doc:             "智谱编程订阅套餐（个人版与团队版密钥独立），含周期调用额度。",
		},
		{
			Template:        AgentTemplateGLMPlatform,
			Vendor:          "glm",
			VendorName:      "智谱 GLM",
			VendorSummary:   glmSummary,
			PlanName:        "按量计费",
			DefaultLogo:     "glm",
			EditableBaseURL: false,
			CanFetchModels:  true,
			Name:            "智谱 GLM（开放平台按量）",
			BaseURL:         "https://open.bigmodel.cn/api/anthropic",
			AuthStyle:       AgentAuthAuthToken,
			Models:          glmBuiltinModels(),
			Doc:             "智谱开放平台按量计费，适合日常对话与后台自动告警分析。",
		},
		{
			Template:        AgentTemplateDeepseek,
			Vendor:          "deepseek",
			VendorName:      "DeepSeek",
			VendorSummary:   "深度求索高性价比推理模型",
			PlanName:        "按量计费",
			DefaultLogo:     "deepseek",
			EditableBaseURL: false,
			CanFetchModels:  true,
			Name:            "DeepSeek（官方按量）",
			BaseURL:         "https://api.deepseek.com/anthropic",
			AuthStyle:       AgentAuthAPIKey,
			Models: []AgentModel{
				{ID: "deepseek-v4-pro", Label: "DeepSeek V4 Pro", ContextWindow: 1000000, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "deepseek-v4-flash", Label: "DeepSeek V4 Flash", ContextWindow: 1000000, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}},
			},
			Doc: "官方按量计费接口，适合日常对话与后台自动告警分析。",
		},
		{
			Template:        AgentTemplateMinimaxCoding,
			Vendor:          "minimax",
			VendorName:      "MiniMax",
			VendorSummary:   minimaxSummary,
			PlanName:        "订阅套餐",
			DefaultLogo:     "minimax",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "MiniMax（M Plan 订阅）",
			BaseURL:         "https://api.minimaxi.com/anthropic",
			AuthStyle:       AgentAuthAuthToken,
			Models:          minimaxBuiltinModels(),
			Doc:             "M Plan 订阅密钥（与按量密钥不通用），支持切换国内/国际站。",
		},
		{
			Template:        AgentTemplateMinimaxPlatform,
			Vendor:          "minimax",
			VendorName:      "MiniMax",
			VendorSummary:   minimaxSummary,
			PlanName:        "按量计费",
			DefaultLogo:     "minimax",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "MiniMax（开放平台按量）",
			BaseURL:         "https://api.minimaxi.com/anthropic",
			AuthStyle:       AgentAuthAuthToken,
			Models:          minimaxBuiltinModels(),
			Doc:             "开放平台按量密钥（与 M Plan 订阅密钥不通用），支持切换国内/国际站。",
		},
		{
			Template:        AgentTemplateOllama,
			Vendor:          "ollama",
			VendorName:      "Ollama",
			VendorSummary:   "本地或内网自建开源模型服务",
			PlanName:        "本地自建",
			DefaultLogo:     "ollama",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "Ollama（本地自建）",
			BaseURL:         "http://localhost:11434",
			AuthStyle:       AgentAuthAuthToken,
			Models:          []AgentModel{}, // 空数组而非 nil；模型通过「获取模型列表」填充
			Doc:             "填写可达的 Ollama 地址（密钥任意填如 ollama），需选用支持工具调用的模型。",
		},
		{
			Template:        AgentTemplateVLLM,
			Vendor:          "vllm",
			VendorName:      "vLLM",
			VendorSummary:   "自建高性能 OpenAI 兼容推理服务",
			PlanName:        "OpenAI 兼容",
			DefaultLogo:     "none",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "vLLM（OpenAI 兼容）",
			BaseURL:         "http://localhost:8000/v1",
			APIProtocol:     AgentAPIProtocolOpenAICompletions,
			AuthStyle:       AgentAuthAuthToken,
			Models:          []AgentModel{},
			Doc:             "填写可达的 vLLM /v1 地址，支持一键拉取已加载模型清单。",
		},
		{
			Template:        AgentTemplateOneAPI,
			Vendor:          "oneapi",
			VendorName:      "OneAPI",
			VendorSummary:   "OpenAI 兼容多模型统一聚合网关",
			PlanName:        "OpenAI 兼容",
			DefaultLogo:     "none",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "OneAPI（OpenAI 兼容）",
			BaseURL:         "http://localhost:3000/v1",
			APIProtocol:     AgentAPIProtocolOpenAICompletions,
			AuthStyle:       AgentAuthAuthToken,
			Models:          []AgentModel{},
			Doc:             "填写 OneAPI / NewAPI 网关 /v1 地址与 Bearer 令牌。",
		},
		{
			Template:        AgentTemplateQwenOpenAI,
			Vendor:          "qwen-openai",
			VendorName:      "通义千问（OpenAI）",
			VendorSummary:   "阿里云百炼 OpenAI 兼容按量接口",
			PlanName:        "OpenAI 兼容",
			DefaultLogo:     "bailian",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "通义千问（OpenAI 兼容）",
			BaseURL:         "https://dashscope.aliyuncs.com/compatible-mode/v1",
			APIProtocol:     AgentAPIProtocolOpenAICompletions,
			AuthStyle:       AgentAuthAuthToken,
			Models: []AgentModel{
				{ID: "qwen3.8-max", Label: "Qwen3.8 Max", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "旗舰推理模型"},
				{ID: "qwen3.8-flash", Label: "Qwen3.8 Flash", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, Note: "轻量高速模型"},
				{ID: "qwen3.7-plus", Label: "Qwen3.7 Plus", ContextWindow: 983616, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
			},
			Doc: "使用百炼兼容模式密钥，支持切换业务空间或海外地域地址。",
		},
		{
			Template:        AgentTemplateDeepseekOpenAI,
			Vendor:          "deepseek-openai",
			VendorName:      "DeepSeek（OpenAI）",
			VendorSummary:   "DeepSeek 原生 OpenAI 兼容按量接口",
			PlanName:        "OpenAI 兼容",
			DefaultLogo:     "deepseek",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "DeepSeek（OpenAI 兼容）",
			BaseURL:         "https://api.deepseek.com/v1",
			APIProtocol:     AgentAPIProtocolOpenAICompletions,
			AuthStyle:       AgentAuthAuthToken,
			Models: []AgentModel{
				{ID: "deepseek-v4-pro", Label: "DeepSeek V4 Pro", ContextWindow: 1000000, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}},
				{ID: "deepseek-v4-flash", Label: "DeepSeek V4 Flash", ContextWindow: 1000000, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}},
			},
			Doc: "使用 DeepSeek 官方 OpenAI 兼容端点，Bearer 令牌鉴权。",
		},
		{
			Template:        AgentTemplateCustom,
			Vendor:          "custom",
			VendorName:      "自定义",
			VendorSummary:   "接入任意兼容接口或模型网关",
			PlanName:        "自定义",
			DefaultLogo:     "none",
			EditableBaseURL: true,
			CanFetchModels:  true,
			Name:            "自定义供应商",
			BaseURL:         "",
			APIProtocol:     AgentAPIProtocolAnthropicMessages,
			AuthStyle:       AgentAuthAPIKey,
			Models:          []AgentModel{}, // 空数组而非 nil：前端按数组遍历
			Doc:             "手动配置兼容接口地址、协议、鉴权方式与模型清单。",
		},
	}
	for i := range tpls {
		if tpls[i].APIProtocol == "" {
			tpls[i].APIProtocol = AgentAPIProtocolAnthropicMessages
		}
	}
	return tpls
}

// FindAgentTemplate 按模板标识查内置模板
func FindAgentTemplate(template string) *AgentProviderTemplate {
	tpls := AgentProviderTemplates()
	for i := range tpls {
		if tpls[i].APIProtocol == "" {
			tpls[i].APIProtocol = AgentAPIProtocolAnthropicMessages
		}
		if tpls[i].Template == template {
			t := tpls[i]
			return &t
		}
	}
	return nil
}

func agentEffortLabel(effort string) string {
	switch effort {
	case AgentEffortLow:
		return "低"
	case AgentEffortMedium:
		return "中"
	case AgentEffortHigh:
		return "高"
	case AgentEffortMax:
		return "极高"
	default:
		return effort
	}
}

// backfillLegacyMediumEffort 为历史配置中的同时含 low 与 high 且尚未含 medium 的模型补入中档。
func backfillLegacyMediumEffort(levels []string) ([]string, bool) {
	hasLow, hasMedium, hasHigh := false, false, false
	for _, l := range levels {
		switch l {
		case AgentEffortLow:
			hasLow = true
		case AgentEffortMedium:
			hasMedium = true
		case AgentEffortHigh:
			hasHigh = true
		}
	}
	if !hasLow || !hasHigh || hasMedium {
		return levels, false
	}
	out := make([]string, 0, len(levels)+1)
	inserted := false
	for _, l := range levels {
		out = append(out, l)
		if !inserted && l == AgentEffortLow {
			out = append(out, AgentEffortMedium)
			inserted = true
		}
	}
	return out, true
}

// nearestAgentEffort 按模型能力表降级请求的思考档位，返回实际生效档与降级说明。
// 档位序：low < medium < high < max。请求档不可用时取不超过它的最高档；都更高时取最低可用档。
func nearestAgentEffort(levels []string, requested string) (string, string) {
	if len(levels) == 0 {
		return requested, ""
	}
	order := map[string]int{AgentEffortLow: 0, AgentEffortMedium: 1, AgentEffortHigh: 2, AgentEffortMax: 3}
	reqRank, ok := order[requested]
	if !ok {
		requested = AgentEffortHigh
		reqRank = order[AgentEffortHigh]
	}
	for _, l := range levels {
		if l == requested {
			return requested, ""
		}
	}
	best := ""
	for _, l := range levels {
		if order[l] <= reqRank && (best == "" || order[l] > order[best]) {
			best = l
		}
	}
	if best == "" {
		best = levels[0]
		for _, l := range levels {
			if order[l] < order[best] {
				best = l
			}
		}
	}
	return best, "模型不支持思考强度「" + agentEffortLabel(requested) + "」，已自动调整为「" + agentEffortLabel(best) + "」"
}

// validateAgentProviderBaseURL 校验供应商接口地址合法性，拦截空白、占位符、userinfo 与查询/片段注入字符。
func validateAgentProviderBaseURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errString("接口地址不能为空")
	}
	if strings.ContainsAny(trimmed, "{}") {
		return errString("接口地址包含未替换的占位符，请填写真实地址")
	}
	if strings.ContainsAny(trimmed, "?#\r\n\x00") {
		return errString("接口地址不允许包含查询参数、锚点（#）或控制字符")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("接口地址无法解析: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return errString("接口地址仅支持 http:// 或 https:// 协议")
	}
	if u.User != nil {
		return errString("接口地址不允许携带 userinfo 凭据")
	}
	if strings.TrimSpace(u.Host) == "" || strings.TrimSpace(u.Hostname()) == "" {
		return errString("接口地址缺少有效主机名")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errString("接口地址不允许包含查询参数或锚点")
	}
	return nil
}

// validateAgentProvider 创建/更新前的合法性校验
func validateAgentProvider(p *AgentProvider) error {
	if strings.TrimSpace(p.Name) == "" {
		return errString("供应商名称不能为空")
	}
	switch p.Template {
	case AgentTemplateBailianTokenPlan,
		AgentTemplateBailianPayg,
		AgentTemplateBailianCodingPlan,
		AgentTemplateDeepseek,
		AgentTemplateKimiCoding,
		AgentTemplateKimiPlatform,
		AgentTemplateCustom,
		AgentTemplateOllama,
		AgentTemplateGLMCoding,
		AgentTemplateGLMPlatform,
		AgentTemplateMinimaxCoding,
		AgentTemplateMinimaxPlatform,
		AgentTemplateVLLM,
		AgentTemplateOneAPI,
		AgentTemplateQwenOpenAI,
		AgentTemplateDeepseekOpenAI:
	default:
		return errString("供应商模板非法: " + p.Template)
	}
	if strings.TrimSpace(p.APIProtocol) == "" {
		if t := FindAgentTemplate(p.Template); t != nil && t.APIProtocol != "" {
			p.APIProtocol = t.APIProtocol
		} else {
			p.APIProtocol = AgentAPIProtocolAnthropicMessages
		}
	}
	if err := ValidateAgentAPIProtocol(p.APIProtocol); err != nil {
		return err
	}
	p.APIProtocol = NormalizeAgentAPIProtocol(p.APIProtocol)
	if err := validateAgentProviderBaseURL(p.BaseURL); err != nil {
		return err
	}
	if (p.APIProtocol == AgentAPIProtocolOpenAICompletions || p.APIProtocol == AgentAPIProtocolOpenAIResponses) && p.AuthStyle == "" {
		p.AuthStyle = AgentAuthAuthToken
	}
	switch p.AuthStyle {
	case AgentAuthAPIKey, AgentAuthAuthToken:
	default:
		return errString("鉴权方式非法，仅支持请求头密钥或令牌鉴权")
	}
	if len(p.Models) == 0 {
		return errString("至少配置一个模型")
	}
	seenModels := make(map[string]struct{}, len(p.Models))
	for i := range p.Models {
		m := &p.Models[i]
		id := strings.TrimSpace(m.ID)
		if id == "" {
			return errString("模型标识不能为空")
		}
		if _, dup := seenModels[id]; dup {
			return errString("存在重复的模型标识: " + id)
		}
		seenModels[id] = struct{}{}
		if m.ContextWindow <= 0 {
			return errString("模型 " + id + " 的上下文窗口必须为正数")
		}
		if m.EffortLevels == nil {
			m.EffortLevels = []string{}
		}
		for _, e := range m.EffortLevels {
			if e != AgentEffortLow && e != AgentEffortMedium && e != AgentEffortHigh && e != AgentEffortMax {
				return errString("模型 " + id + " 的思考强度档位非法: " + e)
			}
		}
	}
	p.OwnerUserID = strings.TrimSpace(p.OwnerUserID)
	p.OwnerScope = strings.TrimSpace(p.OwnerScope)
	if p.OwnerScope == "" {
		if p.OwnerUserID != "" {
			p.OwnerScope = AgentProviderOwnerScopePersonal
		} else {
			p.OwnerScope = AgentProviderOwnerScopePlatform
		}
	}
	switch p.OwnerScope {
	case AgentProviderOwnerScopePlatform, AgentProviderOwnerScopePersonal:
	default:
		return errString("供应商归属作用域非法: " + p.OwnerScope)
	}
	if p.OwnerScope == AgentProviderOwnerScopePlatform {
		p.OwnerUserID = ""
	}
	if p.OwnerScope == AgentProviderOwnerScopePersonal {
		if p.OwnerUserID == "" {
			return errString("个人供应商必须绑定归属用户")
		}
		if err := validatePersonalProviderBaseURL(p.BaseURL); err != nil {
			return err
		}
	}
	p.ShareMode = strings.TrimSpace(p.ShareMode)
	if p.ShareMode == "" {
		if p.OwnerScope == AgentProviderOwnerScopePlatform {
			p.ShareMode = AgentProviderShareModeAllUsers
		} else {
			p.ShareMode = AgentProviderShareModePrivate
		}
	}
	switch p.ShareMode {
	case AgentProviderShareModePrivate, AgentProviderShareModeAllUsers, AgentProviderShareModeSpecificUsers:
	default:
		return errString("供应商共享模式非法: " + p.ShareMode)
	}
	normalizedShared := normalizeStringSlice(p.SharedModels)
	if len(normalizedShared) > 0 {
		pruned := make([]string, 0, len(normalizedShared))
		for _, mid := range normalizedShared {
			if _, ok := seenModels[mid]; ok {
				pruned = append(pruned, mid)
			}
		}
		if len(pruned) == 0 && p.ShareMode != AgentProviderShareModePrivate {
			return errString("已开放共享的模型子集在当前模型列表中不存在，请先调整共享策略")
		}
		normalizedShared = pruned
	}
	p.SharedModels = normalizedShared
	return nil
}

type errString string

func (e errString) Error() string { return string(e) }
