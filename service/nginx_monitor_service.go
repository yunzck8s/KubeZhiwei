package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"
)

// MonitorOverview 监控概览数据
type MonitorOverview struct {
	TotalRequests        uint64  `json:"total_requests"`
	Availability         float64 `json:"availability"`
	ErrorRate            float64 `json:"error_rate"`
	SLO                  float64 `json:"slo"`
	Err5xxRate           float64 `json:"err_5xx_rate"`
	Err4xxRate           float64 `json:"err_4xx_rate"`
	LatencyAvg           float64 `json:"latency_avg"`
	LatencyP50           float64 `json:"latency_p50"`
	LatencyP75           float64 `json:"latency_p75"`
	LatencyP95           float64 `json:"latency_p95"`
	LatencyP99           float64 `json:"latency_p99"`
	UpstreamLatencyP95   float64 `json:"upstream_latency_p95"`
	ErrorBudgetRemaining float64 `json:"error_budget_remaining"`
	BurnRate             float64 `json:"burn_rate"`

	// 30 天错误预算具象请求数账本
	BudgetTotalRequests   uint64 `json:"budget_total_requests"`
	BudgetAllowedErrors   uint64 `json:"budget_allowed_errors"`
	BudgetConsumedErrors  uint64 `json:"budget_consumed_errors"`
	BudgetRemainingErrors int64  `json:"budget_remaining_errors"`

	// 同环比变化率
	QPSMomRate          float64 `json:"qps_mom_rate"`          // QPS 环比变化率 (%)
	QPSYoyRate          float64 `json:"qps_yoy_rate"`          // QPS 同比变化率 (%)
	AvailabilityMomDiff float64 `json:"availability_mom_diff"` // 可用率环比差值 (e.g. +0.001)
	AvailabilityYoyDiff float64 `json:"availability_yoy_diff"` // 可用率同比差值
	LatencyP95MomRate   float64 `json:"latency_p95_mom_rate"`  // P95 延迟环比变化率 (%)
	LatencyP95YoyRate   float64 `json:"latency_p95_yoy_rate"`  // P95 延迟同比变化率 (%)
}

// TrendDataPoint 趋势数据点
type TrendDataPoint struct {
	TimeBucket   string    `json:"time_bucket"`
	Timestamp    time.Time `ch:"time_bucket" json:"timestamp"`
	QPS          float64   `ch:"qps" json:"qps"`
	IngressMB    float64   `ch:"ingress_mb" json:"ingress_mb"`
	EgressMB     float64   `ch:"egress_mb" json:"egress_mb"`
	Avg          float64   `ch:"avg_latency" json:"avg"`
	P50          float64   `ch:"p50" json:"p50"`
	P75          float64   `ch:"p75" json:"p75"`
	P95          float64   `ch:"p95" json:"p95"`
	P99          float64   `ch:"p99" json:"p99"`
	Availability float64   `ch:"availability" json:"availability"`
	ErrorRate    float64   `json:"error_rate"`
}

// TopPathItem Top 接口项
type TopPathItem struct {
	Path       string  `ch:"path" json:"path"`
	Count      uint64  `ch:"total_count" json:"count"`
	AvgLatency float64 `json:"avg_latency"`
	P95Latency float64 `ch:"p95_latency" json:"p95_latency"`
	P99Latency float64 `json:"p99_latency"`
	ErrorCount uint64  `ch:"error_count" json:"error_count"`
	ErrorRate  float64 `ch:"error_rate" json:"error_rate"`
}

// TopPathsResponse Top 接口响应
type TopPathsResponse struct {
	SlowPaths  []TopPathItem `json:"slow_paths"`
	ErrorPaths []TopPathItem `json:"error_paths"`
}

type rawMetrics struct {
	TotalRequests   uint64  `ch:"total_requests"`
	SuccessRequests uint64  `ch:"success_requests"`
	ResponseTimeSum float64 `ch:"responsetime_sum"`
	AvgLatency      float64
	P50Latency      float64 `ch:"p50"`
	P75Latency      float64 `ch:"p75"`
	P95Latency      float64 `ch:"p95"`
	P99Latency      float64 `ch:"p99"`
}

var stepIntervalMap = map[string]string{
	"1m":  "toStartOfInterval(timestamp, INTERVAL 1 MINUTE)",
	"5m":  "toStartOfInterval(timestamp, INTERVAL 5 MINUTE)",
	"15m": "toStartOfInterval(timestamp, INTERVAL 15 MINUTE)",
	"1h":  "toStartOfInterval(timestamp, INTERVAL 1 HOUR)",
	"2h":  "toStartOfInterval(timestamp, INTERVAL 2 HOUR)",
	"12h": "toStartOfInterval(timestamp, INTERVAL 12 HOUR)",
	"1d":  "toStartOfInterval(timestamp, INTERVAL 1 DAY)",
}

