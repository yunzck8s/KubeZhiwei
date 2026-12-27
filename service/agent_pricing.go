package service

import (
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// AgentModelPrice 单模型 Token 计费单价（每百万 Token，支持缓存读写及 DeepSeek 峰谷倍率）
type AgentModelPrice struct {
	Currency           string  `json:"currency"`                       // CNY | USD
	InputPer1M         float64 `json:"input_per_1m"`                   // 输入单价 / 1M tokens
	CacheWritePer1M    float64 `json:"cache_write_per_1m"`             // 缓存写入单价 / 1M tokens
	CacheReadPer1M     float64 `json:"cache_read_per_1m"`              // 缓存命中单价 / 1M tokens
	OutputPer1M        float64 `json:"output_per_1m"`                  // 输出单价 / 1M tokens
	PeakHourMultiplier float64 `json:"peak_hour_multiplier,omitempty"` // 高峰时段倍率（如 DeepSeek 08:30-00:30 CST）
}

// RecommendedQuotaModeForTemplate 返回各供应商模板推荐的默认额度模式与统计周期
func RecommendedQuotaModeForTemplate(tpl string) (quotaMode string, defaultPeriod string) {
	switch strings.TrimSpace(tpl) {
	case AgentTemplateBailianTokenPlan:
		return store.AgentQuotaModeWeightedTokens, store.AgentQuotaPeriodMonthly
	case AgentTemplateBailianCodingPlan, AgentTemplateKimiCoding, AgentTemplateGLMCoding, AgentTemplateMinimaxCoding:
		return store.AgentQuotaModeTurns, store.AgentQuotaPeriodRolling5h
	case AgentTemplateOllama, AgentTemplateVLLM:
		return store.AgentQuotaModeUnlimited, store.AgentQuotaPeriodTotal
	case AgentTemplateBailianPayg, AgentTemplateDeepseek, AgentTemplateKimiPlatform, AgentTemplateGLMPlatform, AgentTemplateMinimaxPlatform, AgentTemplateCustom,
		AgentTemplateOneAPI, AgentTemplateQwenOpenAI, AgentTemplateDeepseekOpenAI:
		return store.AgentQuotaModeCost, store.AgentQuotaPeriodMonthly
	default:
		return store.AgentQuotaModeCost, store.AgentQuotaPeriodMonthly
	}
}

var shanghaiLoc = time.FixedZone("CST", 8*3600)

// IsDeepSeekPeakHour 判断是否处于 DeepSeek 北京时间标准高峰时段（08:30 ~ 次日 00:30，其余 00:30~08:30 为错峰半价时段）
func IsDeepSeekPeakHour(at time.Time) bool {
	if at.IsZero() {
		at = time.Now()
	}
	cst := at.In(shanghaiLoc)
	mins := cst.Hour()*60 + cst.Minute()
	// Off-peak is [00:30, 08:30) -> [30, 510)
	return mins < 30 || mins >= 510
}

// builtinPricingCatalog 内置全 12 套模板参考单价目录（单位：CNY 或 USD / 1M tokens）
var builtinPricingCatalog = map[string]map[string]AgentModelPrice{
	AgentTemplateBailianPayg: {
		"qwen3.8-max":     {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.4, OutputPer1M: 16.0},
		"qwen3.8-flash":   {Currency: "CNY", InputPer1M: 0.3, CacheWritePer1M: 0.375, CacheReadPer1M: 0.03, OutputPer1M: 1.2},
		"qwen3.7-max":     {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.4, OutputPer1M: 16.0},
		"qwen3.7-plus":    {Currency: "CNY", InputPer1M: 0.8, CacheWritePer1M: 1.0, CacheReadPer1M: 0.08, OutputPer1M: 2.0},
		"qwen3.6-plus":    {Currency: "CNY", InputPer1M: 0.8, CacheWritePer1M: 1.0, CacheReadPer1M: 0.08, OutputPer1M: 2.0},
		"qwen3.6-flash":   {Currency: "CNY", InputPer1M: 0.15, CacheWritePer1M: 0.19, CacheReadPer1M: 0.015, OutputPer1M: 0.6},
		"deepseek-v4-pro": {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.5, CacheReadPer1M: 0.2, OutputPer1M: 8.0},
		"glm-5.3":         {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.8, OutputPer1M: 16.0},
		"kimi-k2.5":       {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.7, OutputPer1M: 16.0},
		"MiniMax-M2.5":    {Currency: "CNY", InputPer1M: 2.1, CacheWritePer1M: 2.6, CacheReadPer1M: 0.21, OutputPer1M: 8.4},
		"*":               {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.5, CacheReadPer1M: 0.2, OutputPer1M: 8.0},
	},
	AgentTemplateBailianTokenPlan: {
		"auto":            {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.5, CacheReadPer1M: 0.2, OutputPer1M: 8.0},
		"qwen3.8-max":     {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.4, OutputPer1M: 16.0},
		"qwen3.8-flash":   {Currency: "CNY", InputPer1M: 0.3, CacheWritePer1M: 0.375, CacheReadPer1M: 0.03, OutputPer1M: 1.2},
		"qwen3.7-max":     {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.4, OutputPer1M: 16.0},
		"qwen3.7-plus":    {Currency: "CNY", InputPer1M: 0.8, CacheWritePer1M: 1.0, CacheReadPer1M: 0.08, OutputPer1M: 2.0},
		"qwen3.6-flash":   {Currency: "CNY", InputPer1M: 0.15, CacheWritePer1M: 0.19, CacheReadPer1M: 0.015, OutputPer1M: 0.6},
		"deepseek-v4-pro": {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.5, CacheReadPer1M: 0.2, OutputPer1M: 8.0},
		"glm-5.3":         {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.8, OutputPer1M: 16.0},
		"qwen3.6-plus":    {Currency: "CNY", InputPer1M: 0.8, CacheWritePer1M: 1.0, CacheReadPer1M: 0.08, OutputPer1M: 2.0},
		"kimi-k2.7-code":  {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.7, OutputPer1M: 16.0},
		"kimi-k2.5":       {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.7, OutputPer1M: 16.0},
		"glm-5":           {Currency: "CNY", InputPer1M: 3.0, CacheWritePer1M: 3.75, CacheReadPer1M: 0.6, OutputPer1M: 12.0},
		"MiniMax-M2.5":    {Currency: "CNY", InputPer1M: 2.1, CacheWritePer1M: 2.6, CacheReadPer1M: 0.21, OutputPer1M: 8.4},
		"*":               {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.5, CacheReadPer1M: 0.2, OutputPer1M: 8.0},
	},
	AgentTemplateBailianCodingPlan: {
		"qwen3.7-plus": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"qwen3.6-plus": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"qwen3.5-plus": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"kimi-k2.5":    {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"glm-5":        {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"MiniMax-M2.5": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"*":            {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
	},
	AgentTemplateDeepseek: {
		"deepseek-v4-pro":   {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.0, CacheReadPer1M: 0.2, OutputPer1M: 8.0, PeakHourMultiplier: 1.0},
		"deepseek-v4-flash": {Currency: "CNY", InputPer1M: 0.5, CacheWritePer1M: 0.5, CacheReadPer1M: 0.05, OutputPer1M: 2.0, PeakHourMultiplier: 1.0},
		"*":                 {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.0, CacheReadPer1M: 0.2, OutputPer1M: 8.0, PeakHourMultiplier: 1.0},
	},
	AgentTemplateKimiCoding: {
		"kimi-for-coding":           {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"k3-256k":                   {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"k3[1m]":                    {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"kimi-for-coding-highspeed": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"*":                         {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
	},
	AgentTemplateKimiPlatform: {
		"kimi-k3[1m]":    {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.7, OutputPer1M: 16.0},
		"kimi-k2.6":      {Currency: "CNY", InputPer1M: 3.0, CacheWritePer1M: 3.75, CacheReadPer1M: 0.5, OutputPer1M: 12.0},
		"kimi-k2.7-code": {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.7, OutputPer1M: 16.0},
		"*":              {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.7, OutputPer1M: 16.0},
	},
	AgentTemplateGLMCoding: {
		"glm-5.3":          {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"glm-5.3[1m]":      {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"glm-5.3-flash":    {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"glm-5.3-flash[1m]": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"glm-5.2":          {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"glm-5.2[1m]":      {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"glm-4.5-air":      {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"*":                {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
	},
	AgentTemplateGLMPlatform: {
		"glm-5.3":          {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.8, OutputPer1M: 16.0},
		"glm-5.3[1m]":      {Currency: "CNY", InputPer1M: 6.0, CacheWritePer1M: 7.5, CacheReadPer1M: 1.2, OutputPer1M: 24.0},
		"glm-5.3-flash":    {Currency: "CNY", InputPer1M: 0.5, CacheWritePer1M: 0.625, CacheReadPer1M: 0.1, OutputPer1M: 2.0},
		"glm-5.3-flash[1m]": {Currency: "CNY", InputPer1M: 0.8, CacheWritePer1M: 1.0, CacheReadPer1M: 0.16, OutputPer1M: 3.2},
		"glm-5.2":          {Currency: "CNY", InputPer1M: 3.0, CacheWritePer1M: 3.75, CacheReadPer1M: 0.6, OutputPer1M: 12.0},
		"glm-5.2[1m]":      {Currency: "CNY", InputPer1M: 5.0, CacheWritePer1M: 6.25, CacheReadPer1M: 1.0, OutputPer1M: 20.0},
		"glm-4.5-air":      {Currency: "CNY", InputPer1M: 0.5, CacheWritePer1M: 0.625, CacheReadPer1M: 0.1, OutputPer1M: 2.0},
		"*":                {Currency: "CNY", InputPer1M: 3.0, CacheWritePer1M: 3.75, CacheReadPer1M: 0.6, OutputPer1M: 12.0},
	},
	AgentTemplateMinimaxCoding: {
		"MiniMax-M4":         {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"MiniMax-M3.1-Flash": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"MiniMax-M3":         {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"MiniMax-M2.7":       {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"MiniMax-M2.5":       {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
		"*":                  {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
	},
	AgentTemplateMinimaxPlatform: {
		"MiniMax-M4":         {Currency: "CNY", InputPer1M: 2.1, CacheWritePer1M: 2.625, CacheReadPer1M: 0.21, OutputPer1M: 8.4},
		"MiniMax-M3.1-Flash": {Currency: "CNY", InputPer1M: 0.7, CacheWritePer1M: 0.875, CacheReadPer1M: 0.07, OutputPer1M: 2.8},
		"MiniMax-M3":         {Currency: "CNY", InputPer1M: 1.5, CacheWritePer1M: 1.875, CacheReadPer1M: 0.15, OutputPer1M: 6.0},
		"MiniMax-M2.7":       {Currency: "CNY", InputPer1M: 2.1, CacheWritePer1M: 2.625, CacheReadPer1M: 0.21, OutputPer1M: 8.4},
		"MiniMax-M2.5":       {Currency: "CNY", InputPer1M: 2.1, CacheWritePer1M: 2.625, CacheReadPer1M: 0.21, OutputPer1M: 8.4},
		"*":                  {Currency: "CNY", InputPer1M: 2.1, CacheWritePer1M: 2.625, CacheReadPer1M: 0.21, OutputPer1M: 8.4},
	},
	AgentTemplateOllama: {
		"*": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
	},
	AgentTemplateCustom: {
		"*": {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.5, CacheReadPer1M: 0.2, OutputPer1M: 8.0},
	},
	AgentTemplateVLLM: {
		"*": {Currency: "CNY", InputPer1M: 0, CacheWritePer1M: 0, CacheReadPer1M: 0, OutputPer1M: 0},
	},
	AgentTemplateOneAPI: {
		"*": {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.5, CacheReadPer1M: 0.2, OutputPer1M: 8.0},
	},
	AgentTemplateQwenOpenAI: {
		"qwen3.8-max":   {Currency: "CNY", InputPer1M: 4.0, CacheWritePer1M: 5.0, CacheReadPer1M: 0.4, OutputPer1M: 16.0},
		"qwen3.8-flash": {Currency: "CNY", InputPer1M: 0.3, CacheWritePer1M: 0.375, CacheReadPer1M: 0.03, OutputPer1M: 1.2},
		"qwen3.7-plus":  {Currency: "CNY", InputPer1M: 0.8, CacheWritePer1M: 1.0, CacheReadPer1M: 0.08, OutputPer1M: 2.0},
		"*":             {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.5, CacheReadPer1M: 0.2, OutputPer1M: 8.0},
	},
	AgentTemplateDeepseekOpenAI: {
		"deepseek-v4-pro":   {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.0, CacheReadPer1M: 0.2, OutputPer1M: 8.0, PeakHourMultiplier: 1.0},
		"deepseek-v4-flash": {Currency: "CNY", InputPer1M: 0.5, CacheWritePer1M: 0.5, CacheReadPer1M: 0.05, OutputPer1M: 2.0, PeakHourMultiplier: 1.0},
		"*":                 {Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.0, CacheReadPer1M: 0.2, OutputPer1M: 8.0, PeakHourMultiplier: 1.0},
	},
}

// BuiltinPricingCatalog 返回内置供应商模板的单价目录副本
func BuiltinPricingCatalog() map[string]map[string]AgentModelPrice {
	out := make(map[string]map[string]AgentModelPrice, len(builtinPricingCatalog))
	for tpl, models := range builtinPricingCatalog {
		cp := make(map[string]AgentModelPrice, len(models))
		for m, p := range models {
			cp[m] = p
		}
		out[tpl] = cp
	}
	return out
}

// ResolveModelPrice 解析有效单价（供应商自定义 model_pricing 覆盖内置目录）
func ResolveModelPrice(tpl, modelID string, custom map[string]AgentModelPrice) (AgentModelPrice, bool) {
	mid := strings.TrimSpace(modelID)
	if len(custom) > 0 {
		if p, ok := custom[mid]; ok {
			return normalizeModelPrice(p), true
		}
		if p, ok := custom["*"]; ok {
			return normalizeModelPrice(p), true
		}
	}
	if models, ok := builtinPricingCatalog[strings.TrimSpace(tpl)]; ok {
		if p, ok := models[mid]; ok {
			return normalizeModelPrice(p), true
		}
		if p, ok := models["*"]; ok {
			return normalizeModelPrice(p), true
		}
	}
	return AgentModelPrice{Currency: store.AgentQuotaCurrencyCNY}, false
}

func normalizeModelPrice(p AgentModelPrice) AgentModelPrice {
	cur := strings.ToUpper(strings.TrimSpace(p.Currency))
	if cur != store.AgentQuotaCurrencyUSD {
		cur = store.AgentQuotaCurrencyCNY
	}
	p.Currency = cur
	return p
}

// CalculateWeightedTokens 计算加权 Token 消耗：in*1.0 + cache_write*1.25 + cache_read*0.1 + out*outputWeight（默认 4.0）。
// 调用方须先完成多协议归一化（防双扣）：OpenAI/Responses/Gemini 的 inputTokens 不含缓存命中量，
// outputTokens 已含 reasoning/thoughts 且不再二次累加；负值按 0 钳位。
func CalculateWeightedTokens(inputTokens, cacheWriteTokens, cacheReadTokens, outputTokens int64, outputWeight float64) float64 {
	if outputWeight <= 0 {
		outputWeight = store.DefaultQuotaOutputWeight
	}
	var wt float64
	if inputTokens > 0 {
		wt += float64(inputTokens) * 1.0
	}
	if cacheWriteTokens > 0 {
		wt += float64(cacheWriteTokens) * 1.25
	}
	if cacheReadTokens > 0 {
		wt += float64(cacheReadTokens) * 0.1
	}
	if outputTokens > 0 {
		wt += float64(outputTokens) * outputWeight
	}
	return wt
}

// CalculateTokenCost 计算单步/单轮 Token 费用及币种（支持 DeepSeek 高峰时段倍率）。
// 输入须遵循与 CalculateWeightedTokens 相同的归一化契约（负值按 0 钳位，不重复计费）。
func CalculateTokenCost(tpl, modelID string, custom map[string]AgentModelPrice, inputTokens, cacheWriteTokens, cacheReadTokens, outputTokens int64, at time.Time) (float64, string) {
	price, ok := ResolveModelPrice(tpl, modelID, custom)
	if !ok {
		return 0, store.AgentQuotaCurrencyCNY
	}
	var cost float64
	if inputTokens > 0 {
		cost += float64(inputTokens) * price.InputPer1M / 1_000_000.0
	}
	if cacheWriteTokens > 0 {
		cost += float64(cacheWriteTokens) * price.CacheWritePer1M / 1_000_000.0
	}
	if cacheReadTokens > 0 {
		cost += float64(cacheReadTokens) * price.CacheReadPer1M / 1_000_000.0
	}
	if outputTokens > 0 {
		cost += float64(outputTokens) * price.OutputPer1M / 1_000_000.0
	}
	if (strings.TrimSpace(tpl) == AgentTemplateDeepseek || strings.TrimSpace(tpl) == AgentTemplateDeepseekOpenAI) && price.PeakHourMultiplier > 0 && IsDeepSeekPeakHour(at) {
		cost *= price.PeakHourMultiplier
	}
	return cost, price.Currency
}

var quotaPeriodCSTLocation = time.FixedZone("CST", 8*3600)

// ConvertCurrency 币种换算（同币种直接返回；CNY<->USD 按参考汇率 7.2 折算，用于跨币种聚合比较）
func ConvertCurrency(amount float64, from, to string) float64 {
	f := strings.ToUpper(strings.TrimSpace(from))
	t := strings.ToUpper(strings.TrimSpace(to))
	if f == "" {
		f = store.AgentQuotaCurrencyCNY
	}
	if t == "" {
		t = store.AgentQuotaCurrencyCNY
	}
	if f == t || amount == 0 {
		return amount
	}
	const usdToCNY = 7.2
	if f == store.AgentQuotaCurrencyUSD && t == store.AgentQuotaCurrencyCNY {
		return amount * usdToCNY
	}
	if f == store.AgentQuotaCurrencyCNY && t == store.AgentQuotaCurrencyUSD {
		return amount / usdToCNY
	}
	return amount
}

// QuotaPeriodStart 计算配额周期的起始时间（按 Asia/Shanghai 业务日/周/月边界对齐，total 返回 nil）
func QuotaPeriodStart(period string, now time.Time) *time.Time {
	if now.IsZero() {
		now = time.Now()
	}
	local := now.In(quotaPeriodCSTLocation)
	switch strings.TrimSpace(period) {
	case store.AgentQuotaPeriodDaily:
		t := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, quotaPeriodCSTLocation).UTC()
		return &t
	case store.AgentQuotaPeriodWeekly:
		weekday := int(local.Weekday())
		if weekday == 0 {
			weekday = 7
		}
		startDay := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, quotaPeriodCSTLocation).AddDate(0, 0, -(weekday - 1)).UTC()
		return &startDay
	case store.AgentQuotaPeriodMonthly:
		t := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, quotaPeriodCSTLocation).UTC()
		return &t
	case store.AgentQuotaPeriodRolling5h:
		t := now.UTC().Add(-5 * time.Hour)
		return &t
	case store.AgentQuotaPeriodTotal, "":
		return nil
	default:
		t := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, quotaPeriodCSTLocation).UTC()
		return &t
	}
}

// QuotaPeriodResetAt 计算下一次周期重置时间（RFC3339）
func QuotaPeriodResetAt(period string, now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	local := now.In(quotaPeriodCSTLocation)
	switch strings.TrimSpace(period) {
	case store.AgentQuotaPeriodDaily:
		return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, quotaPeriodCSTLocation).AddDate(0, 0, 1).UTC().Format(time.RFC3339)
	case store.AgentQuotaPeriodWeekly:
		weekday := int(local.Weekday())
		if weekday == 0 {
			weekday = 7
		}
		return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, quotaPeriodCSTLocation).AddDate(0, 0, 8-weekday).UTC().Format(time.RFC3339)
	case store.AgentQuotaPeriodMonthly:
		return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, quotaPeriodCSTLocation).AddDate(0, 1, 0).UTC().Format(time.RFC3339)
	case store.AgentQuotaPeriodRolling5h:
		return now.UTC().Add(5 * time.Hour).Format(time.RFC3339)
	default:
		return ""
	}
}

func validateQuotaSpec(mode, currency, period string, limit, outputWeight float64) error {
	switch strings.TrimSpace(mode) {
	case "", store.AgentQuotaModeUnlimited, store.AgentQuotaModeCost, store.AgentQuotaModeWeightedTokens, store.AgentQuotaModeTurns:
	default:
		return fmt.Errorf("%w: invalid quota_mode %q", store.ErrValidation, mode)
	}
	if strings.TrimSpace(currency) != "" {
		c := strings.ToUpper(strings.TrimSpace(currency))
		if c != store.AgentQuotaCurrencyCNY && c != store.AgentQuotaCurrencyUSD {
			return fmt.Errorf("%w: invalid currency %q", store.ErrValidation, currency)
		}
	}
	switch strings.TrimSpace(period) {
	case "", store.AgentQuotaPeriodTotal, store.AgentQuotaPeriodDaily, store.AgentQuotaPeriodWeekly, store.AgentQuotaPeriodMonthly, store.AgentQuotaPeriodRolling5h:
	default:
		return fmt.Errorf("%w: invalid period %q", store.ErrValidation, period)
	}
	if limit < 0 || outputWeight < 0 {
		return fmt.Errorf("%w: limit and output_weight must be non-negative", store.ErrValidation)
	}
	return nil
}
