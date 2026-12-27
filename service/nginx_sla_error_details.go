package service

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	slowCancellationMinSeconds = 1.0
	// fastCancellationMaxSeconds 客户端在 <100ms 内主动中断请求（如前端路由切换/重复挂载取消），不计入持续 499 取消率告警
	fastCancellationMaxSeconds = 0.1
)

// SLABucketErrorDetails 保留每个入口/路径/短窗的失败状态码与客户端取消计数。
type SLABucketErrorDetails struct {
	CancelledRequests     uint64
	SlowCancelledRequests uint64
	FastCancelledRequests uint64
	StatusCounts          map[int]uint64
}

// attachSLAErrorDetails 按现有接口桶匹配明细，并按服务归属合并跨入口计数。
func attachSLAErrorDetails(ifaces map[string]*InterfaceBucketSeries, services map[string]*ServiceBucketSeries,
	pathToService map[string]string, details map[string]map[int64]SLABucketErrorDetails) {
	byService := make(map[string]map[int64]SLABucketErrorDetails)
	for key, iface := range ifaces {
		if iface == nil || len(details[key]) == 0 {
			continue
		}
		service := pathToService[iface.Path]
		for i := range iface.Buckets {
			bucket := &iface.Buckets[i]
			detail, ok := details[key][bucket.BucketIdx]
			if !ok {
				continue
			}
			bucket.ErrorDetails = detail
			if services[service] == nil {
				continue
			}
			if byService[service] == nil {
				byService[service] = make(map[int64]SLABucketErrorDetails)
			}
			combined := byService[service][bucket.BucketIdx]
			combined.CancelledRequests += detail.CancelledRequests
			combined.SlowCancelledRequests += detail.SlowCancelledRequests
			combined.FastCancelledRequests += detail.FastCancelledRequests
			if combined.StatusCounts == nil {
				combined.StatusCounts = make(map[int]uint64, len(detail.StatusCounts))
			}
			for status, count := range detail.StatusCounts {
				combined.StatusCounts[status] += count
			}
			byService[service][bucket.BucketIdx] = combined
		}
	}
	for service, byBucket := range byService {
		for i := range services[service].Buckets {
			bucket := &services[service].Buckets[i]
			bucket.ErrorDetails = byBucket[bucket.BucketIdx]
		}
	}
}

// GetSLABucketErrorDetails 补充分钟预聚表中未存储的失败状态码，不改变原始请求数和成功数。
func (c *ClickHouseService) GetSLABucketErrorDetails(ctx context.Context, longStart, end time.Time, shortMinutes int, settings MonitorSLASettings) (map[string]map[int64]SLABucketErrorDetails, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if shortMinutes <= 0 {
		shortMinutes = 1
	}
	allowClause, allowArgs := c.buildDomainAllowlistSQL()
	wsClause, wsArgs := settings.BuildExcludeSQL("path", true)
	query := `
		SELECT
			domain,
			path,
			intDiv(dateDiff('minute', ?, toStartOfMinute(timestamp), 'UTC'), ?) AS bucket_idx,
			status,
			count() AS requests,
			countIf(status = 499 AND responsetime >= ?) AS slow_cancelled,
			countIf(status = 499 AND responsetime < ?) AS fast_cancelled
		FROM nginxlogs.nginx_access
		WHERE timestamp >= ? AND timestamp < ? AND path != ''
			AND NOT ` + slaSuccessStatusSQL + allowClause + wsClause + `
		GROUP BY domain, path, bucket_idx, status
		ORDER BY domain, path, bucket_idx, status
	`
	args := make([]interface{}, 0, 6+len(allowArgs)+len(wsArgs))
	args = append(args, longStart, shortMinutes, slowCancellationMinSeconds, fastCancellationMaxSeconds, longStart, end)
	args = append(args, allowArgs...)
	args = append(args, wsArgs...)

	queryCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rows, err := c.conn.Query(queryCtx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询 SLA 错误状态码明细失败: %w", err)
	}
	defer rows.Close()

	out := make(map[string]map[int64]SLABucketErrorDetails)
	for rows.Next() {
		var (
			domain, path string
			idx          int64
			status       int32
			requests     uint64
			slow         uint64
			fast         uint64
		)
		if err := rows.Scan(&domain, &path, &idx, &status, &requests, &slow, &fast); err != nil {
			return nil, fmt.Errorf("扫描 SLA 错误状态码明细失败: %w", err)
		}
		key := interfaceKey(domain, path)
		if out[key] == nil {
			out[key] = make(map[int64]SLABucketErrorDetails)
		}
		detail := out[key][idx]
		if detail.StatusCounts == nil {
			detail.StatusCounts = make(map[int]uint64)
		}
		detail.StatusCounts[int(status)] += requests
		if status == 499 {
			detail.CancelledRequests += requests
			detail.SlowCancelledRequests += slow
			detail.FastCancelledRequests += fast
		}
		out[key][idx] = detail
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 SLA 错误状态码明细失败: %w", err)
	}
	return out, nil
}

