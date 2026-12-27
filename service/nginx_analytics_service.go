package service

import (
	"context"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

const (
	// NginxAnalyticsDisconnectedMsg ClickHouse 未配置或未连通时的统一诚实提示文案
	NginxAnalyticsDisconnectedMsg = "当前环境 ClickHouse (nginxlogs) 未连接"
	defaultNginxAnalyticsDB       = "nginxlogs"
	defaultNginxAnalyticsLimit    = 50
	maxNginxAnalyticsLimit        = 200
	nginxAnalyticsQueryTimeout    = 15 * time.Second
	nginxAnalyticsTopSeriesNodes  = 10
	nginxAnalyticsSampleLimit     = 50
)

var validCHIdentifierRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// NginxAnalyticsQuerier 抽象 ClickHouse 只读查询接口（driver.Conn 原生满足），便于无端口单测与跨集群只读联调注入
type NginxAnalyticsQuerier interface {
	Query(ctx context.Context, query string, args ...any) (driver.Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) driver.Row
}

// NginxAnalyticsFilter 5 个流量分析接口共享的过滤与时间窗参数
type NginxAnalyticsFilter struct {
	Start     int64
	End       int64
	TimeRange string
	Step      int64
	ServerIP  string
	Domain    string
	Status    string
	Path      string
	URIMode   string // "path" | "top_path"
	ClientIP  string
	GroupBy   string // /uris 专用: "path" | "top_path"
	SortBy    string // /uris 专用: "pv" | "p95" | "avg" | "resp_bytes" | "err_5xx" | "slow"
	Limit     int
	NoCache   bool
}

// ==================== 响应 DTO 定义（1:1 对齐 Phase 2 冻结契约） ====================

// NginxAnalyticsOptions GET /api/k8s/monitor/nginx-analytics/options 响应载荷
type NginxAnalyticsOptions struct {
	Connected      bool     `json:"connected"`
	Database       string   `json:"database"`
	Error          string   `json:"error"`
	ServerIPs      []string `json:"serverIps"`
	Domains        []string `json:"domains"`
	HasEmptyDomain bool     `json:"hasEmptyDomain"`
	TopPaths       []string `json:"topPaths"`
	TopClientIPs   []string `json:"topClientIps"`
}

// NginxAnalyticsKPI 全景总览 18 项核心指标汇总
type NginxAnalyticsKPI struct {
	TotalPV        uint64  `json:"totalPv"`
	UniqueUV       uint64  `json:"uniqueUv"`
	AvgQPS         float64 `json:"avgQps"`
	PeakQPS        float64 `json:"peakQps"`
	SuccessRate    float64 `json:"successRate"`
	AvgLatencySec  float64 `json:"avgLatencySec"`
	P50LatencySec  float64 `json:"p50LatencySec"`
	P95LatencySec  float64 `json:"p95LatencySec"`
	P99LatencySec  float64 `json:"p99LatencySec"`
	AvgUpstreamSec float64 `json:"avgUpstreamSec"`
	TotalReqBytes  uint64  `json:"totalReqBytes"`
	TotalRespBytes uint64  `json:"totalRespBytes"`
	PeakOutBps     float64 `json:"peakOutBps"`
	Count2xx       uint64  `json:"count2xx"`
	Count3xx       uint64  `json:"count3xx"`
	Count4xx       uint64  `json:"count4xx"`
	Count5xx       uint64  `json:"count5xx"`
	SlowCount500ms uint64  `json:"slowCount500ms"`
}

// NginxAnalyticsSeriesPoint 全景总览单时间桶时序点
type NginxAnalyticsSeriesPoint struct {
	T              int64   `json:"t"`
	PV             uint64  `json:"pv"`
	UV             uint64  `json:"uv"`
	QPS            float64 `json:"qps"`
	AvgLatencySec  float64 `json:"avgLatencySec"`
	P50LatencySec  float64 `json:"p50LatencySec"`
	P95LatencySec  float64 `json:"p95LatencySec"`
	P99LatencySec  float64 `json:"p99LatencySec"`
	AvgUpstreamSec float64 `json:"avgUpstreamSec"`
	InBps          float64 `json:"inBps"`
	OutBps         float64 `json:"outBps"`
	C1xx           uint64  `json:"c1xx"`
	C2xx           uint64  `json:"c2xx"`
	C3xx           uint64  `json:"c3xx"`
	C4xx           uint64  `json:"c4xx"`
	C5xx           uint64  `json:"c5xx"`
	SlowCount      uint64  `json:"slowCount"`
	SlowRatioPct   float64 `json:"slowRatioPct"`
}

// NginxLatencyBucket 响应耗时 6 档分布桶
type NginxLatencyBucket struct {
	Bucket   string  `json:"bucket"`
	Count    uint64  `json:"count"`
	RatioPct float64 `json:"ratioPct"`
}

// DimensionItem 通用维度计数与占比项
type DimensionItem struct {
	Name     string  `json:"name"`
	Count    uint64  `json:"count"`
	RatioPct float64 `json:"ratioPct"`
}

// NginxAnalyticsOverview GET /api/k8s/monitor/nginx-analytics/overview 响应载荷
type NginxAnalyticsOverview struct {
	Connected      bool                        `json:"connected"`
	Error          string                      `json:"error"`
	Start          int64                       `json:"start"`
	End            int64                       `json:"end"`
	StepSeconds    int64                       `json:"stepSeconds"`
	KPI            NginxAnalyticsKPI           `json:"kpi"`
	Series         []NginxAnalyticsSeriesPoint `json:"series"`
	LatencyBuckets []NginxLatencyBucket        `json:"latencyBuckets"`
	Methods        []DimensionItem             `json:"methods"`
}

// GatewayNodeSeries 网关节点（server_ip）汇总与时序数组
type GatewayNodeSeries struct {
	Name           string    `json:"name"`
	TotalPV        uint64    `json:"totalPv"`
	RatioPct       float64   `json:"ratioPct"`
	AvgLatencySec  float64   `json:"avgLatencySec"`
	P95LatencySec  float64   `json:"p95LatencySec"`
	Count5xx       uint64    `json:"count5xx"`
	Error5xxPct    float64   `json:"error5xxPct"`
	QPSSeries      []float64 `json:"qpsSeries"`
	SharePctSeries []float64 `json:"sharePctSeries"`
	LatencySeries  []float64 `json:"latencySeries"`
}

// UpstreamNodeSeries 后端上游实例（upstreamhost）汇总与时序数组
type UpstreamNodeSeries struct {
	Name           string    `json:"name"`
	TotalPV        uint64    `json:"totalPv"`
	RatioPct       float64   `json:"ratioPct"`
	AvgUpstreamSec float64   `json:"avgUpstreamSec"`
	P95UpstreamSec float64   `json:"p95UpstreamSec"`
	AvgLatencySec  float64   `json:"avgLatencySec"`
	Count4xx       uint64    `json:"count4xx"`
	Count5xx       uint64    `json:"count5xx"`
	Error5xxPct    float64   `json:"error5xxPct"`
	QPSSeries      []float64 `json:"qpsSeries"`
	SharePctSeries []float64 `json:"sharePctSeries"`
	LatencySeries  []float64 `json:"latencySeries"`
}

// NginxAnalyticsUpstreams GET /api/k8s/monitor/nginx-analytics/upstreams 响应载荷
type NginxAnalyticsUpstreams struct {
	Connected   bool                 `json:"connected"`
	Error       string               `json:"error"`
	StepSeconds int64                `json:"stepSeconds"`
	Timestamps  []int64              `json:"timestamps"`
	Gateways    []GatewayNodeSeries  `json:"gateways"`
	Upstreams   []UpstreamNodeSeries `json:"upstreams"`
}

// UriRankItem 接口路径单次聚合全景排行项
type UriRankItem struct {
	URI            string  `json:"uri"`
	PV             uint64  `json:"pv"`
	UV             uint64  `json:"uv"`
	QPS            float64 `json:"qps"`
	AvgRespBytes   float64 `json:"avgRespBytes"`
	TotalRespBytes uint64  `json:"totalRespBytes"`
	AvgLatencySec  float64 `json:"avgLatencySec"`
	P50LatencySec  float64 `json:"p50LatencySec"`
	P95LatencySec  float64 `json:"p95LatencySec"`
	P99LatencySec  float64 `json:"p99LatencySec"`
	MaxLatencySec  float64 `json:"maxLatencySec"`
	Count2xx       uint64  `json:"count2xx"`
	Count4xx       uint64  `json:"count4xx"`
	Count5xx       uint64  `json:"count5xx"`
	SlowCount500ms uint64  `json:"slowCount500ms"`
	ErrorRatePct   float64 `json:"errorRatePct"`
	Error5xxPct    float64 `json:"error5xxPct"`
}

// NginxSampleLog 慢请求（>=500ms）或错误请求（>=400）明细样本
type NginxSampleLog struct {
	Timestamp       string  `json:"timestamp"`
	ServerIP        string  `json:"serverIp"`
	Domain          string  `json:"domain"`
	Method          string  `json:"method"`
	Path            string  `json:"path"`
	Query           string  `json:"query"`
	Status          int32   `json:"status"`
	ResponseTimeSec float64 `json:"responseTimeSec"`
	UpstreamTimeSec float64 `json:"upstreamTimeSec"`
	UpstreamHost    string  `json:"upstreamHost"`
	ResponseBytes   int64   `json:"responseBytes"`
	ClientIP        string  `json:"clientIp"`
	Region          string  `json:"region"`
	UserAgent       string  `json:"userAgent"`
}

// NginxAnalyticsURIs GET /api/k8s/monitor/nginx-analytics/uris 响应载荷
type NginxAnalyticsURIs struct {
	Connected          bool             `json:"connected"`
	Error              string           `json:"error"`
	GroupBy            string           `json:"groupBy"`
	Items              []UriRankItem    `json:"items"`
	SlowOrErrorSamples []NginxSampleLog `json:"slowOrErrorSamples"`
}

// ClientRankItem 客户端访客 IP 聚合排行项
type ClientRankItem struct {
	ClientIP       string  `json:"clientIp"`
	Region         string  `json:"region"`
	City           string  `json:"city"`
	PV             uint64  `json:"pv"`
	QPS            float64 `json:"qps"`
	TotalReqBytes  uint64  `json:"totalReqBytes"`
	TotalRespBytes uint64  `json:"totalRespBytes"`
	AvgLatencySec  float64 `json:"avgLatencySec"`
	Count4xx       uint64  `json:"count4xx"`
	Count5xx       uint64  `json:"count5xx"`
	ErrorRatePct   float64 `json:"errorRatePct"`
}

// NginxAnalyticsClients GET /api/k8s/monitor/nginx-analytics/clients 响应载荷
type NginxAnalyticsClients struct {
	Connected bool             `json:"connected"`
	Error     string           `json:"error"`
	Clients   []ClientRankItem `json:"clients"`
	Regions   []DimensionItem  `json:"regions"`
	Cities    []DimensionItem  `json:"cities"`
	Referers  []DimensionItem  `json:"referers"`
	Browsers  []DimensionItem  `json:"browsers"`
	OSList    []DimensionItem  `json:"osList"`
	Devices   []DimensionItem  `json:"devices"`
}

// ==================== 服务实现 ====================

// NginxAnalyticsService 原生 ClickHouse Nginx 流量深度分析服务
type NginxAnalyticsService struct {
	querier NginxAnalyticsQuerier
	cfg     *config.AppConfig
	now     func() time.Time
}

// NewNginxAnalyticsService 从现有 ClickHouseService 构造流量分析服务（ch == nil 时安全构造未连通态实例）
func NewNginxAnalyticsService(ch *ClickHouseService) *NginxAnalyticsService {
	if ch == nil || ch.conn == nil {
		return &NginxAnalyticsService{now: time.Now}
	}
	return &NginxAnalyticsService{
		querier: ch.conn,
		cfg:     ch.config,
		now:     time.Now,
	}
}

// NewNginxAnalyticsServiceWithQuerier 使用自定义只读查询器构造服务（供单测与跨集群实况冒烟调用）
func NewNginxAnalyticsServiceWithQuerier(q NginxAnalyticsQuerier, cfg *config.AppConfig) *NginxAnalyticsService {
	return &NginxAnalyticsService{
		querier: q,
		cfg:     cfg,
		now:     time.Now,
	}
}

// GetDefaultNginxAnalyticsService 基于全局 ClickHouse 单例获取服务实例
func GetDefaultNginxAnalyticsService() *NginxAnalyticsService {
	return NewNginxAnalyticsService(GetClickHouse())
}

func (s *NginxAnalyticsService) databaseName() string {
	if s != nil && s.cfg != nil {
		db := strings.TrimSpace(s.cfg.ClickHouse.Database)
		if validCHIdentifierRegex.MatchString(db) {
			return db
		}
	}
	return defaultNginxAnalyticsDB
}

func (s *NginxAnalyticsService) accessTable() string {
	return s.databaseName() + ".nginx_access"
}

func (s *NginxAnalyticsService) queryCtx(parent context.Context) (context.Context, context.CancelFunc) {
	base := withLargeQueryCtx(parent)
	return context.WithTimeout(base, nginxAnalyticsQueryTimeout)
}

// ==================== 时间窗、自适应步长与参数化条件构造 ====================

func (s *NginxAnalyticsService) resolveWindowAndStep(f NginxAnalyticsFilter) (startTime, endTime time.Time, startSec, endSec, stepSec int64, limit int) {
	w := s.resolveAnalyticsWindow(f, false)
	return w.startTime, w.endTime, w.startSec, w.endSec, w.stepSec, w.limit
}

func resolveAnalyticsStepSeconds(spanSec, requestedStep int64) int64 {
	if requestedStep > 0 {
		step := requestedStep
		if step < 10 {
			step = 10
		}
		if step > 86400 {
			step = 86400
		}
		// 防止超大时间窗选极小步长打爆前端点数（上限 1000 点）
		if spanSec/step > 1000 {
			for _, cand := range []int64{10, 60, 300, 900, 3600, 14400, 86400} {
				if spanSec/cand <= 1000 {
					return cand
				}
			}
			return 86400
		}
		return step
	}

	switch {
	case spanSec <= 1800: // <= 30m (如 15m -> 90 点)
		return 10
	case spanSec <= 14400: // <= 4h (如 1h -> 60 点)
		return 60
	case spanSec <= 108000: // <= 30h (如 6h -> 72 点, 24h -> 288 点)
		return 300
	default: // > 30h (如 7d -> 168 点)
		return 3600
	}
}

func (s *NginxAnalyticsService) domainAllowlistCond() (string, []any) {
	if s == nil || s.cfg == nil || len(s.cfg.Monitor.DomainAllowlist) == 0 {
		return "", nil
	}
	allowlist := s.cfg.Monitor.DomainAllowlist
	conds := make([]string, 0, len(allowlist))
	args := make([]any, 0, len(allowlist)*2)
	for _, suffix := range allowlist {
		suffix = strings.TrimSpace(suffix)
		if suffix == "" {
			continue
		}
		conds = append(conds, "(domain = ? OR domain LIKE ?)")
		args = append(args, suffix, "%."+suffix)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "(" + strings.Join(conds, " OR ") + ")", args
}

// buildAnalyticsPrewhereAndWhere 生成 100% 参数化的 PREWHERE timestamp 范围与 WHERE 过滤子句
func (s *NginxAnalyticsService) buildAnalyticsPrewhereAndWhere(
	startTime, endTime time.Time,
	f NginxAnalyticsFilter,
	extraConds ...string,
) (string, []any) {
	args := []any{startTime, endTime}
	conds := make([]string, 0, 6+len(extraConds))

	if ip := strings.TrimSpace(f.ServerIP); ip != "" {
		conds = append(conds, "server_ip = ?")
		args = append(args, ip)
	}

	domain := strings.TrimSpace(f.Domain)
	switch {
	case domain == EmptyDomainSentinel:
		conds = append(conds, "domain = ''")
	case domain != "":
		conds = append(conds, "domain = ?")
		args = append(args, domain)
	default:
		if allowCond, allowArgs := s.domainAllowlistCond(); allowCond != "" {
			conds = append(conds, allowCond)
			args = append(args, allowArgs...)
		}
	}

	if stCond, stArgs := buildStatusFilterCond(f.Status); stCond != "" {
		conds = append(conds, stCond)
		args = append(args, stArgs...)
	}

	if p := strings.TrimSpace(f.Path); p != "" {
		if strings.EqualFold(strings.TrimSpace(f.URIMode), "top_path") {
			conds = append(conds, "top_path = ?")
		} else {
			conds = append(conds, "path = ?")
		}
		args = append(args, p)
	}

	if cip := strings.TrimSpace(f.ClientIP); cip != "" {
		conds = append(conds, "client_ip = ?")
		args = append(args, cip)
	}

	for _, ec := range extraConds {
		if strings.TrimSpace(ec) != "" {
			conds = append(conds, ec)
		}
	}

	clause := "PREWHERE timestamp >= ? AND timestamp <= ?"
	if len(conds) > 0 {
		clause += " WHERE " + strings.Join(conds, " AND ")
	}
	return clause, args
}

func buildStatusFilterCond(raw string) (string, []any) {
	st := strings.ToLower(strings.TrimSpace(raw))
	switch st {
	case "", "all":
		return "", nil
	case "1xx":
		return "(status >= 100 AND status < 200)", nil
	case "2xx":
		return "(status >= 200 AND status < 300)", nil
	case "3xx":
		return "(status >= 300 AND status < 400)", nil
	case "4xx":
		return "(status >= 400 AND status < 500)", nil
	case "5xx":
		return "(status >= 500 AND status < 600)", nil
	case "non2xx":
		return "(status < 200 OR status >= 300)", nil
	default:
		if code, err := strconv.Atoi(st); err == nil && code >= 100 && code <= 599 {
			return "status = ?", []any{int32(code)}
		}
		return "", nil
	}
}

// ==================== 1. GET /options ====================

// GetOptions 查询连通状态与当前时间窗内活跃的网关节点、域名（含空域名检测）、Top 接口与 Top 访客 IP
func (s *NginxAnalyticsService) GetOptions(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsOptions, error) {
	return s.getOptionsCached(ctx, f)
}

func (s *NginxAnalyticsService) queryOptions(ctx context.Context, f NginxAnalyticsFilter, w nginxAnalyticsWindow) (*NginxAnalyticsOptions, error) {
	out := &NginxAnalyticsOptions{
		Connected:    false,
		Database:     s.databaseName(),
		Error:        "",
		ServerIPs:    []string{},
		Domains:      []string{},
		TopPaths:     []string{},
		TopClientIPs: []string{},
	}
	startTime, endTime := w.startTime, w.endTime
	tbl := s.accessTable()

	// 1. 网关节点候选（受时间窗与域名白名单约束，不受当前选中 server_ip/domain 窄化，方便切换）
	baseFilter := NginxAnalyticsFilter{}
	gwClause, gwArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, baseFilter, "server_ip != ''")
	qCtx1, cancel1 := s.queryCtx(ctx)
	gwRows, err := s.querier.Query(qCtx1, fmt.Sprintf(`
		SELECT server_ip, toUInt64(count()) AS c
		FROM %s
		%s
		GROUP BY server_ip
		ORDER BY c DESC, server_ip ASC
		LIMIT 100
	`, tbl, gwClause), gwArgs...)
	if err != nil {
		cancel1()
		return nil, fmt.Errorf("查询网关节点列表失败: %w", err)
	}
	for gwRows.Next() {
		var ip string
		var c uint64
		if sErr := gwRows.Scan(&ip, &c); sErr != nil {
			gwRows.Close()
			cancel1()
			return nil, fmt.Errorf("扫描网关节点列表失败: %w", sErr)
		}
		if ip != "" {
			out.ServerIPs = append(out.ServerIPs, ip)
		}
	}
	if rErr := gwRows.Err(); rErr != nil {
		gwRows.Close()
		cancel1()
		return nil, rErr
	}
	gwRows.Close()
	cancel1()

	// 2. 域名列表与宿主机空域名存在性检测（遵守 CONTEXT.md：默认统计全部入口，识别 domain = ''）
	domClause, domArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, baseFilter)
	qCtx2, cancel2 := s.queryCtx(ctx)
	domRows, err := s.querier.Query(qCtx2, fmt.Sprintf(`
		SELECT domain, toUInt64(count()) AS c
		FROM %s
		%s
		GROUP BY domain
		ORDER BY c DESC, domain ASC
		LIMIT 201
	`, tbl, domClause), domArgs...)
	if err != nil {
		cancel2()
		return nil, fmt.Errorf("查询域名列表失败: %w", err)
	}
	for domRows.Next() {
		var dom string
		var c uint64
		if sErr := domRows.Scan(&dom, &c); sErr != nil {
			domRows.Close()
			cancel2()
			return nil, fmt.Errorf("扫描域名列表失败: %w", sErr)
		}
		if dom == "" {
			if c > 0 {
				out.HasEmptyDomain = true
			}
			continue
		}
		if len(out.Domains) < 200 {
			out.Domains = append(out.Domains, dom)
		}
	}
	if rErr := domRows.Err(); rErr != nil {
		domRows.Close()
		cancel2()
		return nil, rErr
	}
	domRows.Close()
	cancel2()

	// 3. Top 100 接口路径（联动已选网关节点与域名）
	scopedFilter := NginxAnalyticsFilter{
		ServerIP: f.ServerIP,
		Domain:   f.Domain,
		Status:   f.Status,
	}
	pathClause, pathArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, scopedFilter, "path != ''")
	qCtx3, cancel3 := s.queryCtx(ctx)
	pathRows, err := s.querier.Query(qCtx3, fmt.Sprintf(`
		SELECT path, toUInt64(count()) AS c
		FROM %s
		%s
		GROUP BY path
		ORDER BY c DESC, path ASC
		LIMIT 100
	`, tbl, pathClause), pathArgs...)
	if err != nil {
		cancel3()
		return nil, fmt.Errorf("查询 Top 接口候选失败: %w", err)
	}
	for pathRows.Next() {
		var p string
		var c uint64
		if sErr := pathRows.Scan(&p, &c); sErr != nil {
			pathRows.Close()
			cancel3()
			return nil, fmt.Errorf("扫描 Top 接口候选失败: %w", sErr)
		}
		if p != "" {
			out.TopPaths = append(out.TopPaths, p)
		}
	}
	if rErr := pathRows.Err(); rErr != nil {
		pathRows.Close()
		cancel3()
		return nil, rErr
	}
	pathRows.Close()
	cancel3()

	// 4. Top 100 访客客户端 IP（联动已选网关节点与域名）
	cipClause, cipArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, scopedFilter, "client_ip != ''")
	qCtx4, cancel4 := s.queryCtx(ctx)
	cipRows, err := s.querier.Query(qCtx4, fmt.Sprintf(`
		SELECT client_ip, toUInt64(count()) AS c
		FROM %s
		%s
		GROUP BY client_ip
		ORDER BY c DESC, client_ip ASC
		LIMIT 100
	`, tbl, cipClause), cipArgs...)
	if err != nil {
		cancel4()
		return nil, fmt.Errorf("查询 Top 访客 IP 候选失败: %w", err)
	}
	for cipRows.Next() {
		var cip string
		var c uint64
		if sErr := cipRows.Scan(&cip, &c); sErr != nil {
			cipRows.Close()
			cancel4()
			return nil, fmt.Errorf("扫描 Top 访客 IP 候选失败: %w", sErr)
		}
		if cip != "" {
			out.TopClientIPs = append(out.TopClientIPs, cip)
		}
	}
	if rErr := cipRows.Err(); rErr != nil {
		cipRows.Close()
		cancel4()
		return nil, rErr
	}
	cipRows.Close()
	cancel4()

	out.Connected = true
	return out, nil
}

