package service

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func newTestProviderStore(t *testing.T) *AgentProviderStore {
	t.Helper()
	store, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatalf("创建 store 失败: %v", err)
	}
	return store
}

func createTestProvider(t *testing.T, s *AgentProviderStore, template, key string) *AgentProvider {
	t.Helper()
	p, err := s.Create(AgentProvider{Template: template, APIKey: key})
	if err != nil {
		t.Fatalf("创建 provider 失败: %v", err)
	}
	return p
}

// 模板预填 + 落盘 + 重载
func TestAgentProviderStoreCreateAndReload(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "providers.json")
	s, _ := NewAgentProviderStore(file)

	p := createTestProvider(t, s, AgentTemplateDeepseek, "sk-testkey1234567890")
	if p.BaseURL != "https://api.deepseek.com/anthropic" {
		t.Errorf("模板预填 base_url 失败: %s", p.BaseURL)
	}
	if p.AuthStyle != AgentAuthAPIKey {
		t.Errorf("模板预填 auth_style 失败: %s", p.AuthStyle)
	}
	if len(p.Models) == 0 {
		t.Error("模板预填 models 失败")
	}

	// 文件权限必须是 0600（含 API key）
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("providers 文件不存在: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Errorf("providers 文件权限应为 0600，实际: %o", info.Mode().Perm())
	}

	// 重载后数据完整
	s2, err := NewAgentProviderStore(file)
	if err != nil {
		t.Fatalf("重载失败: %v", err)
	}
	got, err := s2.Get(p.ID)
	if err != nil || got.APIKey != "sk-testkey1234567890" {
		t.Errorf("重载后 provider 数据错误: %+v, %v", got, err)
	}
}

// 掩码回显：List 不泄露全 key
func TestAgentProviderStoreMasking(t *testing.T) {
	s := newTestProviderStore(t)
	p := createTestProvider(t, s, AgentTemplateDeepseek, "sk-abcdef1234567890")

	listed := s.List()
	if len(listed) != 1 {
		t.Fatalf("List 应返回 1 个 provider，实际 %d", len(listed))
	}
	masked := listed[0].APIKey
	if strings.Contains(masked, "abcdef1234567890") || masked == "sk-abcdef1234567890" {
		t.Errorf("List 泄露了完整 key: %s", masked)
	}
	if !strings.Contains(masked, "****") {
		t.Errorf("掩码格式错误: %s", masked)
	}

	// Get（内部用）返回完整 key
	full, _ := s.Get(p.ID)
	if full.APIKey != "sk-abcdef1234567890" {
		t.Error("Get 应返回完整 key")
	}
}

// 更新时 key 留空 = 不变
func TestAgentProviderStoreUpdateKeepsKey(t *testing.T) {
	s := newTestProviderStore(t)
	p := createTestProvider(t, s, AgentTemplateDeepseek, "sk-original-key-9999")

	updated, err := s.Update(p.ID, AgentProvider{Name: "新名字", APIKey: ""})
	if err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if updated.APIKey != "sk-original-key-9999" {
		t.Errorf("key 留空更新应保持不变，实际: %s", updated.APIKey)
	}
	if updated.Name != "新名字" {
		t.Errorf("名称未更新: %s", updated.Name)
	}
}

// 删除时清理场景引用
func TestAgentProviderStoreDeleteCleansSettings(t *testing.T) {
	s := newTestProviderStore(t)
	p := createTestProvider(t, s, AgentTemplateDeepseek, "sk-key-0000")

	if err := s.UpdateSettings(AgentSceneSettings{
		ChatDefault:          AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
		Investigate:          AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-flash", Effort: AgentEffortLow},
		InvestigateFallbacks: []AgentModelRef{{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortLow}},
	}); err != nil {
		t.Fatalf("更新设置失败: %v", err)
	}
	if err := s.Delete(p.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	settings := s.Settings()
	if settings.ChatDefault.ProviderID != "" || settings.Investigate.ProviderID != "" || len(settings.InvestigateFallbacks) != 0 {
		t.Errorf("删除后场景引用未清理: %+v", settings)
	}
}

// 损坏文件：备份并从空启动
func TestAgentProviderStoreCorruptFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "providers.json")
	if err := os.WriteFile(file, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := NewAgentProviderStore(file)
	if err != nil {
		t.Fatalf("损坏文件应能恢复，实际报错: %v", err)
	}
	if len(s.List()) != 0 {
		t.Error("损坏恢复后应为空 registry")
	}
	matches, _ := filepath.Glob(file + ".corrupt-*")
	if len(matches) != 1 {
		t.Error("损坏文件应被备份为 .corrupt-*")
	}
}