// EmptyDomainSentinel 精确筛选 domain = ''（宿主机 Nginx 未采集 $host 或历史空域名记录）的查询哨兵值，
// 与 domain == ""（跨全部入口汇总）严格区分，防止空域名单接口下钻时串入其他域名流量。
const EmptyDomainSentinel = "__EMPTY__"

// buildDomainScopeSQL 构造域名过滤子句：
//   - domain == EmptyDomainSentinel → 精确匹配空域名记录 (AND domain = '')
//   - domain != ""                  → 精确匹配指定域名 (AND domain = ?)
//   - domain == ""                  → 跨全部入口汇总（若配置了 domain_allowlist 则按白名单收敛）
func (c *ClickHouseService) buildDomainScopeSQL(domain string) (string, []interface{}) {
	if domain == EmptyDomainSentinel {
		return " AND domain = ''", nil
	}
	if domain != "" {
		return " AND domain = ?", []interface{}{domain}
	}
	return c.buildDomainAllowlistSQL()
}

// getDomainSLO 获取指定域名的 SLO 目标（支持在线 ConfigMap 持久化的动态覆盖）
func (c *ClickHouseService) getDomainSLO(domain string) float64 {
	ensureSLOConfigLoaded(c)
	sloConfigMu.RLock()
	defer sloConfigMu.RUnlock()
	if c == nil || c.config == nil {
		return 0.999
	}
	if domain != "" && domain != EmptyDomainSentinel {
		if slo, ok := c.config.Monitor.DomainSLOs[domain]; ok && slo > 0 && slo < 1 {
			return slo
		}
	}
	if c.config.Monitor.DefaultSLO > 0 && c.config.Monitor.DefaultSLO < 1 {
		return c.config.Monitor.DefaultSLO
	}
	return 0.999
}

// ParseTimeRange 解析时间段并返回开始/结束时间
func ParseTimeRange(timeRange string) (time.Time, time.Time, error) {
	end := time.Now()
	var duration time.Duration
	switch timeRange {
	case "1h":
		duration = time.Hour
	case "6h":
		duration = 6 * time.Hour
	case "24h":
		duration = 24 * time.Hour
	case "7d":
		duration = 7 * 24 * time.Hour
	case "30d":
		duration = 30 * 24 * time.Hour
	default:
		duration = time.Hour
	}
	return end.Add(-duration), end, nil
}

// resolveStep 根据时间段自动或手动解析 step 间隔和对应的秒数
func resolveStep(timeRange, step string) (string, float64) {
	if step == "" {
		switch timeRange {
		case "1h":
			step = "1m"
		case "6h":
			step = "5m"
		case "24h":
			step = "15m"
		case "7d":
			step = "2h"
		case "30d":
			step = "12h"
		default:
			step = "1m"
		}
	}

	if _, ok := stepIntervalMap[step]; !ok {
		step = "1m"
	}

	var seconds float64
	switch step {
	case "1m":
		seconds = 60
	case "5m":
		seconds = 300
	case "15m":
		seconds = 900
	case "1h":
		seconds = 3600
	case "2h":
		seconds = 7200
	case "12h":
		seconds = 43200
	case "1d":
		seconds = 86400
	default:
		seconds = 60
	}
	return step, seconds
}

// fetchRawMetrics 从分钟级预聚表查询指定时段的请求计数、延迟总和与延迟分位数
func (c *ClickHouseService) fetchRawMetrics(ctx context.Context, start, end time.Time, domain string, path string, pathsFilter []string) (*rawMetrics, error) {
	settings := c.currentSLASettings()
	if path != "" && settings.IsPathExcluded(path) {
		return &rawMetrics{}, nil
	}

	query := `
		SELECT 
			sum(total_requests) AS total_requests,
			sum(success_requests) AS success_requests,
			sum(responsetime_sum) AS responsetime_sum,
			quantilesMerge(0.50, 0.75, 0.95, 0.99)(responsetime_state) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ?
	`
	args := []interface{}{start, end}

	domClause, domArgs := c.buildDomainScopeSQL(domain)
	query += domClause
	args = append(args, domArgs...)
	if path != "" {
		query += " AND path = ?"
		args = append(args, path)
	} else if len(pathsFilter) > 0 {
		query += " AND path IN ?"
		args = append(args, pathsFilter)
	} else {
		wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
		query += wsClause
		args = append(args, wsArgs...)
	}

	row := c.conn.QueryRow(ctx, query, args...)
	var (
		m  rawMetrics
		qs []float64
	)
	if err := row.Scan(&m.TotalRequests, &m.SuccessRequests, &m.ResponseTimeSum, &qs); err != nil {
		return nil, err
	}
	if m.TotalRequests > 0 {
		m.AvgLatency = m.ResponseTimeSum / float64(m.TotalRequests)
	}
	if len(qs) == 4 {
		m.P50Latency = qs[0]
		m.P75Latency = qs[1]
		m.P95Latency = qs[2]
		m.P99Latency = qs[3]
	}
	return &m, nil
}

