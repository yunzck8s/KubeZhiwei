package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

const monitorSLOFilePath = "monitor_slo.json"

var (
	sloConfigMu     sync.RWMutex
	sloConfigLoaded bool
)

// MonitorSLOConfig 在线可编辑的 SLO 目标配置（持久化至 ConfigMap/kubea-runtime-state + 本地文件）
type MonitorSLOConfig struct {
	DefaultSLO float64            `json:"default_slo"`
	DomainSLOs map[string]float64 `json:"domain_slos"`
}

func ensureSLOConfigLoaded(c *ClickHouseService) {
	sloConfigMu.RLock()
	if sloConfigLoaded {
		sloConfigMu.RUnlock()
		return
	}
	sloConfigMu.RUnlock()

	sloConfigMu.Lock()
	defer sloConfigMu.Unlock()
	if sloConfigLoaded {
		return
	}
	sloConfigLoaded = true
	if c == nil || c.config == nil {
		return
	}

	data, fromCM := readSLOConfigRaw()
	if len(data) == 0 {
		return
	}
	var persisted MonitorSLOConfig
	if err := json.Unmarshal(data, &persisted); err != nil {
		return
	}
	if persisted.DefaultSLO >= 0.5 && persisted.DefaultSLO < 1.0 {
		c.config.Monitor.DefaultSLO = persisted.DefaultSLO
	}
	if persisted.DomainSLOs != nil {
		nextDomains := make(map[string]float64, len(persisted.DomainSLOs))
		for k, v := range persisted.DomainSLOs {
			if k != "" && v >= 0.5 && v < 1.0 {
				nextDomains[k] = v
			}
		}
		c.config.Monitor.DomainSLOs = nextDomains
	}
	if !fromCM {
		_ = writeRuntimeStateToConfigMap(nil, RuntimeStateKeyMonitorSLO, data)
	}
}

// GetSLOConfig 获取当前生效的默认 SLO 与各域名专属 SLO 目标
func (c *ClickHouseService) GetSLOConfig() MonitorSLOConfig {
	ensureSLOConfigLoaded(c)
	sloConfigMu.RLock()
	defer sloConfigMu.RUnlock()

	out := MonitorSLOConfig{
		DefaultSLO: 0.999,
		DomainSLOs: make(map[string]float64),
	}
	if c == nil || c.config == nil {
		return out
	}
	if c.config.Monitor.DefaultSLO > 0 && c.config.Monitor.DefaultSLO < 1.0 {
		out.DefaultSLO = c.config.Monitor.DefaultSLO
	}
	for k, v := range c.config.Monitor.DomainSLOs {
		out.DomainSLOs[k] = v
	}
	return out
}

// UpdateSLOConfig 在线更新默认 SLO 与各域名 SLO 目标，并同步持久化到 ConfigMap 与本地文件
func (c *ClickHouseService) UpdateSLOConfig(cfg MonitorSLOConfig) error {
	ctx, cancel := ContextHelper.WithShortTimeout()
	defer cancel()
	return c.UpdateSLOConfigContext(ctx, cfg)
}

// UpdateSLOConfigContext 在调用方上下文内更新默认 SLO 与各域名 SLO 目标，并失效 SLA 共享查询缓存
func (c *ClickHouseService) UpdateSLOConfigContext(ctx context.Context, cfg MonitorSLOConfig) error {
	if cfg.DefaultSLO < 0.5 || cfg.DefaultSLO >= 1.0 {
		return fmt.Errorf("默认 SLO 必须在 [0.5, 1.0) 区间内（如 0.999 表示 99.9%%）")
	}
	cleanedDomains := make(map[string]float64, len(cfg.DomainSLOs))
	for k, v := range cfg.DomainSLOs {
		dom := strings.TrimSpace(k)
		if dom == "" {
			continue
		}
		if v < 0.5 || v >= 1.0 {
			return fmt.Errorf("域名 %s 的 SLO 必须在 [0.5, 1.0) 区间内", dom)
		}
		cleanedDomains[dom] = v
	}

	persistObj := MonitorSLOConfig{
		DefaultSLO: cfg.DefaultSLO,
		DomainSLOs: cleanedDomains,
	}
	data, err := json.MarshalIndent(persistObj, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 SLO 配置失败: %w", err)
	}

	sloConfigMu.Lock()
	sloConfigLoaded = true
	if c != nil && c.config != nil {
		c.config.Monitor.DefaultSLO = cfg.DefaultSLO
		c.config.Monitor.DomainSLOs = cleanedDomains
	}
	sloConfigMu.Unlock()

	if err := persistSLOConfigRaw(data); err != nil {
		return err
	}
	BumpQueryCacheDomainVersion(ctx, slaQueryCacheDomain)
	return nil
}

// DomainSLOSummary 单域名 SLO 健康度汇总（供 SLA 驾驶舱顶部域名矩阵条使用）
type DomainSLOSummary struct {
	Domain               string  `json:"domain"`
	Entrance             string  `json:"entrance"` // external / internal
	SLO                  float64 `json:"slo"`
	TotalRequests        uint64  `json:"total_requests"`
	Availability         float64 `json:"availability"`
	ErrorRate            float64 `json:"error_rate"`
	ErrorBudgetRemaining float64 `json:"error_budget_remaining"`
	BurnRate             float64 `json:"burn_rate"`
	LatencyAvg           float64 `json:"latency_avg"`
	LatencyP95           float64 `json:"latency_p95"`
	LatencyP99           float64 `json:"latency_p99"`
	BreachCount          int     `json:"breach_count"`
}

