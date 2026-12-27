package store

import (
	"context"
	"strings"
)

// AgentTurnCost 只暴露同一会话下的回合汇总，不暴露账本 ID 或供应商信息。
type AgentTurnCost struct {
	TurnID      string  `json:"turn_id"`
	CostVersion int     `json:"cost_version"`
	TotalUSD    float64 `json:"total_cost_usd"`
	Incomplete  bool    `json:"cost_incomplete"`
	Status      string  `json:"cost_status"`
	Unpriced    bool    `json:"-"`
	WriteFailed bool    `json:"-"`
	// DurationMs 来自 sidecar done 事件，未记录时省略。
	DurationMs int64 `json:"duration_ms,omitempty"`
	// UsageBreakdown 按主/子代理拆分步数、Token 与原币种金额，与直播 step_usage 累计口径一致。
	UsageBreakdown *TurnUsageBreakdown `json:"usage_breakdown,omitempty"`
}

// TurnRoleUsage 与前端 RoleUsageMetrics 同形；金额按账本原币种累计，不折算。
type TurnRoleUsage struct {
	Steps            int                `json:"steps"`
	PricedSteps      int                `json:"priced_steps"`
	FreeSteps        int                `json:"free_steps"`
	UnpricedSteps    int                `json:"unpriced_steps"`
	InputTokens      int64              `json:"input_tokens"`
	OutputTokens     int64              `json:"output_tokens"`
	CacheReadTokens  int64              `json:"cache_read_tokens"`
	CacheWriteTokens int64              `json:"cache_write_tokens"`
	CostsByCurrency  map[string]float64 `json:"costs_by_currency"`
}

// TurnUsageBreakdown 回合内主代理与子代理的步级用量。
type TurnUsageBreakdown struct {
	Main     TurnRoleUsage `json:"main"`
	Subagent TurnRoleUsage `json:"subagent"`
}

// TurnUsageSteps 一组账本步（同角色、同币种、同定价状态）的合计。
type TurnUsageSteps struct {
	RoleKind         string
	Currency         string
	Priced           bool
	Amount           float64
	Steps            int
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// Add 按直播 accumulateRoleUsage 的规则累计：未定价记 unpriced，金额为 0 记 free，其余按原币种记金额。
func (b *TurnUsageBreakdown) Add(s TurnUsageSteps) {
	role := &b.Main
	if s.RoleKind == "subagent" {
		role = &b.Subagent
	}
	steps := max(s.Steps, 1)
	role.Steps += steps
	role.InputTokens += s.InputTokens
	role.OutputTokens += s.OutputTokens
	role.CacheReadTokens += s.CacheReadTokens
	role.CacheWriteTokens += s.CacheWriteTokens
	switch {
	case !s.Priced:
		role.UnpricedSteps += steps
	case s.Amount == 0:
		role.FreeSteps += steps
	default:
		role.PricedSteps += steps
		currency := strings.ToUpper(strings.TrimSpace(s.Currency))
		if currency == "" {
			currency = AgentQuotaCurrencyUSD
		}
		if role.CostsByCurrency == nil {
			role.CostsByCurrency = make(map[string]float64)
		}
		role.CostsByCurrency[currency] += s.Amount
	}
}

// NormalizeEmptyCosts 让 JSON 里的 costs_by_currency 恒为对象。
func (b *TurnUsageBreakdown) NormalizeEmptyCosts() {
	for _, role := range []*TurnRoleUsage{&b.Main, &b.Subagent} {
		if role.CostsByCurrency == nil {
			role.CostsByCurrency = map[string]float64{}
		}
	}
}

const MaxSessionTurnCosts = 256

// MarkPendingTurnCost 仅在终态尚有在途账本或写入失败时记录缺口。旧状态不能覆盖新的失败。
func (r *PostgresAgentQuotaRepo) MarkPendingTurnCost(ctx context.Context, sid, tid string, expected int, failed bool) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO agent_turn_cost_states (session_id, turn_id, expected_steps, write_failed)
		 VALUES ($1,$2,$3,$4)
		 ON CONFLICT (session_id, turn_id) DO UPDATE SET
		   expected_steps=GREATEST(agent_turn_cost_states.expected_steps, EXCLUDED.expected_steps),
		   write_failed=agent_turn_cost_states.write_failed OR EXCLUDED.write_failed`,
		sid, tid, expected, failed)
	if err != nil {
		return wrapDBError(err)
	}
	return nil
}

// RecordTurnDuration 记录回合耗时；同一回合重复写入以最后一次为准。
func (r *PostgresAgentQuotaRepo) RecordTurnDuration(ctx context.Context, sid, tid string, durationMs int64) error {
	if strings.TrimSpace(sid) == "" || strings.TrimSpace(tid) == "" || durationMs <= 0 {
		return ErrValidation
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO agent_turn_durations (session_id, turn_id, duration_ms) VALUES ($1,$2,$3)
		 ON CONFLICT (session_id, turn_id) DO UPDATE SET duration_ms=EXCLUDED.duration_ms`,
		sid, tid, durationMs)
	if err != nil {
		return wrapDBError(err)
	}
	return nil
}

