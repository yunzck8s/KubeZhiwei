package service

import (
	"context"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

const (
	// clickHouseLargeMaxQuerySize 将多路径 IN / transform 查询的 SQL 文本上限放宽到 8 MiB，防止触发默认 256 KiB max_query_size 限制
	clickHouseLargeMaxQuerySize = 8 * 1024 * 1024
	// maxPathsPerServiceBatch 每次服务级聚合查询携带的路径上限；按「完整微服务」为单位打包，确保单服务跨路径 quantilesMerge 100% 精确无损
	maxPathsPerServiceBatch = 500
)

type servicePathBatch struct {
	Paths []string
	Svcs  []string
}

func withLargeQueryCtx(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_query_size": clickHouseLargeMaxQuerySize,
	}))
}

// partitionServicePathBatches 将 path -> service 映射按「完整微服务」打包为若干不超过 maxPaths 的查询批次。
// 同一微服务的全部路径始终落在同一批次内，保证 ClickHouse 侧 GROUP BY service 的 quantilesMerge 严格精确。
func partitionServicePathBatches(pathToService map[string]string, maxPaths int) []servicePathBatch {
	if len(pathToService) == 0 {
		return nil
	}
	if maxPaths <= 0 {
		maxPaths = maxPathsPerServiceBatch
	}
	bySvc := make(map[string][]string)
	for p, svc := range pathToService {
		if p == "" || svc == "" {
			continue
		}
		bySvc[svc] = append(bySvc[svc], p)
	}
	if len(bySvc) == 0 {
		return nil
	}

	svcNames := make([]string, 0, len(bySvc))
	for svc, list := range bySvc {
		sort.Strings(list)
		bySvc[svc] = list
		svcNames = append(svcNames, svc)
	}
	sort.Strings(svcNames)

	var batches []servicePathBatch
	var cur servicePathBatch
	for _, svc := range svcNames {
		list := bySvc[svc]
		if len(cur.Paths) > 0 && len(cur.Paths)+len(list) > maxPaths {
			batches = append(batches, cur)
			cur = servicePathBatch{}
		}
		for _, p := range list {
			cur.Paths = append(cur.Paths, p)
			cur.Svcs = append(cur.Svcs, svc)
		}
		if len(cur.Paths) >= maxPaths {
			batches = append(batches, cur)
			cur = servicePathBatch{}
		}
	}
	if len(cur.Paths) > 0 {
		batches = append(batches, cur)
	}
	return batches
}

// NginxAccessLog Nginx访问日志结构体
type NginxAccessLog struct {
	Timestamp           time.Time `ch:"timestamp"`
	ServerIP            string    `ch:"server_ip"`
	Domain              string    `ch:"domain"`
	RequestMethod       string    `ch:"request_method"`
	Status              int32     `ch:"status"`
	TopPath             string    `ch:"top_path"`
	Path                string    `ch:"path"`
	Query               string    `ch:"query"`
	Protocol            string    `ch:"protocol"`
	Referer             string    `ch:"referer"`
	UpstreamHost        string    `ch:"upstreamhost"`
	ResponseTime        float32   `ch:"responsetime"`
	UpstreamTime        float32   `ch:"upstreamtime"`
	Duration            float32   `ch:"duration"`
	RequestLength       int32     `ch:"request_length"`
	ResponseLength      int32     `ch:"response_length"`
	ClientIP            string    `ch:"client_ip"`
	ClientLatitude      float32   `ch:"client_latitude"`
	ClientLongitude     float32   `ch:"client_longitude"`
	RemoteUser          string    `ch:"remote_user"`
	RemoteIP            string    `ch:"remote_ip"`
	XFF                 string    `ch:"xff"`
	ClientCity          string    `ch:"client_city"`
	ClientRegion        string    `ch:"client_region"`
	ClientCountry       string    `ch:"client_country"`
	HTTPUserAgent       string    `ch:"http_user_agent"`
	ClientBrowserFamily string    `ch:"client_browser_family"`
	ClientBrowserMajor  string    `ch:"client_browser_major"`
	ClientOSFamily      string    `ch:"client_os_family"`
	ClientOSMajor       string    `ch:"client_os_major"`
	ClientDeviceBrand   string    `ch:"client_device_brand"`
	ClientDeviceModel   string    `ch:"client_device_model"`
	CreatedTime         time.Time `ch:"createdtime"`
}

