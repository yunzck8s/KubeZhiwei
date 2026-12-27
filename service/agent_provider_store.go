package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== provider registry 的 JSON 文件持久化 =====
// 沿用 alert_silence 的原子写先例（tmp + rename），但权限收紧为 0600（含 API key）。

// AgentModelRef 场景对「provider + 模型 + 思考档位」的引用
type AgentModelRef struct {
	ProviderID string `json:"provider_id"`
	ModelID    string `json:"model_id"`
	Effort     string `json:"effort"` // low / medium / high / max
}

// 告警受控自愈档位与默认熔断阈值
const (
	RemediationModeOff      = "off"
	RemediationModeApproval = "approval"
	RemediationModeAuto     = "auto"

	DefaultRemediationCooldownMinutes   = 60
	DefaultRemediationMaxActionsPerHour = 5
)

var systemProtectedNamespaces = map[string]bool{
	"kube-system":       true,
	"kube-public":       true,
	"kube-node-lease":   true,
	"vmks":              true,
	"prometheus":        true,
	"monitoring":        true,
	"openebs":           true,
	"velero":            true,
	"ingress-nginx":     true,
	"kube-flannel":      true,
	"calico-system":     true,
	"deepflow":          true,
	"cert-manager":      true,
	"argocd":            true,
	"harbor":            true,
	"longhorn-system":   true,
	"rook-ceph":         true,
	"istio-system":      true,
	"kyverno":           true,
	"gatekeeper-system": true,
	"kubea-system":      true,
}

// IsSystemProtectedNamespace 判断命名空间是否属于不可绕过的系统/监控/存储或独立 KubeZhiwei 自身保护禁区
func IsSystemProtectedNamespace(ns string) bool {
	normalized := strings.ToLower(strings.TrimSpace(ns))
	if systemProtectedNamespaces[normalized] {
		return true
	}
	if selfNS := strings.ToLower(detectExplicitSelfNamespace()); selfNS != "" && selfNS != "default" && normalized == selfNS {
		return true
	}
	return false
}

// AgentRemediationSettings 告警受控自愈策略设置
type AgentRemediationSettings struct {
	Mode               string   `json:"mode"`                 // "off" | "approval" | "auto"
	AllowedNamespaces  []string `json:"allowed_namespaces"`   // 显式允许生效的业务命名空间白名单
	ExcludedWorkloads  []string `json:"excluded_workloads"`   // 排除的工作负载（"ns/name" 或 "name"）
	CooldownMinutes    int      `json:"cooldown_minutes"`     // 单负载冷却分钟数（默认 60，范围 5~1440）
	MaxActionsPerHour  int      `json:"max_actions_per_hour"` // 全集群每小时自动自愈上限（默认 5，范围 1~50）
	ExternalConsoleURL string   `json:"external_console_url"` // 可选控制台根 URL（用于群消息附带审批深链）
}

// AgentSceneSettings 场景化设置
type AgentSceneSettings struct {
	// ChatDefault 人工对话默认模型
	ChatDefault AgentModelRef `json:"chat_default"`
	// Investigate 告警自动诊断使用的模型（P2）
	Investigate AgentModelRef `json:"investigate"`
	// InvestigateFallbacks 自动诊断降级链（主 provider 限流/失败时按序切换）
	InvestigateFallbacks []AgentModelRef `json:"investigate_fallbacks"`
	// InvestigateEnabled 自动告警分析总开关（默认 false，opt-in；关闭后仍可在告警中心手动分析）
	InvestigateEnabled bool `json:"investigate_enabled"`
	// Remediation 告警受控自愈设置（默认 off）
	Remediation AgentRemediationSettings `json:"remediation"`
}

func normalizeStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, item := range in {
		v := strings.TrimSpace(item)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func normalizeRemediationSettings(r *AgentRemediationSettings) {
	r.Mode = strings.TrimSpace(r.Mode)
	if r.Mode == "" {
		r.Mode = RemediationModeOff
	}
	r.AllowedNamespaces = normalizeStringSlice(r.AllowedNamespaces)
	r.ExcludedWorkloads = normalizeStringSlice(r.ExcludedWorkloads)
	if r.CooldownMinutes <= 0 {
		r.CooldownMinutes = DefaultRemediationCooldownMinutes
	}
	if r.MaxActionsPerHour <= 0 {
		r.MaxActionsPerHour = DefaultRemediationMaxActionsPerHour
	}
	r.ExternalConsoleURL = strings.TrimRight(strings.TrimSpace(r.ExternalConsoleURL), "/")
}

func validateAndNormalizeRemediationSettings(r *AgentRemediationSettings) error {
	normalizeRemediationSettings(r)
	switch r.Mode {
	case RemediationModeOff, RemediationModeApproval, RemediationModeAuto:
	default:
		return errString("无效的告警受控自愈模式: " + r.Mode)
	}
	for _, ns := range r.AllowedNamespaces {
		if IsSystemProtectedNamespace(ns) {
			return errString("系统受保护命名空间不允许加入自愈白名单: " + ns)
		}
	}
	if r.Mode != RemediationModeOff && len(r.AllowedNamespaces) == 0 {
		return errString("开启告警受控自愈时，请至少选择一个允许生效的业务命名空间")
	}
	if r.CooldownMinutes < 5 || r.CooldownMinutes > 1440 {
		return errString("单负载冷却时间须在 5 ~ 1440 分钟之间")
	}
	if r.MaxActionsPerHour < 1 || r.MaxActionsPerHour > 50 {
		return errString("全局每小时自动自愈上限须在 1 ~ 50 次之间")
	}
	if r.ExternalConsoleURL != "" {
		u, err := url.Parse(r.ExternalConsoleURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errString("控制台外部访问地址须为合法的 http:// 或 https:// URL")
		}
	}
	return nil
}

// agentProviderFile 持久化文件结构
type agentProviderFile struct {
	Providers        []AgentProvider    `json:"providers"`
	Settings         AgentSceneSettings `json:"settings"`
	EffortV2Migrated bool               `json:"effort_v2_migrated,omitempty"`
}

const (
	aiConfigLocalCacheTTL = 45 * time.Second

	topicAgentProviders = "agent:providers"
	topicAgentSidecar   = "agent:sidecar"
	topicAgentSkills    = "agent:skills"
)

// AgentProviderStore provider registry（支持平台级与个人级归属、线程安全）
type AgentProviderStore struct {
	filePath        string
	mu              sync.RWMutex
	data            agentProviderFile
	effortV2Checked bool
	haCacheValid    bool
	haCachedAt      time.Time
	haCachedRT      *HARuntime
	haCacheTTL      time.Duration
	quotaSvc        *AgentQuotaService
}

// SetQuotaService 注入关联的配额计量服务（用于 ListVisibleForUser 附带剩余额度与 Delete 级联清理）
func (s *AgentProviderStore) SetQuotaService(q *AgentQuotaService) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.quotaSvc = q
	s.mu.Unlock()
}