// ==================== 2. GET /overview ====================

var fixedLatencyBucketLabels = [6]string{
	"<10ms",
	"10~50ms",
	"50~200ms",
	"200~500ms",
	"500ms~1s",
	">=1s",
}

// GetOverview 查询全局 KPI 汇总、核心时序曲线、耗时 6 档分布与 HTTP 方法分布
func (s *NginxAnalyticsService) GetOverview(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsOverview, error) {
	return s.getOverviewCached(ctx, f)
}

func (s *NginxAnalyticsService) queryOverview(ctx context.Context, f NginxAnalyticsFilter, w nginxAnalyticsWindow) (*NginxAnalyticsOverview, error) {
	startTime, endTime, startSec, endSec, stepSec := w.startTime, w.endTime, w.startSec, w.endSec, w.stepSec
	out := &NginxAnalyticsOverview{
		Connected:      false,
		Error:          "",
		Start:          startSec,
		End:            endSec,
		StepSeconds:    stepSec,
		Series:         []NginxAnalyticsSeriesPoint{},
		LatencyBuckets: makeEmptyLatencyBuckets(),
		Methods:        []DimensionItem{},
	}

	tbl := s.accessTable()
	whereClause, whereArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, f)

	// 1. 单次扫描同时计算 KPI 汇总与 6 档耗时分布桶
	var (
		totalPV, uniqueUV, reqBytes, respBytes       uint64
		c2xx, c3xx, c4xx, c5xx, slow500ms            uint64
		b0, b1, b2, b3, b4, b5                       uint64
		avgRT, avgUT                                 float64
		qs                                           []float64
	)
	qCtx1, cancel1 := s.queryCtx(ctx)
	kpiSQL := fmt.Sprintf(`
		SELECT
			toUInt64(count()) AS total_pv,
			toUInt64(uniqCombined(client_ip)) AS unique_uv,
			toFloat64(if(count() > 0, avg(toFloat64(responsetime)), 0)) AS avg_rt,
			quantilesTDigest(0.5, 0.95, 0.99)(toFloat64(responsetime)) AS qs,
			toFloat64(if(count() > 0, avg(greatest(toFloat64(upstreamtime), 0)), 0)) AS avg_ut,
			toUInt64(sum(greatest(toInt64(request_length), 0))) AS req_bytes,
			toUInt64(sum(greatest(toInt64(response_length), 0))) AS resp_bytes,
			toUInt64(countIf(status >= 200 AND status < 300)) AS c2xx,
			toUInt64(countIf(status >= 300 AND status < 400)) AS c3xx,
			toUInt64(countIf(status >= 400 AND status < 500)) AS c4xx,
			toUInt64(countIf(status >= 500 AND status < 600)) AS c5xx,
			toUInt64(countIf(responsetime >= 0.5)) AS slow_500ms,
			toUInt64(countIf(responsetime < 0.01)) AS b_lt10,
			toUInt64(countIf(responsetime >= 0.01 AND responsetime < 0.05)) AS b_10_50,
			toUInt64(countIf(responsetime >= 0.05 AND responsetime < 0.2)) AS b_50_200,
			toUInt64(countIf(responsetime >= 0.2 AND responsetime < 0.5)) AS b_200_500,
			toUInt64(countIf(responsetime >= 0.5 AND responsetime < 1.0)) AS b_500_1s,
			toUInt64(countIf(responsetime >= 1.0)) AS b_ge1s
		FROM %s
		%s
	`, tbl, whereClause)

	if err := s.querier.QueryRow(qCtx1, kpiSQL, whereArgs...).Scan(
		&totalPV, &uniqueUV, &avgRT, &qs, &avgUT,
		&reqBytes, &respBytes,
		&c2xx, &c3xx, &c4xx, &c5xx, &slow500ms,
		&b0, &b1, &b2, &b3, &b4, &b5,
	); err != nil {
		cancel1()
		return nil, fmt.Errorf("查询流量总览 KPI 失败: %w", err)
	}
	cancel1()

	var p50, p95, p99 float64
	if len(qs) >= 3 {
		p50 = sanitizeFloat(qs[0])
		p95 = sanitizeFloat(qs[1])
		p99 = sanitizeFloat(qs[2])
	}

	windowSec := float64(endSec - startSec)
	if windowSec < 1 {
		windowSec = 1
	}
	successRate := 0.0
	if totalPV > 0 {
		successRate = sanitizeFloat(float64(c2xx+c3xx) * 100.0 / float64(totalPV))
	}

	rawBucketCounts := [6]uint64{b0, b1, b2, b3, b4, b5}
	for i, lbl := range fixedLatencyBucketLabels {
		out.LatencyBuckets[i] = NginxLatencyBucket{
			Bucket:   lbl,
			Count:    rawBucketCounts[i],
			RatioPct: calcRatioPct(rawBucketCounts[i], totalPV),
		}
	}

	// 2. 分桶时序聚合（单次扫描）
	bucketMap := make(map[int64]NginxAnalyticsSeriesPoint)
	var peakQPS, peakOutBps float64
	if totalPV > 0 {
		qCtx2, cancel2 := s.queryCtx(ctx)
		seriesArgs := make([]any, 0, 2+len(whereArgs))
		seriesArgs = append(seriesArgs, stepSec, stepSec)
		seriesArgs = append(seriesArgs, whereArgs...)

		seriesSQL := fmt.Sprintf(`
			SELECT
				toInt64(intDiv(toUnixTimestamp(timestamp), toUInt32(?))) * toInt64(?) AS bucket_ts,
				toUInt64(count()) AS pv,
				toUInt64(uniqCombined(client_ip)) AS uv,
				toFloat64(if(count() > 0, avg(toFloat64(responsetime)), 0)) AS avg_rt,
				quantilesTDigest(0.5, 0.95, 0.99)(toFloat64(responsetime)) AS qs,
				toFloat64(if(count() > 0, avg(greatest(toFloat64(upstreamtime), 0)), 0)) AS avg_ut,
				toUInt64(sum(greatest(toInt64(request_length), 0))) AS in_bytes,
				toUInt64(sum(greatest(toInt64(response_length), 0))) AS out_bytes,
				toUInt64(countIf(status >= 100 AND status < 200)) AS c1xx,
				toUInt64(countIf(status >= 200 AND status < 300)) AS c2xx,
				toUInt64(countIf(status >= 300 AND status < 400)) AS c3xx,
				toUInt64(countIf(status >= 400 AND status < 500)) AS c4xx,
				toUInt64(countIf(status >= 500 AND status < 600)) AS c5xx,
				toUInt64(countIf(responsetime >= 0.5)) AS slow_cnt
			FROM %s
			%s
			GROUP BY bucket_ts
			ORDER BY bucket_ts ASC
		`, tbl, whereClause)

		sRows, err := s.querier.Query(qCtx2, seriesSQL, seriesArgs...)
		if err != nil {
			cancel2()
			return nil, fmt.Errorf("查询流量时序趋势失败: %w", err)
		}
		stepF := float64(stepSec)
		for sRows.Next() {
			var (
				bTs                                            int64
				pv, uv, inBytes, outBytes                      uint64
				sc1, sc2, sc3, sc4, sc5, slowCnt               uint64
				bAvgRT, bAvgUT                                 float64
				bQs                                            []float64
			)
			if sErr := sRows.Scan(
				&bTs, &pv, &uv, &bAvgRT, &bQs, &bAvgUT,
				&inBytes, &outBytes,
				&sc1, &sc2, &sc3, &sc4, &sc5, &slowCnt,
			); sErr != nil {
				sRows.Close()
				cancel2()
				return nil, fmt.Errorf("扫描流量时序趋势失败: %w", sErr)
			}
			var bp50, bp95, bp99 float64
			if len(bQs) >= 3 {
				bp50 = sanitizeFloat(bQs[0])
				bp95 = sanitizeFloat(bQs[1])
				bp99 = sanitizeFloat(bQs[2])
			}
			qps := sanitizeFloat(float64(pv) / stepF)
			inBps := sanitizeFloat(float64(inBytes) / stepF)
			outBps := sanitizeFloat(float64(outBytes) / stepF)
			if qps > peakQPS {
				peakQPS = qps
			}
			if outBps > peakOutBps {
				peakOutBps = outBps
			}
			bucketMap[bTs] = NginxAnalyticsSeriesPoint{
				T:              bTs,
				PV:             pv,
				UV:             uv,
				QPS:            qps,
				AvgLatencySec:  sanitizeFloat(bAvgRT),
				P50LatencySec:  bp50,
				P95LatencySec:  bp95,
				P99LatencySec:  bp99,
				AvgUpstreamSec: sanitizeFloat(bAvgUT),
				InBps:          inBps,
				OutBps:         outBps,
				C1xx:           sc1,
				C2xx:           sc2,
				C3xx:           sc3,
				C4xx:           sc4,
				C5xx:           sc5,
				SlowCount:      slowCnt,
				SlowRatioPct:   calcRatioPct(slowCnt, pv),
			}
		}
		if rErr := sRows.Err(); rErr != nil {
			sRows.Close()
			cancel2()
			return nil, rErr
		}
		sRows.Close()
		cancel2()

		grid := buildAlignedBucketTimestamps(startSec, endSec, stepSec)
		out.Series = make([]NginxAnalyticsSeriesPoint, len(grid))
		for i, ts := range grid {
			if pt, ok := bucketMap[ts]; ok {
				out.Series[i] = pt
			} else {
				out.Series[i] = NginxAnalyticsSeriesPoint{T: ts}
			}
		}
	}

	out.KPI = NginxAnalyticsKPI{
		TotalPV:        totalPV,
		UniqueUV:       uniqueUV,
		AvgQPS:         sanitizeFloat(float64(totalPV) / windowSec),
		PeakQPS:        peakQPS,
		SuccessRate:    successRate,
		AvgLatencySec:  sanitizeFloat(avgRT),
		P50LatencySec:  p50,
		P95LatencySec:  p95,
		P99LatencySec:  p99,
		AvgUpstreamSec: sanitizeFloat(avgUT),
		TotalReqBytes:  reqBytes,
		TotalRespBytes: respBytes,
		PeakOutBps:     peakOutBps,
		Count2xx:       c2xx,
		Count3xx:       c3xx,
		Count4xx:       c4xx,
		Count5xx:       c5xx,
		SlowCount500ms: slow500ms,
	}

	// 3. HTTP 请求方法占比分布
	if totalPV > 0 {
		methods, err := s.queryDimensionList(ctx, tbl, "if(request_method = '', '(未知)', request_method)", whereClause, whereArgs, totalPV, 20)
		if err != nil {
			return nil, fmt.Errorf("查询 HTTP 方法分布失败: %w", err)
		}
		out.Methods = methods
	}

	out.Connected = true
	return out, nil
}