// TrafficStats 流量统计结果
type TrafficStats struct {
	TotalCount         uint64  `ch:"total_count"`
	AvgRequestSize     float64 `ch:"avg_request_size"`
	AvgResponseSize    float64 `ch:"avg_response_size"`
	MaxRequestSize     int32   `ch:"max_request_size"`
	MaxResponseSize    int32   `ch:"max_response_size"`
	LargeRequestCount  uint64  `ch:"large_request_count"`
	LargeResponseCount uint64  `ch:"large_response_count"`
	Domain             string  `ch:"domain"`
	TopPath            string  `ch:"top_path"`
}

// ClickHouseService ClickHouse服务结构体
type ClickHouseService struct {
	conn        clickhouse.Conn
	config      *config.AppConfig
	slaSettings *SLASettingsManager
	schemaMu    sync.Mutex
}

// currentSLASettings 返回当前生效的 SLA 过滤与告警配置（单测未注入 config 时直接走纯内存默认值）
func (c *ClickHouseService) currentSLASettings() MonitorSLASettings {
	if c != nil && c.slaSettings != nil {
		return c.slaSettings.Get()
	}
	if c == nil || c.config == nil {
		return DefaultMonitorSLASettings(nil)
	}
	return GlobalSLASettings().Get()
}

// ClickHouse 全局 ClickHouse 服务单例
var ClickHouse *ClickHouseService

// InitClickHouseService 初始化全局 ClickHouse 服务
func InitClickHouseService(cfg *config.AppConfig) error {
	ch, err := NewClickHouseService(cfg)
	SetClickHouse(ch)
	if err == nil && cfg != nil {
		GlobalSLASettings().BindBaseConfig(cfg)
	}
	return err
}

// NewClickHouseService 创建新的ClickHouse服务实例
func NewClickHouseService(cfg *config.AppConfig) (*ClickHouseService, error) {
	conn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{fmt.Sprintf("%s:%d", cfg.ClickHouse.Host, cfg.ClickHouse.Port)},
		Auth: clickhouse.Auth{
			Database: cfg.ClickHouse.Database,
			Username: cfg.ClickHouse.Username,
			Password: cfg.ClickHouse.Password,
		},
		Settings: clickhouse.Settings{
			"max_execution_time": 60,
		},
		DialTimeout:      time.Duration(10) * time.Second,
		MaxOpenConns:     5,
		MaxIdleConns:     5,
		ConnMaxLifetime:  time.Duration(10) * time.Minute,
		ConnOpenStrategy: clickhouse.ConnOpenInOrder,
	})
	if err != nil {
		return nil, fmt.Errorf("连接ClickHouse失败: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := conn.Ping(pingCtx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ClickHouse连接测试失败: %w", err)
	}

	log.Printf("ClickHouse连接成功: %s:%d/%s", cfg.ClickHouse.Host, cfg.ClickHouse.Port, cfg.ClickHouse.Database)
	if len(cfg.Monitor.DomainAllowlist) > 0 {
		log.Printf("网站监控域名白名单已生效: %v（仅统计匹配域名及其子域名）", cfg.Monitor.DomainAllowlist)
	} else {
		log.Printf("网站监控域名白名单未配置，统计全部域名")
	}

	return &ClickHouseService{
		conn:   conn,
		config: cfg,
	}, nil
}