// SLAErrorDetailsQuery AI 诊断专用的 SLA / 网关请求错误明细查询参数。
type SLAErrorDetailsQuery struct {
	Domain     string
	Path       string
	TimeRange  string
	OnlyErrors bool
	ClientIP   string
	Limit      int
}

// SLAErrorStatusStat 单 HTTP 状态码统计与平均耗时。
type SLAErrorStatusStat struct {
	Status         int     `json:"status"`
	Count          uint64  `json:"count"`
	AvgResponseSec float64 `json:"avg_response_sec"`
	AvgUpstreamSec float64 `json:"avg_upstream_sec"`
}

// SLAErrorDimCount 维度（Referer / UA / ClientIP）计数项。
type SLAErrorDimCount struct {
	Value string `json:"value"`
	Count uint64 `json:"count"`
}

// SLAErrorUpstreamStat 后端上游节点错误与耗时统计。
type SLAErrorUpstreamStat struct {
	UpstreamHost   string  `json:"upstream_host"`
	Count          uint64  `json:"count"`
	AvgUpstreamSec float64 `json:"avg_upstream_sec"`
}

// SLAErrorSample 网关原始请求样本（用于串联前端日志、trace_id 与相邻调用链）。
type SLAErrorSample struct {
	Timestamp    string  `json:"timestamp"`
	Domain       string  `json:"domain"`
	Method       string  `json:"method"`
	Status       int     `json:"status"`
	Path         string  `json:"path"`
	Query        string  `json:"query,omitempty"`
	ResponseTime float64 `json:"response_time"`
	UpstreamTime float64 `json:"upstream_time"`
	ClientIP     string  `json:"client_ip"`
	TraceID      string  `json:"trace_id,omitempty"`
	Referer      string  `json:"referer,omitempty"`
	UserAgent    string  `json:"user_agent,omitempty"`
	UpstreamHost string  `json:"upstream_host,omitempty"`
}

// SLAErrorDetailsResponse 聚合后的网关 SLA 错误明细快照（切片永不为 nil）。
type SLAErrorDetailsResponse struct {
	Domain          string                 `json:"domain"`
	Path            string                 `json:"path,omitempty"`
	TimeRange       string                 `json:"time_range"`
	OnlyErrors      bool                   `json:"only_errors"`
	ClientIP        string                 `json:"client_ip,omitempty"`
	TotalMatched    uint64                 `json:"total_matched"`
	StatusBreakdown []SLAErrorStatusStat   `json:"status_breakdown"`
	TopReferers     []SLAErrorDimCount     `json:"top_referers"`
	TopUserAgents   []SLAErrorDimCount     `json:"top_user_agents"`
	TopUpstreams    []SLAErrorUpstreamStat `json:"top_upstreams"`
	TopClientIPs    []SLAErrorDimCount     `json:"top_client_ips"`
	RecentSamples   []SLAErrorSample       `json:"recent_samples"`
}

func parseAgentSLAWindow(tr string) (string, time.Duration) {
	switch strings.ToLower(strings.TrimSpace(tr)) {
	case "15m":
		return "15m", 15 * time.Minute
	case "6h":
		return "6h", 6 * time.Hour
	case "24h":
		return "24h", 24 * time.Hour
	case "7d":
		return "7d", 7 * 24 * time.Hour
	default:
		return "1h", time.Hour
	}
}

