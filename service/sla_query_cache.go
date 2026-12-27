package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	slaQueryCacheDomain    = "sla"
	maxPathsPerBudgetBatch = 1000
)

type slaCtxKey int

const (
	slaNoCacheCtxKey slaCtxKey = iota + 1
	slaServiceHintCtxKey
)

// SLAErrorBudgetCount 记录单个 (domain, path) 在 30 天错误预算窗口内的请求总数与成功数。
type SLAErrorBudgetCount struct {
	Total   uint64 `json:"total"`
	Success uint64 `json:"success"`
}

// WithSLANoCache 在 context 中注入强刷标记（?nocache=1 时跳过缓存读取并回填）。
func WithSLANoCache(ctx context.Context, noCache bool) context.Context {
	if ctx == nil {
		ctx = context.TODO()
	}
	if !noCache {
		return ctx
	}
	return context.WithValue(ctx, slaNoCacheCtxKey, true)
}

func slaNoCacheFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(slaNoCacheCtxKey).(bool)
	return v
}

// WithSLAServiceHint 在 context 中记录调用方筛选的微服务名，确保按服务过滤的缓存键具备显式维度。
func WithSLAServiceHint(ctx context.Context, serviceName string) context.Context {
	trimmed := strings.TrimSpace(serviceName)
	if trimmed == "" || ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, slaServiceHintCtxKey, trimmed)
}

func slaServiceHintFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(slaServiceHintCtxKey).(string)
	return v
}

func ensureBoundedSLAContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if ctx == nil {
		return ContextHelper.WithCustomTimeout(timeout)
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return ContextHelper.FromParent(ctx, timeout)
}

func slaTimeRangeDuration(timeRange string) time.Duration {
	switch timeRange {
	case "1h":
		return time.Hour
	case "6h":
		return 6 * time.Hour
	case "24h":
		return 24 * time.Hour
	case "7d":
		return 7 * 24 * time.Hour
	case "30d":
		return 30 * 24 * time.Hour
	default:
		return time.Hour
	}
}

func slaTimeRangeCacheWindow(timeRange string, now time.Time) (start, alignedEnd time.Time, ttl time.Duration) {
	dur := slaTimeRangeDuration(timeRange)
	bucket := time.Minute
	ttl = 60 * time.Second
	if dur >= 24*time.Hour {
		bucket = 5 * time.Minute
		ttl = 5 * time.Minute
	}
	alignedEnd = AlignTimeWindowEnd(now, bucket)
	return alignedEnd.Add(-dur), alignedEnd, ttl
}

func (c *ClickHouseService) domainAllowlistSignature() string {
	if c == nil || c.config == nil || len(c.config.Monitor.DomainAllowlist) == 0 {
		return ""
	}
	return HashQueryParts(c.config.Monitor.DomainAllowlist...)
}

func slaWSFilterSignature(settings MonitorSLASettings) string {
	parts := make([]string, 0, 2+len(settings.WebSocketPaths)+len(settings.IgnoredPaths))
	parts = append(parts, strconv.FormatBool(settings.IgnoreWebSocket))
	parts = append(parts, settings.WebSocketPaths...)
	parts = append(parts, "--ignored--")
	parts = append(parts, settings.IgnoredPaths...)
	return HashQueryParts(parts...)
}

func slaAlertEvalSettingsSignature(settings MonitorSLASettings) string {
	raw, err := json.Marshal(settings)
	if err != nil {
		return slaWSFilterSignature(settings)
	}
	return HashQueryParts(string(raw))
}

func slaPathsSignature(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	cp := append([]string(nil), paths...)
	sort.Strings(cp)
	return HashQueryParts(cp...)
}

func querySLACache[T any](
	ctx context.Context,
	name string,
	keyParts []string,
	ttl time.Duration,
	computeTimeout time.Duration,
	fn func(context.Context) (T, error),
) (T, error) {
	return QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain:         slaQueryCacheDomain,
		Name:           name,
		KeyParts:       keyParts,
		TTL:            ttl,
		NoCache:        slaNoCacheFromContext(ctx),
		ComputeTimeout: computeTimeout,
	}, fn)
}

func uniqueSortedNonEmptyPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func matchDomainScope(candidateDomain, scopeDomain string) bool {
	if scopeDomain == EmptyDomainSentinel {
		return candidateDomain == ""
	}
	if scopeDomain != "" {
		return candidateDomain == scopeDomain
	}
	return true
}

func (c *ClickHouseService) domainMatchesAllowlist(domain string) bool {
	d := strings.TrimSpace(domain)
	if d == "" || d == EmptyDomainSentinel {
		return false
	}
	if c == nil || c.config == nil || len(c.config.Monitor.DomainAllowlist) == 0 {
		return true
	}
	for _, suffix := range c.config.Monitor.DomainAllowlist {
		if suffix == "" {
			continue
		}
		if d == suffix || strings.HasSuffix(d, "."+suffix) {
			return true
		}
	}
	return false
}

func (c *ClickHouseService) budget30dCacheScope(domain string) string {
	d := strings.TrimSpace(domain)
	if d == "" || c == nil || c.config == nil || len(c.config.Monitor.DomainAllowlist) == 0 {
		return ""
	}
	if d != EmptyDomainSentinel && c.domainMatchesAllowlist(d) {
		return ""
	}
	return d
}

func (c *ClickHouseService) budget30dDomainsCacheOpts(now time.Time, scopeDomain string, settings MonitorSLASettings, noCache bool) (time.Time, QueryCacheOpts) {
	alignedEnd := AlignTimeWindowEnd(now, 5*time.Minute)
	keyParts := []string{
		alignedEnd.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	if scopeDomain != "" {
		keyParts = append(keyParts, "scope:"+scopeDomain)
	}
	return alignedEnd, QueryCacheOpts{
		Domain:         slaQueryCacheDomain,
		Name:           "budget30d_domains",
		KeyParts:       keyParts,
		TTL:            6 * time.Minute,
		NoCache:        noCache,
		ComputeTimeout: LongTimeout,
	}
}

func (c *ClickHouseService) tryReadSharedDomainBudget30d(ctx context.Context, now time.Time, settings MonitorSLASettings, noCache bool) (map[string]SLAErrorBudgetCount, bool) {
	return c.tryReadSharedDomainBudget30dForScope(ctx, now, "", settings, noCache)
}

func (c *ClickHouseService) tryReadSharedDomainBudget30dForScope(ctx context.Context, now time.Time, domain string, settings MonitorSLASettings, noCache bool) (map[string]SLAErrorBudgetCount, bool) {
	if noCache {
		return nil, false
	}
	scopeDomain := c.budget30dCacheScope(domain)
	_, opts := c.budget30dDomainsCacheOpts(now, scopeDomain, settings, false)
	ver := QueryCacheDomainVersion(ctx, opts.Domain)
	if ver == "" {
		return nil, false
	}
	cacheKey := store.RedisKeyQueryCache(opts.Domain, opts.Name, ver, HashQueryParts(opts.KeyParts...))
	res, ok := QueryCacheReadRaw[map[string]SLAErrorBudgetCount](ctx, cacheKey)
	if !ok || res.Data == nil {
		return nil, false
	}
	return res.Data, true
}

func (c *ClickHouseService) getSharedDomainBudget30dForScope(ctx context.Context, now time.Time, domain string, settings MonitorSLASettings, noCache bool) (map[string]SLAErrorBudgetCount, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	scopeDomain := c.budget30dCacheScope(domain)
	alignedEnd, opts := c.budget30dDomainsCacheOpts(now, scopeDomain, settings, noCache)
	return QueryCacheGetOrCompute(ctx, opts, func(qCtx context.Context) (map[string]SLAErrorBudgetCount, error) {
		wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
		scopeClause, scopeArgs := c.buildDomainScopeSQL(scopeDomain)
		query := `
			SELECT
				domain,
				sum(total_requests)   AS total,
				sum(success_requests) AS success
			FROM nginxlogs.nginx_access_agg_1m
			WHERE minute >= ? AND minute < ?` + scopeClause + wsClause + `
			GROUP BY domain
		`
		args := make([]interface{}, 0, 2+len(scopeArgs)+len(wsArgs))
		args = append(args, alignedEnd.Add(-30*24*time.Hour), alignedEnd)
		args = append(args, scopeArgs...)
		args = append(args, wsArgs...)

		rows, err := c.conn.Query(qCtx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("查询30天分域共享预算失败: %w", err)
		}
		defer rows.Close()

		budgets := make(map[string]SLAErrorBudgetCount)
		for rows.Next() {
			var (
				d string
				b SLAErrorBudgetCount
			)
			if err := rows.Scan(&d, &b.Total, &b.Success); err != nil {
				return nil, fmt.Errorf("扫描30天分域共享预算失败: %w", err)
			}
			budgets[d] = b
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return budgets, nil
	})
}

func aggregateDomainBudget30d(domainBudgets map[string]SLAErrorBudgetCount, domain string) *rawMetrics {
	out := &rawMetrics{}
	for d, b := range domainBudgets {
		if !matchDomainScope(d, domain) {
			continue
		}
		out.TotalRequests += b.Total
		out.SuccessRequests += b.Success
	}
	return out
}

func (c *ClickHouseService) fetchBudget30dForOverview(ctx context.Context, end time.Time, domain, path string, pathsFilter []string, settings MonitorSLASettings, noCache bool) (*rawMetrics, error) {
	if path == "" && len(pathsFilter) == 0 {
		domainBudgets, err := c.getSharedDomainBudget30dForScope(ctx, end, domain, settings, noCache)
		if err != nil {
			return nil, err
		}
		return aggregateDomainBudget30d(domainBudgets, domain), nil
	}
	return c.queryScopedBudget30dTotal(ctx, end, domain, path, pathsFilter)
}

func chunkStringBatches(items []string, batchSize int) [][]string {
	if len(items) == 0 {
		return nil
	}
	if batchSize <= 0 {
		batchSize = maxPathsPerBudgetBatch
	}
	batches := make([][]string, 0, (len(items)+batchSize-1)/batchSize)
	for i := 0; i < len(items); i += batchSize {
		hi := i + batchSize
		if hi > len(items) {
			hi = len(items)
		}
		batches = append(batches, items[i:hi])
	}
	return batches
}

func buildBatchPathFilter(ctx context.Context, batch []string) (context.Context, string, any) {
	if len(batch) == 1 {
		return ctx, " AND path = ?", batch[0]
	}
	return withLargeQueryCtx(ctx), " AND path IN ?", batch
}

func (c *ClickHouseService) queryScopedBudget30dTotal(ctx context.Context, end time.Time, domain, path string, pathsFilter []string) (*rawMetrics, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	alignedEnd := AlignTimeWindowEnd(end, 5*time.Minute)
	budgetStart := alignedEnd.Add(-30 * 24 * time.Hour)
	domClause, domArgs := c.buildDomainScopeSQL(domain)

	var pathBatches [][]string
	if path != "" {
		pathBatches = [][]string{{path}}
	} else {
		pathBatches = chunkStringBatches(uniqueSortedNonEmptyPaths(pathsFilter), maxPathsPerBudgetBatch)
	}

	out := &rawMetrics{}
	for _, batch := range pathBatches {
		qCtx, pathClause, pathArg := buildBatchPathFilter(ctx, batch)
		query := `
			SELECT
				sum(total_requests)   AS total,
				sum(success_requests) AS success
			FROM nginxlogs.nginx_access_agg_1m
			WHERE minute >= ? AND minute < ?` + domClause + pathClause
		args := make([]interface{}, 0, 3+len(domArgs))
		args = append(args, budgetStart, alignedEnd)
		args = append(args, domArgs...)
		args = append(args, pathArg)

		var total, success uint64
		if err := c.conn.QueryRow(qCtx, query, args...).Scan(&total, &success); err != nil {
			return nil, fmt.Errorf("查询30天定向预算计数失败: %w", err)
		}
		out.TotalRequests += total
		out.SuccessRequests += success
	}
	return out, nil
}

func (c *ClickHouseService) queryInterfaceBudgets30d(ctx context.Context, end time.Time, domain string, paths []string, excludeEmptyDomain, onlyWithErrors bool) (map[string]interfaceBudget, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	uniquePaths := uniqueSortedNonEmptyPaths(paths)
	if len(uniquePaths) == 0 {
		return map[string]interfaceBudget{}, nil
	}

	alignedEnd := AlignTimeWindowEnd(end, 5*time.Minute)
	budgetStart := alignedEnd.Add(-30 * 24 * time.Hour)
	domClause, domArgs := c.buildDomainScopeSQL(domain)
	extraDom := ""
	if excludeEmptyDomain {
		extraDom = " AND domain != ''"
	}
	havingClause := ""
	if onlyWithErrors {
		havingClause = " HAVING total > success"
	}

	budgets := make(map[string]interfaceBudget, len(uniquePaths))
	for _, batch := range chunkStringBatches(uniquePaths, maxPathsPerBudgetBatch) {
		qCtx, pathClause, pathArg := buildBatchPathFilter(ctx, batch)
		query := `
			SELECT
				domain,
				path,
				sum(total_requests)   AS total,
				sum(success_requests) AS success
			FROM nginxlogs.nginx_access_agg_1m
			WHERE minute >= ? AND minute < ?` + domClause + extraDom + pathClause + `
			GROUP BY domain, path` + havingClause
		args := make([]interface{}, 0, 3+len(domArgs))
		args = append(args, budgetStart, alignedEnd)
		args = append(args, domArgs...)
		args = append(args, pathArg)

		rows, err := c.conn.Query(qCtx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("查询30天接口预算计数失败: %w", err)
		}
		for rows.Next() {
			var (
				d, p string
				b    interfaceBudget
			)
			if err := rows.Scan(&d, &p, &b.total, &b.success); err != nil {
				rows.Close()
				return nil, fmt.Errorf("扫描30天接口预算计数失败: %w", err)
			}
			budgets[interfaceKey(d, p)] = b
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return budgets, nil
}

type cachedSLAAlertEvalEnvelope struct {
	DomainVer    string               `json:"domain_ver"`
	SettingsSig  string               `json:"settings_sig"`
	AllowlistSig string               `json:"allowlist_sig"`
	Summary      *SLAAlertEvalSummary `json:"summary"`
}

func publishSLAAlertEvalSummary(ctx context.Context, summary *SLAAlertEvalSummary, interval time.Duration) {
	publishSLAAlertEvalSummaryWithMeta(ctx, summary, interval, DefaultMonitorSLASettings(nil), "")
}

func publishSLAAlertEvalSummaryWithMeta(ctx context.Context, summary *SLAAlertEvalSummary, interval time.Duration, settings MonitorSLASettings, allowlistSig string) {
	if summary == nil {
		return
	}
	if interval <= 0 {
		interval = 60 * time.Second
	}
	version := QueryCacheDomainVersion(ctx, slaQueryCacheDomain)
	if version == "" {
		return
	}
	env := cachedSLAAlertEvalEnvelope{
		DomainVer:    version,
		SettingsSig:  slaAlertEvalSettingsSignature(settings),
		AllowlistSig: allowlistSig,
		Summary:      summary,
	}
	QueryCacheWriteRaw(ctx, store.RedisKeySLAAlertEvalSummary(), 2*interval, 1<<20, env)
}

func (n *NginxMonitorAlertService) evaluateCurrentRulesCached(ctx context.Context, domain string) (*SLAAlertEvalSummary, error) {
	if n == nil || n.clickhouseService == nil {
		return nil, fmt.Errorf("ClickHouse 服务未初始化")
	}
	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, 45*time.Second)
	defer cancel()

	domain = strings.TrimSpace(domain)
	noCache := slaNoCacheFromContext(ctx)
	settings := n.currentSettings()

	if domain == "" && !noCache && settings.AlertEnabled {
		if res, ok := QueryCacheReadRaw[cachedSLAAlertEvalEnvelope](ctx, store.RedisKeySLAAlertEvalSummary()); ok &&
			res.Data.DomainVer != "" &&
			res.Data.Summary != nil &&
			res.Data.DomainVer == QueryCacheDomainVersion(ctx, slaQueryCacheDomain) &&
			res.Data.SettingsSig == slaAlertEvalSettingsSignature(settings) &&
			res.Data.AllowlistSig == n.clickhouseService.domainAllowlistSignature() {
			return res.Data.Summary, nil
		}
	}

	alignedNow := AlignTimeWindowEnd(time.Now(), time.Minute).Add(-time.Minute)
	keyParts := []string{
		domain,
		alignedNow.Format(time.RFC3339),
		n.clickhouseService.domainAllowlistSignature(),
		slaAlertEvalSettingsSignature(settings),
	}
	return querySLACache(ctx, "alert_eval_v2", keyParts, time.Minute, 45*time.Second, func(qCtx context.Context) (*SLAAlertEvalSummary, error) {
		in, err := n.fetchSLAEvaluationInput(qCtx, alignedNow, settings, domain)
		if err != nil {
			return nil, err
		}
		_, summary := EvaluateSLASnapshot(qCtx, in)
		return summary, nil
	})
}

func (c *ClickHouseService) cachedGetOverviewWithPaths(ctx context.Context, domain, path string, pathsFilter []string, filterByPaths bool, timeRange string) (*MonitorOverview, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if filterByPaths && len(pathsFilter) == 0 && path == "" {
		slo := c.getDomainSLO(domain)
		return &MonitorOverview{
			Availability:         1.0,
			SLO:                  sanitizeFloat(slo),
			ErrorBudgetRemaining: 1.0,
		}, nil
	}
	settings := c.currentSLASettings()
	if path != "" && settings.IsPathExcluded(path) {
		slo := c.getDomainSLO(domain)
		return &MonitorOverview{
			Availability:         1.0,
			SLO:                  sanitizeFloat(slo),
			ErrorBudgetRemaining: 1.0,
		}, nil
	}

	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, LongTimeout)
	defer cancel()

	start, end, ttl := slaTimeRangeCacheWindow(timeRange, time.Now())
	noCache := slaNoCacheFromContext(ctx)
	keyParts := []string{
		domain,
		path,
		slaServiceHintFromContext(ctx),
		strconv.FormatBool(filterByPaths),
		slaPathsSignature(pathsFilter),
		timeRange,
		end.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "overview", keyParts, ttl, LongTimeout, func(qCtx context.Context) (*MonitorOverview, error) {
		return c.computeOverviewWithPaths(qCtx, domain, path, pathsFilter, filterByPaths, start, end, settings, noCache)
	})
}

func (c *ClickHouseService) cachedGetTrendWithPaths(ctx context.Context, domain, path string, pathsFilter []string, filterByPaths bool, timeRange, step string) ([]TrendDataPoint, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if filterByPaths && len(pathsFilter) == 0 && path == "" {
		return []TrendDataPoint{}, nil
	}
	settings := c.currentSLASettings()
	if path != "" && settings.IsPathExcluded(path) {
		return []TrendDataPoint{}, nil
	}

	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, DefaultTimeout)
	defer cancel()

	start, end, ttl := slaTimeRangeCacheWindow(timeRange, time.Now())
	resolvedStep, stepSeconds := resolveStep(timeRange, step)
	keyParts := []string{
		domain,
		path,
		slaServiceHintFromContext(ctx),
		strconv.FormatBool(filterByPaths),
		slaPathsSignature(pathsFilter),
		timeRange,
		resolvedStep,
		end.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "trend", keyParts, ttl, DefaultTimeout, func(qCtx context.Context) ([]TrendDataPoint, error) {
		return c.computeTrendWithPaths(qCtx, domain, path, pathsFilter, start, end, resolvedStep, stepSeconds, settings)
	})
}

func (c *ClickHouseService) cachedGetTop(ctx context.Context, domain, path, timeRange string) (*TopPathsResponse, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	settings := c.currentSLASettings()
	if path != "" && settings.IsPathExcluded(path) {
		return &TopPathsResponse{SlowPaths: []TopPathItem{}, ErrorPaths: []TopPathItem{}}, nil
	}

	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, DefaultTimeout)
	defer cancel()

	start, end, ttl := slaTimeRangeCacheWindow(timeRange, time.Now())
	keyParts := []string{
		"nostatic-v1",
		domain,
		path,
		timeRange,
		end.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "top", keyParts, ttl, DefaultTimeout, func(qCtx context.Context) (*TopPathsResponse, error) {
		return c.computeTop(qCtx, domain, path, start, end, settings)
	})
}