// Close 关闭ClickHouse连接
func (c *ClickHouseService) Close() error {
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// CheckTrafficAnomalies 检查流量异常（统一过滤 WebSocket 请求，避免长连接断开累计字节误报）
func (c *ClickHouseService) CheckTrafficAnomalies() ([]TrafficStats, error) {
	return c.CheckTrafficAnomaliesWithContext(context.Background())
}

// GetRecentLargeRequests 获取最近的大请求详情（统一过滤 WebSocket 请求）
func (c *ClickHouseService) GetRecentLargeRequests(domain, topPath string, limit int) ([]NginxAccessLog, error) {
	return c.GetRecentLargeRequestsWithContext(context.Background(), domain, topPath, limit)
}

// TestConnection 测试ClickHouse连接
func (c *ClickHouseService) TestConnection() error {
	ctx := context.Background()

	// 执行简单查询测试连接
	var count uint64
	err := c.conn.QueryRow(ctx, `SELECT count(*) FROM nginxlogs.nginx_access WHERE timestamp >= now() - INTERVAL 1 MINUTE`).Scan(&count)
	if err != nil {
		return fmt.Errorf("ClickHouse连接测试失败: %w", err)
	}

	log.Printf("ClickHouse连接测试成功，最近1分钟有 %d 条记录", count)
	return nil
}

// NginxAggBackfillDays 预聚表为空或升级重建时回填的历史天数（覆盖 30 天 SLO 错误预算窗口）
const NginxAggBackfillDays = 30

// slaSuccessStatusSQL 统一 SLA 请求成功状态码口径：HTTP 2xx 及标准重定向/缓存协商 3xx（301/302/303/304/307/308）。
// 显式保留 304 与 302 字面量：既支持新版 v3 物化视图升级探测，也确保旧版（仅检查 "304"）共存时不触发回退重建。
const slaSuccessStatusSQL = "((status >= 200 AND status < 300) OR status IN (301, 302, 303, 304, 307, 308))"

// EnsureNginxAggSchema 确保分钟级预聚表与物化视图存在且符合 v3 口径（2xx/3xx 成功口径 + responsetime_sum + WebSocket 过滤）；
// 若检测到旧版表结构则自动平滑重建，并按 24 小时切片增量回填历史数据（DDL 参考 scripts/clickhouse/nginx_access_agg_1m.sql）。
func (c *ClickHouseService) EnsureNginxAggSchema(ctx context.Context, backfillDays int) error {
	if c.conn == nil {
		return fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if backfillDays <= 0 {
		backfillDays = NginxAggBackfillDays
	}

	c.schemaMu.Lock()
	defer c.schemaMu.Unlock()

	var existingTables uint64
	if err := c.conn.QueryRow(ctx, `
		SELECT count() FROM system.tables
		WHERE database = 'nginxlogs' AND name = 'nginx_access_agg_1m'
	`).Scan(&existingTables); err == nil && existingTables > 0 {
		var hasSumCol uint64
		_ = c.conn.QueryRow(ctx, `
			SELECT count() FROM system.columns
			WHERE database = 'nginxlogs' AND table = 'nginx_access_agg_1m' AND name = 'responsetime_sum'
		`).Scan(&hasSumCol)

		var mvDDL string
		_ = c.conn.QueryRow(ctx, `
			SELECT create_table_query FROM system.tables
			WHERE database = 'nginxlogs' AND name = 'nginx_access_agg_1m_mv'
		`).Scan(&mvDDL)

		needsUpgrade := hasSumCol == 0 || !strings.Contains(mvDDL, "304") || !strings.Contains(mvDDL, "302") || !strings.Contains(mvDDL, "101")
		if needsUpgrade {
			log.Printf("检测到旧版预聚表或物化视图口径，正在平滑重建为 v3（2xx/3xx 成功口径 + responsetime_sum + WebSocket 过滤）...")
			if err := c.conn.Exec(ctx, `DROP VIEW IF EXISTS nginxlogs.nginx_access_agg_1m_mv`); err != nil {
				return fmt.Errorf("删除旧版预聚物化视图失败: %w", err)
			}
			if err := c.conn.Exec(ctx, `DROP TABLE IF EXISTS nginxlogs.nginx_access_agg_1m`); err != nil {
				return fmt.Errorf("删除旧版预聚表失败: %w", err)
			}
		}
	}

	createTable := `
		CREATE TABLE IF NOT EXISTS nginxlogs.nginx_access_agg_1m
		(
			minute             DateTime,
			domain             String,
			path               String,
			total_requests     SimpleAggregateFunction(sum, UInt64),
			success_requests   SimpleAggregateFunction(sum, UInt64),
			responsetime_sum   SimpleAggregateFunction(sum, Float64),
			responsetime_state AggregateFunction(quantiles(0.50, 0.75, 0.95, 0.99), Float32)
		)
		ENGINE = AggregatingMergeTree()
		PARTITION BY toYYYYMMDD(minute)
		ORDER BY (domain, path, minute)
		TTL minute + toIntervalDay(35)
	`
	if err := c.conn.Exec(ctx, createTable); err != nil {
		return fmt.Errorf("创建预聚表失败: %w", err)
	}

	// 回填上界 = MV 创建分钟边界再留 2 分钟安全边距：防止 MV 创建后迟到写入的边界行被双重计数，
	// 同时使历史窗口 [start, cutoff) 完全独立于实时 MV 新写入行（minute >= cutoff）。
	cutoff := time.Now().Truncate(time.Minute).Add(-2 * time.Minute)
	start := cutoff.Add(-time.Duration(backfillDays) * 24 * time.Hour)

	createMV := `
		CREATE MATERIALIZED VIEW IF NOT EXISTS nginxlogs.nginx_access_agg_1m_mv
		TO nginxlogs.nginx_access_agg_1m
		AS
		SELECT
			toStartOfMinute(timestamp)                                           AS minute,
			domain,
			path,
			toUInt64(count())                                                    AS total_requests,
			toUInt64(countIf(` + slaSuccessStatusSQL + `))                       AS success_requests,
			sum(toFloat64(responsetime))                                         AS responsetime_sum,
			quantilesState(0.50, 0.75, 0.95, 0.99)(responsetime)                 AS responsetime_state
		FROM nginxlogs.nginx_access
		WHERE status != 101
			AND lower(path) != '/ws'
			AND lower(path) NOT LIKE '%/ws/%'
			AND lower(path) NOT LIKE '%/websocket%'
			AND lower(path) NOT LIKE '/socket.io/%'
		GROUP BY minute, domain, path
	`
	if err := c.conn.Exec(ctx, createMV); err != nil {
		return fmt.Errorf("创建预聚物化视图失败: %w", err)
	}

	// 按 24 小时切片统计历史窗口 [start, cutoff) 内已有预聚数据，支持断点续传且不受实时 MV 写入干扰
	chunkRows, err := c.conn.Query(ctx, `
		SELECT intDiv(dateDiff('minute', ?, minute), 1440) AS chunk_idx, count()
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ?
		GROUP BY chunk_idx
	`, start, start, cutoff)
	if err != nil {
		return fmt.Errorf("检查预聚表历史切片失败: %w", err)
	}
	filledChunks := make(map[int64]uint64, backfillDays)
	for chunkRows.Next() {
		var idx int64
		var cnt uint64
		if err := chunkRows.Scan(&idx, &cnt); err != nil {
			chunkRows.Close()
			return fmt.Errorf("扫描预聚表历史切片失败: %w", err)
		}
		if idx >= 0 && int(idx) < backfillDays && cnt > 0 {
			filledChunks[idx] = cnt
		}
	}
	if err := chunkRows.Err(); err != nil {
		chunkRows.Close()
		return fmt.Errorf("读取预聚表历史切片失败: %w", err)
	}
	chunkRows.Close()

	if len(filledChunks) >= backfillDays {
		return nil
	}

	var hasAnyRaw uint64
	if err := c.conn.QueryRow(ctx, `
		SELECT count() FROM (
			SELECT 1 FROM nginxlogs.nginx_access WHERE timestamp >= ? AND timestamp < ? LIMIT 1
		)
	`, start, cutoff).Scan(&hasAnyRaw); err != nil {
		return fmt.Errorf("检查原始访问表历史数据失败: %w", err)
	}
	if hasAnyRaw == 0 {
		return nil
	}

	settings := c.currentSLASettings()
	wsClause, wsArgs := BuildWSExcludeSQL("path", true, settings.IgnoreWebSocket, settings.WebSocketPaths)
	backfillSQL := `
		INSERT INTO nginxlogs.nginx_access_agg_1m
		SELECT
			toStartOfMinute(timestamp)                                           AS minute,
			domain,
			path,
			toUInt64(count())                                                    AS total_requests,
			toUInt64(countIf(` + slaSuccessStatusSQL + `))                       AS success_requests,
			sum(toFloat64(responsetime))                                         AS responsetime_sum,
			quantilesState(0.50, 0.75, 0.95, 0.99)(responsetime)                 AS responsetime_state
		FROM nginxlogs.nginx_access
		WHERE timestamp >= ? AND timestamp < ?` + wsClause + `
		GROUP BY minute, domain, path
	`
	backfillCtx := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": 300,
		"max_query_size":     clickHouseLargeMaxQuerySize,
	}))

	// 由近及远按 24 小时切片回填：优先在最初几秒内填满近 48h 数据（供实时告警与 24h 看板立即生效），再平滑补齐 30d 预算窗口
	backfilledChunks := 0
	for idx := backfillDays - 1; idx >= 0; idx-- {
		if filledChunks[int64(idx)] > 0 {
			continue
		}
		chunkStart := start.Add(time.Duration(idx) * 24 * time.Hour)
		chunkEnd := chunkStart.Add(24 * time.Hour)
		if chunkEnd.After(cutoff) {
			chunkEnd = cutoff
		}

		var chunkHasRaw uint64
		if err := c.conn.QueryRow(ctx, `
			SELECT count() FROM (
				SELECT 1 FROM nginxlogs.nginx_access WHERE timestamp >= ? AND timestamp < ? LIMIT 1
			)
		`, chunkStart, chunkEnd).Scan(&chunkHasRaw); err != nil {
			return fmt.Errorf("检查原始访问表切片 [%s ~ %s) 失败: %w", chunkStart.Format("2006-01-02 15:04"), chunkEnd.Format("2006-01-02 15:04"), err)
		}
		if chunkHasRaw == 0 {
			continue
		}

		if backfilledChunks == 0 {
			log.Printf("开始按 24h 切片增量回填最近 %d 天预聚数据（v3 口径）...", backfillDays)
		}
		args := make([]interface{}, 0, 2+len(wsArgs))
		args = append(args, chunkStart, chunkEnd)
		args = append(args, wsArgs...)
		if err := c.conn.Exec(backfillCtx, backfillSQL, args...); err != nil {
			return fmt.Errorf("回填预聚表切片 [%s ~ %s) 失败: %w", chunkStart.Format("2006-01-02 15:04"), chunkEnd.Format("2006-01-02 15:04"), err)
		}
		backfilledChunks++
	}
	if backfilledChunks > 0 {
		log.Printf("预聚表历史切片回填完成，本次写入 %d 个 24h 切片（窗口 %s ~ %s）", backfilledChunks, start.Format("2006-01-02 15:04"), cutoff.Format("2006-01-02 15:04"))
	}
	return nil
}