// GetOverview 获取特定时间范围、域名和接口路径下的监控概览数据
func (c *ClickHouseService) GetOverview(domain string, path string, timeRange string) (*MonitorOverview, error) {
	ctx, cancel := ContextHelper.WithLongTimeout()
	defer cancel()
	return c.GetOverviewWithPathsContext(ctx, domain, path, nil, false, timeRange)
}

// GetOverviewContext 在调用方上下文内获取监控概览数据
func (c *ClickHouseService) GetOverviewContext(ctx context.Context, domain string, path string, timeRange string) (*MonitorOverview, error) {
	return c.GetOverviewWithPathsContext(ctx, domain, path, nil, false, timeRange)
}

// GetOverviewWithPaths 获取监控概览数据（支持按服务归属的一组 paths 过滤）
func (c *ClickHouseService) GetOverviewWithPaths(domain string, path string, pathsFilter []string, filterByPaths bool, timeRange string) (*MonitorOverview, error) {
	ctx, cancel := ContextHelper.WithLongTimeout()
	defer cancel()
	return c.GetOverviewWithPathsContext(ctx, domain, path, pathsFilter, filterByPaths, timeRange)
}

// GetOverviewWithPathsContext 在调用方上下文内获取监控概览数据（支持按服务归属的一组 paths 过滤）
func (c *ClickHouseService) GetOverviewWithPathsContext(ctx context.Context, domain string, path string, pathsFilter []string, filterByPaths bool, timeRange string) (*MonitorOverview, error) {
	return c.cachedGetOverviewWithPaths(ctx, domain, path, pathsFilter, filterByPaths, timeRange)
}