// QuotaService 返回关联的配额服务（若未显式注入且全局 HA 已启用，则按需构建 HA 配额服务）
func (s *AgentProviderStore) QuotaService() *AgentQuotaService {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	q := s.quotaSvc
	s.mu.RUnlock()
	if q != nil {
		return q
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil {
		return NewAgentQuotaService(s, store.NewPostgresAgentQuotaRepo(rt.Postgres), rt.Redis, "")
	}
	return nil
}

// NewAgentProviderStore 加载或创建 store；HA 启用时使用 MySQL agent_providers + KV，文件损坏时备份为 .corrupt-<ts> 并从空启动
func NewAgentProviderStore(filePath string) (*AgentProviderStore, error) {
	s := &AgentProviderStore{
		filePath:   filePath,
		haCacheTTL: aiConfigLocalCacheTTL,
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		trackHAAgentProviderStore(s)
		if err := s.reloadFromHALocked(rt); err != nil {
			logger.Warn("从 PostgreSQL 加载 agent providers 失败: " + err.Error())
		} else {
			s.haCacheValid = true
			s.haCachedAt = time.Now()
			s.haCachedRT = rt
		}
		return s, nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			s.data.EffortV2Migrated = true
			return s, nil // 首次运行：空配置
		}
		return nil, fmt.Errorf("读取供应商配置文件失败: %w", err)
	}
	if len(raw) == 0 {
		s.data.EffortV2Migrated = true
		return s, nil
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		backup := filePath + ".corrupt-" + time.Now().Format("20060102150405")
		if rerr := os.Rename(filePath, backup); rerr != nil {
			return nil, fmt.Errorf("供应商配置文件损坏且备份失败: %w（原始错误: %v）", rerr, err)
		}
		logger.Error("供应商配置文件损坏，已备份到 " + backup + " 并从空配置启动")
		s.data = agentProviderFile{EffortV2Migrated: true}
		return s, nil
	}
	if !s.data.EffortV2Migrated {
		_ = backfillProvidersMediumEffort(s.data.Providers)
		s.data.EffortV2Migrated = true
		if werr := s.saveLocked(); werr != nil {
			logger.Warn("保存 agent effort v2 回填配置失败: " + werr.Error())
		}
	}
	for i := range s.data.Providers {
		scope := strings.TrimSpace(s.data.Providers[i].OwnerScope)
		if scope == "" || scope == AgentProviderOwnerScopePlatform {
			s.data.Providers[i].OwnerScope = AgentProviderOwnerScopePlatform
			s.data.Providers[i].OwnerUserID = ""
		}
	}
	return s, nil
}

func haAgentCipher(rt *HARuntime) *store.SecretCipher {
	if rt == nil {
		return nil
	}
	return rt.Cipher
}

func providerFromRecord(rec store.AgentProviderRecord, cipher *store.SecretCipher) AgentProvider {
	apiKey := rec.APIKey
	if cipher != nil && apiKey != "" {
		if dec, _, err := cipher.DecryptCompat(apiKey); err == nil {
			apiKey = dec
		}
	}
	models := make([]AgentModel, len(rec.Models))
	for i, m := range rec.Models {
		eff := make([]string, len(m.EffortLevels))
		copy(eff, m.EffortLevels)
		models[i] = AgentModel{
			ID:              m.ID,
			Label:           m.Label,
			ContextWindow:   m.ContextWindow,
			EffortLevels:    eff,
			Note:            m.Note,
			DefaultDisabled: m.DefaultDisabled,
		}
	}
	ownerScope := strings.TrimSpace(rec.OwnerScope)
	if ownerScope == "" {
		ownerScope = AgentProviderOwnerScopePlatform
	}
	shareMode := strings.TrimSpace(rec.ShareMode)
	if shareMode == "" {
		if ownerScope == AgentProviderOwnerScopePlatform {
			shareMode = AgentProviderShareModeAllUsers
		} else {
			shareMode = AgentProviderShareModePrivate
		}
	}
	sharedModels := normalizeStringSlice(rec.SharedModels)
	var pricing map[string]AgentModelPrice
	if len(rec.ModelPricing) > 0 && string(rec.ModelPricing) != "{}" && string(rec.ModelPricing) != "null" {
		_ = json.Unmarshal(rec.ModelPricing, &pricing)
	}
	return AgentProvider{
		ID:           rec.ID,
		Name:         rec.Name,
		Template:     rec.Template,
		Logo:         rec.Logo,
		BaseURL:      rec.BaseURL,
		APIProtocol:  NormalizeAgentAPIProtocol(rec.APIProtocol),
		AuthStyle:    rec.AuthStyle,
		APIKey:       apiKey,
		Models:       models,
		Enabled:      rec.Enabled,
		OwnerUserID: func() string {
			if ownerScope == AgentProviderOwnerScopePlatform {
				return ""
			}
			return strings.TrimSpace(rec.OwnerUserID)
		}(),
		OwnerScope:   ownerScope,
		ShareMode:    shareMode,
		SharedModels: sharedModels,
		ModelPricing: pricing,
		CreatedAt:    rec.CreatedAt,
		UpdatedAt:    rec.UpdatedAt,
	}
}