func makeEmptyLatencyBuckets() []NginxLatencyBucket {
	res := make([]NginxLatencyBucket, len(fixedLatencyBucketLabels))
	for i, lbl := range fixedLatencyBucketLabels {
		res[i] = NginxLatencyBucket{Bucket: lbl, Count: 0, RatioPct: 0}
	}
	return res
}

// ==================== 3. GET /upstreams ====================

// GetUpstreams 查询网关节点（server_ip）与后端上游实例（upstreamhost）的汇总对比及 Top 10 时序占比曲线
func (s *NginxAnalyticsService) GetUpstreams(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsUpstreams, error) {
	return s.getUpstreamsCached(ctx, f)
}

func (s *NginxAnalyticsService) queryUpstreams(ctx context.Context, f NginxAnalyticsFilter, w nginxAnalyticsWindow) (*NginxAnalyticsUpstreams, error) {
	startTime, endTime, startSec, endSec, stepSec, limit := w.startTime, w.endTime, w.startSec, w.endSec, w.stepSec, w.limit
	out := &NginxAnalyticsUpstreams{
		Connected:   false,
		Error:       "",
		StepSeconds: stepSec,
		Timestamps:  []int64{},
		Gateways:    []GatewayNodeSeries{},
		Upstreams:   []UpstreamNodeSeries{},
	}

	tbl := s.accessTable()
	whereClause, whereArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, f)

	// 1. 网关节点汇总
	gwArgs := append(append([]any{}, whereArgs...), limit)
	qCtx1, cancel1 := s.queryCtx(ctx)
	gwRows, err := s.querier.Query(qCtx1, fmt.Sprintf(`
		SELECT
			if(server_ip = '', '(未知网关)', server_ip) AS gw,
			toUInt64(count()) AS pv,
			toFloat64(if(count() > 0, avg(toFloat64(responsetime)), 0)) AS avg_rt,
			quantilesTDigest(0.95)(toFloat64(responsetime)) AS qs,
			toUInt64(countIf(status >= 500 AND status < 600)) AS c5xx
		FROM %s
		%s
		GROUP BY gw
		ORDER BY pv DESC, gw ASC
		LIMIT ?
	`, tbl, whereClause), gwArgs...)
	if err != nil {
		cancel1()
		return nil, fmt.Errorf("查询网关节点统计失败: %w", err)
	}
	var totalGatewayPV uint64
	for gwRows.Next() {
		var (
			name   string
			pv     uint64
			avgRT  float64
			qs     []float64
			c5xx   uint64
		)
		if sErr := gwRows.Scan(&name, &pv, &avgRT, &qs, &c5xx); sErr != nil {
			gwRows.Close()
			cancel1()
			return nil, fmt.Errorf("扫描网关节点统计失败: %w", sErr)
		}
		totalGatewayPV += pv
		p95 := 0.0
		if len(qs) >= 1 {
			p95 = sanitizeFloat(qs[0])
		}
		out.Gateways = append(out.Gateways, GatewayNodeSeries{
			Name:           name,
			TotalPV:        pv,
			AvgLatencySec:  sanitizeFloat(avgRT),
			P95LatencySec:  p95,
			Count5xx:       c5xx,
			Error5xxPct:    calcRatioPct(c5xx, pv),
			QPSSeries:      []float64{},
			SharePctSeries: []float64{},
			LatencySeries:  []float64{},
		})
	}
	if rErr := gwRows.Err(); rErr != nil {
		gwRows.Close()
		cancel1()
		return nil, rErr
	}
	gwRows.Close()
	cancel1()

	// 2. 后端上游实例汇总（空 upstreamhost 或 '-' 统一归为 '(本地直响)'）
	upArgs := append(append([]any{}, whereArgs...), limit)
	qCtx2, cancel2 := s.queryCtx(ctx)
	upRows, err := s.querier.Query(qCtx2, fmt.Sprintf(`
		SELECT
			if(upstreamhost = '' OR upstreamhost = '-', '(本地直响)', upstreamhost) AS up,
			toUInt64(count()) AS pv,
			toFloat64(if(count() > 0, avg(greatest(toFloat64(upstreamtime), 0)), 0)) AS avg_ut,
			quantilesTDigest(0.95)(greatest(toFloat64(upstreamtime), 0)) AS qs_ut,
			toFloat64(if(count() > 0, avg(toFloat64(responsetime)), 0)) AS avg_rt,
			toUInt64(countIf(status >= 400 AND status < 500)) AS c4xx,
			toUInt64(countIf(status >= 500 AND status < 600)) AS c5xx
		FROM %s
		%s
		GROUP BY up
		ORDER BY pv DESC, up ASC
		LIMIT ?
	`, tbl, whereClause), upArgs...)
	if err != nil {
		cancel2()
		return nil, fmt.Errorf("查询上游实例统计失败: %w", err)
	}
	var totalUpstreamPV uint64
	for upRows.Next() {
		var (
			name           string
			pv, c4xx, c5xx uint64
			avgUT, avgRT   float64
			qsUT           []float64
		)
		if sErr := upRows.Scan(&name, &pv, &avgUT, &qsUT, &avgRT, &c4xx, &c5xx); sErr != nil {
			upRows.Close()
			cancel2()
			return nil, fmt.Errorf("扫描上游实例统计失败: %w", sErr)
		}
		totalUpstreamPV += pv
		p95UT := 0.0
		if len(qsUT) >= 1 {
			p95UT = sanitizeFloat(qsUT[0])
		}
		out.Upstreams = append(out.Upstreams, UpstreamNodeSeries{
			Name:           name,
			TotalPV:        pv,
			AvgUpstreamSec: sanitizeFloat(avgUT),
			P95UpstreamSec: p95UT,
			AvgLatencySec:  sanitizeFloat(avgRT),
			Count4xx:       c4xx,
			Count5xx:       c5xx,
			Error5xxPct:    calcRatioPct(c5xx, pv),
			QPSSeries:      []float64{},
			SharePctSeries: []float64{},
			LatencySeries:  []float64{},
		})
	}
	if rErr := upRows.Err(); rErr != nil {
		upRows.Close()
		cancel2()
		return nil, rErr
	}
	upRows.Close()
	cancel2()

	denomPV := totalGatewayPV
	if totalUpstreamPV > denomPV {
		denomPV = totalUpstreamPV
	}
	if denomPV == 0 {
		out.Connected = true
		return out, nil
	}

	for i := range out.Gateways {
		out.Gateways[i].RatioPct = calcRatioPct(out.Gateways[i].TotalPV, denomPV)
	}
	for i := range out.Upstreams {
		out.Upstreams[i].RatioPct = calcRatioPct(out.Upstreams[i].TotalPV, denomPV)
	}

	grid := buildAlignedBucketTimestamps(startSec, endSec, stepSec)
	out.Timestamps = grid
	tsIndex := make(map[int64]int, len(grid))
	for i, ts := range grid {
		tsIndex[ts] = i
	}
	stepF := float64(stepSec)

	// 3. Top 10 网关节点分桶时序与服务端直接占比计算
	if len(out.Gateways) > 0 && len(grid) > 0 {
		topGWCount := len(out.Gateways)
		if topGWCount > nginxAnalyticsTopSeriesNodes {
			topGWCount = nginxAnalyticsTopSeriesNodes
		}
		topGWNames := make([]string, topGWCount)
		gwIdxByName := make(map[string]int, topGWCount)
		placeholders := make([]string, topGWCount)
		inArgs := make([]any, topGWCount)
		for i := 0; i < topGWCount; i++ {
			name := out.Gateways[i].Name
			topGWNames[i] = name
			gwIdxByName[name] = i
			placeholders[i] = "?"
			inArgs[i] = name
			out.Gateways[i].QPSSeries = make([]float64, len(grid))
			out.Gateways[i].SharePctSeries = make([]float64, len(grid))
			out.Gateways[i].LatencySeries = make([]float64, len(grid))
		}

		gwSeriesArgs := make([]any, 0, 2+len(inArgs)+len(whereArgs))
		gwSeriesArgs = append(gwSeriesArgs, stepSec, stepSec)
		gwSeriesArgs = append(gwSeriesArgs, inArgs...)
		gwSeriesArgs = append(gwSeriesArgs, whereArgs...)

		gwExpr := "if(server_ip = '', '(未知网关)', server_ip)"
		qCtx3, cancel3 := s.queryCtx(ctx)
		gwSRows, sErr := s.querier.Query(qCtx3, fmt.Sprintf(`
			SELECT
				toInt64(intDiv(toUnixTimestamp(timestamp), toUInt32(?))) * toInt64(?) AS bucket_ts,
				if(%s IN (%s), %s, '__OTHER__') AS gw_grp,
				toUInt64(count()) AS pv,
				toFloat64(if(count() > 0, avg(toFloat64(responsetime)), 0)) AS avg_rt
			FROM %s
			%s
			GROUP BY bucket_ts, gw_grp
			ORDER BY bucket_ts ASC
		`, gwExpr, strings.Join(placeholders, ","), gwExpr, tbl, whereClause), gwSeriesArgs...)
		if sErr != nil {
			cancel3()
			return nil, fmt.Errorf("查询网关时序曲线失败: %w", sErr)
		}

		type bucketNodeStat struct {
			pv    uint64
			avgRT float64
		}
		bucketTotals := make([]uint64, len(grid))
		gwCell := make([][]bucketNodeStat, topGWCount)
		for i := range gwCell {
			gwCell[i] = make([]bucketNodeStat, len(grid))
		}
		for gwSRows.Next() {
			var bTs int64
			var grp string
			var pv uint64
			var avgRT float64
			if err := gwSRows.Scan(&bTs, &grp, &pv, &avgRT); err != nil {
				gwSRows.Close()
				cancel3()
				return nil, fmt.Errorf("扫描网关时序曲线失败: %w", err)
			}
			bIdx, ok := tsIndex[bTs]
			if !ok {
				continue
			}
			bucketTotals[bIdx] += pv
			if gIdx, isTop := gwIdxByName[grp]; isTop {
				gwCell[gIdx][bIdx] = bucketNodeStat{pv: pv, avgRT: sanitizeFloat(avgRT)}
			}
		}
		if rErr := gwSRows.Err(); rErr != nil {
			gwSRows.Close()
			cancel3()
			return nil, rErr
		}
		gwSRows.Close()
		cancel3()

		for gIdx := 0; gIdx < topGWCount; gIdx++ {
			for bIdx := range grid {
				st := gwCell[gIdx][bIdx]
				out.Gateways[gIdx].QPSSeries[bIdx] = sanitizeFloat(float64(st.pv) / stepF)
				out.Gateways[gIdx].SharePctSeries[bIdx] = calcRatioPct(st.pv, bucketTotals[bIdx])
				out.Gateways[gIdx].LatencySeries[bIdx] = st.avgRT
			}
		}
	}

	// 4. Top 10 后端上游实例分桶时序与服务端直接占比计算
	if len(out.Upstreams) > 0 && len(grid) > 0 {
		topUPCount := len(out.Upstreams)
		if topUPCount > nginxAnalyticsTopSeriesNodes {
			topUPCount = nginxAnalyticsTopSeriesNodes
		}
		upIdxByName := make(map[string]int, topUPCount)
		placeholders := make([]string, topUPCount)
		inArgs := make([]any, topUPCount)
		for i := 0; i < topUPCount; i++ {
			name := out.Upstreams[i].Name
			upIdxByName[name] = i
			placeholders[i] = "?"
			inArgs[i] = name
			out.Upstreams[i].QPSSeries = make([]float64, len(grid))
			out.Upstreams[i].SharePctSeries = make([]float64, len(grid))
			out.Upstreams[i].LatencySeries = make([]float64, len(grid))
		}

		upSeriesArgs := make([]any, 0, 2+len(inArgs)+len(whereArgs))
		upSeriesArgs = append(upSeriesArgs, stepSec, stepSec)
		upSeriesArgs = append(upSeriesArgs, inArgs...)
		upSeriesArgs = append(upSeriesArgs, whereArgs...)

		upExpr := "if(upstreamhost = '' OR upstreamhost = '-', '(本地直响)', upstreamhost)"
		qCtx4, cancel4 := s.queryCtx(ctx)
		upSRows, sErr := s.querier.Query(qCtx4, fmt.Sprintf(`
			SELECT
				toInt64(intDiv(toUnixTimestamp(timestamp), toUInt32(?))) * toInt64(?) AS bucket_ts,
				if(%s IN (%s), %s, '__OTHER__') AS up_grp,
				toUInt64(count()) AS pv,
				toFloat64(if(count() > 0, avg(if(upstreamtime > 0, toFloat64(upstreamtime), toFloat64(responsetime))), 0)) AS avg_lat
			FROM %s
			%s
			GROUP BY bucket_ts, up_grp
			ORDER BY bucket_ts ASC
		`, upExpr, strings.Join(placeholders, ","), upExpr, tbl, whereClause), upSeriesArgs...)
		if sErr != nil {
			cancel4()
			return nil, fmt.Errorf("查询上游时序曲线失败: %w", sErr)
		}

		type bucketUpStat struct {
			pv     uint64
			avgLat float64
		}
		bucketTotals := make([]uint64, len(grid))
		upCell := make([][]bucketUpStat, topUPCount)
		for i := range upCell {
			upCell[i] = make([]bucketUpStat, len(grid))
		}
		for upSRows.Next() {
			var bTs int64
			var grp string
			var pv uint64
			var avgLat float64
			if err := upSRows.Scan(&bTs, &grp, &pv, &avgLat); err != nil {
				upSRows.Close()
				cancel4()
				return nil, fmt.Errorf("扫描上游时序曲线失败: %w", err)
			}
			bIdx, ok := tsIndex[bTs]
			if !ok {
				continue
			}
			bucketTotals[bIdx] += pv
			if uIdx, isTop := upIdxByName[grp]; isTop {
				upCell[uIdx][bIdx] = bucketUpStat{pv: pv, avgLat: sanitizeFloat(avgLat)}
			}
		}
		if rErr := upSRows.Err(); rErr != nil {
			upSRows.Close()
			cancel4()
			return nil, rErr
		}
		upSRows.Close()
		cancel4()

		for uIdx := 0; uIdx < topUPCount; uIdx++ {
			for bIdx := range grid {
				st := upCell[uIdx][bIdx]
				out.Upstreams[uIdx].QPSSeries[bIdx] = sanitizeFloat(float64(st.pv) / stepF)
				out.Upstreams[uIdx].SharePctSeries[bIdx] = calcRatioPct(st.pv, bucketTotals[bIdx])
				out.Upstreams[uIdx].LatencySeries[bIdx] = st.avgLat
			}
		}
	}

	out.Connected = true
	return out, nil
}

