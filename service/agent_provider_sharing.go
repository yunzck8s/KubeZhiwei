package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
)

// VisibleAgentProvider 面向用户对话/列表展示的供应商视图（严格隔离非归属者的凭据与敏感地址）
type VisibleAgentProvider struct {
	AgentProvider
	Ownership     string                `json:"ownership"` // mine | shared | platform
	OwnerName     string                `json:"owner_name,omitempty"`
	MyQuotaStatus *UserQuotaStatus      `json:"my_quota_status,omitempty"`
	MyQuota       *UserQuotaStatus      `json:"my_quota,omitempty"`
	ShareSummary  *ProviderShareSummary `json:"share_summary,omitempty"`
}

// ResolveOwnerDisplayName 解析供应商归属者或调用者的展示名称（无 IAM 运行时回退 userID）
func ResolveOwnerDisplayName(userID string) string {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return ""
	}
	if uid == "*" {
		return "全员默认"
	}
	if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		p, err := ResolvePrincipalCached(ctx, uid)
		cancel()
		if err == nil && p != nil {
			if name := firstNonEmptyTrimmed(p.User.DisplayName, p.User.Username); name != "" {
				return name
			}
		}
	}
	return uid
}

func isModelAllowedBySharedList(sharedModels []string, modelID string) bool {
	if len(sharedModels) == 0 {
		return true
	}
	mid := strings.TrimSpace(modelID)
	for _, m := range sharedModels {
		if strings.TrimSpace(m) == mid {
			return true
		}
	}
	return false
}

// ListVisibleForUser 返回指定用户当前真实有权用于对话的供应商清单（含个人/受邀共享/平台供应商，非归属者彻底剥离 api_key 与敏感 base_url）。
func (s *AgentProviderStore) ListVisibleForUser(userID string, includePlatform bool) []VisibleAgentProvider {
	if s == nil {
		return []VisibleAgentProvider{}
	}
	uid := strings.TrimSpace(userID)
	s.refreshIfHA()

	s.mu.RLock()
	snapshot := make([]AgentProvider, len(s.data.Providers))
	copy(snapshot, s.data.Providers)
	s.mu.RUnlock()

	quotaSvc := s.QuotaService()
	actor := NewProviderAccessActor(uid)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out := make([]VisibleAgentProvider, 0, len(snapshot))
	for _, p := range snapshot {
		scope, _ := normalizeProviderScopeAndMode(&p)
		if scope == AgentProviderOwnerScopePlatform && !includePlatform {
			continue
		}
		dec, err := EvaluateProviderAccess(ctx, quotaSvc, &p, actor, "")
		if err != nil || !dec.Allowed {
			continue
		}
		if dec.Ownership == "mine" {
			item := VisibleAgentProvider{
				AgentProvider: p.Masked(),
				Ownership:     "mine",
				OwnerName:     ResolveOwnerDisplayName(p.OwnerUserID),
			}
			if quotaSvc != nil {
				if st, qerr := quotaSvc.getUserQuotaStatusResolved(ctx, p.ID, &p, uid, nil, ""); qerr == nil {
					item.MyQuotaStatus = st
					item.MyQuota = st
				}
			}
			out = append(out, item)
			continue
		}

		redacted := p.RedactedForNonOwner()
		if len(redacted.Models) == 0 {
			continue
		}
		item := VisibleAgentProvider{
			AgentProvider: redacted,
			Ownership:     dec.Ownership,
			OwnerName:     ResolveOwnerDisplayName(p.OwnerUserID),
		}
		if quotaSvc != nil && uid != "" {
			if st, qerr := quotaSvc.getUserQuotaStatusResolved(ctx, p.ID, &p, uid, dec.Share, ""); qerr == nil {
				item.MyQuotaStatus = st
				item.MyQuota = st
			}
		}
		out = append(out, item)
	}
	return out
}