func providerToRecord(p AgentProvider, cipher *store.SecretCipher) (store.AgentProviderRecord, error) {
	apiKey := p.APIKey
	if cipher != nil && apiKey != "" {
		enc, err := cipher.EncryptIfPlain(apiKey)
		if err != nil {
			return store.AgentProviderRecord{}, err
		}
		apiKey = enc
	}
	models := make([]store.AgentModelSpec, len(p.Models))
	for i, m := range p.Models {
		eff := make([]string, len(m.EffortLevels))
		copy(eff, m.EffortLevels)
		models[i] = store.AgentModelSpec{
			ID:              m.ID,
			Label:           m.Label,
			ContextWindow:   m.ContextWindow,
			EffortLevels:    eff,
			Note:            m.Note,
			DefaultDisabled: m.DefaultDisabled,
		}
	}
	var pricingRaw json.RawMessage
	if len(p.ModelPricing) > 0 {
		if b, err := json.Marshal(p.ModelPricing); err == nil {
			pricingRaw = b
		}
	}
	ownerScope := strings.TrimSpace(p.OwnerScope)
	if ownerScope == "" {
		ownerScope = AgentProviderOwnerScopePlatform
	}
	ownerUserID := strings.TrimSpace(p.OwnerUserID)
	if ownerScope == AgentProviderOwnerScopePlatform {
		ownerUserID = ""
	}
	return store.AgentProviderRecord{
		ID:           p.ID,
		Name:         p.Name,
		Template:     p.Template,
		Logo:         p.Logo,
		BaseURL:      p.BaseURL,
		APIProtocol:  NormalizeAgentAPIProtocol(p.APIProtocol),
		AuthStyle:    p.AuthStyle,
		APIKey:       apiKey,
		Models:       models,
		Enabled:      p.Enabled,
		OwnerUserID:  ownerUserID,
		OwnerScope:   ownerScope,
		ShareMode:    strings.TrimSpace(p.ShareMode),
		SharedModels: normalizeStringSlice(p.SharedModels),
		ModelPricing: pricingRaw,
		CreatedAt:    p.CreatedAt,
		UpdatedAt:    p.UpdatedAt,
	}, nil
}

func backfillProvidersMediumEffort(providers []AgentProvider) []int {
	var changedIdx []int
	for i := range providers {
		providerChanged := false
		for j := range providers[i].Models {
			if next, ok := backfillLegacyMediumEffort(providers[i].Models[j].EffortLevels); ok {
				providers[i].Models[j].EffortLevels = next
				providerChanged = true
			}
		}
		if providerChanged {
			changedIdx = append(changedIdx, i)
		}
	}
	return changedIdx
}

func (s *AgentProviderStore) reloadFromHALocked(rt *HARuntime) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	recs, err := rt.Agent.ListProviders(ctx)
	if err != nil {
		return err
	}
	cipher := haAgentCipher(rt)
	providers := make([]AgentProvider, 0, len(recs))
	for _, r := range recs {
		providers = append(providers, providerFromRecord(r, cipher))
	}
	if !s.effortV2Checked && rt.KV != nil {
		migrated, found, kerr := store.GetKVJSON[bool](ctx, rt.KV, store.PlatformKVKeyAgentEffortV2Migrated)
		if kerr == nil {
			if !found || !migrated {
				allSaved := true
				for _, idx := range backfillProvidersMediumEffort(providers) {
					rec, rerr := providerToRecord(providers[idx], cipher)
					if rerr != nil {
						allSaved = false
						logger.Warn("HA effort v2 回填加密 provider 失败: " + rerr.Error())
						continue
					}
					if uerr := rt.Agent.UpsertProvider(ctx, &rec); uerr != nil {
						allSaved = false
						logger.Warn("HA effort v2 回填写入 PostgreSQL 失败: " + uerr.Error())
					}
				}
				if allSaved {
					if _, serr := store.SetKVJSON(ctx, rt.KV, store.PlatformKVKeyAgentEffortV2Migrated, true, "agent-provider-store"); serr != nil {
						logger.Warn("写入 HA effort v2 迁移标记失败: " + serr.Error())
					} else {
						s.effortV2Checked = true
					}
				}
			} else {
				s.effortV2Checked = true
			}
		}
	}
	s.data.Providers = providers
	if rt.KV != nil {
		st, found, err := store.GetKVJSON[AgentSceneSettings](ctx, rt.KV, store.PlatformKVKeyAgentSceneSettings)
		if err != nil {
			return err
		}
		if found {
			s.data.Settings = st
		} else {
			s.data.Settings = AgentSceneSettings{}
		}
	}
	return nil
}