func (c *ClickHouseService) computeOverviewWithPaths(ctx context.Context, domain string, path string, pathsFilter []string, filterByPaths bool, start, end time.Time, settings MonitorSLASettings, noCache bool) (*MonitorOverview, error) {
	if len(pathsFilter) > 0 {
		ctx = withLargeQueryCtx(ctx)
	}
	duration := end.Sub(start)

	yoyOffset := 24 * time.Hour
	if duration >= 24*time.Hour {
		yoyOffset = 7 * 24 * time.Hour
	}

	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		errs        []error
		curM        *rawMetrics
		budgetM     *rawMetrics
		momM        *rawMetrics
		yoyM        *rawMetrics
		err5xxCount uint64
		err4xxCount uint64
		upstreamP95 float64
	)

	// 1. 当前窗口主指标（从预聚表查询，2xx/3xx 口径）
	wg.Add(1)
	go func() {
		defer wg.Done()
		m, err := c.fetchRawMetrics(ctx, start, end, domain, path, pathsFilter)
		if err != nil {
			mu.Lock()
			errs = append(errs, fmt.Errorf("查询监控概览数据失败: %w", err))
			mu.Unlock()
			return
		}
		curM = m
	}()

	// 2. 补充指标（细分 5xx/4xx 计数与 Upstream P95，来自原始表，统一过滤 WebSocket）
	wg.Add(1)
	go func() {
		defer wg.Done()
		rawQ := `
			SELECT
				countIf(status >= 500) AS err_5xx_count,
				countIf(status >= 400 AND status < 500) AS err_4xx_count,
				quantile(0.95)(upstreamtime) AS upstream_p95
			FROM nginxlogs.nginx_access
			WHERE timestamp >= ? AND timestamp < ?
		`
		rArgs := []interface{}{start, end}
		domClause, domArgs := c.buildDomainScopeSQL(domain)
		rawQ += domClause
		rArgs = append(rArgs, domArgs...)
		if path != "" {
			rawQ += " AND path = ?"
			rArgs = append(rArgs, path)
			if settings.IgnoreWebSocket {
				rawQ += " AND status != 101"
			}
		} else if len(pathsFilter) > 0 {
			rawQ += " AND path IN ?"
			rArgs = append(rArgs, pathsFilter)
			if settings.IgnoreWebSocket {
				rawQ += " AND status != 101"
			}
		} else {
			wsClause, wsArgs := settings.BuildExcludeSQL("path", true)
			rawQ += wsClause
			rArgs = append(rArgs, wsArgs...)
		}
		_ = c.conn.QueryRow(ctx, rawQ, rArgs...).Scan(&err5xxCount, &err4xxCount, &upstreamP95)
	}()

	// 3. 30天预算时段（全路径走分域共享缓存，精确路径/服务聚合走 ClickHouse 定向聚合）
	if (path == "" && len(pathsFilter) == 0) || duration < 30*24*time.Hour {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := c.fetchBudget30dForOverview(ctx, end, domain, path, pathsFilter, settings, noCache)
			if err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("查询30天预算数据失败: %w", err))
				mu.Unlock()
				return
			}
			budgetM = m
		}()
	}

	// 4. MoM 环比时段
	wg.Add(1)
	go func() {
		defer wg.Done()
		m, err := c.fetchRawMetrics(ctx, start.Add(-duration), start, domain, path, pathsFilter)
		if err != nil {
			mu.Lock()
			errs = append(errs, fmt.Errorf("查询环比(MoM)数据失败: %w", err))
			mu.Unlock()
			return
		}
		momM = m
	}()

	// 5. YoY 同比时段
	wg.Add(1)
	go func() {
		defer wg.Done()
		m, err := c.fetchRawMetrics(ctx, start.Add(-yoyOffset), end.Add(-yoyOffset), domain, path, pathsFilter)
		if err != nil {
			mu.Lock()
			errs = append(errs, fmt.Errorf("查询同比(YoY)数据失败: %w", err))
			mu.Unlock()
			return
		}
		yoyM = m
	}()

	wg.Wait()

	if len(errs) > 0 {
		return nil, errs[0]
	}
	if curM == nil {
		curM = &rawMetrics{}
	}
	if budgetM == nil && (path != "" || len(pathsFilter) > 0) && duration >= 30*24*time.Hour {
		budgetM = curM
	}

	totalRequests := curM.TotalRequests
	successRequests := curM.SuccessRequests
	totalErrCount := uint64(0)
	if totalRequests > successRequests {
		totalErrCount = totalRequests - successRequests
	}
	avgLatency := curM.AvgLatency
	p50 := curM.P50Latency
	p75 := curM.P75Latency
	p95 := curM.P95Latency
	p99 := curM.P99Latency

	availability := 1.0
	errorRate := 0.0
	if totalRequests > 0 {
		availability = float64(successRequests) / float64(totalRequests)
		errorRate = float64(totalErrCount) / float64(totalRequests)
	}
	err5xxRate := 0.0
	if totalRequests > 0 && err5xxCount <= totalRequests {
		err5xxRate = float64(err5xxCount) / float64(totalRequests)
	}
	err4xxRate := 0.0
	if totalRequests > 0 && err4xxCount <= totalRequests {
		err4xxRate = float64(err4xxCount) / float64(totalRequests)
	}

	// SRE SLO & Burn Rate & 30d 错误预算账本计算（统一按非 2xx/3xx 错误口径）
	slo := c.getDomainSLO(domain)
	maxAllowedErrRate := 1.0 - slo

	remainingBudget := 1.0
	var (
		budgetTotalReqs     uint64
		budgetAllowedErrs   uint64
		budgetConsumedErrs  uint64
		budgetRemainingErrs int64
	)
	if budgetM != nil && budgetM.TotalRequests > 0 {
		budgetTotalReqs = budgetM.TotalRequests
		if budgetM.TotalRequests > budgetM.SuccessRequests {
			budgetConsumedErrs = budgetM.TotalRequests - budgetM.SuccessRequests
		}
		maxAllowedErrors := float64(budgetM.TotalRequests) * maxAllowedErrRate
		budgetAllowedErrs = uint64(math.Floor(maxAllowedErrors))
		budgetRemainingErrs = int64(budgetAllowedErrs) - int64(budgetConsumedErrs)
		if maxAllowedErrors > 0 {
			remainingBudget = (maxAllowedErrors - float64(budgetConsumedErrs)) / maxAllowedErrors
		}
	}

	burnRate := 0.0
	if totalRequests > 0 && maxAllowedErrRate > 0 {
		burnRate = errorRate / maxAllowedErrRate
	}

	var (
		qpsMomRate          float64
		qpsYoyRate          float64
		availabilityMomDiff float64
		availabilityYoyDiff float64
		latencyP95MomRate   float64
		latencyP95YoyRate   float64
	)

	if momM != nil {
		if momM.TotalRequests > 0 {
			qpsMomRate = float64(int64(totalRequests)-int64(momM.TotalRequests)) / float64(momM.TotalRequests) * 100
			if totalRequests > 0 {
				momAvailability := float64(momM.SuccessRequests) / float64(momM.TotalRequests)
				availabilityMomDiff = availability - momAvailability
			}
		}
		if totalRequests > 0 && momM.P95Latency > 0 {
			latencyP95MomRate = (p95 - momM.P95Latency) / momM.P95Latency * 100
		}
	}

	if yoyM != nil {
		if yoyM.TotalRequests > 0 {
			qpsYoyRate = float64(int64(totalRequests)-int64(yoyM.TotalRequests)) / float64(yoyM.TotalRequests) * 100
			if totalRequests > 0 {
				yoyAvailability := float64(yoyM.SuccessRequests) / float64(yoyM.TotalRequests)
				availabilityYoyDiff = availability - yoyAvailability
			}
		}
		if totalRequests > 0 && yoyM.P95Latency > 0 {
			latencyP95YoyRate = (p95 - yoyM.P95Latency) / yoyM.P95Latency * 100
		}
	}

	return &MonitorOverview{
		TotalRequests:         totalRequests,
		Availability:          sanitizeFloat(availability),
		ErrorRate:             sanitizeFloat(errorRate),
		SLO:                   sanitizeFloat(slo),
		Err5xxRate:            sanitizeFloat(err5xxRate),
		Err4xxRate:            sanitizeFloat(err4xxRate),
		LatencyAvg:            sanitizeFloat(avgLatency),
		LatencyP50:            sanitizeFloat(p50),
		LatencyP75:            sanitizeFloat(p75),
		LatencyP95:            sanitizeFloat(p95),
		LatencyP99:            sanitizeFloat(p99),
		UpstreamLatencyP95:    sanitizeFloat(upstreamP95),
		ErrorBudgetRemaining:  sanitizeFloat(remainingBudget),
		BurnRate:              sanitizeFloat(burnRate),
		BudgetTotalRequests:   budgetTotalReqs,
		BudgetAllowedErrors:   budgetAllowedErrs,
		BudgetConsumedErrors:  budgetConsumedErrs,
		BudgetRemainingErrors: budgetRemainingErrs,
		QPSMomRate:            sanitizeFloat(qpsMomRate),
		QPSYoyRate:            sanitizeFloat(qpsYoyRate),
		AvailabilityMomDiff:   sanitizeFloat(availabilityMomDiff),
		AvailabilityYoyDiff:   sanitizeFloat(availabilityYoyDiff),
		LatencyP95MomRate:     sanitizeFloat(latencyP95MomRate),
		LatencyP95YoyRate:     sanitizeFloat(latencyP95YoyRate),
	}, nil
}