func (c *ClickHouseService) probeNginxAccessOptionalCols(ctx context.Context) map[string]bool {
	cols := map[string]bool{}
	rows, err := c.conn.Query(ctx,
		`SELECT name FROM system.columns WHERE database = 'nginxlogs' AND table = 'nginx_access' AND name IN ('trace_id','referer','http_user_agent','upstreamhost')`)
	if err != nil {
		return cols
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil && name != "" {
			cols[name] = true
		}
	}
	return cols
}

func (c *ClickHouseService) querySLAErrorDimTop(ctx context.Context, expr, where string, baseArgs []interface{}, limit int) []SLAErrorDimCount {
	q := fmt.Sprintf(`SELECT %s AS val, toUInt64(count()) AS cnt FROM nginxlogs.nginx_access%s GROUP BY val ORDER BY cnt DESC, val ASC LIMIT %d`, expr, where, limit)
	rows, err := c.conn.Query(ctx, q, baseArgs...)
	if err != nil {
		return []SLAErrorDimCount{}
	}
	defer rows.Close()
	out := make([]SLAErrorDimCount, 0, limit)
	for rows.Next() {
		var item SLAErrorDimCount
		if rows.Scan(&item.Value, &item.Count) == nil {
			out = append(out, item)
		}
	}
	return out
}