// AggInterfaceMetrics 预聚表中单接口在某时间窗内的聚合指标（延迟单位：秒）
type AggInterfaceMetrics struct {
	Domain          string
	Path            string
	TotalRequests   uint64
	SuccessRequests uint64
	ResponseTimeSum float64
	Avg             float64
	P50             float64
	P75             float64
	P95             float64
	P99             float64
}

// interfaceKey 预聚指标 map 的 key（domain|path）
func interfaceKey(domain, path string) string {
	return domain + "|" + path
}

// GetAggWindowMetrics 从预聚表批量获取时间窗内所有接口的指标（total >= minRequests 才返回）
func (c *ClickHouseService) GetAggWindowMetrics(ctx context.Context, start, end time.Time, minRequests uint64) (map[string]*AggInterfaceMetrics, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}

	settings := c.currentSLASettings()
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)

	query := `
		SELECT
			domain,
			path,
			sum(total_requests)   AS total,
			sum(success_requests) AS success,
			sum(responsetime_sum) AS rt_sum,
			quantilesMerge(0.50, 0.75, 0.95, 0.99)(responsetime_state) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ?` + wsClause + `
		GROUP BY domain, path
		HAVING total >= ?
	`
	args := make([]interface{}, 0, 3+len(wsArgs))
	args = append(args, start, end)
	args = append(args, wsArgs...)
	args = append(args, minRequests)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询预聚窗口指标失败: %w", err)
	}
	defer rows.Close()

	metrics := make(map[string]*AggInterfaceMetrics)
	for rows.Next() {
		var (
			m  AggInterfaceMetrics
			qs []float64
		)
		if err := rows.Scan(&m.Domain, &m.Path, &m.TotalRequests, &m.SuccessRequests, &m.ResponseTimeSum, &qs); err != nil {
			return nil, fmt.Errorf("扫描预聚窗口指标失败: %w", err)
		}
		if m.TotalRequests > 0 {
			m.Avg = sanitizeFloat(m.ResponseTimeSum / float64(m.TotalRequests))
		}
		if len(qs) == 4 {
			m.P50, m.P75, m.P95, m.P99 = sanitizeFloat(qs[0]), sanitizeFloat(qs[1]), sanitizeFloat(qs[2]), sanitizeFloat(qs[3])
		}
		metrics[interfaceKey(m.Domain, m.Path)] = &m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return metrics, nil
}