// GetTrend 获取折线图趋势指标 (支持域名和具体接口路径过滤)
func (c *ClickHouseService) GetTrend(domain string, path string, timeRange string, step string) ([]TrendDataPoint, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return c.GetTrendWithPathsContext(ctx, domain, path, nil, false, timeRange, step)
}

// GetTrendContext 在调用方上下文内获取折线图趋势指标
func (c *ClickHouseService) GetTrendContext(ctx context.Context, domain string, path string, timeRange string, step string) ([]TrendDataPoint, error) {
	return c.GetTrendWithPathsContext(ctx, domain, path, nil, false, timeRange, step)
}

// GetTrendWithPaths 获取折线图趋势指标（支持按微服务路径集合过滤，2xx/3xx 成功口径 + WebSocket 过滤）
func (c *ClickHouseService) GetTrendWithPaths(domain string, path string, pathsFilter []string, filterByPaths bool, timeRange string, step string) ([]TrendDataPoint, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return c.GetTrendWithPathsContext(ctx, domain, path, pathsFilter, filterByPaths, timeRange, step)
}

// GetTrendWithPathsContext 在调用方上下文内获取折线图趋势指标（支持按微服务路径集合过滤）
func (c *ClickHouseService) GetTrendWithPathsContext(ctx context.Context, domain string, path string, pathsFilter []string, filterByPaths bool, timeRange string, step string) ([]TrendDataPoint, error) {
	return c.cachedGetTrendWithPaths(ctx, domain, path, pathsFilter, filterByPaths, timeRange, step)
}

