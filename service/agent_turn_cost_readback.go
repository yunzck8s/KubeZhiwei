package service

import (
	"context"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

type pendingTurnCost struct {
	ExpectedSteps int  `json:"expected_steps"`
	WriteFailed   bool `json:"write_failed"`
}

type turnCostRepository interface {
	MarkPendingTurnCost(context.Context, string, string, int, bool) error
	ListSessionTurnCosts(context.Context, string) ([]store.AgentTurnCost, error)
}

type turnDurationRepository interface {
	RecordTurnDuration(context.Context, string, string, int64) error
}

// RecordTurnDuration 持久化 sidecar done 事件的回合耗时，刷新后的消息页脚据此显示与直播相同的耗时。
func (s *AgentQuotaService) RecordTurnDuration(sid, tid string, durationMs int64) {
	if s == nil || sid == "" || tid == "" || durationMs <= 0 {
		return
	}
	if repo := s.activeRepo(); repo != nil {
		if durations, ok := repo.(turnDurationRepository); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := durations.RecordTurnDuration(ctx, sid, tid, durationMs); err != nil {
				logger.Warn("记录回合耗时失败: " + err.Error())
			}
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.durations == nil {
		s.durations = make(map[string]map[string]int64)
	}
	if s.durations[sid] == nil {
		s.durations[sid] = make(map[string]int64)
	}
	s.durations[sid][tid] = durationMs
	if err := s.saveStandaloneLocked(); err != nil {
		logger.Warn("保存回合耗时失败: " + err.Error())
	}
}

func (s *AgentQuotaService) trackMissingCost(sid, tid string) func(int, bool) {
	if s == nil || sid == "" || tid == "" {
		return nil
	}
	return func(expected int, failed bool) {
		if repo := s.activeRepo(); repo != nil {
			if costs, ok := repo.(turnCostRepository); ok {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := costs.MarkPendingTurnCost(ctx, sid, tid, expected, failed); err != nil {
					logger.Warn("记录回合待结算状态失败: " + err.Error())
				}
			}
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.pendingCosts == nil {
			s.pendingCosts = make(map[string]map[string]pendingTurnCost)
		}
		if s.pendingCosts[sid] == nil {
			s.pendingCosts[sid] = make(map[string]pendingTurnCost)
		}
		prev := s.pendingCosts[sid][tid]
		s.pendingCosts[sid][tid] = pendingTurnCost{
			ExpectedSteps: max(expected, prev.ExpectedSteps),
			WriteFailed:   failed || prev.WriteFailed,
		}
		if err := s.saveStandaloneLocked(); err != nil {
			logger.Warn("保存回合待结算状态失败: " + err.Error())
		}
	}
}

// SessionTurnCosts 仅供通过会话访问校验的详情处理器调用。
func (s *AgentQuotaService) SessionTurnCosts(ctx context.Context, sid string) ([]store.AgentTurnCost, error) {
	if s == nil || strings.TrimSpace(sid) == "" {
		return nil, nil
	}
	var costs []store.AgentTurnCost
	if repo := s.activeRepo(); repo != nil {
		reader, ok := repo.(turnCostRepository)
		if !ok {
			return nil, nil
		}
		var err error
		costs, err = reader.ListSessionTurnCosts(ctx, sid)
		if err != nil {
			return nil, err
		}
	} else {
		costs = s.standaloneTurnCosts(sid)
	}
	for i := range costs {
		c := &costs[i]
		c.Incomplete = c.Incomplete || c.WriteFailed
		switch {
		case c.WriteFailed:
			c.Status = TurnCostStatusWriteFailed
		case c.Incomplete:
			c.Status = TurnCostStatusIncomplete
		case c.Unpriced:
			c.Status = TurnCostStatusUnpriced
		case c.TotalUSD > 0:
			c.Status = TurnCostStatusPriced
		default:
			c.Status = TurnCostStatusFree
		}
	}
	return costs, nil
}

func (s *AgentQuotaService) standaloneTurnCosts(sid string) []store.AgentTurnCost {
	s.mu.Lock()
	defer s.mu.Unlock()
	byID := make(map[string]int)
	var costs []store.AgentTurnCost
	get := func(tid string) *store.AgentTurnCost {
		if idx, ok := byID[tid]; ok {
			return &costs[idx]
		}
		if len(costs) >= store.MaxSessionTurnCosts {
			return nil
		}
		byID[tid] = len(costs)
		costs = append(costs, store.AgentTurnCost{TurnID: tid})
		return &costs[len(costs)-1]
	}
	for i := len(s.ledger) - 1; i >= 0; i-- {
		rec := &s.ledger[i]
		if rec.SessionID != sid || rec.TurnID == "" {
			continue
		}
		if c := get(rec.TurnID); c != nil {
			c.CostVersion++
			c.TotalUSD += ConvertCurrency(rec.CostAmount, rec.CostCurrency, store.AgentQuotaCurrencyUSD)
			priced := rec.Priced != nil && *rec.Priced || rec.Priced == nil && rec.CostAmount > 0
			if !priced {
				c.Unpriced = true
			}
			if c.UsageBreakdown == nil {
				c.UsageBreakdown = &store.TurnUsageBreakdown{}
			}
			c.UsageBreakdown.Add(store.TurnUsageSteps{
				RoleKind: rec.RoleKind, Currency: rec.CostCurrency, Priced: priced, Amount: rec.CostAmount,
				Steps: rec.StepCount, InputTokens: rec.InputTokens, OutputTokens: rec.OutputTokens,
				CacheReadTokens: rec.CacheReadTokens, CacheWriteTokens: rec.CacheWriteTokens,
			})
		}
	}
	for tid, p := range s.pendingCosts[sid] {
		if c := get(tid); c != nil {
			c.Incomplete = c.CostVersion < p.ExpectedSteps
			c.WriteFailed = p.WriteFailed
		}
	}
	for i := range costs {
		costs[i].DurationMs = s.durations[sid][costs[i].TurnID]
		if costs[i].UsageBreakdown != nil {
			costs[i].UsageBreakdown.NormalizeEmptyCosts()
		}
	}
	return costs
}