// LatencySample 延迟基线单日样本（延迟单位：秒）
type LatencySample struct {
	P50 float64
	P95 float64
}

// GetLatencyBaselineSlots 获取过去 days 天中每天与 [slotStart, slotEnd) 同时段的接口延迟样本，
// 返回 map[domain|path] → 按天样本列表（顺序无关）。
func (c *ClickHouseService) GetLatencyBaselineSlots(ctx context.Context, slotStart, slotEnd time.Time, days int) (map[string][]LatencySample, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}

	conditions := make([]string, 0, days)
	args := make([]interface{}, 0, days*2)
	for i := 1; i <= days; i++ {
		conditions = append(conditions, "(minute >= ? AND minute < ?)")
		offset := time.Duration(i) * 24 * time.Hour
		args = append(args, slotStart.Add(-offset), slotEnd.Add(-offset))
	}
	settings := c.currentSLASettings()
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	args = append(args, wsArgs...)

	query := fmt.Sprintf(`
		SELECT
			domain,
			path,
			toDate(minute) AS day,
			quantilesMerge(0.50, 0.95)(responsetime_state) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE (%s)%s
		GROUP BY domain, path, day
	`, strings.Join(conditions, " OR "), wsClause)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询延迟基线样本失败: %w", err)
	}
	defer rows.Close()

	samples := make(map[string][]LatencySample)
	for rows.Next() {
		var (
			domain, path string
			day          time.Time
			qs           []float64
		)
		if err := rows.Scan(&domain, &path, &day, &qs); err != nil {
			return nil, fmt.Errorf("扫描延迟基线样本失败: %w", err)
		}
		if len(qs) != 2 {
			continue
		}
		key := interfaceKey(domain, path)
		samples[key] = append(samples[key], LatencySample{P50: sanitizeFloat(qs[0]), P95: sanitizeFloat(qs[1])})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return samples, nil
}