func (c *ClickHouseService) computeTrendWithPaths(ctx context.Context, domain string, path string, pathsFilter []string, start, end time.Time, resolvedStep string, stepSeconds float64, settings MonitorSLASettings) ([]TrendDataPoint, error) {
	if len(pathsFilter) > 0 {
		ctx = withLargeQueryCtx(ctx)
	}
	intervalFunc := stepIntervalMap[resolvedStep]

	query := fmt.Sprintf(`
		SELECT 
			%s AS time_bucket,
			count(*) / ? AS qps,
			sum(request_length) / 1024 / 1024 AS ingress_mb,
			sum(response_length) / 1024 / 1024 AS egress_mb,
			avg(responsetime) AS avg_latency,
			quantile(0.50)(responsetime) AS p50,
			quantile(0.75)(responsetime) AS p75,
			quantile(0.95)(responsetime) AS p95,
			quantile(0.99)(responsetime) AS p99,
			countIf(` + slaSuccessStatusSQL + `) / count(*) AS availability
		FROM nginxlogs.nginx_access
		WHERE timestamp >= ? AND timestamp < ?
	`, intervalFunc)

	args := []interface{}{stepSeconds, start, end}

	domClause, domArgs := c.buildDomainScopeSQL(domain)
	query += domClause
	args = append(args, domArgs...)
	if path != "" {
		query += " AND path = ?"
		args = append(args, path)
		if settings.IgnoreWebSocket {
			query += " AND status != 101"
		}
	} else if len(pathsFilter) > 0 {
		query += " AND path IN ?"
		args = append(args, pathsFilter)
		if settings.IgnoreWebSocket {
			query += " AND status != 101"
		}
	} else {
		wsClause, wsArgs := settings.BuildExcludeSQL("path", true)
		query += wsClause
		args = append(args, wsArgs...)
	}

	query += " GROUP BY time_bucket ORDER BY time_bucket ASC"

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询趋势图数据失败: %w", err)
	}
	defer rows.Close()

	points := make([]TrendDataPoint, 0)
	for rows.Next() {
		var dp TrendDataPoint
		if err := rows.Scan(
			&dp.Timestamp,
			&dp.QPS,
			&dp.IngressMB,
			&dp.EgressMB,
			&dp.Avg,
			&dp.P50,
			&dp.P75,
			&dp.P95,
			&dp.P99,
			&dp.Availability,
		); err != nil {
			return nil, fmt.Errorf("扫描趋势图数据失败: %w", err)
		}
		dp.QPS = sanitizeFloat(dp.QPS)
		dp.IngressMB = sanitizeFloat(dp.IngressMB)
		dp.EgressMB = sanitizeFloat(dp.EgressMB)
		dp.Avg = sanitizeFloat(dp.Avg)
		dp.P50 = sanitizeFloat(dp.P50)
		dp.P75 = sanitizeFloat(dp.P75)
		dp.P95 = sanitizeFloat(dp.P95)
		dp.P99 = sanitizeFloat(dp.P99)
		dp.Availability = sanitizeFloat(dp.Availability)
		if dp.QPS > 0 && dp.Availability <= 1.0 {
			dp.ErrorRate = sanitizeFloat(1.0 - dp.Availability)
		}
		dp.TimeBucket = dp.Timestamp.Format("2006-01-02 15:04:05")
		points = append(points, dp)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return points, nil
}

// GetTop 获取访问慢的以及报错最多的 Top10 路径列表 (支持域名和具体接口路径过滤，读取分钟级预聚表)
func (c *ClickHouseService) GetTop(domain string, path string, timeRange string) (*TopPathsResponse, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return c.GetTopContext(ctx, domain, path, timeRange)
}

// GetTopContext 在调用方上下文内获取 Top10 慢路径与错误路径排行
func (c *ClickHouseService) GetTopContext(ctx context.Context, domain string, path string, timeRange string) (*TopPathsResponse, error) {
	return c.cachedGetTop(ctx, domain, path, timeRange)
}