// CanUserAccessProviderModel 校验用户是否有权调用指定供应商及其模型，返回 (provider, ownership, error)
func (s *AgentProviderStore) CanUserAccessProviderModel(userID, providerID, modelID string) (*AgentProvider, string, error) {
	p, err := s.Get(providerID)
	if err != nil {
		return nil, "", err
	}
	quotaSvc := s.QuotaService()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	dec, aerr := EvaluateProviderAccess(ctx, quotaSvc, p, NewProviderAccessActor(userID), modelID)
	cancel()
	if aerr != nil {
		return nil, "", errString("校验供应商共享权限失败，请稍后重试")
	}
	if !dec.Allowed {
		return nil, "", providerAccessDenyError(p, dec, modelID)
	}
	return p, dec.Ownership, nil
}

// UserShareUsageBreakdown 归属者视角的单用户分享用量明细
type UserShareUsageBreakdown struct {
	UserID           string           `json:"user_id"`
	UserName         string           `json:"user_name"`
	QuotaMode        string           `json:"quota_mode"`
	Currency         string           `json:"currency,omitempty"`
	Period           string           `json:"period"`
	QuotaLimit       float64          `json:"quota_limit"`
	Enabled          bool             `json:"enabled"`
	InputTokens      int64            `json:"input_tokens"`
	CacheReadTokens  int64            `json:"cache_read_tokens"`
	CacheWriteTokens int64            `json:"cache_write_tokens"`
	OutputTokens     int64            `json:"output_tokens"`
	WeightedTokens   float64          `json:"weighted_tokens"`
	CostAmount       float64          `json:"cost_amount"`
	CostCurrency     string           `json:"cost_currency"`
	StepCount        int64            `json:"step_count"`
	TurnCount        int64            `json:"turn_count"`
	Used             float64          `json:"used"`
	Remaining        float64          `json:"remaining"`
	QuotaStatus      *UserQuotaStatus `json:"quota_status,omitempty"`
}

// ProviderShareAnalytics 供应商配额池及按用户消耗分析汇总
type ProviderShareAnalytics struct {
	ProviderID string                              `json:"provider_id"`
	Pool       *store.AgentProviderQuotaPoolRecord `json:"pool,omitempty"`
	PoolUsed   float64                             `json:"pool_used,omitempty"`
	PoolLimit  float64                             `json:"pool_limit,omitempty"`
	PoolPeriod string                              `json:"pool_period,omitempty"`
	Total      store.AgentUsageAggregate           `json:"total"`
	Users      []UserShareUsageBreakdown           `json:"users"`
}

// GetQuotaPool 查询供应商级总配额池配置（未配置返回 nil, nil）
func (s *AgentQuotaService) GetQuotaPool(ctx context.Context, providerID string) (*store.AgentProviderQuotaPoolRecord, error) {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return nil, nil
	}
	if repo := s.activeRepo(); repo != nil {
		rec, err := repo.GetQuotaPool(ctx, pid)
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return rec, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.pools[pid]
	if !ok {
		return nil, nil
	}
	cp := rec
	return &cp, nil
}

func validateCostQuotaAgainstProvider(prov *AgentProvider, mode string) error {
	if strings.TrimSpace(mode) != store.AgentQuotaModeCost || prov == nil {
		return nil
	}
	if (IsSubscriptionAgentTemplate(prov.Template) || prov.Template == AgentTemplateOllama) && len(prov.ModelPricing) == 0 {
		return fmt.Errorf("%w: 当前供应商模板内置参考单价为 0，若启用「按量费用」限额请先配置模型单价，或改用加权 Token / 周期轮次模式", store.ErrValidation)
	}
	return nil
}

