package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// InspectionSLAStatusBreakdown 巡检快照与 get_slo_status 使用的网关错误状态码拆分汇总。
type InspectionSLAStatusBreakdown struct {
	Available        bool    `json:"available"`
	Err5xxCount      uint64  `json:"err_5xx_count"`
	Err404Count      uint64  `json:"err_404_count"`
	Err499Count      uint64  `json:"err_499_count"`
	ErrOther4xxCount uint64  `json:"err_other_4xx_count"`
	Err5xxRatePct    float64 `json:"err_5xx_rate_pct"`
	Err404RatePct    float64 `json:"err_404_rate_pct"`
	Err499RatePct    float64 `json:"err_499_rate_pct"`
	ErrOther4xxPct   float64 `json:"err_other_4xx_rate_pct"`
}

// TotalErrors 返回状态码拆分中的异常请求总数。
func (b *InspectionSLAStatusBreakdown) TotalErrors() uint64 {
	if b == nil {
		return 0
	}
	return b.Err5xxCount + b.Err404Count + b.Err499Count + b.ErrOther4xxCount
}

// FillRates 按窗口总请求数计算各类状态码占总请求数的百分比。
func (b *InspectionSLAStatusBreakdown) FillRates(totalRequests uint64) {
	if b == nil || totalRequests == 0 {
		return
	}
	denom := float64(totalRequests)
	b.Err5xxRatePct = sanitizeFloat(float64(b.Err5xxCount) * 100.0 / denom)
	b.Err404RatePct = sanitizeFloat(float64(b.Err404Count) * 100.0 / denom)
	b.Err499RatePct = sanitizeFloat(float64(b.Err499Count) * 100.0 / denom)
	b.ErrOther4xxPct = sanitizeFloat(float64(b.ErrOther4xxCount) * 100.0 / denom)
}

// InspectionSLA5xxPath 服务端 5xx 错误数排行条目。
type InspectionSLA5xxPath struct {
	Path           string `json:"path"`
	Err5xxCount    uint64 `json:"err_5xx_count"`
	DominantStatus int    `json:"dominant_status"`
}

// InspectionSLAPathStatusInfo 单个接口路径下的错误状态码分布与主导状态码。
type InspectionSLAPathStatusInfo struct {
	Err5xxCount      uint64 `json:"err_5xx_count"`
	Err404Count      uint64 `json:"err_404_count"`
	Err499Count      uint64 `json:"err_499_count"`
	ErrOther4xxCount uint64 `json:"err_other_4xx_count"`
	DominantStatus   int    `json:"dominant_status"`
}

// InspectionSLAErrorSummary 巡检专用网关错误状态码拆分、Top 5xx 路径及热点错误路径状态映射。
type InspectionSLAErrorSummary struct {
	Breakdown    InspectionSLAStatusBreakdown          `json:"breakdown"`
	Top5xxPaths  []InspectionSLA5xxPath                `json:"top_5xx_paths"`
	PathStatuses map[string]InspectionSLAPathStatusInfo `json:"path_statuses"`
}

// agentInterfaceSLOView 供 get_slo_status 使用的精简接口 SLO 视图（移除误导性 err_5xx_rate 别名）。
type agentInterfaceSLOView struct {
	Domain                string  `json:"domain"`
	Path                  string  `json:"path"`
	Service               string  `json:"service,omitempty"`
	TotalRequests         uint64  `json:"total_requests"`
	Availability          float64 `json:"availability"`
	ErrorRate             float64 `json:"error_rate"`
	SLO                   float64 `json:"slo"`
	ErrorBudgetRemaining  float64 `json:"error_budget_remaining"`
	LatencyP95            float64 `json:"latency_p95"`
	LatencyP99            float64 `json:"latency_p99"`
	BurnRate              float64 `json:"burn_rate"`
	Breach                bool    `json:"breach"`
	BudgetTotalRequests   uint64  `json:"budget_total_requests"`
	BudgetAllowedErrors   uint64  `json:"budget_allowed_errors"`
	BudgetConsumedErrors  uint64  `json:"budget_consumed_errors"`
	BudgetRemainingErrors int64   `json:"budget_remaining_errors"`
}