func (c *ClickHouseService) cachedGetMonitorDomains(ctx context.Context) ([]string, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, DefaultTimeout)
	defer cancel()

	settings := c.currentSLASettings()
	alignedEnd := AlignTimeWindowEnd(time.Now(), 5*time.Minute)
	keyParts := []string{
		alignedEnd.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "domains", keyParts, 10*time.Minute, DefaultTimeout, func(qCtx context.Context) ([]string, error) {
		return c.computeMonitorDomains(qCtx, settings)
	})
}

func (c *ClickHouseService) cachedGetMonitorPaths(ctx context.Context, domain string) ([]string, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, DefaultTimeout)
	defer cancel()

	settings := c.currentSLASettings()
	alignedEnd := AlignTimeWindowEnd(time.Now(), 5*time.Minute)
	keyParts := []string{
		domain,
		alignedEnd.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "paths", keyParts, 10*time.Minute, DefaultTimeout, func(qCtx context.Context) ([]string, error) {
		return c.computeMonitorPaths(qCtx, domain, settings)
	})
}

func (c *ClickHouseService) cachedGetDomainSLOSummaries(ctx context.Context, timeRange string) ([]DomainSLOSummary, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, LongTimeout)
	defer cancel()

	settings := c.currentSLASettings()
	start, end, ttl := slaTimeRangeCacheWindow(timeRange, time.Now())
	noCache := slaNoCacheFromContext(ctx)
	keyParts := []string{
		timeRange,
		end.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "domains_summary", keyParts, ttl, LongTimeout, func(qCtx context.Context) ([]DomainSLOSummary, error) {
		return c.computeDomainSLOSummaries(qCtx, start, end, settings, noCache)
	})
}