func (c *ClickHouseService) computeTop(ctx context.Context, domain string, path string, start, end time.Time, settings MonitorSLASettings) (*TopPathsResponse, error) {

	query := `
		SELECT
			path,
			sum(total_requests) AS total_count,
			sum(success_requests) AS success_count,
			sum(responsetime_sum) AS rt_sum,
			quantilesMerge(0.50, 0.75, 0.95, 0.99)(responsetime_state) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ?
	`
	args := []interface{}{start, end}
	domClause, domArgs := c.buildDomainScopeSQL(domain)
	query += domClause
	args = append(args, domArgs...)
	if path != "" {
		query += " AND path = ?"
		args = append(args, path)
	} else {
		wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
		query += wsClause
		args = append(args, wsArgs...)
	}
	query += " GROUP BY path HAVING total_count >= 5"

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询 Top 接口排行失败: %w", err)
	}
	defer rows.Close()

	var allItems []TopPathItem
	for rows.Next() {
		var (
			p       string
			total   uint64
			success uint64
			rtSum   float64
			qs      []float64
		)
		if err := rows.Scan(&p, &total, &success, &rtSum, &qs); err != nil {
			return nil, err
		}
		if path == "" && (IsStaticOrNoisePath(p) || settings.IsPathExcluded(p)) {
			continue
		}
		var errCount uint64
		if total > success {
			errCount = total - success
		}
		var errRate, avgLat, p95, p99 float64
		if total > 0 {
			errRate = sanitizeFloat(float64(errCount) / float64(total))
			avgLat = sanitizeFloat(rtSum / float64(total))
		}
		if len(qs) == 4 {
			p95 = sanitizeFloat(qs[2])
			p99 = sanitizeFloat(qs[3])
		}
		allItems = append(allItems, TopPathItem{
			Path:       p,
			Count:      total,
			AvgLatency: avgLat,
			P95Latency: p95,
			P99Latency: p99,
			ErrorCount: errCount,
			ErrorRate:  errRate,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	slowPaths := make([]TopPathItem, len(allItems))
	copy(slowPaths, allItems)
	sort.Slice(slowPaths, func(i, j int) bool {
		if slowPaths[i].P95Latency != slowPaths[j].P95Latency {
			return slowPaths[i].P95Latency > slowPaths[j].P95Latency
		}
		if slowPaths[i].Count != slowPaths[j].Count {
			return slowPaths[i].Count > slowPaths[j].Count
		}
		return slowPaths[i].Path < slowPaths[j].Path
	})
	if len(slowPaths) > 10 {
		slowPaths = slowPaths[:10]
	}

	errorPaths := make([]TopPathItem, 0, len(allItems))
	for _, it := range allItems {
		if it.ErrorCount > 0 {
			errorPaths = append(errorPaths, it)
		}
	}
	sort.Slice(errorPaths, func(i, j int) bool {
		if errorPaths[i].ErrorRate != errorPaths[j].ErrorRate {
			return errorPaths[i].ErrorRate > errorPaths[j].ErrorRate
		}
		if errorPaths[i].ErrorCount != errorPaths[j].ErrorCount {
			return errorPaths[i].ErrorCount > errorPaths[j].ErrorCount
		}
		if errorPaths[i].Count != errorPaths[j].Count {
			return errorPaths[i].Count > errorPaths[j].Count
		}
		return errorPaths[i].Path < errorPaths[j].Path
	})
	if len(errorPaths) > 10 {
		errorPaths = errorPaths[:10]
	}

	return &TopPathsResponse{
		SlowPaths:  slowPaths,
		ErrorPaths: errorPaths,
	}, nil
}

// GetMonitorDomains 获取可用域名列表
func (c *ClickHouseService) GetMonitorDomains() ([]string, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return c.GetMonitorDomainsContext(ctx)
}

// GetMonitorDomainsContext 在调用方上下文内获取可用域名列表
func (c *ClickHouseService) GetMonitorDomainsContext(ctx context.Context) ([]string, error) {
	return c.cachedGetMonitorDomains(ctx)
}

func (c *ClickHouseService) computeMonitorDomains(ctx context.Context, settings MonitorSLASettings) ([]string, error) {
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()

	query := `SELECT DISTINCT domain FROM nginxlogs.nginx_access_agg_1m WHERE minute >= now() - INTERVAL 7 DAY AND domain != ''` + allowClause + wsClause + ` ORDER BY domain ASC`
	args := make([]interface{}, 0, len(allowArgs)+len(wsArgs))
	args = append(args, allowArgs...)
	args = append(args, wsArgs...)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询域名列表失败: %w", err)
	}
	defer rows.Close()

	var domains []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		domains = append(domains, d)
	}
	if domains == nil {
		domains = []string{}
	}
	return domains, nil
}

// GetMonitorPaths 获取可用接口路径列表 (自动过滤 WebSocket 路径)
func (c *ClickHouseService) GetMonitorPaths(domain string) ([]string, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return c.GetMonitorPathsContext(ctx, domain)
}

// GetMonitorPathsContext 在调用方上下文内获取可用接口路径列表
func (c *ClickHouseService) GetMonitorPathsContext(ctx context.Context, domain string) ([]string, error) {
	return c.cachedGetMonitorPaths(ctx, domain)
}

func (c *ClickHouseService) computeMonitorPaths(ctx context.Context, domain string, settings MonitorSLASettings) ([]string, error) {
	query := `
		SELECT DISTINCT path 
		FROM nginxlogs.nginx_access_agg_1m 
		WHERE minute >= now() - INTERVAL 7 DAY AND path != ''
	`
	var args []interface{}
	domClause, domArgs := c.buildDomainScopeSQL(domain)
	query += domClause
	args = append(args, domArgs...)
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	query += wsClause
	args = append(args, wsArgs...)
	query += " ORDER BY path ASC LIMIT 1000"

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询接口路径列表失败: %w", err)
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	if paths == nil {
		paths = []string{}
	}
	return paths, nil
}

// NginxRequestLog 单请求明细（接口/服务 SLA 下钻用）
type NginxRequestLog struct {
	Timestamp      time.Time `ch:"timestamp" json:"timestamp"`
	Domain         string    `ch:"domain" json:"domain,omitempty"`
	Method         string    `ch:"request_method" json:"method"`
	Status         int32     `ch:"status" json:"status"`
	Path           string    `ch:"path" json:"path"`
	Query          string    `ch:"query" json:"query"`
	ResponseTime   float32   `ch:"responsetime" json:"response_time"`
	UpstreamTime   float32   `ch:"upstreamtime" json:"upstream_time"`
	RequestLength  int32     `ch:"request_length" json:"request_length"`
	ResponseLength int32     `ch:"response_length" json:"response_length"`
	ClientIP       string    `ch:"client_ip" json:"client_ip"`
	TraceID        string    `ch:"trace_id" json:"trace_id"`
}

// RequestLogsResponse 单请求明细分页响应
type RequestLogsResponse struct {
	Total uint64            `json:"total"`
	Items []NginxRequestLog `json:"items"`
}