func (s *AgentProviderStore) effectiveCacheTTL() time.Duration {
	if s != nil && s.haCacheTTL > 0 {
		return s.haCacheTTL
	}
	return aiConfigLocalCacheTTL
}

// InvalidateHACache 使本副本内存缓存失效（由跨副本 Pub/Sub 或运行时切换调用）。
func (s *AgentProviderStore) InvalidateHACache() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.haCacheValid = false
	s.haCachedAt = time.Time{}
	s.mu.Unlock()
}

func (s *AgentProviderStore) ensureHARefreshed(force bool) *HARuntime {
	rt := GetHARuntime()
	if rt == nil || rt.Agent == nil {
		return nil
	}
	trackHAAgentProviderStore(s)
	ttl := s.effectiveCacheTTL()
	if !force {
		s.mu.RLock()
		fresh := s.haCacheValid && s.haCachedRT == rt && time.Since(s.haCachedAt) < ttl
		s.mu.RUnlock()
		if fresh {
			return rt
		}
	}
	s.mu.Lock()
	if !force && s.haCacheValid && s.haCachedRT == rt && time.Since(s.haCachedAt) < ttl {
		s.mu.Unlock()
		return rt
	}
	if err := s.reloadFromHALocked(rt); err != nil {
		logger.Warn("刷新 PostgreSQL agent providers 失败（沿用内存缓存）: " + err.Error())
	} else {
		s.haCacheValid = true
		s.haCachedAt = time.Now()
		s.haCachedRT = rt
	}
	s.mu.Unlock()
	return rt
}

func (s *AgentProviderStore) refreshIfHA() *HARuntime {
	return s.ensureHARefreshed(false)
}

// save 原子落盘（0600：文件内含接口密钥明文）
func (s *AgentProviderStore) saveLocked() error {
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建目录失败: %w", err)
		}
	}
	data, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	return os.Rename(tmp, s.filePath)
}

func cleanPersistedModels(models []AgentModel) []AgentModel {
	if len(models) == 0 {
		return models
	}
	out := make([]AgentModel, len(models))
	for i, m := range models {
		m.DefaultDisabled = false
		out[i] = m
	}
	return out
}

func filterTemplateDefaultModels(models []AgentModel) []AgentModel {
	out := make([]AgentModel, 0, len(models))
	for _, m := range models {
		if m.DefaultDisabled {
			continue
		}
		m.DefaultDisabled = false
		out = append(out, m)
	}
	return out
}

// List 返回掩码后的供应商列表（接口回显用）
func (s *AgentProviderStore) List() []AgentProvider {
	s.refreshIfHA()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]AgentProvider, 0, len(s.data.Providers))
	for _, p := range s.data.Providers {
		out = append(out, p.Masked())
	}
	return out
}

// Get 返回未掩码的供应商（路由层内部用，HA 模式命中本地缓存与 Pub/Sub 失效）
func (s *AgentProviderStore) Get(id string) (*AgentProvider, error) {
	s.refreshIfHA()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.data.Providers {
		if s.data.Providers[i].ID == id {
			p := s.data.Providers[i]
			return &p, nil
		}
	}
	return nil, errString("供应商不存在: " + id)
}