// 场景设置引用不存在的 provider 应拒绝
func TestAgentProviderStoreSettingsValidation(t *testing.T) {
	s := newTestProviderStore(t)
	err := s.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: "p-not-exist", ModelID: "m", Effort: AgentEffortHigh},
	})
	if err == nil {
		t.Error("引用不存在的 provider 应报错")
	}
}

// 路由层：effort 能力表降级
func TestAgentRouterEffortDegrade(t *testing.T) {
	s := newTestProviderStore(t)
	// kimi-platform 的 kimi-k2.7-code 只支持 high/max
	p, err := s.Create(AgentProvider{Template: AgentTemplateKimiPlatform, APIKey: "sk-kimi-key-0000"})
	if err != nil {
		t.Fatalf("创建 provider 失败: %v", err)
	}

	creds, err := s.ResolveChat(AgentModelRef{ProviderID: p.ID, ModelID: "kimi-k2.7-code", Effort: AgentEffortLow})
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if creds.Effort != AgentEffortHigh {
		t.Errorf("k2.7-code 请求 low 应降级为 high，实际: %s", creds.Effort)
	}
	if creds.EffortNote == "" {
		t.Error("降级应有说明")
	}
	if creds.AuthStyle != AgentAuthAuthToken {
		t.Errorf("kimi-platform 应为 Bearer 鉴权，实际: %s", creds.AuthStyle)
	}

	// 不降级时无说明
	creds, err = s.ResolveChat(AgentModelRef{ProviderID: p.ID, ModelID: "kimi-k2.7-code", Effort: AgentEffortMax})
	if err != nil || creds.Effort != AgentEffortMax || creds.EffortNote != "" {
		t.Errorf("max 档应直接生效无说明: %+v, %v", creds, err)
	}
}