// ShortBucketPoint 单个短时间窗口（如 1 分钟）内的请求与延迟统计（延迟单位：秒）
type ShortBucketPoint struct {
	BucketIdx       int64
	TotalRequests   uint64
	SuccessRequests uint64
	P95             float64
	ErrorDetails    SLABucketErrorDetails
}

// InterfaceBucketSeries 单接口在长窗口内的短窗分桶序列
type InterfaceBucketSeries struct {
	Domain  string
	Path    string
	Buckets []ShortBucketPoint
}

// ServiceBucketSeries 单微服务在长窗口内跨入口聚合后的短窗分桶序列
type ServiceBucketSeries struct {
	Service   string
	Entrances []string
	Buckets   []ShortBucketPoint
}

// GetInterfaceBucketSeries 获取长窗 [longStart, end) 内按 shortMinutes 分桶的各接口序列。
// 分桶索引相对 longStart 计算，确保最后一个桶 idx == (longMinutes/shortMinutes - 1) 严格对应最近一个完整短窗。
func (c *ClickHouseService) GetInterfaceBucketSeries(ctx context.Context, longStart, end time.Time, shortMinutes int, settings MonitorSLASettings) (map[string]*InterfaceBucketSeries, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if shortMinutes <= 0 {
		shortMinutes = 1
	}
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()

	query := `
		SELECT
			domain,
			path,
			intDiv(dateDiff('minute', ?, minute), ?) AS bucket_idx,
			sum(total_requests)   AS total,
			sum(success_requests) AS success,
			quantilesMerge(0.95)(responsetime_state) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path != ''` + allowClause + wsClause + `
		GROUP BY domain, path, bucket_idx
		ORDER BY domain, path, bucket_idx ASC
	`
	args := make([]interface{}, 0, 4+len(allowArgs)+len(wsArgs))
	args = append(args, longStart, shortMinutes, longStart, end)
	args = append(args, allowArgs...)
	args = append(args, wsArgs...)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询接口短窗分桶序列失败: %w", err)
	}
	defer rows.Close()

	series := make(map[string]*InterfaceBucketSeries)
	for rows.Next() {
		var (
			domain, path string
			idx          int64
			total        uint64
			success      uint64
			qs           []float64
		)
		if err := rows.Scan(&domain, &path, &idx, &total, &success, &qs); err != nil {
			return nil, fmt.Errorf("扫描接口短窗分桶序列失败: %w", err)
		}
		var p95 float64
		if len(qs) >= 1 {
			p95 = sanitizeFloat(qs[0])
		}
		key := interfaceKey(domain, path)
		item, ok := series[key]
		if !ok {
			item = &InterfaceBucketSeries{Domain: domain, Path: path}
			series[key] = item
		}
		item.Buckets = append(item.Buckets, ShortBucketPoint{
			BucketIdx:       idx,
			TotalRequests:   total,
			SuccessRequests: success,
			P95:             p95,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return series, nil
}

// GetInterfaceYesterdayP95 获取前一天同时段窗口 [slotStart, slotEnd) 各接口的 P95 响应延迟（单位：秒）
func (c *ClickHouseService) GetInterfaceYesterdayP95(ctx context.Context, slotStart, slotEnd time.Time, minRequests uint64, settings MonitorSLASettings) (map[string]float64, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()

	query := `
		SELECT
			domain,
			path,
			sum(total_requests) AS total,
			quantilesMerge(0.95)(responsetime_state) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path != ''` + allowClause + wsClause + `
		GROUP BY domain, path
		HAVING total >= ?
	`
	args := make([]interface{}, 0, 3+len(allowArgs)+len(wsArgs))
	args = append(args, slotStart, slotEnd)
	args = append(args, allowArgs...)
	args = append(args, wsArgs...)
	args = append(args, minRequests)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询昨日同时段接口 P95 失败: %w", err)
	}
	defer rows.Close()

	out := make(map[string]float64)
	for rows.Next() {
		var (
			domain, path string
			total        uint64
			qs           []float64
		)
		if err := rows.Scan(&domain, &path, &total, &qs); err != nil {
			return nil, err
		}
		if len(qs) >= 1 {
			out[interfaceKey(domain, path)] = sanitizeFloat(qs[0])
		}
	}
	return out, rows.Err()
}

// ossLatencyExcludeCond 服务级 P95 聚合时剔除 URL 含 oss 的请求（与 isLatencyExemptPath 语义一致），请求数与错误率仍含这些请求。
const ossLatencyExcludeCond = "positionCaseInsensitive(path, 'oss') = 0"

// GetServiceBucketSeries 利用 ClickHouse transform(path, ...) 在数据库侧精确合并同一微服务跨入口的 quantilesState 分桶序列
func (c *ClickHouseService) GetServiceBucketSeries(ctx context.Context, longStart, end time.Time, shortMinutes int, pathToService map[string]string, settings MonitorSLASettings) (map[string]*ServiceBucketSeries, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	batches := partitionServicePathBatches(pathToService, maxPathsPerServiceBatch)
	if len(batches) == 0 {
		return map[string]*ServiceBucketSeries{}, nil
	}
	if shortMinutes <= 0 {
		shortMinutes = 1
	}

	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()
	qCtx := withLargeQueryCtx(ctx)

	query := `
		SELECT
			transform(path, ?, ?, '') AS service,
			intDiv(dateDiff('minute', ?, minute), ?) AS bucket_idx,
			sum(total_requests)   AS total,
			sum(success_requests) AS success,
			quantilesMergeIf(0.95)(responsetime_state, ` + ossLatencyExcludeCond + `) AS qs,
			groupUniqArray(domain) AS entrances
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path IN ?` + allowClause + wsClause + `
		GROUP BY service, bucket_idx
		HAVING service != ''
		ORDER BY service, bucket_idx ASC
	`

	out := make(map[string]*ServiceBucketSeries)
	entranceSets := make(map[string]map[string]struct{})

	for _, batch := range batches {
		args := make([]interface{}, 0, 7+len(allowArgs)+len(wsArgs))
		args = append(args, batch.Paths, batch.Svcs, longStart, shortMinutes, longStart, end, batch.Paths)
		args = append(args, allowArgs...)
		args = append(args, wsArgs...)

		rows, err := c.conn.Query(qCtx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("查询服务短窗分桶序列失败: %w", err)
		}

		for rows.Next() {
			var (
				svc       string
				idx       int64
				total     uint64
				success   uint64
				qs        []float64
				entrances []string
			)
			if err := rows.Scan(&svc, &idx, &total, &success, &qs, &entrances); err != nil {
				rows.Close()
				return nil, fmt.Errorf("扫描服务短窗分桶序列失败: %w", err)
			}
			var p95 float64
			if len(qs) >= 1 {
				p95 = sanitizeFloat(qs[0])
			}
			item, ok := out[svc]
			if !ok {
				item = &ServiceBucketSeries{Service: svc}
				out[svc] = item
				entranceSets[svc] = make(map[string]struct{})
			}
			for _, d := range entrances {
				if trimmed := strings.TrimSpace(d); trimmed != "" {
					entranceSets[svc][trimmed] = struct{}{}
				}
			}
			item.Buckets = append(item.Buckets, ShortBucketPoint{
				BucketIdx:       idx,
				TotalRequests:   total,
				SuccessRequests: success,
				P95:             p95,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	for svc, set := range entranceSets {
		list := make([]string, 0, len(set))
		for d := range set {
			list = append(list, d)
		}
		sort.Strings(list)
		out[svc].Entrances = list
	}
	return out, nil
}

// GetServiceYesterdayP95 获取前一天同时段窗口 [slotStart, slotEnd) 各微服务跨入口聚合的 P95 响应延迟（单位：秒）
func (c *ClickHouseService) GetServiceYesterdayP95(ctx context.Context, slotStart, slotEnd time.Time, minRequests uint64, pathToService map[string]string, settings MonitorSLASettings) (map[string]float64, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	batches := partitionServicePathBatches(pathToService, maxPathsPerServiceBatch)
	if len(batches) == 0 {
		return map[string]float64{}, nil
	}

	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()
	qCtx := withLargeQueryCtx(ctx)

	query := `
		SELECT
			transform(path, ?, ?, '') AS service,
			sum(total_requests) AS total,
			quantilesMergeIf(0.95)(responsetime_state, ` + ossLatencyExcludeCond + `) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path IN ?` + allowClause + wsClause + `
		GROUP BY service
		HAVING service != '' AND total >= ?
	`

	out := make(map[string]float64)
	for _, batch := range batches {
		args := make([]interface{}, 0, 6+len(allowArgs)+len(wsArgs))
		args = append(args, batch.Paths, batch.Svcs, slotStart, slotEnd, batch.Paths)
		args = append(args, allowArgs...)
		args = append(args, wsArgs...)
		args = append(args, minRequests)

		rows, err := c.conn.Query(qCtx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("查询昨日同时段服务 P95 失败: %w", err)
		}
		for rows.Next() {
			var (
				svc   string
				total uint64
				qs    []float64
			)
			if err := rows.Scan(&svc, &total, &qs); err != nil {
				rows.Close()
				return nil, err
			}
			if len(qs) >= 1 {
				out[svc] = sanitizeFloat(qs[0])
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// buildDomainAllowlistSQL 构建可选的域名白名单 SQL 子句
func (c *ClickHouseService) buildDomainAllowlistSQL() (string, []interface{}) {
	if c == nil || c.config == nil || len(c.config.Monitor.DomainAllowlist) == 0 {
		return "", nil
	}
	allowlist := c.config.Monitor.DomainAllowlist
	conditions := make([]string, 0, len(allowlist))
	args := make([]interface{}, 0, len(allowlist)*2)
	for _, suffix := range allowlist {
		conditions = append(conditions, "(domain = ? OR domain LIKE ?)")
		args = append(args, suffix, "%."+suffix)
	}
	return " AND (" + strings.Join(conditions, " OR ") + ")", args
}