// GetRequestLogs 分页查询单请求明细（按时间倒序；onlyErrors 时返回全部非 2xx/3xx 错误请求，统一过滤 WebSocket）
func (c *ClickHouseService) GetRequestLogs(domain, path string, start, end time.Time, onlyErrors bool, page, limit int) (*RequestLogsResponse, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return c.GetRequestLogsWithPathsContext(ctx, domain, path, nil, false, start, end, onlyErrors, page, limit)
}

// GetRequestLogsContext 在调用方上下文内分页查询单请求明细
func (c *ClickHouseService) GetRequestLogsContext(ctx context.Context, domain, path string, start, end time.Time, onlyErrors bool, page, limit int) (*RequestLogsResponse, error) {
	return c.GetRequestLogsWithPathsContext(ctx, domain, path, nil, false, start, end, onlyErrors, page, limit)
}

// GetRequestLogsWithPaths 分页查询单请求明细（支持按微服务归属路径集合过滤）
func (c *ClickHouseService) GetRequestLogsWithPaths(domain, path string, pathsFilter []string, filterByPaths bool, start, end time.Time, onlyErrors bool, page, limit int) (*RequestLogsResponse, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return c.GetRequestLogsWithPathsContext(ctx, domain, path, pathsFilter, filterByPaths, start, end, onlyErrors, page, limit)
}

// GetRequestLogsWithPathsContext 在调用方上下文内分页查询单请求明细（支持按微服务归属路径集合过滤）
func (c *ClickHouseService) GetRequestLogsWithPathsContext(ctx context.Context, domain, path string, pathsFilter []string, filterByPaths bool, start, end time.Time, onlyErrors bool, page, limit int) (*RequestLogsResponse, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if page < 1 {
		page = 1
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	if filterByPaths && len(pathsFilter) == 0 && path == "" {
		return &RequestLogsResponse{Total: 0, Items: []NginxRequestLog{}}, nil
	}

	settings := c.currentSLASettings()
	if path != "" && settings.IsPathExcluded(path) {
		return &RequestLogsResponse{Total: 0, Items: []NginxRequestLog{}}, nil
	}

	where := " WHERE timestamp >= ? AND timestamp < ?"
	args := []interface{}{start, end}
	domClause, domArgs := c.buildDomainScopeSQL(domain)
	where += domClause
	args = append(args, domArgs...)
	if path != "" {
		where += " AND path = ?"
		args = append(args, path)
		if settings.IgnoreWebSocket {
			where += " AND status != 101"
		}
	} else if len(pathsFilter) > 0 {
		where += " AND path IN ?"
		args = append(args, pathsFilter)
		if settings.IgnoreWebSocket {
			where += " AND status != 101"
		}
	} else {
		wsClause, wsArgs := settings.BuildExcludeSQL("path", true)
		where += wsClause
		args = append(args, wsArgs...)
	}
	if onlyErrors {
		where += " AND NOT " + slaSuccessStatusSQL
	}

	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, DefaultTimeout)
	defer cancel()
	if len(pathsFilter) > 0 {
		ctx = withLargeQueryCtx(ctx)
	}
	var total uint64
	if err := c.conn.QueryRow(ctx, `SELECT count() FROM nginxlogs.nginx_access`+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("统计请求明细失败: %w", err)
	}

	var traceIDColumns uint64
	if err := c.conn.QueryRow(ctx, `SELECT count() FROM system.columns WHERE database = 'nginxlogs' AND table = 'nginx_access' AND name = 'trace_id'`).Scan(&traceIDColumns); err != nil {
		return nil, fmt.Errorf("查询请求明细字段失败: %w", err)
	}
	traceIDColumn := "'' AS trace_id"
	if traceIDColumns > 0 {
		traceIDColumn = "trace_id"
	}

	query := `
		SELECT timestamp, request_method, status, path, query, responsetime, upstreamtime,
		       request_length, response_length, client_ip, ` + traceIDColumn + `
		FROM nginxlogs.nginx_access` + where + `
		ORDER BY timestamp DESC
		LIMIT ? OFFSET ?`
	qargs := append(append([]interface{}{}, args...), limit, (page-1)*limit)
	rows, err := c.conn.Query(ctx, query, qargs...)
	if err != nil {
		return nil, fmt.Errorf("查询请求明细失败: %w", err)
	}
	defer rows.Close()

	items := make([]NginxRequestLog, 0, limit)
	for rows.Next() {
		var item NginxRequestLog
		if err := rows.Scan(&item.Timestamp, &item.Method, &item.Status, &item.Path, &item.Query,
			&item.ResponseTime, &item.UpstreamTime, &item.RequestLength, &item.ResponseLength,
			&item.ClientIP, &item.TraceID); err != nil {
			continue
		}
		items = append(items, item)
	}
	return &RequestLogsResponse{Total: total, Items: items}, nil
}