// ==================== 4. GET /uris ====================

// GetURIs 单次扫描聚合接口全景排行表（支持 path / top_path 切换与 6 维排序）及慢/错请求明细样本
func (s *NginxAnalyticsService) GetURIs(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsURIs, error) {
	return s.getURIsCached(ctx, f)
}

func (s *NginxAnalyticsService) queryURIs(ctx context.Context, f NginxAnalyticsFilter, w nginxAnalyticsWindow) (*NginxAnalyticsURIs, error) {
	groupBy := normalizeURIGroupBy(f.GroupBy)
	out := &NginxAnalyticsURIs{
		Connected:          false,
		Error:              "",
		GroupBy:            groupBy,
		Items:              []UriRankItem{},
		SlowOrErrorSamples: []NginxSampleLog{},
	}
	startTime, endTime, startSec, endSec, limit := w.startTime, w.endTime, w.startSec, w.endSec, w.limit
	windowSec := float64(endSec - startSec)
	if windowSec < 1 {
		windowSec = 1
	}
	tbl := s.accessTable()

	uriExpr := "if(path = '', '/', path)"
	if groupBy == "top_path" {
		uriExpr = "if(top_path != '', top_path, if(path = '', '/', path))"
	}
	orderExpr := resolveURISortOrderSQL(f.SortBy)

	whereClause, whereArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, f)
	rankArgs := append(append([]any{}, whereArgs...), limit)

	qCtx1, cancel1 := s.queryCtx(ctx)
	rankSQL := fmt.Sprintf(`
		SELECT
			%s AS uri_key,
			toUInt64(count()) AS pv,
			toUInt64(uniqCombined(client_ip)) AS uv,
			toFloat64(if(count() > 0, avg(greatest(toFloat64(response_length), 0)), 0)) AS avg_resp_bytes,
			toUInt64(sum(greatest(toInt64(response_length), 0))) AS total_resp_bytes,
			toFloat64(if(count() > 0, avg(toFloat64(responsetime)), 0)) AS avg_rt,
			quantilesTDigest(0.5, 0.95, 0.99)(toFloat64(responsetime)) AS qs,
			toFloat64(if(count() > 0, max(toFloat64(responsetime)), 0)) AS max_rt,
			toUInt64(countIf(status >= 200 AND status < 300)) AS c2xx,
			toUInt64(countIf(status >= 400 AND status < 500)) AS c4xx,
			toUInt64(countIf(status >= 500 AND status < 600)) AS c5xx,
			toUInt64(countIf(responsetime >= 0.5)) AS slow_500ms
		FROM %s
		%s
		GROUP BY uri_key
		ORDER BY %s
		LIMIT ?
	`, uriExpr, tbl, whereClause, orderExpr)

	rRows, err := s.querier.Query(qCtx1, rankSQL, rankArgs...)
	if err != nil {
		cancel1()
		return nil, fmt.Errorf("查询接口全景排行失败: %w", err)
	}
	for rRows.Next() {
		var (
			uri                             string
			pv, uv, totalResp               uint64
			c2xx, c4xx, c5xx, slow500ms     uint64
			avgResp, avgRT, maxRT           float64
			qs                              []float64
		)
		if sErr := rRows.Scan(
			&uri, &pv, &uv, &avgResp, &totalResp,
			&avgRT, &qs, &maxRT,
			&c2xx, &c4xx, &c5xx, &slow500ms,
		); sErr != nil {
			rRows.Close()
			cancel1()
			return nil, fmt.Errorf("扫描接口全景排行失败: %w", sErr)
		}
		var p50, p95, p99 float64
		if len(qs) >= 3 {
			p50 = sanitizeFloat(qs[0])
			p95 = sanitizeFloat(qs[1])
			p99 = sanitizeFloat(qs[2])
		}
		out.Items = append(out.Items, UriRankItem{
			URI:            uri,
			PV:             pv,
			UV:             uv,
			QPS:            sanitizeFloat(float64(pv) / windowSec),
			AvgRespBytes:   sanitizeFloat(avgResp),
			TotalRespBytes: totalResp,
			AvgLatencySec:  sanitizeFloat(avgRT),
			P50LatencySec:  p50,
			P95LatencySec:  p95,
			P99LatencySec:  p99,
			MaxLatencySec:  sanitizeFloat(maxRT),
			Count2xx:       c2xx,
			Count4xx:       c4xx,
			Count5xx:       c5xx,
			SlowCount500ms: slow500ms,
			ErrorRatePct:   calcRatioPct(c4xx+c5xx, pv),
			Error5xxPct:    calcRatioPct(c5xx, pv),
		})
	}
	if rErr := rRows.Err(); rErr != nil {
		rRows.Close()
		cancel1()
		return nil, rErr
	}
	rRows.Close()
	cancel1()

	// 2. 最近 50 条慢请求（responsetime >= 0.5）或错误请求（status >= 400）样本
	sampleClause, sampleArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, f, "(responsetime >= 0.5 OR status >= 400)")
	sampleArgs = append(sampleArgs, nginxAnalyticsSampleLimit)

	qCtx2, cancel2 := s.queryCtx(ctx)
	sampleSQL := fmt.Sprintf(`
		SELECT
			timestamp,
			server_ip,
			domain,
			request_method,
			path,
			query,
			toInt32(status) AS st,
			toFloat64(responsetime) AS rt,
			greatest(toFloat64(upstreamtime), 0) AS ut,
			upstreamhost,
			greatest(toInt64(response_length), 0) AS resp_len,
			client_ip,
			client_region,
			client_city,
			http_user_agent
		FROM %s
		%s
		ORDER BY timestamp DESC
		LIMIT ?
	`, tbl, sampleClause)

	smRows, err := s.querier.Query(qCtx2, sampleSQL, sampleArgs...)
	if err != nil {
		cancel2()
		return nil, fmt.Errorf("查询慢/错请求明细样本失败: %w", err)
	}
	for smRows.Next() {
		var (
			ts                                                     time.Time
			serverIP, domain, method, path, rawQ, upHost, clientIP string
			cRegion, cCity, ua                                     string
			status                                                 int32
			rt, ut                                                 float64
			respLen                                                int64
		)
		if sErr := smRows.Scan(
			&ts, &serverIP, &domain, &method, &path, &rawQ,
			&status, &rt, &ut, &upHost, &respLen,
			&clientIP, &cRegion, &cCity, &ua,
		); sErr != nil {
			smRows.Close()
			cancel2()
			return nil, fmt.Errorf("扫描慢/错请求明细样本失败: %w", sErr)
		}
		out.SlowOrErrorSamples = append(out.SlowOrErrorSamples, NginxSampleLog{
			Timestamp:       ts.UTC().Format(time.RFC3339),
			ServerIP:        serverIP,
			Domain:          domain,
			Method:          method,
			Path:            path,
			Query:           rawQ,
			Status:          status,
			ResponseTimeSec: sanitizeFloat(rt),
			UpstreamTimeSec: sanitizeFloat(ut),
			UpstreamHost:    upHost,
			ResponseBytes:   respLen,
			ClientIP:        clientIP,
			Region:          formatClientLocation(cRegion, cCity),
			UserAgent:       ua,
		})
	}
	if rErr := smRows.Err(); rErr != nil {
		smRows.Close()
		cancel2()
		return nil, rErr
	}
	smRows.Close()
	cancel2()

	out.Connected = true
	return out, nil
}

