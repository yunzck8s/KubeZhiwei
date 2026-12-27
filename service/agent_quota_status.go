package service

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// GetUserQuotaStatus 查询用户在指定供应商下的实时可用额度状态
func (s *AgentQuotaService) GetUserQuotaStatus(ctx context.Context, providerID, userID string) (*UserQuotaStatus, error) {
	return s.GetUserQuotaStatusExcludingTurn(ctx, providerID, userID, "")
}

// GetUserQuotaStatusExcludingTurn 查询用户在指定供应商下的实时可用额度状态（可选剔除当前回合自身的预占，供步前校验防自阻塞）
func (s *AgentQuotaService) GetUserQuotaStatusExcludingTurn(ctx context.Context, providerID, userID, excludeTurnID string) (*UserQuotaStatus, error) {
	pid := strings.TrimSpace(providerID)
	uid := strings.TrimSpace(userID)
	if pid == "" {
		return nil, fmt.Errorf("%w: provider_id is required", store.ErrValidation)
	}
	var prov *AgentProvider
	if s.providers != nil {
		var err error
		prov, err = s.providers.Get(pid)
		if err != nil {
			return nil, err
		}
	}
	var share *store.AgentProviderShareRecord
	if prov != nil {
		_, shareMode := normalizeProviderScopeAndMode(prov)
		var serr error
		share, serr = s.GetEffectiveShareForMode(ctx, pid, shareMode, uid)
		if serr != nil {
			return nil, serr
		}
	} else {
		var serr error
		share, serr = s.GetEffectiveShareForUser(ctx, pid, uid)
		if serr != nil {
			return nil, serr
		}
	}
	return s.getUserQuotaStatusResolved(ctx, pid, prov, uid, share, excludeTurnID)
}

func (s *AgentQuotaService) getUserQuotaStatusResolved(ctx context.Context, providerID string, prov *AgentProvider, uid string, share *store.AgentProviderShareRecord, excludeTurnID string) (*UserQuotaStatus, error) {
	pid := strings.TrimSpace(providerID)
	if pid == "" && prov != nil {
		pid = strings.TrimSpace(prov.ID)
	}
	actor := NewProviderAccessActor(uid)
	dec := ProviderAccessDecision{Allowed: true, Share: share}
	if prov != nil {
		var aerr error
		dec, aerr = EvaluateProviderAccess(ctx, s, prov, actor, "")
		if aerr != nil {
			return nil, aerr
		}
		if !dec.Allowed {
			return &UserQuotaStatus{Allowed: false, Reason: dec.Reason, QuotaMode: store.AgentQuotaModeUnlimited}, nil
		}
		if share == nil {
			share = dec.Share
		}
	}
	if dec.ExemptPool && dec.ExemptShare {
		return &UserQuotaStatus{
			Allowed:     true,
			PoolAllowed: true,
			UserAllowed: true,
			QuotaMode:   store.AgentQuotaModeUnlimited,
			Period:      store.AgentQuotaPeriodTotal,
			Unlimited:   true,
		}, nil
	}

	pool, err := s.GetQuotaPool(ctx, pid)
	if err != nil {
		return nil, err
	}

	now := s.nowFn()
	poolRes, userRes := s.currentReserveAmounts(ctx, pid, uid)
	if strings.TrimSpace(excludeTurnID) != "" {
		ownPoolRes, ownUserRes := s.getTurnReservationAmounts(ctx, pid, excludeTurnID)
		poolRes = math.Max(0, poolRes-ownPoolRes)
		userRes = math.Max(0, userRes-ownUserRes)
	}

	poolExhausted := false
	var poolStatus *UserQuotaStatus
	if !dec.ExemptPool && pool != nil && pool.Enabled && pool.QuotaMode != store.AgentQuotaModeUnlimited && pool.QuotaLimit > 0 {
		agg, uerr := s.sumPoolUsage(ctx, pid, prov, QuotaPeriodStart(pool.Period, now))
		if uerr != nil {
			return nil, uerr
		}
		used := metricValueFromAgg(agg, pool.QuotaMode, pool.Currency)
		rem := math.Max(0, pool.QuotaLimit-used-poolRes)
		pct := math.Min(100, ((used+poolRes)/pool.QuotaLimit)*100)
		poolExhausted = rem <= 1e-9
		poolStatus = &UserQuotaStatus{
			Allowed:       !poolExhausted,
			PoolAllowed:   !poolExhausted,
			UserAllowed:   true,
			QuotaMode:     pool.QuotaMode,
			Currency:      pool.Currency,
			Period:        pool.Period,
			OutputWeight:  pool.OutputWeight,
			Limit:         pool.QuotaLimit,
			Used:          used,
			Reserved:      poolRes,
			Remaining:     rem,
			PercentUsed:   pct,
			ResetAt:       QuotaPeriodResetAt(pool.Period, now),
			PoolExhausted: poolExhausted,
			PoolQuotaMode: pool.QuotaMode,
			PoolLimit:     pool.QuotaLimit,
			PoolUsed:      used,
		}
		if poolExhausted {
			poolStatus.Reason = "pool_quota_exceeded"
		}
	}

	if !dec.ExemptShare && share != nil && share.Enabled && share.QuotaMode != store.AgentQuotaModeUnlimited && share.QuotaLimit > 0 {
		agg, uerr := s.sumUsage(ctx, pid, uid, QuotaPeriodStart(share.Period, now))
		if uerr != nil {
			return nil, uerr
		}
		used := metricValueFromAgg(agg, share.QuotaMode, share.Currency)
		rem := math.Max(0, share.QuotaLimit-used-userRes)
		pct := math.Min(100, ((used+userRes)/share.QuotaLimit)*100)
		userExhausted := rem <= 1e-9
		st := &UserQuotaStatus{
			Allowed:       !userExhausted && !poolExhausted,
			PoolAllowed:   !poolExhausted,
			UserAllowed:   !userExhausted,
			QuotaMode:     share.QuotaMode,
			Currency:      share.Currency,
			Period:        share.Period,
			OutputWeight:  share.OutputWeight,
			Limit:         share.QuotaLimit,
			Used:          used,
			Reserved:      userRes,
			Remaining:     rem,
			PercentUsed:   pct,
			ResetAt:       QuotaPeriodResetAt(share.Period, now),
			PoolExhausted: poolExhausted,
		}
		if poolStatus != nil {
			st.PoolQuotaMode = poolStatus.PoolQuotaMode
			st.PoolLimit = poolStatus.PoolLimit
			st.PoolUsed = poolStatus.PoolUsed
		}
		if userExhausted {
			st.Reason = "user_quota_exceeded"
		} else if poolExhausted {
			st.Reason = "pool_quota_exceeded"
		}
		return st, nil
	}

	if poolStatus != nil {
		return poolStatus, nil
	}
	return &UserQuotaStatus{
		Allowed:     true,
		PoolAllowed: true,
		UserAllowed: true,
		QuotaMode:   store.AgentQuotaModeUnlimited,
		Period:      store.AgentQuotaPeriodTotal,
		Unlimited:   true,
	}, nil
}