// GetInspectionSLAErrorSummaryContext 查询观测窗内的 5xx/404/499/其他4xx 拆分、Top 5xx 接口及指定路径状态码注解。
func (c *ClickHouseService) GetInspectionSLAErrorSummaryContext(ctx context.Context, domain, window string, topErrorPaths []string) (*InspectionSLAErrorSummary, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, DefaultTimeout)
	defer cancel()

	settings := c.currentSLASettings()
	limitPaths := uniqueFirstNPaths(topErrorPaths, 5)
	start, end, ttl := slaTimeRangeCacheWindow(window, time.Now())
	keyParts := []string{
		domain,
		window,
		end.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
		slaPathsSignature(limitPaths),
	}
	return querySLACache(ctx, "inspect_err_summary_v1", keyParts, ttl, DefaultTimeout, func(qCtx context.Context) (*InspectionSLAErrorSummary, error) {
		return c.computeInspectionSLAErrorSummary(qCtx, domain, start, end, settings, limitPaths)
	})
}

func uniqueFirstNPaths(paths []string, limit int) []string {
	if len(paths) == 0 || limit <= 0 {
		return nil
	}
	seen := make(map[string]struct{}, minInt(len(paths), limit))
	out := make([]string, 0, minInt(len(paths), limit))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (c *ClickHouseService) computeInspectionSLAErrorSummary(
	ctx context.Context,
	domain string,
	start, end time.Time,
	settings MonitorSLASettings,
	limitPaths []string,
) (*InspectionSLAErrorSummary, error) {
	out := &InspectionSLAErrorSummary{
		Top5xxPaths:  []InspectionSLA5xxPath{},
		PathStatuses: make(map[string]InspectionSLAPathStatusInfo),
	}

	domClause, domArgs := c.buildDomainScopeSQL(domain)
	wsClause, wsArgs := settings.BuildExcludeSQL("path", true)

	// 1. 全入口/指定域名窗口状态码分布（排除 WebSocket 与 ignored_paths）
	q1 := `
		SELECT toInt32(status) AS st, toUInt64(count()) AS cnt
		FROM nginxlogs.nginx_access
		WHERE timestamp >= ? AND timestamp < ? AND status >= 400` + domClause + wsClause + `
		GROUP BY st ORDER BY cnt DESC, st ASC LIMIT 40`
	args1 := make([]interface{}, 0, 2+len(domArgs)+len(wsArgs))
	args1 = append(args1, start, end)
	args1 = append(args1, domArgs...)
	args1 = append(args1, wsArgs...)

	rows1, err := c.conn.Query(ctx, q1, args1...)
	if err != nil {
		return nil, fmt.Errorf("查询网关状态码拆分失败: %w", err)
	}
	for rows1.Next() {
		var st int32
		var cnt uint64
		if scanErr := rows1.Scan(&st, &cnt); scanErr != nil {
			_ = rows1.Close()
			return nil, fmt.Errorf("扫描网关状态码拆分失败: %w", scanErr)
		}
		switch {
		case st >= 500:
			out.Breakdown.Err5xxCount += cnt
		case st == 404:
			out.Breakdown.Err404Count += cnt
		case st == 499:
			out.Breakdown.Err499Count += cnt
		case st >= 400 && st < 500:
			out.Breakdown.ErrOther4xxCount += cnt
		}
	}
	if rErr := rows1.Err(); rErr != nil {
		_ = rows1.Close()
		return nil, fmt.Errorf("读取网关状态码拆分失败: %w", rErr)
	}
	out.Breakdown.Available = true
	_ = rows1.Close()

	// 2. Top 5xx 服务端异常接口（Go 侧复用 IsStaticOrNoisePath 与 IsPathExcluded 去噪）
	q2 := `
		SELECT path, toInt32(status) AS st, toUInt64(count()) AS cnt
		FROM nginxlogs.nginx_access
		WHERE timestamp >= ? AND timestamp < ? AND status >= 500 AND path != ''` + domClause + wsClause + `
		GROUP BY path, st ORDER BY cnt DESC, path ASC LIMIT 50`
	rows2, err := c.conn.Query(ctx, q2, args1...)
	if err != nil {
		return nil, fmt.Errorf("查询 Top 5xx 接口失败: %w", err)
	}
	type acc5xx struct {
		total       uint64
		domStatus   int
		domMaxCount uint64
	}
	by5xxPath := make(map[string]*acc5xx)
	for rows2.Next() {
		var p string
		var st int32
		var cnt uint64
		if scanErr := rows2.Scan(&p, &st, &cnt); scanErr != nil {
			_ = rows2.Close()
			return nil, fmt.Errorf("扫描 Top 5xx 接口失败: %w", scanErr)
		}
		if IsStaticOrNoisePath(p) || settings.IsPathExcluded(p) {
			continue
		}
		entry := by5xxPath[p]
		if entry == nil {
			entry = &acc5xx{}
			by5xxPath[p] = entry
		}
		entry.total += cnt
		if cnt > entry.domMaxCount || (cnt == entry.domMaxCount && (entry.domStatus == 0 || int(st) < entry.domStatus)) {
			entry.domMaxCount = cnt
			entry.domStatus = int(st)
		}
	}
	if rErr := rows2.Err(); rErr != nil {
		_ = rows2.Close()
		return nil, fmt.Errorf("读取 Top 5xx 接口失败: %w", rErr)
	}
	_ = rows2.Close()

	for p, entry := range by5xxPath {
		if entry.total == 0 {
			continue
		}
		out.Top5xxPaths = append(out.Top5xxPaths, InspectionSLA5xxPath{
			Path:           p,
			Err5xxCount:    entry.total,
			DominantStatus: entry.domStatus,
		})
	}
	sort.Slice(out.Top5xxPaths, func(i, j int) bool {
		if out.Top5xxPaths[i].Err5xxCount != out.Top5xxPaths[j].Err5xxCount {
			return out.Top5xxPaths[i].Err5xxCount > out.Top5xxPaths[j].Err5xxCount
		}
		return out.Top5xxPaths[i].Path < out.Top5xxPaths[j].Path
	})
	if len(out.Top5xxPaths) > 5 {
		out.Top5xxPaths = out.Top5xxPaths[:5]
	}

	// 3. 按需补充 top_error_paths 的细分状态码注解（仅查询前 5 个热点路径）
	if len(limitPaths) > 0 {
		q3 := `
			SELECT path, toInt32(status) AS st, toUInt64(count()) AS cnt
			FROM nginxlogs.nginx_access
			WHERE timestamp >= ? AND timestamp < ? AND status >= 400 AND path IN ?` + domClause + wsClause + `
			GROUP BY path, st ORDER BY cnt DESC, path ASC LIMIT 100`
		args3 := make([]interface{}, 0, 3+len(domArgs)+len(wsArgs))
		args3 = append(args3, start, end, limitPaths)
		args3 = append(args3, domArgs...)
		args3 = append(args3, wsArgs...)
		rows3, err := c.conn.Query(ctx, q3, args3...)
		if err != nil {
			return nil, fmt.Errorf("查询热点错误接口状态码分布失败: %w", err)
		}
		domTrack := make(map[string]struct {
			status int
			cnt    uint64
		}, len(limitPaths))
		for rows3.Next() {
			var p string
			var st int32
			var cnt uint64
			if scanErr := rows3.Scan(&p, &st, &cnt); scanErr != nil {
				_ = rows3.Close()
				return nil, fmt.Errorf("扫描热点错误接口状态码分布失败: %w", scanErr)
			}
			info := out.PathStatuses[p]
			switch {
			case st >= 500:
				info.Err5xxCount += cnt
			case st == 404:
				info.Err404Count += cnt
			case st == 499:
				info.Err499Count += cnt
			case st >= 400 && st < 500:
				info.ErrOther4xxCount += cnt
			}
			tr := domTrack[p]
			if cnt > tr.cnt || (cnt == tr.cnt && (tr.status == 0 || int(st) < tr.status)) {
				tr.cnt = cnt
				tr.status = int(st)
				domTrack[p] = tr
			}
			info.DominantStatus = tr.status
			out.PathStatuses[p] = info
		}
		if rErr := rows3.Err(); rErr != nil {
			_ = rows3.Close()
			return nil, fmt.Errorf("读取热点错误接口状态码分布失败: %w", rErr)
		}
		_ = rows3.Close()
	}

	return out, nil
}

// BuildInspectionSLAPolicy 生成巡检快照与 get_slo_status 共用的 SLA v2 策略摘要。
func BuildInspectionSLAPolicy(settings MonitorSLASettings) map[string]any {
	if settings.RuleSchemaVersion < 2 {
		settings.backfillV2Defaults()
	}
	return map[string]any{
		"known":                 true,
		"rule_schema_version":   settings.RuleSchemaVersion,
		"alert_enabled":         settings.AlertEnabled,
		"client_4xx_enabled":    settings.Client4xxEnabled,
		"client_4xx_ignore_404": settings.Client4xxIgnore404,
		"ignored_paths_count":   len(settings.IgnoredPaths),
	}
}

// ReadCachedSLAAlertEvalSummary 从 Valkey 共享缓存做只读读取最新 v2 SLA 告警评估摘要（毫秒级，绝不回源 ClickHouse）。
func ReadCachedSLAAlertEvalSummary(ctx context.Context, ch *ClickHouseService) map[string]any {
	if ch == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	settings := ch.currentSLASettings()
	if !settings.AlertEnabled {
		return nil
	}
	res, ok := QueryCacheReadRaw[cachedSLAAlertEvalEnvelope](ctx, store.RedisKeySLAAlertEvalSummary())
	if !ok || res.Data.DomainVer == "" || res.Data.Summary == nil {
		return nil
	}
	if res.Data.DomainVer != QueryCacheDomainVersion(ctx, slaQueryCacheDomain) ||
		res.Data.SettingsSig != slaAlertEvalSettingsSignature(settings) ||
		res.Data.AllowlistSig != ch.domainAllowlistSignature() {
		return nil
	}
	rulesOut := make([]map[string]any, 0, len(res.Data.Summary.Rules))
	for _, r := range res.Data.Summary.Rules {
		rulesOut = append(rulesOut, map[string]any{
			"rule_id":   r.RuleID,
			"enabled":   r.Enabled,
			"triggered": r.TriggeredCount,
		})
	}
	return map[string]any{
		"available":       true,
		"evaluated_at":    res.Data.Summary.EvaluatedAt,
		"total_triggered": res.Data.Summary.TotalTriggered,
		"rules":           rulesOut,
	}
}

// enrichInspectionSLASection 统一填充巡检快照中 SLA 节点的 5xx/404/499 细分指标、Top 5xx 接口与 v2 策略态势。
func enrichInspectionSLASection(
	ctx context.Context,
	ch *ClickHouseService,
	window string,
	ov *MonitorOverview,
	topErrPaths []map[string]any,
	sla map[string]any,
) {
	if ch == nil || sla == nil {
		return
	}
	sla["alert_policy"] = BuildInspectionSLAPolicy(ch.currentSLASettings())
	if eval := ReadCachedSLAAlertEvalSummary(ctx, ch); eval != nil {
		sla["v2_alert_eval"] = eval
	}

	errPathNames := make([]string, 0, len(topErrPaths))
	for _, it := range topErrPaths {
		if p, _ := it["path"].(string); p != "" {
			errPathNames = append(errPathNames, p)
		}
	}

	top5xx := make([]map[string]any, 0)
	var summary *InspectionSLAErrorSummary
	if s, err := ch.GetInspectionSLAErrorSummaryContext(ctx, "", window, errPathNames); err == nil && s != nil {
		summary = s
		for _, item := range s.Top5xxPaths {
			top5xx = append(top5xx, map[string]any{
				"path":            item.Path,
				"err_5xx_count":   item.Err5xxCount,
				"dominant_status": item.DominantStatus,
			})
		}
	}
	sla["top_5xx_paths"] = top5xx

	breakdownValid := summary != nil && summary.Breakdown.Available &&
		(summary.Breakdown.TotalErrors() > 0 || (ov != nil && ov.ErrorRate == 0))

	var bd InspectionSLAStatusBreakdown
	if breakdownValid {
		bd = summary.Breakdown
		if ov != nil && ov.TotalRequests > 0 {
			bd.FillRates(ov.TotalRequests)
		}
	}

	if ovMap, ok := sla["overview"].(map[string]any); ok && ov != nil {
		err5xxPct := sanitizeFloat(ov.Err5xxRate * 100)
		err4xxPct := sanitizeFloat(ov.Err4xxRate * 100)
		if breakdownValid && ov.TotalRequests > 0 {
			err5xxPct = bd.Err5xxRatePct
			err4xxPct = sanitizeFloat(bd.Err404RatePct + bd.Err499RatePct + bd.ErrOther4xxPct)
		}
		server5xxAvailPct := sanitizeFloat(math.Max(0, 100.0-err5xxPct))
		has5xx := breakdownValid || ov.TotalRequests == 0 || ov.ErrorRate == 0 || ov.Err5xxRate > 0 || ov.Err4xxRate > 0
		ovMap["err_5xx_rate_pct"] = err5xxPct
		ovMap["err_4xx_rate_pct"] = err4xxPct
		ovMap["server_5xx_availability_pct"] = server5xxAvailPct
		ovMap["has_5xx_metrics"] = has5xx
	}

	if breakdownValid {
		sla["status_breakdown"] = bd
	}

	if summary != nil && len(summary.PathStatuses) > 0 {
		for _, it := range topErrPaths {
			p, _ := it["path"].(string)
			if info, found := summary.PathStatuses[p]; found {
				it["dominant_status"] = info.DominantStatus
				it["err_5xx_count"] = info.Err5xxCount
				it["err_404_count"] = info.Err404Count
				it["err_499_count"] = info.Err499Count
			}
		}
	}
}

func buildAgentInterfaceSLOViews(items []InterfaceSLOItem, limit int) []agentInterfaceSLOView {
	if limit <= 0 {
		limit = 10
	}
	out := make([]agentInterfaceSLOView, 0, minInt(limit, len(items)))
	for _, it := range items {
		if IsStaticOrNoisePath(it.Path) {
			continue
		}
		out = append(out, agentInterfaceSLOView{
			Domain:                it.Domain,
			Path:                  it.Path,
			Service:               it.Service,
			TotalRequests:         it.TotalRequests,
			Availability:          it.Availability,
			ErrorRate:             it.ErrorRate,
			SLO:                   it.SLO,
			ErrorBudgetRemaining:  it.ErrorBudgetRemaining,
			LatencyP95:            it.LatencyP95,
			LatencyP99:            it.LatencyP99,
			BurnRate:              it.BurnRate,
			Breach:                it.Breach,
			BudgetTotalRequests:   it.BudgetTotalRequests,
			BudgetAllowedErrors:   it.BudgetAllowedErrors,
			BudgetConsumedErrors:  it.BudgetConsumedErrors,
			BudgetRemainingErrors: it.BudgetRemainingErrors,
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}