// Create 新建供应商（模板预填 + 管理员覆盖）
func (s *AgentProviderStore) Create(in AgentProvider) (*AgentProvider, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Template != "" {
		if t := FindAgentTemplate(in.Template); t != nil {
			if in.Logo == "" && t.DefaultLogo != "" {
				in.Logo = t.DefaultLogo
			}
			if in.Name == "" {
				in.Name = t.Name
			}
			if in.Template != AgentTemplateCustom {
				if in.BaseURL == "" {
					in.BaseURL = t.BaseURL
				}
				if in.APIProtocol == "" && t.APIProtocol != "" {
					in.APIProtocol = t.APIProtocol
				}
				if in.AuthStyle == "" {
					in.AuthStyle = t.AuthStyle
				}
				if len(in.Models) == 0 {
					in.Models = filterTemplateDefaultModels(t.Models)
				}
			}
		}
	}
	if in.APIKey == "" {
		return nil, errString("接口密钥不能为空")
	}
	in.Models = cleanPersistedModels(in.Models)
	if err := validateAgentProvider(&in); err != nil {
		return nil, err
	}
	// 创建即启用（要停用走 Update；bool 零值无法区分「未传」与「false」，创建语义上管理员就是要用它）
	in.Enabled = true

	rt := s.ensureHARefreshed(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Format(time.RFC3339)
	in.ID = "p-" + uuid.NewString()[:8]
	in.CreatedAt = now
	in.UpdatedAt = now
	if rt != nil && rt.Agent != nil {
		rec, err := providerToRecord(in, haAgentCipher(rt))
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = rt.Agent.UpsertProvider(ctx, &rec)
		if err == nil {
			PublishInvalidate(ctx, topicAgentProviders)
		}
		cancel()
		if err != nil {
			return nil, err
		}
		s.data.Providers = append(s.data.Providers, in)
		s.haCacheValid = true
		s.haCachedAt = time.Now()
		s.haCachedRT = rt
		p := in
		return &p, nil
	}
	s.data.Providers = append(s.data.Providers, in)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	p := in
	return &p, nil
}

// AgentProviderPatch HTTP 局部更新载体（指针字段避免漏传 bool/slice 时静默停用或清空共享模型）。
type AgentProviderPatch struct {
	Name         string
	Template     string
	Logo         string
	BaseURL      string
	APIProtocol  string
	AuthStyle    string
	APIKey       string
	Models       *[]AgentModel
	Enabled      *bool
	ShareMode    *string
	SharedModels *[]string
	ModelPricing *map[string]AgentModelPrice
}

// Patch 基于显式传入字段局部更新供应商（不可更改 OwnerScope 与 OwnerUserID）。
func (s *AgentProviderStore) Patch(id string, patch AgentProviderPatch) (*AgentProvider, error) {
	old, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	in := *old
	in.APIKey = patch.APIKey
	if strings.TrimSpace(patch.Name) != "" {
		in.Name = patch.Name
	}
	if strings.TrimSpace(patch.Template) != "" {
		in.Template = patch.Template
	}
	if patch.Logo != "" {
		in.Logo = patch.Logo
	}
	if strings.TrimSpace(patch.BaseURL) != "" {
		in.BaseURL = patch.BaseURL
	}
	if strings.TrimSpace(patch.APIProtocol) != "" {
		in.APIProtocol = patch.APIProtocol
	}
	if strings.TrimSpace(patch.AuthStyle) != "" {
		in.AuthStyle = patch.AuthStyle
	}
	if patch.Models != nil {
		in.Models = *patch.Models
	}
	if patch.Enabled != nil {
		in.Enabled = *patch.Enabled
	}
	if patch.ShareMode != nil && strings.TrimSpace(*patch.ShareMode) != "" {
		in.ShareMode = *patch.ShareMode
	}
	if patch.SharedModels != nil {
		in.SharedModels = *patch.SharedModels
	}
	if patch.ModelPricing != nil {
		in.ModelPricing = *patch.ModelPricing
	}
	return s.Update(id, in)
}

// Update 更新供应商；接口密钥或图标标识传空表示保持不变（清空图标传 "none"）
func (s *AgentProviderStore) Update(id string, in AgentProvider) (*AgentProvider, error) {
	rt := s.ensureHARefreshed(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Providers {
		if s.data.Providers[i].ID != id {
			continue
		}
		old := s.data.Providers[i]
		if in.APIKey == "" {
			in.APIKey = old.APIKey // 留空 = 不变
		}
		in.Name = strings.TrimSpace(in.Name)
		if in.Name == "" {
			in.Name = old.Name
		}
		if in.Template == "" {
			in.Template = old.Template
		}
		if in.Logo == "" {
			in.Logo = old.Logo
		}
		if in.BaseURL == "" {
			in.BaseURL = old.BaseURL
		}
		if strings.TrimSpace(in.APIProtocol) == "" {
			in.APIProtocol = old.APIProtocol
		}
		if in.AuthStyle == "" {
			in.AuthStyle = old.AuthStyle
		}
		if len(in.Models) == 0 {
			in.Models = old.Models
		} else {
			in.Models = cleanPersistedModels(in.Models)
		}
		// 禁止更改已有供应商归属域与归属用户
		in.OwnerScope = old.OwnerScope
		in.OwnerUserID = old.OwnerUserID
		if strings.TrimSpace(in.ShareMode) == "" {
			in.ShareMode = old.ShareMode
		}
		if in.SharedModels == nil {
			in.SharedModels = normalizeStringSlice(old.SharedModels)
		}
		if in.ModelPricing == nil {
			in.ModelPricing = cloneModelPricing(old.ModelPricing)
		}
		if err := validateAgentProvider(&in); err != nil {
			return nil, err
		}
		in.ID = old.ID
		in.CreatedAt = old.CreatedAt
		in.UpdatedAt = time.Now().Format(time.RFC3339)
		if rt != nil && rt.Agent != nil {
			rec, err := providerToRecord(in, haAgentCipher(rt))
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err = rt.Agent.UpsertProvider(ctx, &rec)
			if err == nil {
				PublishInvalidate(ctx, topicAgentProviders)
			}
			cancel()
			if err != nil {
				return nil, err
			}
			s.data.Providers[i] = in
			s.haCacheValid = true
			s.haCachedAt = time.Now()
			s.haCachedRT = rt
			p := in
			return &p, nil
		}
		s.data.Providers[i] = in
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		p := in
		return &p, nil
	}
	return nil, errString("供应商不存在: " + id)
}

// Delete 删除供应商；若场景设置引用了它，同时清理引用与关联配额/共享规则
func (s *AgentProviderStore) Delete(id string) error {
	rt := s.ensureHARefreshed(true)
	quotaSvc := s.QuotaService()
	s.mu.Lock()
	for i := range s.data.Providers {
		if s.data.Providers[i].ID != id {
			continue
		}
		s.data.Providers = append(s.data.Providers[:i], s.data.Providers[i+1:]...)
		settingsChanged := false
		// 清理场景引用
		if s.data.Settings.ChatDefault.ProviderID == id {
			s.data.Settings.ChatDefault = AgentModelRef{}
			settingsChanged = true
		}
		if s.data.Settings.Investigate.ProviderID == id {
			s.data.Settings.Investigate = AgentModelRef{}
			settingsChanged = true
		}
		fb := s.data.Settings.InvestigateFallbacks[:0]
		for _, f := range s.data.Settings.InvestigateFallbacks {
			if f.ProviderID != id {
				fb = append(fb, f)
			} else {
				settingsChanged = true
			}
		}
		s.data.Settings.InvestigateFallbacks = fb
		if rt != nil && rt.Agent != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := rt.Agent.DeleteProvider(ctx, id)
			if err == nil && settingsChanged && rt.KV != nil {
				_, err = store.SetKVJSON(ctx, rt.KV, store.PlatformKVKeyAgentSceneSettings, s.data.Settings, "agent-provider-store")
			}
			if err == nil {
				PublishInvalidate(ctx, topicAgentProviders)
				s.haCacheValid = true
				s.haCachedAt = time.Now()
				s.haCachedRT = rt
			} else {
				s.haCacheValid = false
			}
			s.mu.Unlock()
			var qerr error
			if err == nil && quotaSvc != nil {
				qerr = quotaSvc.DeleteProviderQuotaConfig(ctx, id)
			}
			cancel()
			return errors.Join(err, qerr)
		}
		err := s.saveLocked()
		s.mu.Unlock()
		var qerr error
		if err == nil && quotaSvc != nil {
			qctx, qcancel := context.WithTimeout(context.Background(), 5*time.Second)
			qerr = quotaSvc.DeleteProviderQuotaConfig(qctx, id)
			qcancel()
		}
		return errors.Join(err, qerr)
	}
	s.mu.Unlock()
	return errString("供应商不存在: " + id)
}

// Settings 返回场景设置
func (s *AgentProviderStore) Settings() AgentSceneSettings {
	s.refreshIfHA()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.data.Settings
	if out.InvestigateFallbacks == nil {
		out.InvestigateFallbacks = []AgentModelRef{}
	} else {
		out.InvestigateFallbacks = append([]AgentModelRef(nil), out.InvestigateFallbacks...)
	}
	normalizeRemediationSettings(&out.Remediation)
	return out
}

// UpdateSettings 更新场景设置（引用的供应商必须存在，并校验受控自愈策略）
func (s *AgentProviderStore) UpdateSettings(in AgentSceneSettings) error {
	if in.InvestigateFallbacks == nil {
		in.InvestigateFallbacks = []AgentModelRef{}
	}
	if err := validateAndNormalizeRemediationSettings(&in.Remediation); err != nil {
		return err
	}
	rt := s.ensureHARefreshed(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	provByID := make(map[string]AgentProvider, len(s.data.Providers))
	for _, p := range s.data.Providers {
		provByID[p.ID] = p
	}
	if in.ChatDefault.ProviderID != "" {
		if _, ok := provByID[in.ChatDefault.ProviderID]; !ok {
			return errString("场景设置引用了不存在的供应商: " + in.ChatDefault.ProviderID)
		}
	}
	investigateRefs := append([]AgentModelRef{in.Investigate}, in.InvestigateFallbacks...)
	seenInv := make(map[string]struct{}, len(investigateRefs))
	for _, r := range investigateRefs {
		pid := strings.TrimSpace(r.ProviderID)
		if pid == "" {
			continue
		}
		p, ok := provByID[pid]
		if !ok {
			return errString("场景设置引用了不存在的供应商: " + pid)
		}
		if p.OwnerScope == AgentProviderOwnerScopePersonal {
			return errString("告警分诊仅允许使用平台供应商，不能绑定个人供应商: " + p.Name)
		}
		if !p.Enabled {
			return errString("告警分诊不能绑定已停用供应商: " + p.Name)
		}
		mid := strings.TrimSpace(r.ModelID)
		if mid != "" && p.FindModel(mid) == nil {
			return errString("供应商「" + p.Name + "」下不存在模型: " + mid)
		}
		key := pid + "\x00" + mid
		if _, dup := seenInv[key]; dup {
			return errString("告警分诊主模型与降级链存在重复项: " + p.Name + " / " + mid)
		}
		seenInv[key] = struct{}{}
	}
	s.data.Settings = in
	if rt != nil && rt.KV != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := store.SetKVJSON(ctx, rt.KV, store.PlatformKVKeyAgentSceneSettings, in, "agent-provider-store")
		if err == nil {
			PublishInvalidate(ctx, topicAgentProviders)
			s.haCacheValid = true
			s.haCachedAt = time.Now()
			s.haCachedRT = rt
		} else {
			s.haCacheValid = false
		}
		cancel()
		return err
	}
	return s.saveLocked()
}