func normalizeURIGroupBy(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "top_path") {
		return "top_path"
	}
	return "path"
}

func resolveURISortOrderSQL(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "p95":
		return "if(isNaN(qs[2]), 0.0, qs[2]) DESC, pv DESC"
	case "avg":
		return "avg_rt DESC, pv DESC"
	case "resp_bytes":
		return "total_resp_bytes DESC, pv DESC"
	case "err_5xx":
		return "c5xx DESC, pv DESC"
	case "slow":
		return "slow_500ms DESC, pv DESC"
	default:
		return "pv DESC, uri_key ASC"
	}
}

// ==================== 5. GET /clients ====================

// GetClients 查询访客 IP 排行、省市地域排行、Referer 与浏览器/OS/设备终端画像
func (s *NginxAnalyticsService) GetClients(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsClients, error) {
	return s.getClientsCached(ctx, f)
}

func (s *NginxAnalyticsService) queryClients(ctx context.Context, f NginxAnalyticsFilter, w nginxAnalyticsWindow) (*NginxAnalyticsClients, error) {
	out := &NginxAnalyticsClients{
		Connected: false,
		Error:     "",
		Clients:   []ClientRankItem{},
		Regions:   []DimensionItem{},
		Cities:    []DimensionItem{},
		Referers:  []DimensionItem{},
		Browsers:  []DimensionItem{},
		OSList:    []DimensionItem{},
		Devices:   []DimensionItem{},
	}
	startTime, endTime, startSec, endSec, limit := w.startTime, w.endTime, w.startSec, w.endSec, w.limit
	windowSec := float64(endSec - startSec)
	if windowSec < 1 {
		windowSec = 1
	}
	tbl := s.accessTable()
	whereClause, whereArgs := s.buildAnalyticsPrewhereAndWhere(startTime, endTime, f)

	// 1. 窗口总请求数（作为各维度占比统一分母）
	var totalPV uint64
	qCtx0, cancel0 := s.queryCtx(ctx)
	if err := s.querier.QueryRow(qCtx0, fmt.Sprintf(`SELECT toUInt64(count()) FROM %s %s`, tbl, whereClause), whereArgs...).Scan(&totalPV); err != nil {
		cancel0()
		return nil, fmt.Errorf("查询访客总请求数失败: %w", err)
	}
	cancel0()
	if totalPV == 0 {
		out.Connected = true
		return out, nil
	}

	// 2. Top 客户端访客 IP 排行
	cipArgs := append(append([]any{}, whereArgs...), limit)
	qCtx1, cancel1 := s.queryCtx(ctx)
	cipSQL := fmt.Sprintf(`
		SELECT
			if(client_ip = '', '(未知)', client_ip) AS cip,
			anyLast(client_region) AS region,
			anyLast(client_city) AS city,
			toUInt64(count()) AS pv,
			toUInt64(sum(greatest(toInt64(request_length), 0))) AS req_bytes,
			toUInt64(sum(greatest(toInt64(response_length), 0))) AS resp_bytes,
			toFloat64(if(count() > 0, avg(toFloat64(responsetime)), 0)) AS avg_rt,
			toUInt64(countIf(status >= 400 AND status < 500)) AS c4xx,
			toUInt64(countIf(status >= 500 AND status < 600)) AS c5xx
		FROM %s
		%s
		GROUP BY cip
		ORDER BY pv DESC, cip ASC
		LIMIT ?
	`, tbl, whereClause)

	cRows, err := s.querier.Query(qCtx1, cipSQL, cipArgs...)
	if err != nil {
		cancel1()
		return nil, fmt.Errorf("查询访客 IP 排行失败: %w", err)
	}
	for cRows.Next() {
		var (
			cip, region, city               string
			pv, reqBytes, respBytes         uint64
			c4xx, c5xx                      uint64
			avgRT                           float64
		)
		if sErr := cRows.Scan(&cip, &region, &city, &pv, &reqBytes, &respBytes, &avgRT, &c4xx, &c5xx); sErr != nil {
			cRows.Close()
			cancel1()
			return nil, fmt.Errorf("扫描访客 IP 排行失败: %w", sErr)
		}
		out.Clients = append(out.Clients, ClientRankItem{
			ClientIP:       cip,
			Region:         normalizeDimensionLabel(region, "(未知)"),
			City:           normalizeDimensionLabel(city, "(未知)"),
			PV:             pv,
			QPS:            sanitizeFloat(float64(pv) / windowSec),
			TotalReqBytes:  reqBytes,
			TotalRespBytes: respBytes,
			AvgLatencySec:  sanitizeFloat(avgRT),
			Count4xx:       c4xx,
			Count5xx:       c5xx,
			ErrorRatePct:   calcRatioPct(c4xx+c5xx, pv),
		})
	}
	if rErr := cRows.Err(); rErr != nil {
		cRows.Close()
		cancel1()
		return nil, rErr
	}
	cRows.Close()
	cancel1()

	// 3. 六大维度分布（省/区域、城市、Referer、浏览器、OS、设备品牌）
	dimLimit := 20
	if limit < dimLimit {
		dimLimit = limit
	}

	dimSpecs := []struct {
		expr string
		dest *[]DimensionItem
	}{
		{expr: "if(client_region = '' OR client_region = '-', '(未知)', client_region)", dest: &out.Regions},
		{expr: "if(client_city = '' OR client_city = '-', '(未知)', client_city)", dest: &out.Cities},
		{expr: "if(referer = '' OR referer = '-', '(直接访问)', referer)", dest: &out.Referers},
		{expr: "if(client_browser_family = '' OR client_browser_family = '-', '(未知)', client_browser_family)", dest: &out.Browsers},
		{expr: "if(client_os_family = '' OR client_os_family = '-', '(未知)', client_os_family)", dest: &out.OSList},
		{expr: "if(client_device_brand = '' OR client_device_brand = '-', '(未知)', client_device_brand)", dest: &out.Devices},
	}

	for _, spec := range dimSpecs {
		items, dErr := s.queryDimensionList(ctx, tbl, spec.expr, whereClause, whereArgs, totalPV, dimLimit)
		if dErr != nil {
			return nil, fmt.Errorf("查询访客终端维度分布失败: %w", dErr)
		}
		*spec.dest = items
	}

	out.Connected = true
	return out, nil
}

