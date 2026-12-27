package service

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// ProviderAccessActor 描述发起模型访问或配额校验的调用主体。
type ProviderAccessActor struct {
	UserID             string
	IsSystemBackground bool
}

// NewProviderAccessActor 根据 userID 构建访问主体；system:* 识别为后台无人值守系统任务。
func NewProviderAccessActor(userID string) ProviderAccessActor {
	uid := strings.TrimSpace(userID)
	return ProviderAccessActor{
		UserID:             uid,
		IsSystemBackground: strings.HasPrefix(uid, "system:"),
	}
}

// ProviderAccessDecision 统一的供应商与模型访问判定结果（供可见列表、路由、预检与配额状态共用）。
type ProviderAccessDecision struct {
	Allowed     bool
	Reason      string
	Ownership   string // mine | shared | platform
	ExemptShare bool
	ExemptPool  bool
	Share       *store.AgentProviderShareRecord
}

// ProviderShareSummary 面向「知微治理」管理视图的非个人配额/共享摘要。
type ProviderShareSummary struct {
	SharedUserCount int     `json:"shared_user_count"`
	HasWildcard     bool    `json:"has_wildcard,omitempty"`
	PoolEnabled     bool    `json:"pool_enabled"`
	PoolQuotaMode   string  `json:"pool_quota_mode,omitempty"`
	PoolCurrency    string  `json:"pool_currency,omitempty"`
	PoolPeriod      string  `json:"pool_period,omitempty"`
	PoolLimit       float64 `json:"pool_limit,omitempty"`
	PoolUsed        float64 `json:"pool_used,omitempty"`
}

func normalizeProviderScopeAndMode(p *AgentProvider) (scope, shareMode string) {
	if p == nil {
		return AgentProviderOwnerScopePlatform, AgentProviderShareModeAllUsers
	}
	scope = strings.TrimSpace(p.OwnerScope)
	if scope == "" {
		scope = AgentProviderOwnerScopePlatform
	}
	shareMode = strings.TrimSpace(p.ShareMode)
	if shareMode == "" {
		if scope == AgentProviderOwnerScopePlatform {
			shareMode = AgentProviderShareModeAllUsers
		} else {
			shareMode = AgentProviderShareModePrivate
		}
	}
	return scope, shareMode
}

// EvaluateProviderAccess 统一判定调用主体是否有权访问供应商（及可选指定模型）。
// 规则：
//   - 1A: platform + private 仅允许后台无人值守任务（system:*），拒绝所有人工对话（含超管/管理员）；
//   - personal 归属者本人豁免共享白名单与访客共享总池；
//   - specific_users 严格查精确用户规则，绝不回退通配 "*"。
func EvaluateProviderAccess(
	ctx context.Context,
	quotaSvc *AgentQuotaService,
	prov *AgentProvider,
	actor ProviderAccessActor,
	modelID string,
) (ProviderAccessDecision, error) {
	if prov == nil {
		return ProviderAccessDecision{Allowed: false, Reason: "provider_not_found"}, nil
	}
	if !prov.Enabled {
		return ProviderAccessDecision{Allowed: false, Reason: "provider_disabled"}, nil
	}
	scope, shareMode := normalizeProviderScopeAndMode(prov)
	uid := strings.TrimSpace(actor.UserID)

	if actor.IsSystemBackground {
		if scope != AgentProviderOwnerScopePlatform {
			return ProviderAccessDecision{Allowed: false, Reason: "personal_provider_forbidden"}, nil
		}
		return ProviderAccessDecision{
			Allowed:     true,
			Ownership:   "platform",
			ExemptShare: true,
			ExemptPool:  true,
		}, nil
	}

	if scope == AgentProviderOwnerScopePersonal && uid != "" && prov.OwnerUserID == uid {
		return ProviderAccessDecision{
			Allowed:     true,
			Ownership:   "mine",
			ExemptShare: true,
			ExemptPool:  true,
		}, nil
	}

	var share *store.AgentProviderShareRecord
	switch shareMode {
	case AgentProviderShareModePrivate:
		return ProviderAccessDecision{Allowed: false, Reason: "provider_private"}, nil
	case AgentProviderShareModeSpecificUsers:
		if quotaSvc != nil && uid != "" {
			var err error
			share, err = quotaSvc.GetEffectiveShareForMode(ctx, prov.ID, shareMode, uid)
			if err != nil {
				return ProviderAccessDecision{}, err
			}
		}
		if share == nil || !share.Enabled {
			return ProviderAccessDecision{Allowed: false, Reason: "not_shared_with_user"}, nil
		}
	case AgentProviderShareModeAllUsers, "":
		if quotaSvc != nil && uid != "" {
			var err error
			share, err = quotaSvc.GetEffectiveShareForMode(ctx, prov.ID, shareMode, uid)
			if err != nil {
				return ProviderAccessDecision{}, err
			}
		}
		if share != nil && !share.Enabled {
			return ProviderAccessDecision{Allowed: false, Reason: "share_disabled_for_user", Share: share}, nil
		}
	default:
		return ProviderAccessDecision{Allowed: false, Reason: "provider_private"}, nil
	}

	if strings.TrimSpace(modelID) != "" && !isModelAllowedBySharedList(prov.SharedModels, modelID) {
		return ProviderAccessDecision{Allowed: false, Reason: "model_not_shared", Share: share}, nil
	}

	ownership := "platform"
	if scope == AgentProviderOwnerScopePersonal {
		ownership = "shared"
	}
	return ProviderAccessDecision{
		Allowed:   true,
		Ownership: ownership,
		Share:     share,
	}, nil
}