// GetSLAErrorDetailsForAgent 聚合查询指定入口/路径/客户端的 HTTP 状态码分布、Referer、UA、上游节点与最新请求样本。
func (c *ClickHouseService) GetSLAErrorDetailsForAgent(ctx context.Context, q SLAErrorDetailsQuery) (*SLAErrorDetailsResponse, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	normRange, span := parseAgentSLAWindow(q.TimeRange)
	end := time.Now()
	start := end.Add(-span)

	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	settings := c.currentSLASettings()
	where := " WHERE timestamp >= ? AND timestamp < ?"
	args := []interface{}{start, end}
	domClause, domArgs := c.buildDomainScopeSQL(strings.TrimSpace(q.Domain))
	where += domClause
	args = append(args, domArgs...)

	trimmedPath := strings.TrimSpace(q.Path)
	if trimmedPath != "" {
		where += " AND path = ?"
		args = append(args, trimmedPath)
		if settings.IgnoreWebSocket {
			where += " AND status != 101"
		}
	} else {
		wsClause, wsArgs := settings.BuildExcludeSQL("path", true)
		where += wsClause
		args = append(args, wsArgs...)
	}
	if trimmedIP := strings.TrimSpace(q.ClientIP); trimmedIP != "" {
		where += " AND client_ip = ?"
		args = append(args, trimmedIP)
	}
	if q.OnlyErrors {
		where += " AND NOT " + slaSuccessStatusSQL
	}

	if ctx == nil {
		ctx = context.Background()
	}
	queryCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	resp := &SLAErrorDetailsResponse{
		Domain:          strings.TrimSpace(q.Domain),
		Path:            trimmedPath,
		TimeRange:       normRange,
		OnlyErrors:      q.OnlyErrors,
		ClientIP:        strings.TrimSpace(q.ClientIP),
		StatusBreakdown: []SLAErrorStatusStat{},
		TopReferers:     []SLAErrorDimCount{},
		TopUserAgents:   []SLAErrorDimCount{},
		TopUpstreams:    []SLAErrorUpstreamStat{},
		TopClientIPs:    []SLAErrorDimCount{},
		RecentSamples:   []SLAErrorSample{},
	}

	if err := c.conn.QueryRow(queryCtx, `SELECT toUInt64(count()) FROM nginxlogs.nginx_access`+where, args...).Scan(&resp.TotalMatched); err != nil {
		return nil, fmt.Errorf("统计网关请求明细失败: %w", err)
	}
	if resp.TotalMatched == 0 {
		return resp, nil
	}

	// 1. 状态码分布
	stRows, err := c.conn.Query(queryCtx, `
		SELECT toInt32(status) AS st, toUInt64(count()) AS cnt,
		       toFloat64(avg(greatest(toFloat64(responsetime), 0))) AS avg_rt,
		       toFloat64(avg(greatest(toFloat64(upstreamtime), 0))) AS avg_ut
		FROM nginxlogs.nginx_access`+where+`
		GROUP BY st ORDER BY cnt DESC, st ASC LIMIT 15`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询状态码分布失败: %w", err)
	}
	for stRows.Next() {
		var st int32
		var cnt uint64
		var avgRT, avgUT float64
		if stRows.Scan(&st, &cnt, &avgRT, &avgUT) == nil {
			resp.StatusBreakdown = append(resp.StatusBreakdown, SLAErrorStatusStat{
				Status:         int(st),
				Count:          cnt,
				AvgResponseSec: avgRT,
				AvgUpstreamSec: avgUT,
			})
		}
	}
	if sErr := stRows.Err(); sErr != nil {
		_ = stRows.Close()
		return nil, fmt.Errorf("读取状态码分布失败: %w", sErr)
	}
	_ = stRows.Close()

	// 2. 探测可选列并查询 Top 维度
	optCols := c.probeNginxAccessOptionalCols(queryCtx)
	if optCols["referer"] {
		resp.TopReferers = c.querySLAErrorDimTop(queryCtx, "if(referer = '' OR referer = '-', '(直接访问)', referer)", where, args, 8)
	}
	if optCols["http_user_agent"] {
		resp.TopUserAgents = c.querySLAErrorDimTop(queryCtx, "if(http_user_agent = '' OR http_user_agent = '-', '(未知UA)', http_user_agent)", where, args, 6)
	}
	resp.TopClientIPs = c.querySLAErrorDimTop(queryCtx, "if(client_ip = '', '(未知IP)', client_ip)", where, args, 8)

	if optCols["upstreamhost"] {
		upRows, uErr := c.conn.Query(queryCtx, `
			SELECT if(upstreamhost = '' OR upstreamhost = '-', '(未采集/本地直响)', upstreamhost) AS up,
			       toUInt64(count()) AS cnt,
			       toFloat64(avg(greatest(toFloat64(upstreamtime), 0))) AS avg_ut
			FROM nginxlogs.nginx_access`+where+`
			GROUP BY up ORDER BY cnt DESC, up ASC LIMIT 6`, args...)
		if uErr == nil {
			for upRows.Next() {
				var item SLAErrorUpstreamStat
				if upRows.Scan(&item.UpstreamHost, &item.Count, &item.AvgUpstreamSec) == nil {
					resp.TopUpstreams = append(resp.TopUpstreams, item)
				}
			}
			if uErr := upRows.Err(); uErr != nil {
				_ = upRows.Close()
				return nil, fmt.Errorf("读取上游耗时统计失败: %w", uErr)
			}
			_ = upRows.Close()
		}
	}

	// 3. 最新样本明细
	selOpt := func(col string) string {
		if optCols[col] {
			return col
		}
		return "'' AS " + col
	}
	sampleSQL := `
		SELECT timestamp, domain, request_method, toInt32(status), path, query,
		       toFloat64(responsetime), toFloat64(upstreamtime), client_ip,
		       ` + selOpt("trace_id") + `, ` + selOpt("referer") + `, ` + selOpt("http_user_agent") + `, ` + selOpt("upstreamhost") + `
		FROM nginxlogs.nginx_access` + where + `
		ORDER BY timestamp DESC LIMIT ?`
	sArgs := append(append([]interface{}{}, args...), limit)
	sRows, sErr := c.conn.Query(queryCtx, sampleSQL, sArgs...)
	if sErr != nil {
		return nil, fmt.Errorf("查询网关请求样本失败: %w", sErr)
	}
	defer sRows.Close()
	for sRows.Next() {
		var ts time.Time
		var st int32
		var item SLAErrorSample
		if sRows.Scan(
			&ts, &item.Domain, &item.Method, &st, &item.Path, &item.Query,
			&item.ResponseTime, &item.UpstreamTime, &item.ClientIP,
			&item.TraceID, &item.Referer, &item.UserAgent, &item.UpstreamHost,
		) == nil {
			item.Timestamp = ts.UTC().Format(time.RFC3339Nano)
			item.Status = int(st)
			resp.RecentSamples = append(resp.RecentSamples, item)
		}
	}
	if err := sRows.Err(); err != nil {
		return nil, fmt.Errorf("读取网关请求样本失败: %w", err)
	}
	return resp, nil
}