// ListSessionTurnCosts 从账本回读已录步数及费用，后台补账和页面刷新不依赖原始 SSE 连接。
func (r *PostgresAgentQuotaRepo) ListSessionTurnCosts(ctx context.Context, sid string) ([]AgentTurnCost, error) {
	if strings.TrimSpace(sid) == "" {
		return nil, ErrValidation
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`WITH totals AS (
		   SELECT turn_id, COUNT(*) AS steps, MAX(created_at) AS updated_at,
		          SUM(CASE WHEN cost_currency='USD' THEN cost_amount ELSE cost_amount/$2 END) AS usd,
		          BOOL_OR(NOT COALESCE(priced, cost_amount > 0)) AS unpriced
		   FROM agent_usage_ledger WHERE session_id=$1 AND turn_id <> '' GROUP BY turn_id
		 ), states AS (
		   SELECT * FROM agent_turn_cost_states WHERE session_id=$1
		 )
		 SELECT turn_id, COALESCE(steps,0), COALESCE(usd,0), COALESCE(unpriced,false),
		        COALESCE(write_failed,false),
		        COALESCE(steps,0) < COALESCE(expected_steps,0) OR EXISTS(
		           SELECT 1 FROM agent_usage_pending_reconciliations p
		           WHERE p.turn_id=COALESCE(t.turn_id,s.turn_id) AND p.status='pending'
		             AND (p.target_kind <> 'session' OR p.target_id=$1))
		 FROM totals t FULL JOIN states s USING (turn_id)
		 ORDER BY GREATEST(updated_at,created_at) DESC, turn_id LIMIT $3`,
		sid, agentUsageFXRateUSDTOCNY, MaxSessionTurnCosts)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()
	var result []AgentTurnCost
	for rows.Next() {
		var cost AgentTurnCost
		if err := rows.Scan(&cost.TurnID, &cost.CostVersion, &cost.TotalUSD, &cost.Unpriced, &cost.WriteFailed, &cost.Incomplete); err != nil {
			return nil, wrapDBError(err)
		}
		result = append(result, cost)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDBError(err)
	}
	if len(result) == 0 {
		return result, nil
	}
	if err := r.attachTurnUsageAndDurations(qCtx, sid, result); err != nil {
		return nil, err
	}
	return result, nil
}

// attachTurnUsageAndDurations 为已返回的回合补上分角色用量与耗时。
func (r *PostgresAgentQuotaRepo) attachTurnUsageAndDurations(ctx context.Context, sid string, costs []AgentTurnCost) error {
	turnIDs := make([]string, 0, len(costs))
	byID := make(map[string]*AgentTurnCost, len(costs))
	for i := range costs {
		turnIDs = append(turnIDs, costs[i].TurnID)
		byID[costs[i].TurnID] = &costs[i]
	}
	usage, err := r.pg.DB().QueryContext(ctx,
		`SELECT turn_id, CASE WHEN role_kind='subagent' THEN 'subagent' ELSE 'main' END, cost_currency,
		        COALESCE(priced, cost_amount > 0), SUM(cost_amount), SUM(GREATEST(step_count,1)),
		        SUM(input_tokens), SUM(output_tokens), SUM(cache_read_tokens), SUM(cache_write_tokens)
		 FROM agent_usage_ledger WHERE session_id=$1 AND turn_id = ANY($2::text[])
		 GROUP BY 1, 2, 3, 4, cost_amount = 0`,
		sid, turnIDs)
	if err != nil {
		return wrapDBError(err)
	}
	defer usage.Close()
	for usage.Next() {
		var tid string
		var s TurnUsageSteps
		if err := usage.Scan(&tid, &s.RoleKind, &s.Currency, &s.Priced, &s.Amount, &s.Steps,
			&s.InputTokens, &s.OutputTokens, &s.CacheReadTokens, &s.CacheWriteTokens); err != nil {
			return wrapDBError(err)
		}
		if c := byID[tid]; c != nil {
			if c.UsageBreakdown == nil {
				c.UsageBreakdown = &TurnUsageBreakdown{}
			}
			c.UsageBreakdown.Add(s)
		}
	}
	if err := usage.Err(); err != nil {
		return wrapDBError(err)
	}
	durations, err := r.pg.DB().QueryContext(ctx,
		`SELECT turn_id, duration_ms FROM agent_turn_durations WHERE session_id=$1 AND turn_id = ANY($2::text[])`,
		sid, turnIDs)
	if err != nil {
		return wrapDBError(err)
	}
	defer durations.Close()
	for durations.Next() {
		var tid string
		var ms int64
		if err := durations.Scan(&tid, &ms); err != nil {
			return wrapDBError(err)
		}
		if c := byID[tid]; c != nil {
			c.DurationMs = ms
		}
	}
	if err := durations.Err(); err != nil {
		return wrapDBError(err)
	}
	for i := range costs {
		if costs[i].UsageBreakdown != nil {
			costs[i].UsageBreakdown.NormalizeEmptyCosts()
		}
	}
	return nil
}