// UpsertQuotaPool 创建或更新供应商总配额池
func (s *AgentQuotaService) UpsertQuotaPool(ctx context.Context, pool store.AgentProviderQuotaPoolRecord) (*store.AgentProviderQuotaPoolRecord, error) {
	if err := validateQuotaSpec(pool.QuotaMode, pool.Currency, pool.Period, pool.QuotaLimit, pool.OutputWeight); err != nil {
		return nil, err
	}
	if pool.QuotaMode == "" {
		pool.QuotaMode = store.AgentQuotaModeUnlimited
	}
	if pool.Enabled && s.providers != nil {
		if prov, gerr := s.providers.Get(strings.TrimSpace(pool.ProviderID)); gerr == nil && prov != nil {
			if cerr := validateCostQuotaAgainstProvider(prov, pool.QuotaMode); cerr != nil {
				return nil, cerr
			}
		}
	}
	if pool.Currency == "" {
		pool.Currency = store.AgentQuotaCurrencyCNY
	} else {
		pool.Currency = strings.ToUpper(strings.TrimSpace(pool.Currency))
	}
	if pool.Period == "" {
		pool.Period = store.AgentQuotaPeriodMonthly
	}
	if pool.OutputWeight <= 0 {
		pool.OutputWeight = store.DefaultQuotaOutputWeight
	}
	if repo := s.activeRepo(); repo != nil {
		if err := repo.UpsertQuotaPool(ctx, &pool); err != nil {
			return nil, err
		}
		return &pool, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn().Format(time.RFC3339)
	if old, ok := s.pools[pool.ProviderID]; ok && old.CreatedAt != "" {
		pool.CreatedAt = old.CreatedAt
	} else {
		pool.CreatedAt = now
	}
	pool.UpdatedAt = now
	s.pools[pool.ProviderID] = pool
	if err := s.saveStandaloneLocked(); err != nil {
		return nil, err
	}
	cp := pool
	return &cp, nil
}

// ListProviderShares 列出指定供应商的全部共享配额规则
func (s *AgentQuotaService) ListProviderShares(ctx context.Context, providerID string) ([]store.AgentProviderShareRecord, error) {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return []store.AgentProviderShareRecord{}, nil
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.ListProviderShares(ctx, pid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.shares[pid]
	out := make([]store.AgentProviderShareRecord, 0, len(m))
	for _, rec := range m {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TargetUserID < out[j].TargetUserID })
	return out, nil
}

// ListSharesForUser 列出当前用户可命中的全部已启用共享规则（含全员通配 "*"）
func (s *AgentQuotaService) ListSharesForUser(ctx context.Context, userID string) ([]store.AgentProviderShareRecord, error) {
	uid := strings.TrimSpace(userID)
	if repo := s.activeRepo(); repo != nil {
		return repo.ListSharesForUser(ctx, uid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.AgentProviderShareRecord, 0)
	for _, m := range s.shares {
		if rec, ok := m[uid]; ok && rec.Enabled {
			out = append(out, rec)
		}
		if rec, ok := m["*"]; ok && rec.Enabled {
			out = append(out, rec)
		}
	}
	return out, nil
}

// UpsertProviderShare 创建或更新单条共享配额规则
func (s *AgentQuotaService) UpsertProviderShare(ctx context.Context, share store.AgentProviderShareRecord) (*store.AgentProviderShareRecord, error) {
	if strings.TrimSpace(share.ProviderID) == "" || strings.TrimSpace(share.TargetUserID) == "" {
		return nil, fmt.Errorf("%w: provider_id and target_user_id are required", store.ErrValidation)
	}
	if err := validateQuotaSpec(share.QuotaMode, share.Currency, share.Period, share.QuotaLimit, share.OutputWeight); err != nil {
		return nil, err
	}
	if share.Enabled && s.providers != nil {
		if prov, gerr := s.providers.Get(strings.TrimSpace(share.ProviderID)); gerr == nil && prov != nil {
			if cerr := validateCostQuotaAgainstProvider(prov, share.QuotaMode); cerr != nil {
				return nil, cerr
			}
		}
	}
	share.ProviderID = strings.TrimSpace(share.ProviderID)
	share.TargetUserID = strings.TrimSpace(share.TargetUserID)
	if share.QuotaMode == "" {
		share.QuotaMode = store.AgentQuotaModeUnlimited
	}
	if share.Currency == "" {
		share.Currency = store.AgentQuotaCurrencyCNY
	} else {
		share.Currency = strings.ToUpper(strings.TrimSpace(share.Currency))
	}
	if share.Period == "" {
		share.Period = store.AgentQuotaPeriodMonthly
	}
	if share.OutputWeight <= 0 {
		share.OutputWeight = store.DefaultQuotaOutputWeight
	}
	if share.ID == "" {
		share.ID = "sh-" + uuid.NewString()[:8]
	}
	if repo := s.activeRepo(); repo != nil {
		if err := repo.UpsertProviderShare(ctx, &share); err != nil {
			return nil, err
		}
		return &share, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn().Format(time.RFC3339)
	if s.shares[share.ProviderID] == nil {
		s.shares[share.ProviderID] = make(map[string]store.AgentProviderShareRecord)
	}
	if old, ok := s.shares[share.ProviderID][share.TargetUserID]; ok {
		share.ID = old.ID
		share.CreatedAt = old.CreatedAt
	} else {
		share.CreatedAt = now
	}
	share.UpdatedAt = now
	s.shares[share.ProviderID][share.TargetUserID] = share
	if err := s.saveStandaloneLocked(); err != nil {
		return nil, err
	}
	cp := share
	return &cp, nil
}

// DeleteProviderShare 删除指定共享规则
func (s *AgentQuotaService) DeleteProviderShare(ctx context.Context, providerID, targetUserID string) error {
	pid := strings.TrimSpace(providerID)
	tid := strings.TrimSpace(targetUserID)
	if repo := s.activeRepo(); repo != nil {
		return repo.DeleteProviderShare(ctx, pid, tid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.shares[pid]; m != nil {
		if _, ok := m[tid]; ok {
			delete(m, tid)
			return s.saveStandaloneLocked()
		}
	}
	return store.ErrNotFound
}

// DeleteProviderQuotaConfig 级联删除供应商配额池与全部共享规则
func (s *AgentQuotaService) DeleteProviderQuotaConfig(ctx context.Context, providerID string) error {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return nil
	}
	if repo := s.activeRepo(); repo != nil {
		if err := repo.DeleteQuotaPool(ctx, pid); err != nil {
			return err
		}
		return repo.DeleteSharesByProvider(ctx, pid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pools, pid)
	delete(s.shares, pid)
	return s.saveStandaloneLocked()
}

// ReplaceProviderSharing 在单事务（或单机锁）内原子更新总配额池与全量共享规则。
func (s *AgentQuotaService) ReplaceProviderSharing(
	ctx context.Context,
	providerID string,
	pool *store.AgentProviderQuotaPoolRecord,
	replaceShares bool,
	shares []store.AgentProviderShareRecord,
) (*store.AgentProviderQuotaPoolRecord, []store.AgentProviderShareRecord, error) {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return nil, nil, fmt.Errorf("%w: provider_id is required", store.ErrValidation)
	}
	var prov *AgentProvider
	if s.providers != nil {
		prov, _ = s.providers.Get(pid)
	}
	var normPool *store.AgentProviderQuotaPoolRecord
	if pool != nil {
		cp := *pool
		cp.ProviderID = pid
		if err := validateQuotaSpec(cp.QuotaMode, cp.Currency, cp.Period, cp.QuotaLimit, cp.OutputWeight); err != nil {
			return nil, nil, err
		}
		if cp.QuotaMode == "" {
			cp.QuotaMode = store.AgentQuotaModeUnlimited
		}
		if cp.Currency == "" {
			cp.Currency = store.AgentQuotaCurrencyCNY
		} else {
			cp.Currency = strings.ToUpper(strings.TrimSpace(cp.Currency))
		}
		if cp.Period == "" {
			cp.Period = store.AgentQuotaPeriodMonthly
		}
		if cp.OutputWeight <= 0 {
			cp.OutputWeight = store.DefaultQuotaOutputWeight
		}
		if cp.Enabled {
			if cerr := validateCostQuotaAgainstProvider(prov, cp.QuotaMode); cerr != nil {
				return nil, nil, cerr
			}
		}
		normPool = &cp
	}

	var normShares []store.AgentProviderShareRecord
	if replaceShares {
		normShares = make([]store.AgentProviderShareRecord, 0, len(shares))
		seen := make(map[string]struct{}, len(shares))
		for _, sh := range shares {
			sh.ProviderID = pid
			sh.TargetUserID = strings.TrimSpace(sh.TargetUserID)
			if sh.TargetUserID == "" {
				return nil, nil, fmt.Errorf("%w: target_user_id is required", store.ErrValidation)
			}
			if _, dup := seen[sh.TargetUserID]; dup {
				return nil, nil, fmt.Errorf("%w: duplicate target_user_id %q", store.ErrValidation, sh.TargetUserID)
			}
			seen[sh.TargetUserID] = struct{}{}
			if err := validateQuotaSpec(sh.QuotaMode, sh.Currency, sh.Period, sh.QuotaLimit, sh.OutputWeight); err != nil {
				return nil, nil, err
			}
			if sh.QuotaMode == "" {
				sh.QuotaMode = store.AgentQuotaModeUnlimited
			}
			if sh.Currency == "" {
				sh.Currency = store.AgentQuotaCurrencyCNY
			} else {
				sh.Currency = strings.ToUpper(strings.TrimSpace(sh.Currency))
			}
			if sh.Period == "" {
				sh.Period = store.AgentQuotaPeriodMonthly
			}
			if sh.OutputWeight <= 0 {
				sh.OutputWeight = store.DefaultQuotaOutputWeight
			}
			if sh.ID == "" {
				sh.ID = "sh-" + uuid.NewString()[:8]
			}
			if sh.Enabled {
				if cerr := validateCostQuotaAgainstProvider(prov, sh.QuotaMode); cerr != nil {
					return nil, nil, cerr
				}
			}
			normShares = append(normShares, sh)
		}
	}

	if repo := s.activeRepo(); repo != nil {
		if err := repo.ReplaceProviderSharingTx(ctx, pid, normPool, replaceShares, normShares); err != nil {
			return nil, nil, err
		}
		if normPool == nil {
			normPool, _ = s.GetQuotaPool(ctx, pid)
		}
		if !replaceShares {
			normShares, _ = s.ListProviderShares(ctx, pid)
		}
		return normPool, normShares, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn().Format(time.RFC3339)
	oldPools := s.pools[pid]
	hadPool := false
	if _, ok := s.pools[pid]; ok {
		hadPool = true
	}
	oldShares := s.shares[pid]
	if normPool != nil {
		if hadPool && oldPools.CreatedAt != "" {
			normPool.CreatedAt = oldPools.CreatedAt
		} else {
			normPool.CreatedAt = now
		}
		normPool.UpdatedAt = now
		s.pools[pid] = *normPool
	}
	if replaceShares {
		nextMap := make(map[string]store.AgentProviderShareRecord, len(normShares))
		for i := range normShares {
			sh := normShares[i]
			if old, ok := oldShares[sh.TargetUserID]; ok {
				sh.ID = old.ID
				sh.CreatedAt = old.CreatedAt
			} else {
				sh.CreatedAt = now
			}
			sh.UpdatedAt = now
			normShares[i] = sh
			nextMap[sh.TargetUserID] = sh
		}
		s.shares[pid] = nextMap
	}
	if err := s.saveStandaloneLocked(); err != nil {
		if hadPool {
			s.pools[pid] = oldPools
		} else {
			delete(s.pools, pid)
		}
		if oldShares != nil {
			s.shares[pid] = oldShares
		} else {
			delete(s.shares, pid)
		}
		return nil, nil, err
	}
	if normPool == nil {
		if p, ok := s.pools[pid]; ok {
			cp := p
			normPool = &cp
		}
	}
	if !replaceShares {
		m := s.shares[pid]
		normShares = make([]store.AgentProviderShareRecord, 0, len(m))
		for _, rec := range m {
			normShares = append(normShares, rec)
		}
		sort.Slice(normShares, func(i, j int) bool { return normShares[i].TargetUserID < normShares[j].TargetUserID })
	}
	return normPool, normShares, nil
}

// GetEffectiveShareForUser 按用户优先级查找共享配额规则（精确 user_id 优先于 "*" 通配）
func (s *AgentQuotaService) GetEffectiveShareForUser(ctx context.Context, providerID, userID string) (*store.AgentProviderShareRecord, error) {
	pid := strings.TrimSpace(providerID)
	uid := strings.TrimSpace(userID)
	if pid == "" || uid == "" {
		return nil, nil
	}
	if repo := s.activeRepo(); repo != nil {
		if rec, err := repo.GetProviderShare(ctx, pid, uid); err == nil && rec != nil {
			return rec, nil
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if rec, err := repo.GetProviderShare(ctx, pid, "*"); err == nil && rec != nil {
			return rec, nil
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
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
	if rec, ok := m["*"]; ok {
		cp := rec
		return &cp, nil
	}
	return nil, nil
}

// GetOwnerShareAnalytics 返回供应商归属者视角的总池与分用户用量明细
func (s *AgentQuotaService) GetOwnerShareAnalytics(ctx context.Context, providerID string, since *time.Time) (*ProviderShareAnalytics, error) {
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		return nil, fmt.Errorf("%w: provider_id is required", store.ErrValidation)
	}
	var prov *AgentProvider
	if s.providers != nil {
		prov, _ = s.providers.Get(pid)
	}
	scope, shareMode := normalizeProviderScopeAndMode(prov)
	pool, err := s.GetQuotaPool(ctx, pid)
	if err != nil {
		return nil, err
	}
	now := s.nowFn()
	if since == nil && pool != nil && pool.Enabled {
		since = QuotaPeriodStart(pool.Period, now)
	}
	var poolUsed, poolLimit float64
	poolPeriod := ""
	if pool != nil && pool.Enabled {
		poolPeriod = pool.Period
		poolLimit = pool.QuotaLimit
		if pAgg, perr := s.sumPoolUsage(ctx, pid, prov, QuotaPeriodStart(pool.Period, now)); perr == nil && pAgg != nil {
			poolUsed = metricValueFromAgg(pAgg, pool.QuotaMode, pool.Currency)
		}
	}
	shares, err := s.ListProviderShares(ctx, pid)
	if err != nil {
		return nil, err
	}
	shareByUser := make(map[string]store.AgentProviderShareRecord, len(shares))
	var wildcardShare *store.AgentProviderShareRecord
	if shareMode != AgentProviderShareModePrivate {
		for i := range shares {
			if shares[i].TargetUserID == "*" {
				if shareMode != AgentProviderShareModeSpecificUsers {
					cp := shares[i]
					wildcardShare = &cp
				}
			} else {
				shareByUser[shares[i].TargetUserID] = shares[i]
			}
		}
	}

	var byCaller []store.AgentUsageAggregate
	if repo := s.activeRepo(); repo != nil {
		byCaller, err = repo.AggregateUsageByCaller(ctx, pid, since)
		if err != nil {
			return nil, err
		}
	} else {
		s.mu.Lock()
		grouped := make(map[string]*store.AgentUsageAggregate)
		turnSets := make(map[string]map[string]struct{})
		for _, r := range s.ledger {
			if r.ProviderID != pid {
				continue
			}
			if since != nil && !since.IsZero() && r.CreatedAt.Before(*since) {
				continue
			}
			agg := grouped[r.CallerUserID]
			if agg == nil {
				agg = &store.AgentUsageAggregate{CallerUserID: r.CallerUserID, CostCurrency: r.CostCurrency}
				grouped[r.CallerUserID] = agg
				turnSets[r.CallerUserID] = make(map[string]struct{})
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
			turnSets[r.CallerUserID][tKey] = struct{}{}
		}
		for uid, agg := range grouped {
			agg.TurnCount = int64(len(turnSets[uid]))
			byCaller = append(byCaller, *agg)
		}
		s.mu.Unlock()
	}

	aggMap := make(map[string]store.AgentUsageAggregate, len(byCaller))
	var total store.AgentUsageAggregate
	seenUsers := make(map[string]struct{}, len(byCaller)+len(shareByUser))
	for _, a := range byCaller {
		aggMap[a.CallerUserID] = a
		seenUsers[a.CallerUserID] = struct{}{}
		total.InputTokens += a.InputTokens
		total.CacheReadTokens += a.CacheReadTokens
		total.CacheWriteTokens += a.CacheWriteTokens
		total.OutputTokens += a.OutputTokens
		total.WeightedTokens += a.WeightedTokens
		total.CostAmount += a.CostAmount
		total.CostCNY += a.CostCNY
		total.CostUSD += a.CostUSD
		total.StepCount += a.StepCount
		total.TurnCount += a.TurnCount
		if total.CostCurrency == "" && a.CostCurrency != "" {
			total.CostCurrency = a.CostCurrency
		}
	}
	for uid := range shareByUser {
		seenUsers[uid] = struct{}{}
	}

	targetCurrency := store.AgentQuotaCurrencyCNY
	if pool != nil && strings.TrimSpace(pool.Currency) != "" {
		targetCurrency = strings.ToUpper(strings.TrimSpace(pool.Currency))
	} else if total.CostCurrency != "" {
		targetCurrency = strings.ToUpper(strings.TrimSpace(total.CostCurrency))
	}
	if total.CostCNY > 0 || total.CostUSD > 0 {
		total.CostAmount = metricValueFromAgg(&total, store.AgentQuotaModeCost, targetCurrency)
		total.CostCurrency = targetCurrency
	}
	users := make([]UserShareUsageBreakdown, 0, len(seenUsers))
	for uid := range seenUsers {
		agg := aggMap[uid]
		userCostCur := agg.CostCurrency
		if userCostCur == "" {
			userCostCur = targetCurrency
		}
		userCostAmt := agg.CostAmount
		if agg.CostCNY > 0 || agg.CostUSD > 0 {
			userCostCur = targetCurrency
			userCostAmt = metricValueFromAgg(&agg, store.AgentQuotaModeCost, targetCurrency)
		}
		row := UserShareUsageBreakdown{
			UserID:           uid,
			UserName:         ResolveOwnerDisplayName(uid),
			QuotaMode:        store.AgentQuotaModeUnlimited,
			Period:           store.AgentQuotaPeriodTotal,
			Enabled:          true,
			InputTokens:      agg.InputTokens,
			CacheReadTokens:  agg.CacheReadTokens,
			CacheWriteTokens: agg.CacheWriteTokens,
			OutputTokens:     agg.OutputTokens,
			WeightedTokens:   agg.WeightedTokens,
			CostAmount:       userCostAmt,
			CostCurrency:     userCostCur,
			StepCount:        agg.StepCount,
			TurnCount:        agg.TurnCount,
		}
		if row.CostCurrency == "" {
			row.CostCurrency = store.AgentQuotaCurrencyCNY
		}
		isPersonalOwner := scope == AgentProviderOwnerScopePersonal && prov != nil && prov.OwnerUserID != "" && uid == prov.OwnerUserID
		isSystemCaller := strings.HasPrefix(uid, "system:")
		var effSharePtr *store.AgentProviderShareRecord
		if !isPersonalOwner && !isSystemCaller {
			effShare, hasShare := shareByUser[uid]
			if !hasShare && wildcardShare != nil {
				effShare = *wildcardShare
				hasShare = true
			}
			if hasShare {
				cp := effShare
				effSharePtr = &cp
				row.QuotaMode = effShare.QuotaMode
				row.Currency = effShare.Currency
				row.Period = effShare.Period
				row.QuotaLimit = effShare.QuotaLimit
				row.Enabled = effShare.Enabled
				row.Used = metricValueFromAgg(&agg, effShare.QuotaMode, effShare.Currency)
				if effShare.QuotaLimit > 0 {
					row.Remaining = math.Max(0, effShare.QuotaLimit-row.Used)
				}
			}
		}
		if st, qerr := s.getUserQuotaStatusResolved(ctx, pid, prov, uid, effSharePtr, ""); qerr == nil {
			row.QuotaStatus = st
		}
		users = append(users, row)
	}
	sort.Slice(users, func(i, j int) bool {
		if users[i].CostAmount != users[j].CostAmount {
			return users[i].CostAmount > users[j].CostAmount
		}
		return users[i].UserID < users[j].UserID
	})

	return &ProviderShareAnalytics{
		ProviderID: pid,
		Pool:       pool,
		PoolUsed:   poolUsed,
		PoolLimit:  poolLimit,
		PoolPeriod: poolPeriod,
		Total:      total,
		Users:      users,
	}, nil
}