func (c *ClickHouseService) cachedGetInterfaceSLOsWithPath(ctx context.Context, domain, serviceFilter, pathFilter, timeRange string, limit int) ([]InterfaceSLOItem, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if limit <= 0 {
		limit = 50
	}
	pathFilter = strings.TrimSpace(pathFilter)
	settings := c.currentSLASettings()
	if pathFilter != "" && settings.IsPathExcluded(pathFilter) {
		return []InterfaceSLOItem{}, nil
	}

	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, LongTimeout)
	defer cancel()

	start, end, ttl := slaTimeRangeCacheWindow(timeRange, time.Now())
	noCache := slaNoCacheFromContext(ctx)
	keyParts := []string{
		domain,
		serviceFilter,
		pathFilter,
		timeRange,
		strconv.Itoa(limit),
		end.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "interfaces", keyParts, ttl, LongTimeout, func(qCtx context.Context) ([]InterfaceSLOItem, error) {
		return c.computeInterfaceSLOsWithPath(qCtx, domain, serviceFilter, pathFilter, start, end, limit, settings, noCache)
	})
}

func (c *ClickHouseService) cachedListActivePaths(ctx context.Context, start, end time.Time, domain string, maxPaths int) ([]string, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if maxPaths <= 0 {
		maxPaths = 10000
	}
	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, DefaultTimeout)
	defer cancel()

	settings := c.currentSLASettings()
	ttl := 60 * time.Second
	if end.Sub(start) > 6*time.Hour {
		ttl = 5 * time.Minute
	}
	keyParts := []string{
		domain,
		start.UTC().Format(time.RFC3339),
		end.UTC().Format(time.RFC3339),
		strconv.Itoa(maxPaths),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "active_paths", keyParts, ttl, DefaultTimeout, func(qCtx context.Context) ([]string, error) {
		return c.queryActivePaths(qCtx, start, end, domain, maxPaths, settings)
	})
}

func (c *ClickHouseService) cachedGetServiceSLOs(ctx context.Context, domain, timeRange string, limit int) ([]ServiceSLOItem, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if limit <= 0 {
		limit = 100
	}
	var cancel context.CancelFunc
	ctx, cancel = ensureBoundedSLAContext(ctx, LongTimeout)
	defer cancel()

	settings := c.currentSLASettings()
	start, end, ttl := slaTimeRangeCacheWindow(timeRange, time.Now())
	noCache := slaNoCacheFromContext(ctx)
	keyParts := []string{
		domain,
		timeRange,
		strconv.Itoa(limit),
		end.Format(time.RFC3339),
		c.domainAllowlistSignature(),
		slaWSFilterSignature(settings),
	}
	return querySLACache(ctx, "services", keyParts, ttl, LongTimeout, func(qCtx context.Context) ([]ServiceSLOItem, error) {
		return c.computeServiceSLOs(qCtx, domain, start, end, limit, settings, noCache)
	})
}