// 路由层：显式要求 provider_id + model_id（不再静默回退 ChatDefault）+ 停用拒绝
func TestAgentRouterResolve(t *testing.T) {
	s := newTestProviderStore(t)
	p := createTestProvider(t, s, AgentTemplateDeepseek, "sk-ds-key-1111")

	// 即使配置了 ChatDefault，未显式指定 provider_id + model_id 也必须报错
	if err := s.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveChat(AgentModelRef{}); err == nil {
		t.Error("未显式指定 provider_id 与 model_id 时应报错")
	}
	if _, err := s.ResolveChat(AgentModelRef{ProviderID: p.ID}); err == nil {
		t.Error("缺少 model_id 时应报错")
	}

	creds, err := s.ResolveChat(AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh})
	if err != nil || creds.Model != "deepseek-v4-pro" {
		t.Errorf("显式解析失败: %+v, %v", creds, err)
	}

	// 停用 → 报错
	if _, err := s.Update(p.ID, AgentProvider{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveChat(AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro"}); err == nil {
		t.Error("停用的 provider 应拒绝解析")
	}
}

// 自动诊断降级链：跳过不可用 provider
func TestAgentRouterInvestigateFallback(t *testing.T) {
	s := newTestProviderStore(t)
	bad := createTestProvider(t, s, AgentTemplateDeepseek, "sk-bad-0000")
	good := createTestProvider(t, s, AgentTemplateKimiCoding, "sk-good-0000")

	if err := s.UpdateSettings(AgentSceneSettings{
		Investigate:          AgentModelRef{ProviderID: bad.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortLow},
		InvestigateFallbacks: []AgentModelRef{{ProviderID: good.ID, ModelID: "kimi-for-coding", Effort: AgentEffortHigh}},
	}); err != nil {
		t.Fatal(err)
	}
	// 保存后停掉主 provider，验证运行时降级链跳过不可用项
	disabled := false
	if _, err := s.Patch(bad.ID, AgentProviderPatch{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}

	chain, err := s.ResolveInvestigate()
	if err != nil {
		t.Fatalf("降级链解析失败: %v", err)
	}
	if len(chain) != 1 || chain[0].ProviderID != good.ID {
		t.Errorf("降级链应只含可用的 good provider，实际: %+v", chain)
	}
}

// 自动告警分析开关：默认关闭，UpdateSettings 后持久化
func TestAgentSettingsInvestigateEnabled(t *testing.T) {
	file := filepath.Join(t.TempDir(), "providers.json")
	s, err := NewAgentProviderStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if s.Settings().InvestigateEnabled {
		t.Fatal("开关默认应关闭")
	}
	if err := s.UpdateSettings(AgentSceneSettings{InvestigateEnabled: true}); err != nil {
		t.Fatalf("更新设置失败: %v", err)
	}
	s2, err := NewAgentProviderStore(file)
	if err != nil {
		t.Fatalf("重载失败: %v", err)
	}
	if !s2.Settings().InvestigateEnabled {
		t.Fatal("重载后开关应保持开启")
	}
}

// 内置模板清单必须包含 glm-coding（GLM Coding 套餐：端点/鉴权/模型预填正确）
func TestAgentTemplatesIncludeGLMCoding(t *testing.T) {
	tpl := FindAgentTemplate(AgentTemplateGLMCoding)
	if tpl == nil {
		t.Fatal("模板清单缺少 glm-coding")
	}
	if tpl.BaseURL != "https://open.bigmodel.cn/api/anthropic" {
		t.Errorf("glm-coding 端点错误: %s", tpl.BaseURL)
	}
	if tpl.AuthStyle != AgentAuthAuthToken {
		t.Errorf("glm-coding 应为 Bearer 鉴权（ANTHROPIC_AUTH_TOKEN），实际: %s", tpl.AuthStyle)
	}
	found53 := false
	for _, m := range tpl.Models {
		if m.ID == "glm-5.3" {
			found53 = true
		}
		if m.ContextWindow <= 0 || len(m.EffortLevels) == 0 {
			t.Errorf("glm-coding 模型 %s 元数据不完整: %+v", m.ID, m)
		}
	}
	if !found53 {
		t.Error("glm-coding 应预置 glm-5.3 模型")
	}
}

// 内置模板清单必须包含 custom（新建供应商弹窗的「自定义」入口）
func TestAgentTemplatesIncludeCustom(t *testing.T) {
	var found *AgentProviderTemplate
	for i := range AgentProviderTemplates() {
		if AgentProviderTemplates()[i].Template == AgentTemplateCustom {
			tpl := AgentProviderTemplates()[i]
			found = &tpl
		}
	}
	if found == nil {
		t.Fatal("模板清单缺少 custom，前端将无法新建自定义供应商")
	}
	if found.Models == nil {
		t.Fatal("custom 模板 models 应为空数组（nil 会序列化成 null，前端 map 会崩）")
	}
}

// 百炼三套方案、智谱与 MiniMax 双方案、供应商二级分组元数据与占位符拦截校验
func TestAgentTemplatesBailianAndVendorGrouping(t *testing.T) {
	tpls := AgentProviderTemplates()
	if len(tpls) != 16 {
		t.Fatalf("期望 16 个内置模板（12 Anthropic + 4 OpenAI 兼容），实际 %d", len(tpls))
	}
	vendors := map[string]int{}
	for _, tpl := range tpls {
		if tpl.Vendor == "" || tpl.VendorName == "" || tpl.VendorSummary == "" || tpl.PlanName == "" || tpl.DefaultLogo == "" {
			t.Errorf("模板 %s 分组元数据不完整: %+v", tpl.Template, tpl)
		}
		if tpl.Models == nil {
			t.Errorf("模板 %s models 不应为 nil", tpl.Template)
		}
		if len([]rune(tpl.Doc)) == 0 || len([]rune(tpl.Doc)) > 60 {
			t.Errorf("模板 %s Doc 应为单行精炼说明，实际(%d字): %s", tpl.Template, len([]rune(tpl.Doc)), tpl.Doc)
		}
		vendors[tpl.Vendor]++
	}
	if len(vendors) != 11 || vendors["bailian"] != 3 || vendors["kimi"] != 2 || vendors["glm"] != 2 || vendors["minimax"] != 2 ||
		vendors["vllm"] != 1 || vendors["oneapi"] != 1 || vendors["qwen-openai"] != 1 || vendors["deepseek-openai"] != 1 {
		t.Errorf("供应商分组数量不符: %+v", vendors)
	}

	// 1. 百炼 Token Plan：8 款默认勾选 + 5 款仅团队版默认不勾选
	tp := FindAgentTemplate(AgentTemplateBailianTokenPlan)
	if tp == nil || tp.BaseURL != "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic" || tp.AuthStyle != AgentAuthAuthToken {
		t.Fatalf("bailian-token-plan 模板配置异常: %+v", tp)
	}
	var enabledCount, disabledCount int
	for _, m := range tp.Models {
		if m.DefaultDisabled {
			disabledCount++
			if !strings.Contains(m.Note, "仅团队版") {
				t.Errorf("团队版默认不勾选模型 %s 应标注仅团队版，实际: %q", m.ID, m.Note)
			}
		} else {
			enabledCount++
		}
	}
	if enabledCount != 8 || disabledCount != 5 {
		t.Errorf("bailian-token-plan 应为 8 款默认启用 + 5 款团队版默认不启用，实际: %d / %d", enabledCount, disabledCount)
	}

	s := newTestProviderStore(t)
	createdTP := createTestProvider(t, s, AgentTemplateBailianTokenPlan, "sk-tp-secret-1234")
	if len(createdTP.Models) != 8 {
		t.Errorf("未显式传 models 创建 bailian-token-plan 时应仅预填 8 款通用模型，实际: %d", len(createdTP.Models))
	}
	if createdTP.Logo != "bailian" {
		t.Errorf("bailian-token-plan 默认图标应为 bailian，实际: %q", createdTP.Logo)
	}

	// 2. 百炼按量计费：支持自定义业务空间/海外地址，但拦截未替换的 {WorkspaceId}
	if _, err := s.Create(AgentProvider{
		Template: AgentTemplateBailianPayg,
		BaseURL:  "https://ws-{WorkspaceId}.dashscope.aliyuncs.com/apps/anthropic",
		APIKey:   "sk-payg-1234",
	}); err == nil || !strings.Contains(err.Error(), "占位符") {
		t.Errorf("包含 {WorkspaceId} 未替换占位符应被拒绝，实际: %v", err)
	}
	createdPayg, err := s.Create(AgentProvider{
		Template: AgentTemplateBailianPayg,
		BaseURL:  "https://dashscope-intl.aliyuncs.com/apps/anthropic",
		APIKey:   "sk-payg-intl-1234",
	})
	if err != nil || createdPayg.BaseURL != "https://dashscope-intl.aliyuncs.com/apps/anthropic" {
		t.Fatalf("百炼按量计费自定义海外地域地址创建失败: %+v, %v", createdPayg, err)
	}

	// 3. 百炼 Coding Plan：6 款白名单模型与安全上下文水位
	cp := FindAgentTemplate(AgentTemplateBailianCodingPlan)
	if cp == nil || len(cp.Models) != 6 || cp.BaseURL != "https://coding.dashscope.aliyuncs.com/apps/anthropic" {
		t.Fatalf("bailian-coding-plan 模板异常: %+v", cp)
	}
	for _, m := range cp.Models {
		if strings.HasPrefix(m.ID, "qwen") && m.ContextWindow != 983616 {
			t.Errorf("百炼千问思考模型 %s 上下文窗口应校准为 983616，实际: %d", m.ID, m.ContextWindow)
		}
	}

	// 4. 智谱开放平台按量：支持在线拉取模型
	glmPayg := FindAgentTemplate(AgentTemplateGLMPlatform)
	if glmPayg == nil || !glmPayg.CanFetchModels || glmPayg.AuthStyle != AgentAuthAuthToken {
		t.Fatalf("glm-platform 模板异常: %+v", glmPayg)
	}
}

// 品牌图标持久化生命周期：默认回填、局部更新保留、"none" 显式清空
func TestAgentProviderStoreLogoLifecycle(t *testing.T) {
	s := newTestProviderStore(t)
	custom, err := s.Create(AgentProvider{
		Name:      "内部网关",
		Template:  AgentTemplateCustom,
		Logo:      "claude",
		BaseURL:   "https://gateway.internal/anthropic",
		AuthStyle: AgentAuthAuthToken,
		APIKey:    "sk-gw-12345678",
		Models: []AgentModel{
			{ID: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5", ContextWindow: 200000, EffortLevels: []string{AgentEffortLow, AgentEffortHigh}},
		},
	})
	if err != nil {
		t.Fatalf("创建自定义供应商失败: %v", err)
	}
	if custom.Logo != "claude" {
		t.Fatalf("自定义图标保存错误: %q", custom.Logo)
	}

	// Logo 留空局部更新（例如仅切换启用状态）应保留原图标
	kept, err := s.Update(custom.ID, AgentProvider{Enabled: true})
	if err != nil || kept.Logo != "claude" {
		t.Fatalf("局部更新后应保留原 Logo claude，实际: %+v, %v", kept, err)
	}

	// 显式传 "none" 清空为无图标
	cleared, err := s.Update(custom.ID, AgentProvider{Logo: "none", Enabled: true})
	if err != nil || cleared.Logo != "none" {
		t.Fatalf("传 none 应更新为无图标哨兵，实际: %+v, %v", cleared, err)
	}

	// 新建自定义供应商未填名称（或仅空白字符）时，默认回填「自定义供应商」
	unnamedCustom, err := s.Create(AgentProvider{
		Name:      "   ",
		Template:  AgentTemplateCustom,
		BaseURL:   "https://gateway.internal/anthropic",
		AuthStyle: AgentAuthAPIKey,
		APIKey:    "sk-gw-unnamed",
		Models: []AgentModel{
			{ID: "claude-haiku-4-5", Label: "Claude Haiku 4.5", ContextWindow: 200000, EffortLevels: []string{AgentEffortLow, AgentEffortHigh}},
		},
	})
	if err != nil {
		t.Fatalf("名称留空创建自定义供应商不应报错，实际: %v", err)
	}
	if unnamedCustom.Name != "自定义供应商" {
		t.Errorf("自定义供应商默认名称应为「自定义供应商」，实际: %q", unnamedCustom.Name)
	}

	// 同一供应商内重复模型标识应被拦截
	if _, err := s.Create(AgentProvider{
		Template:  AgentTemplateCustom,
		BaseURL:   "https://gateway.internal/anthropic",
		AuthStyle: AgentAuthAPIKey,
		APIKey:    "sk-dup",
		Models: []AgentModel{
			{ID: "m-dup", Label: "M1", ContextWindow: 131072, EffortLevels: []string{AgentEffortLow}},
			{ID: " m-dup ", Label: "M2", ContextWindow: 131072, EffortLevels: []string{AgentEffortHigh}},
		},
	}); err == nil || !strings.Contains(err.Error(), "重复的模型标识") {
		t.Errorf("重复模型标识应被拒绝，实际: %v", err)
	}
}

func TestAgentSettingsRemediationDefaultsAndValidation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "providers.json")
	s, err := NewAgentProviderStore(file)
	if err != nil {
		t.Fatal(err)
	}

	// 默认兼容旧 JSON：mode=off，熔断默认 60m / 5 次，切片非 nil
	def := s.Settings().Remediation
	if def.Mode != RemediationModeOff || def.CooldownMinutes != 60 || def.MaxActionsPerHour != 5 {
		t.Fatalf("默认受控自愈设置不符合预期: %+v", def)
	}
	if def.AllowedNamespaces == nil || def.ExcludedWorkloads == nil {
		t.Fatalf("默认列表切片不应为 nil: %+v", def)
	}

	// 开启 approval/auto 但未选命名空间应被拒
	if err := s.UpdateSettings(AgentSceneSettings{
		Remediation: AgentRemediationSettings{Mode: RemediationModeApproval},
	}); err == nil || !strings.Contains(err.Error(), "业务命名空间") {
		t.Fatalf("未选命名空间开启审批模式应报错，实际: %v", err)
	}

	// 将系统禁区加入白名单应被拒
	if err := s.UpdateSettings(AgentSceneSettings{
		Remediation: AgentRemediationSettings{
			Mode:              RemediationModeAuto,
			AllowedNamespaces: []string{"default", "kube-system"},
		},
	}); err == nil || !strings.Contains(err.Error(), "系统受保护命名空间") {
		t.Fatalf("系统命名空间进白名单应报错，实际: %v", err)
	}

	// 非法外网 URL / 模式 / 范围应被拒
	if err := s.UpdateSettings(AgentSceneSettings{
		Remediation: AgentRemediationSettings{
			Mode:               RemediationModeAuto,
			AllowedNamespaces:  []string{"default"},
			ExternalConsoleURL: "ftp://invalid",
		},
	}); err == nil {
		t.Fatal("非法协议 URL 应报错")
	}
	if err := s.UpdateSettings(AgentSceneSettings{
		Remediation: AgentRemediationSettings{
			Mode:              RemediationModeAuto,
			AllowedNamespaces: []string{"default"},
			CooldownMinutes:   2,
		},
	}); err == nil {
		t.Fatal("冷却时间低于 5 分钟应报错")
	}
	if err := s.UpdateSettings(AgentSceneSettings{
		Remediation: AgentRemediationSettings{
			Mode:              RemediationModeAuto,
			AllowedNamespaces: []string{"default"},
			MaxActionsPerHour: 100,
		},
	}); err == nil {
		t.Fatal("每小时上限大于 50 应报错")
	}

	// 合法配置应去重、去末尾斜杠并持久化重载
	if err := s.UpdateSettings(AgentSceneSettings{
		InvestigateEnabled: true,
		Remediation: AgentRemediationSettings{
			Mode:               RemediationModeAuto,
			AllowedNamespaces:  []string{" default ", "default", "demo-app"},
			ExcludedWorkloads:  []string{"app-gateway", "app-gateway"},
			CooldownMinutes:    45,
			MaxActionsPerHour:  4,
			ExternalConsoleURL: "https://kubea.example.com/",
		},
	}); err != nil {
		t.Fatalf("合法自愈设置保存失败: %v", err)
	}

	s2, err := NewAgentProviderStore(file)
	if err != nil {
		t.Fatal(err)
	}
	got := s2.Settings().Remediation
	if got.Mode != RemediationModeAuto || len(got.AllowedNamespaces) != 2 || got.AllowedNamespaces[0] != "default" ||
		len(got.ExcludedWorkloads) != 1 || got.CooldownMinutes != 45 || got.MaxActionsPerHour != 4 ||
		got.ExternalConsoleURL != "https://kubea.example.com" {
		t.Fatalf("重载后受控自愈设置失真: %+v", got)
	}
}

func TestAgentTemplatesAndStoreMinimax(t *testing.T) {
	if !IsSubscriptionAgentTemplate(AgentTemplateMinimaxCoding) {
		t.Error("minimax-coding 应判定为订阅制套餐")
	}
	if IsSubscriptionAgentTemplate(AgentTemplateMinimaxPlatform) {
		t.Error("minimax-platform 不应判定为订阅制套餐")
	}

	for _, tplID := range []string{AgentTemplateMinimaxCoding, AgentTemplateMinimaxPlatform} {
		tpl := FindAgentTemplate(tplID)
		if tpl == nil {
			t.Fatalf("模板清单缺少 %s", tplID)
		}
		if tpl.Vendor != "minimax" || tpl.VendorName != "MiniMax" || tpl.DefaultLogo != "minimax" {
			t.Errorf("%s 分组元数据异常: %+v", tplID, tpl)
		}
		if tpl.AuthStyle != AgentAuthAuthToken {
			t.Errorf("%s 必须使用 Bearer 鉴权（auth_token），实际: %s", tplID, tpl.AuthStyle)
		}
		if tpl.BaseURL != "https://api.minimaxi.com/anthropic" || !tpl.EditableBaseURL || !tpl.CanFetchModels {
			t.Errorf("%s 地址或能力标记异常: %+v", tplID, tpl)
		}
		if len(tpl.Models) != 5 {
			t.Fatalf("%s 期望 5 个预置模型，实际 %d", tplID, len(tpl.Models))
		}
		want := map[string]struct {
			ctx      int
			disabled bool
		}{
			"MiniMax-M4":         {ctx: 1000000, disabled: false},
			"MiniMax-M3.1-Flash": {ctx: 1000000, disabled: false},
			"MiniMax-M3":         {ctx: 1000000, disabled: false},
			"MiniMax-M2.7":       {ctx: 204800, disabled: true},
			"MiniMax-M2.5":       {ctx: 196608, disabled: true},
		}
		for _, m := range tpl.Models {
			exp, ok := want[m.ID]
			if !ok {
				t.Errorf("%s 存在非预期预置模型: %s", tplID, m.ID)
				continue
			}
			if m.ContextWindow != exp.ctx || m.DefaultDisabled != exp.disabled || len(m.EffortLevels) != 4 {
				t.Errorf("%s 模型 %s 元数据不符: %+v", tplID, m.ID, m)
			}
		}
	}

	s := newTestProviderStore(t)
	createdCoding := createTestProvider(t, s, AgentTemplateMinimaxCoding, "mm-coding-secret-1234")
	if len(createdCoding.Models) != 3 {
		t.Errorf("minimax-coding 默认应预填 3 款启用模型（M4/M3.1-Flash/M3），实际 %d", len(createdCoding.Models))
	}
	if createdCoding.AuthStyle != AgentAuthAuthToken || createdCoding.Logo != "minimax" {
		t.Errorf("minimax-coding 预填鉴权或图标错误: %+v", createdCoding)
	}

	createdGlobal, err := s.Create(AgentProvider{
		Template: AgentTemplateMinimaxPlatform,
		BaseURL:  "https://api.minimax.io/anthropic",
		APIKey:   "mm-platform-secret-5678",
	})
	if err != nil {
		t.Fatalf("国际站 minimax-platform 创建失败: %v", err)
	}
	if createdGlobal.BaseURL != "https://api.minimax.io/anthropic" || createdGlobal.AuthStyle != AgentAuthAuthToken {
		t.Errorf("国际站 minimax-platform 保存失真: %+v", createdGlobal)
	}
}

func TestFetchAgentProviderModelsMinimaxAndOriginGuard(t *testing.T) {
	for _, tplID := range []string{AgentTemplateMinimaxCoding, AgentTemplateMinimaxPlatform} {
		var gotPath, gotAuth, gotAPIKey string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotAPIKey = r.Header.Get("x-api-key")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[
				{"id":"MiniMax-M4","display_name":"MiniMax M4"},
				{"id":"MiniMax-M2.7"},
				{"id":"MiniMax-Next-Preview","display_name":"MiniMax Next"}
			]}`))
		}))

		models, err := FetchAgentProviderModels(AgentProvider{
			Template: tplID,
			BaseURL:  srv.URL + "/anthropic",
			APIKey:   "mm-secret-token",
		})
		srv.Close()
		if err != nil {
			t.Fatalf("%s 拉取模型失败: %v", tplID, err)
		}
		if gotPath != "/anthropic/v1/models" {
			t.Errorf("%s 应请求 {base}/v1/models，实际: %s", tplID, gotPath)
		}
		if gotAuth != "Bearer mm-secret-token" || gotAPIKey != "" {
			t.Errorf("%s 必须仅带 Authorization: Bearer 鉴权（禁止 x-api-key），实际 auth=%q x-api-key=%q", tplID, gotAuth, gotAPIKey)
		}
		if len(models) != 3 {
			t.Fatalf("%s 期望返回 3 个模型，实际 %d", tplID, len(models))
		}
		if models[0].ID != "MiniMax-M4" || models[0].ContextWindow != 1000000 || len(models[0].EffortLevels) != 4 {
			t.Errorf("%s MiniMax-M4 元数据补全异常: %+v", tplID, models[0])
		}
		if models[1].ID != "MiniMax-M2.7" || models[1].ContextWindow != 204800 {
			t.Errorf("%s MiniMax-M2.7 元数据补全异常: %+v", tplID, models[1])
		}
		if models[2].ContextWindow != AgentFetchedModelDefaultContextWindow {
			t.Errorf("%s 未知模型应回退默认上下文窗口，实际: %d", tplID, models[2].ContextWindow)
		}
	}

	if !isOfficialMinimaxOrigin("https://api.minimaxi.com") || !isOfficialMinimaxOrigin("https://api.minimax.io") {
		t.Error("isOfficialMinimaxOrigin 应放行官方国内/国际站 HTTPS 域名")
	}
	for _, bad := range []string{
		"http://api.minimaxi.com",
		"https://api.minimaxi.com:8443",
		"https://api.minimaxi.com.evil.com",
		"https://evil.example.com",
	} {
		if isOfficialMinimaxOrigin(bad) {
			t.Errorf("isOfficialMinimaxOrigin 不应放行非官方地址: %s", bad)
		}
	}

	store := newTestProviderStore(t)
	savedCoding := createTestProvider(t, store, AgentTemplateMinimaxCoding, "mm-coding-key")
	resolved, err := store.ResolveForModelFetch(AgentProvider{
		ID:       savedCoding.ID,
		Template: AgentTemplateMinimaxCoding,
		BaseURL:  "https://api.minimax.io/anthropic",
		APIKey:   "",
	})
	if err != nil || resolved.APIKey != "mm-coding-key" {
		t.Fatalf("MiniMax 国内站切换国际站时应允许复用同模板已存密钥，实际: %+v, %v", resolved, err)
	}

	if _, err := store.ResolveForModelFetch(AgentProvider{
		ID:       savedCoding.ID,
		Template: AgentTemplateMinimaxPlatform,
		BaseURL:  "https://api.minimax.io/anthropic",
		APIKey:   "",
	}); err == nil {
		t.Error("跨模板（订阅与按量）留空密钥不应复用原密钥")
	}

	if _, err := store.ResolveForModelFetch(AgentProvider{
		ID:       savedCoding.ID,
		Template: AgentTemplateMinimaxCoding,
		BaseURL:  "https://evil.example.com/anthropic",
		APIKey:   "",
	}); err == nil || !strings.Contains(err.Error(), "重新填写接口密钥") {
		t.Errorf("修改为任意第三方域名且留空密钥应被拦截，实际: %v", err)
	}
}

func TestFetchAgentProviderModelsJSONRejectsCrossOriginRedirect(t *testing.T) {
	var leakedHeader string
	targetHit := false
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
		if v := r.Header.Get("Authorization"); v != "" {
			leakedHeader = v
		} else if v := r.Header.Get("x-api-key"); v != "" {
			leakedHeader = v
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer targetSrv.Close()

	var redirectSrv *httptest.Server
	redirectSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cross-origin":
			http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
		case "/same-origin":
			http.Redirect(w, r, "/final-models", http.StatusFound)
		case "/final-models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-chat"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer redirectSrv.Close()

	for _, authStyle := range []string{AgentAuthAuthToken, AgentAuthAPIKey} {
		var out map[string]any
		err := fetchAgentModelsJSON(
			redirectSrv.URL+"/cross-origin",
			AgentProvider{AuthStyle: authStyle, APIKey: "sk-secret-do-not-leak"},
			&out,
		)
		if err == nil || !strings.Contains(err.Error(), "禁止跨源或降级重定向") {
			t.Fatalf("authStyle=%s 跨源重定向应被拦截，实际 err=%v", authStyle, err)
		}
		if targetHit || leakedHeader != "" {
			t.Fatalf("authStyle=%s 跨源重定向不得触达目标或泄露凭据: hit=%v header=%q", authStyle, targetHit, leakedHeader)
		}
	}

	var sameOriginOut struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := fetchAgentModelsJSON(
		redirectSrv.URL+"/same-origin",
		AgentProvider{AuthStyle: AgentAuthAPIKey, APIKey: "sk-same-origin"},
		&sameOriginOut,
	); err != nil {
		t.Fatalf("同源重定向应放行，实际 err=%v", err)
	}
	if len(sameOriginOut.Data) != 1 || sameOriginOut.Data[0].ID != "deepseek-chat" {
		t.Fatalf("同源重定向解码结果异常: %+v", sameOriginOut)
	}
}

func TestAgentEffortMediumRoutingValidationAndLegacyBackfill(t *testing.T) {
	// 1. 4 档序关系与降级策略
	got, note := nearestAgentEffort([]string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}, AgentEffortMedium)
	if got != AgentEffortMedium || note != "" {
		t.Fatalf("支持 medium 时应直接生效，实际 got=%q note=%q", got, note)
	}
	got, note = nearestAgentEffort([]string{AgentEffortLow, AgentEffortHigh, AgentEffortMax}, AgentEffortMedium)
	if got != AgentEffortLow || !strings.Contains(note, "中") || !strings.Contains(note, "低") {
		t.Fatalf("不支持 medium 但有 low 时应向下降级为 low，实际 got=%q note=%q", got, note)
	}
	got, note = nearestAgentEffort([]string{AgentEffortHigh, AgentEffortMax}, AgentEffortMedium)
	if got != AgentEffortHigh || !strings.Contains(note, "高") {
		t.Fatalf("强制高档模型请求 medium 应取最低可用档 high，实际 got=%q note=%q", got, note)
	}
	got, _ = nearestAgentEffort([]string{AgentEffortLow, AgentEffortMedium}, AgentEffortMax)
	if got != AgentEffortMedium {
		t.Fatalf("请求 max 应回退到不超过它的最高档 medium，实际 got=%q", got)
	}

	// 2. validateAgentProvider 放行 medium、拒绝非法档位
	validProv := AgentProvider{
		Name:      "Test",
		Template:  AgentTemplateCustom,
		BaseURL:   "https://example.com/anthropic",
		AuthStyle: AgentAuthAPIKey,
		Models: []AgentModel{
			{ID: "m-med", Label: "M Med", ContextWindow: 131072, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}},
		},
	}
	if err := validateAgentProvider(&validProv); err != nil {
		t.Fatalf("medium 应通过校验: %v", err)
	}
	invalidProv := validProv
	invalidProv.Models = []AgentModel{
		{ID: "m-bad", Label: "M Bad", ContextWindow: 131072, EffortLevels: []string{"ultra"}},
	}
	if err := validateAgentProvider(&invalidProv); err == nil {
		t.Fatal("非法思考强度档位应被拒绝")
	}

	// 3. 历史 JSON 仅首次启动自动回填 medium（保留强制思考 [high,max] 原样）；后续手动取消 medium 不再被重新塞回
	path := filepath.Join(t.TempDir(), "agent-providers.json")
	legacyJSON := `{
  "providers": [
    {
      "id": "p-legacy",
      "name": "Legacy DeepSeek",
      "template": "deepseek",
      "base_url": "https://api.deepseek.com/anthropic",
      "auth_style": "api_key",
      "api_key": "sk-legacy-1234",
      "enabled": true,
      "models": [
        {"id": "ds-pro", "label": "DS Pro", "context_window": 1000000, "effort_levels": ["low", "high", "max"]},
        {"id": "k27", "label": "K2.7", "context_window": 262144, "effort_levels": ["high", "max"]}
      ]
    }
  ],
  "settings": {}
}`
	if err := os.WriteFile(path, []byte(legacyJSON), 0600); err != nil {
		t.Fatal(err)
	}
	store1, err := NewAgentProviderStore(path)
	if err != nil {
		t.Fatalf("加载历史 JSON 失败: %v", err)
	}
	p1, err := store1.Get("p-legacy")
	if err != nil {
		t.Fatal(err)
	}
	wantPro := []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh, AgentEffortMax}
	if len(p1.Models[0].EffortLevels) != 4 {
		t.Fatalf("历史 [low high max] 应回填为 4 档，实际: %v", p1.Models[0].EffortLevels)
	}
	for i, w := range wantPro {
		if p1.Models[0].EffortLevels[i] != w {
			t.Fatalf("回填顺序异常，期望 %v 实际 %v", wantPro, p1.Models[0].EffortLevels)
		}
	}
	if len(p1.Models[1].EffortLevels) != 2 || p1.Models[1].EffortLevels[0] != AgentEffortHigh {
		t.Fatalf("强制思考模型 [high max] 不应补入 medium，实际: %v", p1.Models[1].EffortLevels)
	}

	// 管理员显式移除 ds-pro 的 medium 并保存，重启重新加载不得再次注入 medium
	p1.Models[0].EffortLevels = []string{AgentEffortLow, AgentEffortHigh}
	if _, err := store1.Update(p1.ID, *p1); err != nil {
		t.Fatalf("更新去除 medium 失败: %v", err)
	}
	store2, err := NewAgentProviderStore(path)
	if err != nil {
		t.Fatalf("二次加载失败: %v", err)
	}
	p2, err := store2.Get("p-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if len(p2.Models[0].EffortLevels) != 2 || p2.Models[0].EffortLevels[0] != AgentEffortLow || p2.Models[0].EffortLevels[1] != AgentEffortHigh {
		t.Fatalf("已迁移后管理员显式去掉 medium 应持久保持，实际: %v", p2.Models[0].EffortLevels)
	}
}