// ==================== 内部通用辅助 ====================

func (s *NginxAnalyticsService) queryDimensionList(
	ctx context.Context,
	tbl string,
	dimExpr string,
	whereClause string,
	whereArgs []any,
	totalPV uint64,
	limit int,
) ([]DimensionItem, error) {
	items := make([]DimensionItem, 0)
	args := append(append([]any{}, whereArgs...), limit)
	qCtx, cancel := s.queryCtx(ctx)
	defer cancel()

	rows, err := s.querier.Query(qCtx, fmt.Sprintf(`
		SELECT
			%s AS dim_name,
			toUInt64(count()) AS cnt
		FROM %s
		%s
		GROUP BY dim_name
		ORDER BY cnt DESC, dim_name ASC
		LIMIT ?
	`, dimExpr, tbl, whereClause), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var name string
		var cnt uint64
		if sErr := rows.Scan(&name, &cnt); sErr != nil {
			return nil, sErr
		}
		items = append(items, DimensionItem{
			Name:     name,
			Count:    cnt,
			RatioPct: calcRatioPct(cnt, totalPV),
		})
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, rErr
	}
	return items, nil
}

func buildAlignedBucketTimestamps(startSec, endSec, stepSec int64) []int64 {
	if stepSec <= 0 || endSec < startSec {
		return []int64{}
	}
	first := (startSec / stepSec) * stepSec
	last := (endSec / stepSec) * stepSec
	count := int((last-first)/stepSec) + 1
	if count <= 0 {
		return []int64{first}
	}
	if count > 1500 {
		count = 1500
	}
	out := make([]int64, count)
	for i := 0; i < count; i++ {
		out[i] = first + int64(i)*stepSec
	}
	return out
}

func calcRatioPct(num, denom uint64) float64 {
	if denom == 0 || num == 0 {
		return 0
	}
	return sanitizeFloat(float64(num) * 100.0 / float64(denom))
}

func normalizeDimensionLabel(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return fallback
	}
	return s
}

func formatClientLocation(region, city string) string {
	r := strings.TrimSpace(region)
	c := strings.TrimSpace(city)
	if r == "-" {
		r = ""
	}
	if c == "-" {
		c = ""
	}
	switch {
	case r != "" && c != "" && r != c:
		return r + " " + c
	case r != "":
		return r
	case c != "":
		return c
	default:
		return "(未知)"
	}
}