func providerAccessDenyError(prov *AgentProvider, dec ProviderAccessDecision, modelID string) error {
	name := ""
	if prov != nil {
		name = prov.Name
	}
	switch dec.Reason {
	case "provider_disabled":
		return errString("供应商已停用: " + name)
	case "personal_provider_forbidden":
		return errString("后台无人值守任务禁止调用个人供应商: " + name)
	case "provider_private":
		if prov != nil && prov.OwnerScope == AgentProviderOwnerScopePlatform {
			return errString("平台供应商「" + name + "」当前设置为仅后台任务可用，未开放对话")
		}
		return errString("无权使用未共享的私有供应商: " + name)
	case "not_shared_with_user":
		return errString("未获授权使用该共享供应商: " + name)
	case "share_disabled_for_user":
		return errString("该供应商对当前用户的共享已停用: " + name)
	case "model_not_shared":
		return errString("模型未在供应商共享白名单内: " + strings.TrimSpace(modelID))
	default:
		return errString("无权访问供应商: " + name)
	}
}

// validatePersonalProviderBaseURL 个人供应商保存期静态拦截明确的内网/回环/本地域名地址，避免“保存成功但运行时必遭 SSRF 拦截”。
func validatePersonalProviderBaseURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host == "" {
		return errString("个人供应商接口地址缺少有效主机名")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return errString("个人供应商禁止配置本机或局域网地址（如需接入内网/Ollama 网关，请由管理员在「知微治理 → 平台供应商」配置）")
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := validateAgentDialIP(ip, false, false); err != nil {
			return errString("个人供应商禁止配置内网、回环或保留 IP 地址（如需接入内网/Ollama 网关，请由管理员在「知微治理 → 平台供应商」配置）")
		}
	}
	return nil
}