// GetDomainSLOSummaries 聚合全部活跃域名在所选窗口的 SLO 指标与 30 天错误预算剩余（统一 2xx/3xx 口径并过滤 WebSocket）
func (c *ClickHouseService) GetDomainSLOSummaries(timeRange string) ([]DomainSLOSummary, error) {
	ctx, cancel := ContextHelper.WithLongTimeout()
	defer cancel()
	return c.GetDomainSLOSummariesContext(ctx, timeRange)
}

// GetDomainSLOSummariesContext 在调用方上下文内聚合全部活跃域名在所选窗口的 SLO 指标与 30 天错误预算剩余
func (c *ClickHouseService) GetDomainSLOSummariesContext(ctx context.Context, timeRange string) ([]DomainSLOSummary, error) {
	return c.cachedGetDomainSLOSummaries(ctx, timeRange)
}

func (c *ClickHouseService) computeDomainSLOSummaries(ctx context.Context, start, end time.Time, settings MonitorSLASettings, noCache bool) ([]DomainSLOSummary, error) {
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()

	// 1. 所选窗口按域名聚合
	query := `
		SELECT
			domain,
			sum(total_requests)   AS total,
			sum(success_requests) AS success,
			sum(responsetime_sum) AS rt_sum,
			quantilesMerge(0.50, 0.75, 0.95, 0.99)(responsetime_state) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND domain != ''` + allowClause + wsClause + `
		GROUP BY domain HAVING total > 0
	`
	args := make([]interface{}, 0, 2+len(allowArgs)+len(wsArgs))
	args = append(args, start, end)
	args = append(args, allowArgs...)
	args = append(args, wsArgs...)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询域名 SLO 汇总失败: %w", err)
	}
	defer rows.Close()

	list := make([]DomainSLOSummary, 0)
	for rows.Next() {
		var (
			dom     string
			total   uint64
			success uint64
			rtSum   float64
			qs      []float64
		)
		if err := rows.Scan(&dom, &total, &success, &rtSum, &qs); err != nil {
			return nil, err
		}
		slo := c.getDomainSLO(dom)
		avail := 1.0
		errRate := 0.0
		avgLat := 0.0
		if total > 0 {
			avail = sanitizeFloat(float64(success) / float64(total))
			if total > success {
				errRate = sanitizeFloat(float64(total-success) / float64(total))
			}
			avgLat = sanitizeFloat(rtSum / float64(total))
		}
		burn := 0.0
		if maxErr := 1.0 - slo; maxErr > 0 && total > 0 {
			burn = sanitizeFloat(errRate / maxErr)
		}
		var p95, p99 float64
		if len(qs) == 4 {
			p95 = sanitizeFloat(qs[2])
			p99 = sanitizeFloat(qs[3])
		}
		list = append(list, DomainSLOSummary{
			Domain:               dom,
			Entrance:             entranceLabel(dom),
			SLO:                  sanitizeFloat(slo),
			TotalRequests:        total,
			Availability:         avail,
			ErrorRate:            errRate,
			ErrorBudgetRemaining: 1.0,
			BurnRate:             burn,
			LatencyAvg:           avgLat,
			LatencyP95:           p95,
			LatencyP99:           p99,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 2. 30 天预算窗口：复用共享 budget30d_domains 缓存按域名聚合
	if domainBudgets, budgetErr := c.getSharedDomainBudget30dForScope(ctx, end, "", settings, noCache); budgetErr == nil {
		for i := range list {
			it := &list[i]
			if b, ok := domainBudgets[it.Domain]; ok && b.Total > 0 {
				maxAllowed := float64(b.Total) * (1.0 - it.SLO)
				if maxAllowed > 0 {
					it.ErrorBudgetRemaining = sanitizeFloat((maxAllowed - float64(b.Total-b.Success)) / maxAllowed)
				}
			}
			if it.ErrorBudgetRemaining < 0 || it.Availability < it.SLO {
				it.BreachCount = 1
			}
		}
	}

	// 3. 按 (domain, path) 统计各域名下违约接口数（先判当期可用率，仅健康接口再定向查询 30d 错误预算）
	if len(list) > 0 {
		pathWinQ := `
			SELECT domain, path, sum(total_requests) AS total, sum(success_requests) AS success
			FROM nginxlogs.nginx_access_agg_1m
			WHERE minute >= ? AND minute < ? AND domain != ''` + allowClause + wsClause + `
			GROUP BY domain, path HAVING total >= 5
		`
		if pwRows, err := c.conn.Query(ctx, pathWinQ, args...); err == nil {
			defer pwRows.Close()
			breachByDom := make(map[string]int, len(list))
			type healthyPathCheck struct {
				domain string
				path   string
				slo    float64
			}
			var healthyChecks []healthyPathCheck
			var needBudgetPaths []string
			seenNeedPath := make(map[string]struct{})
			is30dWindow := end.Sub(start) >= 30*24*time.Hour

			for pwRows.Next() {
				var d, p string
				var total, success uint64
				if err := pwRows.Scan(&d, &p, &total, &success); err != nil || total == 0 {
					continue
				}
				slo := c.getDomainSLO(d)
				if float64(success)/float64(total) < slo {
					breachByDom[d]++
					continue
				}
				if is30dWindow {
					if maxAllowed := float64(total) * (1.0 - slo); maxAllowed > 0 && (maxAllowed-float64(total-success)) < 0 {
						breachByDom[d]++
					}
					continue
				}
				healthyChecks = append(healthyChecks, healthyPathCheck{domain: d, path: p, slo: slo})
				if p != "" {
					if _, seen := seenNeedPath[p]; !seen {
						seenNeedPath[p] = struct{}{}
						needBudgetPaths = append(needBudgetPaths, p)
					}
				}
			}
			if len(needBudgetPaths) > 0 {
				if pathBudgets, bErr := c.queryInterfaceBudgets30d(ctx, end, "", needBudgetPaths, true, true); bErr == nil {
					for _, hc := range healthyChecks {
						b, ok := pathBudgets[interfaceKey(hc.domain, hc.path)]
						if !ok || b.total == 0 {
							continue
						}
						if maxAllowed := float64(b.total) * (1.0 - hc.slo); maxAllowed > 0 && (maxAllowed-float64(b.total-b.success)) < 0 {
							breachByDom[hc.domain]++
						}
					}
				}
			}
			for i := range list {
				if cnt := breachByDom[list[i].Domain]; cnt > list[i].BreachCount {
					list[i].BreachCount = cnt
				}
			}
		}
	}

	sort.Slice(list, func(i, j int) bool {
		if list[i].BreachCount != list[j].BreachCount {
			return list[i].BreachCount > list[j].BreachCount
		}
		if list[i].BurnRate != list[j].BurnRate {
			return list[i].BurnRate > list[j].BurnRate
		}
		return list[i].TotalRequests > list[j].TotalRequests
	})
	if list == nil {
		list = []DomainSLOSummary{}
	}
	return list, nil
}

// InterfaceSLOItem 单接口在所选时间窗内的 SLA/SLO 明细（延迟单位：秒）
type InterfaceSLOItem struct {
	Domain               string  `json:"domain"`
	Path                 string  `json:"path"`
	Service              string  `json:"service,omitempty"`
	TotalRequests        uint64  `json:"total_requests"`
	Availability         float64 `json:"availability"`
	ErrorRate            float64 `json:"error_rate"`
	SLO                  float64 `json:"slo"`
	ErrorBudgetRemaining float64 `json:"error_budget_remaining"` // 30 天预算窗口
	LatencyAvg           float64 `json:"latency_avg"`
	LatencyP50           float64 `json:"latency_p50"`
	LatencyP75           float64 `json:"latency_p75"`
	LatencyP95           float64 `json:"latency_p95"`
	LatencyP99           float64 `json:"latency_p99"`
	Err5xxRate           float64 `json:"err_5xx_rate"` // 兼容旧字段名：等同于非 2xx/3xx 错误率
	BurnRate             float64 `json:"burn_rate"`    // 所选窗口错误率 ÷ 允许错误率
	Breach               bool    `json:"breach"`       // 预算耗尽或可用性低于 SLO

	// 30 天预算具象请求数账本
	BudgetTotalRequests   uint64 `json:"budget_total_requests"`
	BudgetAllowedErrors   uint64 `json:"budget_allowed_errors"`
	BudgetConsumedErrors  uint64 `json:"budget_consumed_errors"`
	BudgetRemainingErrors int64  `json:"budget_remaining_errors"`
}

// ServiceSLOItem 微服务粒度在所选时间窗内的 SLA/SLO 明细（排除静态资源与 WebSocket，跨入口或单入口精确聚合分位延迟）
type ServiceSLOItem struct {
	Service               string   `json:"service"`
	Source                string   `json:"source"` // custom / gateway / nacos / prefix
	Deployment            string   `json:"deployment,omitempty"`
	Namespace             string   `json:"namespace,omitempty"`
	InterfaceCount        int      `json:"interface_count"`
	Entrances             []string `json:"entrances"`
	SamplePaths           []string `json:"sample_paths,omitempty"`
	TotalRequests         uint64   `json:"total_requests"`
	Availability          float64  `json:"availability"`
	ErrorRate             float64  `json:"error_rate"`
	SLO                   float64  `json:"slo"`
	ErrorBudgetRemaining  float64  `json:"error_budget_remaining"`
	BurnRate              float64  `json:"burn_rate"`
	LatencyAvg            float64  `json:"latency_avg"`
	LatencyP50            float64  `json:"latency_p50"`
	LatencyP75            float64  `json:"latency_p75"`
	LatencyP95            float64  `json:"latency_p95"`
	LatencyP99            float64  `json:"latency_p99"`
	Breach                bool     `json:"breach"`
	BudgetTotalRequests   uint64   `json:"budget_total_requests"`
	BudgetAllowedErrors   uint64   `json:"budget_allowed_errors"`
	BudgetConsumedErrors  uint64   `json:"budget_consumed_errors"`
	BudgetRemainingErrors int64    `json:"budget_remaining_errors"`
}

// interfaceBudget 单接口/服务 30 天预算窗口的请求计数
type interfaceBudget struct {
	total   uint64
	success uint64
}

// GetInterfaceSLOs 从分钟级预聚表按接口聚合 SLA/SLO 明细（兼容无 service 过滤的调用）
func (c *ClickHouseService) GetInterfaceSLOs(domain, timeRange string, limit int) ([]InterfaceSLOItem, error) {
	return c.GetInterfaceSLOsFiltered(domain, "", timeRange, limit)
}

// GetInterfaceSLOsContext 在调用方上下文内按接口聚合 SLA/SLO 明细
func (c *ClickHouseService) GetInterfaceSLOsContext(ctx context.Context, domain, timeRange string, limit int) ([]InterfaceSLOItem, error) {
	return c.GetInterfaceSLOsWithPathContext(ctx, domain, "", "", timeRange, limit)
}

// GetInterfaceSLOsFiltered 从分钟级预聚表按接口聚合 SLA/SLO 明细（支持按域名及所属微服务过滤）
func (c *ClickHouseService) GetInterfaceSLOsFiltered(domain, serviceFilter, timeRange string, limit int) ([]InterfaceSLOItem, error) {
	return c.GetInterfaceSLOsWithPath(domain, serviceFilter, "", timeRange, limit)
}

// GetInterfaceSLOsFilteredContext 在调用方上下文内按接口聚合 SLA/SLO 明细（支持按域名及所属微服务过滤）
func (c *ClickHouseService) GetInterfaceSLOsFilteredContext(ctx context.Context, domain, serviceFilter, timeRange string, limit int) ([]InterfaceSLOItem, error) {
	return c.GetInterfaceSLOsWithPathContext(ctx, domain, serviceFilter, "", timeRange, limit)
}

// GetInterfaceSLOsWithPath 从分钟级预聚表按接口聚合 SLA/SLO 明细（支持按域名、所属微服务及精确路径 pathFilter 过滤；
// 当显式指定 pathFilter 时不过滤 total < 5 且不受全量 Top100 截断限制，确保告警深链下钻始终能命中目标接口）
func (c *ClickHouseService) GetInterfaceSLOsWithPath(domain, serviceFilter, pathFilter, timeRange string, limit int) ([]InterfaceSLOItem, error) {
	ctx, cancel := ContextHelper.WithLongTimeout()
	defer cancel()
	return c.GetInterfaceSLOsWithPathContext(ctx, domain, serviceFilter, pathFilter, timeRange, limit)
}

// GetInterfaceSLOsWithPathContext 在调用方上下文内按接口聚合 SLA/SLO 明细（支持按域名、所属微服务及精确路径过滤）
func (c *ClickHouseService) GetInterfaceSLOsWithPathContext(ctx context.Context, domain, serviceFilter, pathFilter, timeRange string, limit int) ([]InterfaceSLOItem, error) {
	return c.cachedGetInterfaceSLOsWithPath(ctx, domain, serviceFilter, pathFilter, timeRange, limit)
}

func (c *ClickHouseService) computeInterfaceSLOsWithPath(ctx context.Context, domain, serviceFilter, pathFilter string, start, end time.Time, limit int, settings MonitorSLASettings, _ bool) ([]InterfaceSLOItem, error) {
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	domClause, domArgs := c.buildDomainScopeSQL(domain)

	// 1. 所选窗口的接口级指标（未指定精确路径时用 total >= 5 过滤扫描器偶发噪声；显式指定路径时保留 total > 0）
	query := `
		SELECT
			domain,
			path,
			sum(total_requests)   AS total,
			sum(success_requests) AS success,
			sum(responsetime_sum) AS rt_sum,
			quantilesMerge(0.50, 0.75, 0.95, 0.99)(responsetime_state) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path != ''
	`
	args := []interface{}{start, end}
	query += domClause
	args = append(args, domArgs...)
	if pathFilter != "" {
		query += " AND path = ?"
		args = append(args, pathFilter)
		query += " GROUP BY domain, path HAVING total > 0"
	} else {
		query += wsClause
		args = append(args, wsArgs...)
		query += " GROUP BY domain, path HAVING total >= 5"
	}

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询接口 SLO 明细失败: %w", err)
	}
	defer rows.Close()

	var (
		rawItems   []InterfaceSLOItem
		rawSuccess []uint64
	)
	uniquePaths := make([]string, 0, 128)
	seenPath := make(map[string]struct{}, 128)

	for rows.Next() {
		var (
			it    InterfaceSLOItem
			rtSum float64
			qs    []float64
		)
		var total, success uint64
		if err := rows.Scan(&it.Domain, &it.Path, &total, &success, &rtSum, &qs); err != nil {
			return nil, fmt.Errorf("扫描接口 SLO 明细失败: %w", err)
		}
		it.TotalRequests = total
		if total > 0 {
			it.Availability = sanitizeFloat(float64(success) / float64(total))
			if total > success {
				it.ErrorRate = sanitizeFloat(float64(total-success) / float64(total))
			}
			it.Err5xxRate = it.ErrorRate
			it.LatencyAvg = sanitizeFloat(rtSum / float64(total))
		}
		if len(qs) == 4 {
			it.LatencyP50 = sanitizeFloat(qs[0])
			it.LatencyP75 = sanitizeFloat(qs[1])
			it.LatencyP95 = sanitizeFloat(qs[2])
			it.LatencyP99 = sanitizeFloat(qs[3])
		}
		it.SLO = sanitizeFloat(c.getDomainSLO(it.Domain))
		if maxErrRate := 1.0 - it.SLO; maxErrRate > 0 && total > 0 {
			it.BurnRate = sanitizeFloat(it.ErrorRate / maxErrRate)
		}
		rawItems = append(rawItems, it)
		rawSuccess = append(rawSuccess, success)
		if _, ok := seenPath[it.Path]; !ok {
			seenPath[it.Path] = struct{}{}
			uniquePaths = append(uniquePaths, it.Path)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 为接口补充微服务归属（并支持按 serviceFilter 过滤）
	attrMap := GlobalSLAServiceResolver().ResolvePaths(ctx, uniquePaths)
	items := make([]InterfaceSLOItem, 0, len(rawItems))
	itemSuccess := make([]uint64, 0, len(rawItems))
	for i, it := range rawItems {
		if attr, ok := attrMap[it.Path]; ok {
			it.Service = attr.Service
		}
		if serviceFilter != "" && it.Service != serviceFilter {
			continue
		}
		items = append(items, it)
		itemSuccess = append(itemSuccess, rawSuccess[i])
	}

	if len(items) == 0 {
		return []InterfaceSLOItem{}, nil
	}

	// 2. 30 天预算窗口：30d 窗口直接复用 Step 1 计数；其余窗口按可见接口路径集定点批量查询
	budgets := make(map[string]interfaceBudget, len(items))
	if end.Sub(start) >= 30*24*time.Hour {
		for i, it := range items {
			budgets[interfaceKey(it.Domain, it.Path)] = interfaceBudget{total: it.TotalRequests, success: itemSuccess[i]}
		}
	} else {
		targetPaths := make([]string, 0, len(items))
		for _, it := range items {
			targetPaths = append(targetPaths, it.Path)
		}
		var bErr error
		budgets, bErr = c.queryInterfaceBudgets30d(ctx, end, domain, targetPaths, false, false)
		if bErr != nil {
			return nil, fmt.Errorf("查询接口预算窗口计数失败: %w", bErr)
		}
	}

	// 3. 合并计算预算剩余、请求数账本与达标状态
	for i := range items {
		it := &items[i]
		it.ErrorBudgetRemaining = 1.0
		if b, ok := budgets[interfaceKey(it.Domain, it.Path)]; ok && b.total > 0 {
			it.BudgetTotalRequests = b.total
			if b.total > b.success {
				it.BudgetConsumedErrors = b.total - b.success
			}
			maxAllowedErrors := float64(b.total) * (1.0 - it.SLO)
			it.BudgetAllowedErrors = uint64(math.Floor(maxAllowedErrors))
			it.BudgetRemainingErrors = int64(it.BudgetAllowedErrors) - int64(it.BudgetConsumedErrors)
			if maxAllowedErrors > 0 {
				it.ErrorBudgetRemaining = sanitizeFloat((maxAllowedErrors - float64(it.BudgetConsumedErrors)) / maxAllowedErrors)
			}
		}
		it.Breach = it.ErrorBudgetRemaining < 0 || it.Availability < it.SLO
	}

	sortInterfaceSLOItems(items)
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

// GetServicePaths 查询某时间范围内归属到指定微服务的全部活跃 URL 路径（供服务级概览/趋势/请求明细下钻使用）
func (c *ClickHouseService) GetServicePaths(ctx context.Context, domain, serviceName, timeRange string) ([]string, error) {
	if c.conn == nil || strings.TrimSpace(serviceName) == "" {
		return nil, nil
	}
	start, end, _ := slaTimeRangeCacheWindow(timeRange, time.Now())
	allPaths, err := c.listActivePaths(ctx, start, end, domain, 10000)
	if err != nil {
		return nil, err
	}
	attrMap := GlobalSLAServiceResolver().ResolvePaths(ctx, allPaths)
	var matched []string
	for _, p := range allPaths {
		if attr, ok := attrMap[p]; ok && attr.Service == serviceName {
			matched = append(matched, p)
		}
	}
	return matched, nil
}

// listActivePaths 查询时间窗口内按请求量倒序的活跃路径列表（自动过滤 WebSocket，并接入共享缓存）
func (c *ClickHouseService) listActivePaths(ctx context.Context, start, end time.Time, domain string, maxPaths int) ([]string, error) {
	return c.cachedListActivePaths(ctx, start, end, domain, maxPaths)
}

func (c *ClickHouseService) queryActivePaths(ctx context.Context, start, end time.Time, domain string, maxPaths int, settings MonitorSLASettings) ([]string, error) {
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)

	query := `
		SELECT path, sum(total_requests) AS total
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path != ''
	`
	args := []interface{}{start, end}
	domClause, domArgs := c.buildDomainScopeSQL(domain)
	query += domClause
	args = append(args, domArgs...)
	query += wsClause
	args = append(args, wsArgs...)
	query += " GROUP BY path HAVING total > 0 ORDER BY total DESC LIMIT ?"
	args = append(args, maxPaths)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询活跃路径失败: %w", err)
	}
	defer rows.Close()

	paths := make([]string, 0)
	for rows.Next() {
		var p string
		var total uint64
		if err := rows.Scan(&p, &total); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}

// GetServiceSLOs 按微服务粒度精确聚合 SLA 指标（在 ClickHouse 侧用 quantilesMerge 合并同服务下全部路径与入口的分位桶）
func (c *ClickHouseService) GetServiceSLOs(domain, timeRange string, limit int) ([]ServiceSLOItem, error) {
	ctx, cancel := ContextHelper.WithLongTimeout()
	defer cancel()
	return c.GetServiceSLOsContext(ctx, domain, timeRange, limit)
}

// GetServiceSLOsContext 在调用方上下文内按微服务粒度精确聚合 SLA 指标
func (c *ClickHouseService) GetServiceSLOsContext(ctx context.Context, domain, timeRange string, limit int) ([]ServiceSLOItem, error) {
	return c.cachedGetServiceSLOs(ctx, domain, timeRange, limit)
}

func (c *ClickHouseService) computeServiceSLOs(ctx context.Context, domain string, start, end time.Time, limit int, settings MonitorSLASettings, _ bool) ([]ServiceSLOItem, error) {

	activePaths, err := c.listActivePaths(ctx, start, end, domain, 10000)
	if err != nil {
		return nil, err
	}
	if len(activePaths) == 0 {
		return []ServiceSLOItem{}, nil
	}

	resolver := GlobalSLAServiceResolver()
	attrMap := resolver.ResolvePaths(ctx, activePaths)
	if len(attrMap) == 0 {
		return []ServiceSLOItem{}, nil
	}

	pathToService := make(map[string]string, len(attrMap))
	svcMeta := make(map[string]ServiceAttribution)
	svcPaths := make(map[string][]string)
	sourcePriority := map[string]int{"custom": 4, "gateway": 3, "nacos": 2, "prefix": 1}

	// activePaths 已按请求量倒序排列，因此追加进 svcPaths 的前几条天然是该服务的核心高频接口
	for _, p := range activePaths {
		attr, ok := attrMap[p]
		if !ok || attr.Service == "" {
			continue
		}
		pathToService[p] = attr.Service
		svcPaths[attr.Service] = append(svcPaths[attr.Service], p)
		if cur, exists := svcMeta[attr.Service]; !exists || sourcePriority[attr.Source] > sourcePriority[cur.Source] {
			svcMeta[attr.Service] = attr
		}
	}
	batches := partitionServicePathBatches(pathToService, maxPathsPerServiceBatch)
	if len(batches) == 0 {
		return []ServiceSLOItem{}, nil
	}

	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	domClause, domArgs := c.buildDomainScopeSQL(domain)
	qCtx := withLargeQueryCtx(ctx)

	buildScopeWhere := func(winStart, winEnd time.Time, batchPaths []string) (string, []interface{}) {
		w := " WHERE minute >= ? AND minute < ? AND path IN ?"
		a := []interface{}{winStart, winEnd, batchPaths}
		w += domClause
		a = append(a, domArgs...)
		w += wsClause
		a = append(a, wsArgs...)
		return w, a
	}

	// 1. 所选时间窗微服务聚合（按完整微服务分批查询，精确合并 quantilesState 且防 SQL 超长）
	items := make([]ServiceSLOItem, 0)
	svcWinBudget := make(map[string]interfaceBudget)
	sloTarget := c.getDomainSLO(domain)

	for _, batch := range batches {
		winWhere, winWhereArgs := buildScopeWhere(start, end, batch.Paths)
		query := `
			SELECT
				transform(path, ?, ?, '') AS service,
				sum(total_requests)   AS total,
				sum(success_requests) AS success,
				sum(responsetime_sum) AS rt_sum,
				quantilesMerge(0.50, 0.75, 0.95, 0.99)(responsetime_state) AS qs,
				groupUniqArray(domain) AS entrances
			FROM nginxlogs.nginx_access_agg_1m` + winWhere + `
			GROUP BY service
			HAVING service != '' AND total > 0
		`
		qArgs := append([]interface{}{batch.Paths, batch.Svcs}, winWhereArgs...)

		rows, err := c.conn.Query(qCtx, query, qArgs...)
		if err != nil {
			return nil, fmt.Errorf("查询微服务 SLA 明细失败: %w", err)
		}

		for rows.Next() {
			var (
				svc       string
				total     uint64
				success   uint64
				rtSum     float64
				qs        []float64
				entrances []string
			)
			if err := rows.Scan(&svc, &total, &success, &rtSum, &qs, &entrances); err != nil {
				rows.Close()
				return nil, fmt.Errorf("扫描微服务 SLA 明细失败: %w", err)
			}
			meta := svcMeta[svc]
			allSvcPaths := svcPaths[svc]
			sample := allSvcPaths
			if len(sample) > 5 {
				sample = sample[:5]
			}
			cleanEntrances := make([]string, 0, len(entrances))
			for _, d := range entrances {
				if trimmed := strings.TrimSpace(d); trimmed != "" {
					cleanEntrances = append(cleanEntrances, trimmed)
				}
			}
			sort.Strings(cleanEntrances)

			it := ServiceSLOItem{
				Service:              svc,
				Source:               meta.Source,
				Deployment:           meta.Deployment,
				Namespace:            meta.Namespace,
				InterfaceCount:       len(allSvcPaths),
				Entrances:            cleanEntrances,
				SamplePaths:          sample,
				TotalRequests:        total,
				SLO:                  sanitizeFloat(sloTarget),
				ErrorBudgetRemaining: 1.0,
			}
			if total > 0 {
				it.Availability = sanitizeFloat(float64(success) / float64(total))
				if total > success {
					it.ErrorRate = sanitizeFloat(float64(total-success) / float64(total))
				}
				it.LatencyAvg = sanitizeFloat(rtSum / float64(total))
			}
			if len(qs) == 4 {
				it.LatencyP50 = sanitizeFloat(qs[0])
				it.LatencyP75 = sanitizeFloat(qs[1])
				it.LatencyP95 = sanitizeFloat(qs[2])
				it.LatencyP99 = sanitizeFloat(qs[3])
			}
			if maxErr := 1.0 - it.SLO; maxErr > 0 && total > 0 {
				it.BurnRate = sanitizeFloat(it.ErrorRate / maxErr)
			}
			svcWinBudget[svc] = interfaceBudget{total: total, success: success}
			items = append(items, it)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	// 2. 30 天错误预算窗口：30d 窗口直接复用 Step 1 计数；其余窗口按微服务批次直查 ClickHouse 聚合
	var budgets map[string]interfaceBudget
	if end.Sub(start) >= 30*24*time.Hour {
		budgets = svcWinBudget
	} else {
		alignedBudgetEnd := AlignTimeWindowEnd(end, 5*time.Minute)
		budgetStart := alignedBudgetEnd.Add(-30 * 24 * time.Hour)
		budgets = make(map[string]interfaceBudget, len(items))
		for _, batch := range batches {
			bWhere, bWhereArgs := buildScopeWhere(budgetStart, alignedBudgetEnd, batch.Paths)
			bQuery := `
				SELECT
					transform(path, ?, ?, '') AS service,
					sum(total_requests)   AS total,
					sum(success_requests) AS success
				FROM nginxlogs.nginx_access_agg_1m` + bWhere + `
				GROUP BY service
				HAVING service != '' AND total > 0
			`
			bArgs := append([]interface{}{batch.Paths, batch.Svcs}, bWhereArgs...)
			if bRows, bErr := c.conn.Query(qCtx, bQuery, bArgs...); bErr == nil {
				for bRows.Next() {
					var svc string
					var b interfaceBudget
					if scanErr := bRows.Scan(&svc, &b.total, &b.success); scanErr == nil {
						budgets[svc] = b
					}
				}
				bRows.Close()
			}
		}
	}
	for i := range items {
		it := &items[i]
		if b, ok := budgets[it.Service]; ok && b.total > 0 {
			it.BudgetTotalRequests = b.total
			if b.total > b.success {
				it.BudgetConsumedErrors = b.total - b.success
			}
			maxAllowedErrors := float64(b.total) * (1.0 - it.SLO)
			it.BudgetAllowedErrors = uint64(math.Floor(maxAllowedErrors))
			it.BudgetRemainingErrors = int64(it.BudgetAllowedErrors) - int64(it.BudgetConsumedErrors)
			if maxAllowedErrors > 0 {
				it.ErrorBudgetRemaining = sanitizeFloat((maxAllowedErrors - float64(it.BudgetConsumedErrors)) / maxAllowedErrors)
			}
		}
		it.Breach = it.ErrorBudgetRemaining < 0 || it.Availability < it.SLO
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Breach != items[j].Breach {
			return items[i].Breach
		}
		if items[i].ErrorRate != items[j].ErrorRate {
			return items[i].ErrorRate > items[j].ErrorRate
		}
		return items[i].TotalRequests > items[j].TotalRequests
	})
	if len(items) > limit {
		items = items[:limit]
	}
	if items == nil {
		items = []ServiceSLOItem{}
	}
	return items, nil
}

// sortInterfaceSLOItems 排序接口 SLO 明细：违约接口始终置顶，其次按燃烧率降序、预算剩余升序、请求量降序
func sortInterfaceSLOItems(items []InterfaceSLOItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Breach != items[j].Breach {
			return items[i].Breach
		}
		if items[i].BurnRate != items[j].BurnRate {
			return items[i].BurnRate > items[j].BurnRate
		}
		if items[i].ErrorBudgetRemaining != items[j].ErrorBudgetRemaining {
			return items[i].ErrorBudgetRemaining < items[j].ErrorBudgetRemaining
		}
		return items[i].TotalRequests > items[j].TotalRequests
	})
}

// BurnRateWindow 单条多窗口多燃烧率规则的当前评估结果
type BurnRateWindow struct {
	Name          string  `json:"name"`
	LongWindow    string  `json:"long_window"`
	ShortWindow   string  `json:"short_window"`
	Factor        float64 `json:"factor"`
	Severity      string  `json:"severity"`
	SpeedDesc     string  `json:"speed_desc"`
	LongBurn      float64 `json:"long_burn"`
	ShortBurn     float64 `json:"short_burn"`
	LongRequests  uint64  `json:"long_requests"`
	ShortRequests uint64  `json:"short_requests"`
	MinRequests   uint64  `json:"min_requests"`
	Triggered     bool    `json:"triggered"`
}

// fmtWindow 时间窗展示格式：天/小时/分钟（如 72h → 3d）
func fmtWindow(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	}
	if d >= time.Hour && d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

// evaluateBurnRateWindow 纯函数：结合最小样本门槛与长短窗燃烧率计算单条规则评估结果
func evaluateBurnRateWindow(rule burnRateRule, longM, shortM *AggInterfaceMetrics, slo float64, baseMinReq uint64, baseWindow time.Duration) BurnRateWindow {
	longBurn := burnRate(longM, slo)
	shortBurn := burnRate(shortM, slo)
	minLong := scaleMinRequests(baseMinReq, rule.longWindow, baseWindow)
	minShort := scaleMinRequests(baseMinReq, rule.shortWindow, baseWindow)
	var longReqs, shortReqs uint64
	if longM != nil {
		longReqs = longM.TotalRequests
	}
	if shortM != nil {
		shortReqs = shortM.TotalRequests
	}
	triggered := longReqs >= minLong &&
		shortReqs >= minShort &&
		longBurn >= rule.factor &&
		shortBurn >= rule.factor

	return BurnRateWindow{
		Name:          rule.name,
		LongWindow:    fmtWindow(rule.longWindow),
		ShortWindow:   fmtWindow(rule.shortWindow),
		Factor:        rule.factor,
		Severity:      rule.severity,
		SpeedDesc:     rule.speedDesc,
		LongBurn:      longBurn,
		ShortBurn:     shortBurn,
		LongRequests:  longReqs,
		ShortRequests: shortReqs,
		MinRequests:   minLong,
		Triggered:     triggered,
	}
}

// GetBurnRateWindows 按 4 条多窗口多燃烧率规则评估当前错误预算燃烧态势（统一 2xx/3xx 口径并过滤 WebSocket）
func (c *ClickHouseService) GetBurnRateWindows(domain, path string) ([]BurnRateWindow, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return c.GetBurnRateWindowsContext(ctx, domain, path)
}

// GetBurnRateWindowsContext 在调用方上下文内按 4 条多窗口多燃烧率规则评估当前错误预算燃烧态势
func (c *ClickHouseService) GetBurnRateWindowsContext(ctx context.Context, domain, path string) ([]BurnRateWindow, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}

	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, DefaultTimeout)
	defer cancel()
	now := time.Now().Truncate(time.Minute).Add(-time.Minute)

	baseWindow := 5 * time.Minute
	baseMinReq := uint64(30)
	if c.config != nil {
		if c.config.NginxAlert.TimeWindow > 0 {
			baseWindow = time.Duration(c.config.NginxAlert.TimeWindow) * time.Minute
		}
		if c.config.NginxAlert.MinRequests > 0 {
			baseMinReq = uint64(c.config.NginxAlert.MinRequests)
		}
	}

	settings := c.currentSLASettings()
	if path != "" && settings.IsPathExcluded(path) {
		slo := c.getDomainSLO(domain)
		out := make([]BurnRateWindow, 0, len(nginxBurnRateRules))
		for _, rule := range nginxBurnRateRules {
			out = append(out, evaluateBurnRateWindow(rule, &AggInterfaceMetrics{}, &AggInterfaceMetrics{}, slo, baseMinReq, baseWindow))
		}
		return out, nil
	}

	selects := ""
	var args []interface{}
	var maxWindow time.Duration
	for i, rule := range nginxBurnRateRules {
		for j, w := range []time.Duration{rule.longWindow, rule.shortWindow} {
			if w > maxWindow {
				maxWindow = w
			}
			selects += fmt.Sprintf("sumIf(total_requests, minute >= ?) AS t%d_%d, sumIf(success_requests, minute >= ?) AS s%d_%d, ", i, j, i, j)
			args = append(args, now.Add(-w), now.Add(-w))
		}
	}
	query := fmt.Sprintf(`
		SELECT %s count() AS _rows
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ?
	`, selects)
	args = append(args, now.Add(-maxWindow), now)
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

	dest := make([]interface{}, 0, len(nginxBurnRateRules)*4+1)
	counts := make([]uint64, len(nginxBurnRateRules)*4)
	for i := range counts {
		dest = append(dest, &counts[i])
	}
	var rowCount uint64
	dest = append(dest, &rowCount)
	if err := c.conn.QueryRow(ctx, query, args...).Scan(dest...); err != nil {
		return nil, fmt.Errorf("查询燃烧率窗口计数失败: %w", err)
	}

	slo := c.getDomainSLO(domain)
	out := make([]BurnRateWindow, 0, len(nginxBurnRateRules))
	for i, rule := range nginxBurnRateRules {
		longM := &AggInterfaceMetrics{TotalRequests: counts[i*4], SuccessRequests: counts[i*4+1]}
		shortM := &AggInterfaceMetrics{TotalRequests: counts[i*4+2], SuccessRequests: counts[i*4+3]}
		out = append(out, evaluateBurnRateWindow(rule, longM, shortM, slo, baseMinReq, baseWindow))
	}
	return out, nil
}