// GetEffectiveShareForMode 按供应商当前共享模式查找用户的生效配额规则：
// specific_users 严格禁止回退 "*"，all_users 按精确 user_id 优先于 "*" 匹配，private 返回 nil。
func (s *AgentQuotaService) GetEffectiveShareForMode(ctx context.Context, providerID, shareMode, userID string) (*store.AgentProviderShareRecord, error) {
	pid := strings.TrimSpace(providerID)
	uid := strings.TrimSpace(userID)
	mode := strings.TrimSpace(shareMode)
	if pid == "" || uid == "" || mode == AgentProviderShareModePrivate {
		return nil, nil
	}
	allowWildcard := mode != AgentProviderShareModeSpecificUsers
	if repo := s.activeRepo(); repo != nil {
		if rec, err := repo.GetProviderShare(ctx, pid, uid); err == nil && rec != nil {
			return rec, nil
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if allowWildcard {
			if rec, err := repo.GetProviderShare(ctx, pid, "*"); err == nil && rec != nil {
				return rec, nil
			} else if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
		}
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.shares[pid]
	if m == nil {
		return nil, nil
	}
	if rec, ok := m[uid]; ok {
		cp := rec
		return &cp, nil
	}
	if allowWildcard {
		if rec, ok := m["*"]; ok {
			cp := rec
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *AgentQuotaService) sumPoolUsage(ctx context.Context, providerID string, prov *AgentProvider, since *time.Time) (*store.AgentUsageAggregate, error) {
	pid := strings.TrimSpace(providerID)
	excludeOwner := ""
	if prov != nil {
		if pid == "" {
			pid = strings.TrimSpace(prov.ID)
		}
		if prov.OwnerScope == AgentProviderOwnerScopePersonal {
			excludeOwner = strings.TrimSpace(prov.OwnerUserID)
		}
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.SumUsageExcluding(ctx, pid, excludeOwner, "system:", since)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sumUsageExcludingStandaloneLocked(pid, excludeOwner, "system:", since), nil
}

func (s *AgentQuotaService) sumUsageExcludingStandaloneLocked(providerID, excludeCaller, excludePrefix string, since *time.Time) *store.AgentUsageAggregate {
	agg := &store.AgentUsageAggregate{}
	turns := make(map[string]struct{})
	for _, r := range s.ledger {
		if r.ProviderID != providerID {
			continue
		}
		if excludeCaller != "" && r.CallerUserID == excludeCaller {
			continue
		}
		if excludePrefix != "" && strings.HasPrefix(r.CallerUserID, excludePrefix) {
			continue
		}
		if since != nil && !since.IsZero() && r.CreatedAt.Before(*since) {
			continue
		}
		agg.InputTokens += r.InputTokens
		agg.CacheReadTokens += r.CacheReadTokens
		agg.CacheWriteTokens += r.CacheWriteTokens
		agg.OutputTokens += r.OutputTokens
		agg.WeightedTokens += r.WeightedTokens
		agg.CostAmount += r.CostAmount
		if strings.EqualFold(r.CostCurrency, store.AgentQuotaCurrencyUSD) {
			agg.CostUSD += r.CostAmount
		} else {
			agg.CostCNY += r.CostAmount
		}
		agg.StepCount += int64(r.StepCount)
		tKey := r.TurnID
		if tKey == "" {
			tKey = r.ID
		}
		turns[tKey] = struct{}{}
	}
	agg.TurnCount = int64(len(turns))
	return agg
}

// BuildProviderShareSummary 生成平台管理视角下的非个人配额/共享摘要（不暴露误导性的个人额度）。
func (s *AgentQuotaService) BuildProviderShareSummary(ctx context.Context, prov *AgentProvider) *ProviderShareSummary {
	if s == nil || prov == nil {
		return nil
	}
	summary := &ProviderShareSummary{}
	if shares, err := s.ListProviderShares(ctx, prov.ID); err == nil {
		for _, sh := range shares {
			if !sh.Enabled {
				continue
			}
			if sh.TargetUserID == "*" {
				summary.HasWildcard = true
			} else {
				summary.SharedUserCount++
			}
		}
	}
	if pool, err := s.GetQuotaPool(ctx, prov.ID); err == nil && pool != nil && pool.Enabled {
		summary.PoolEnabled = true
		summary.PoolQuotaMode = pool.QuotaMode
		summary.PoolCurrency = pool.Currency
		summary.PoolPeriod = pool.Period
		summary.PoolLimit = pool.QuotaLimit
		if agg, uerr := s.sumPoolUsage(ctx, prov.ID, prov, QuotaPeriodStart(pool.Period, s.nowFn())); uerr == nil && agg != nil {
			summary.PoolUsed = metricValueFromAgg(agg, pool.QuotaMode, pool.Currency)
		}
	}
	return summary
}
