package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// CorootTraceFilter 链路筛选条件（field: ServiceName | SpanName | TraceId；op: = | != | ~ | !~）
type CorootTraceFilter struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// CorootTraceQueryOptions 双通道（OTel / eBPF）链路查询参数
type CorootTraceQueryOptions struct {
	Source     string // "otel" | "ebpf" | ""(auto)
	From       string
	To         string
	TsFromMs   int64
	TsToMs     int64
	DurFromMs  *float64
	DurToMs    *float64
	ErrorsOnly bool
	ExcludeAux bool
	Sort       string // "timestamp_desc" | "duration_desc" | "duration_asc"
	Page       int
	PageSize   int
	Filters    []CorootTraceFilter
}

// CorootTraceOverallStat 顶部全局 RED 汇总指标
type CorootTraceOverallStat struct {
	TotalRPS     float64 `json:"totalRps"`
	FailedRPS    float64 `json:"failedRps"`
	ErrorRatePct float64 `json:"errorRatePct"`
	P50Ms        float64 `json:"p50Ms"`
	P95Ms        float64 `json:"p95Ms"`
	P99Ms        float64 `json:"p99Ms"`
}

// CorootTraceRouteStat 接口级 RED 排行条目
type CorootTraceRouteStat struct {
	Cluster      string  `json:"cluster"`
	ServiceName  string  `json:"serviceName"`
	SpanName     string  `json:"spanName"`
	TotalCount   uint64  `json:"totalCount"`
	TotalRPS     float64 `json:"totalRps"`
	FailedRPS    float64 `json:"failedRps"`
	ErrorRatePct float64 `json:"errorRatePct"`
	P50Ms        float64 `json:"p50Ms"`
	P95Ms        float64 `json:"p95Ms"`
	P99Ms        float64 `json:"p99Ms"`
}

// ApmTraceErrorCause 错误根因聚合条目（按叶子异常服务+操作+错误摘要归并）
type ApmTraceErrorCause struct {
	ServiceName   string  `json:"serviceName"`
	SpanName      string  `json:"spanName"`
	ErrorMessage  string  `json:"errorMessage"`
	Count         uint64  `json:"count"`
	SharePct      float64 `json:"sharePct"`
	SampleTraceID string  `json:"sampleTraceId"`
}

// ApmTraceAttrDiffValue 慢/错调用与基线样本在单个属性值上的分布对比
type ApmTraceAttrDiffValue struct {
	Value        string  `json:"value"`
	SelectionPct float64 `json:"selectionPct"`
	BaselinePct  float64 `json:"baselinePct"`
	DeltaPct     float64 `json:"deltaPct"`
}

// ApmTraceAttrDiff 属性差分维度条目
type ApmTraceAttrDiff struct {
	Key       string                  `json:"key"`
	MaxDelta  float64                 `json:"maxDelta"`
	TopValues []ApmTraceAttrDiffValue `json:"topValues"`
}

// CorootTracesOverviewResponse 链路概览响应（含热力图、全局/接口 RED、错误根因与属性差分）
type CorootTracesOverviewResponse struct {
	ProjectID       string                 `json:"projectId"`
	Cluster         string                 `json:"cluster"`
	Source          string                 `json:"source"`
	MetricsReady    bool                   `json:"metricsReady"`
	ClickhouseReady bool                   `json:"clickhouseReady"`
	EbpfAvailable   bool                   `json:"ebpfAvailable,omitempty"`
	Services        []string               `json:"services"`
	Heatmap         *CorootTraceHeatmap    `json:"heatmap,omitempty"`
	Overall         CorootTraceOverallStat `json:"overall"`
	Routes          []CorootTraceRouteStat `json:"routes"`
	ErrorCauses     []ApmTraceErrorCause   `json:"errorCauses"`
	AttrDiffs       []ApmTraceAttrDiff     `json:"attrDiffs"`
}

// CorootTraceListItem 调用链列表行（同时支撑 OTel 全链路摘要与 eBPF L7 协议请求表）
type CorootTraceListItem struct {
	TraceID         string            `json:"traceId"`
	SpanID          string            `json:"spanId"`
	Source          string            `json:"source"`
	Service         string            `json:"service"`
	Client          string            `json:"client,omitempty"`
	TargetService   string            `json:"targetService,omitempty"`
	Protocol        string            `json:"protocol,omitempty"`
	Name            string            `json:"name"`
	Cluster         string            `json:"cluster"`
	TimestampMs     int64             `json:"timestampMs"`
	DurationMs      float64           `json:"durationMs"`
	SpanCount       int               `json:"spanCount"`
	SpanCountSnake  int               `json:"span_count,omitempty"`
	ErrorSpanCount  int               `json:"errorSpanCount"`
	Services        []string          `json:"services,omitempty"`
	Error           bool              `json:"error"`
	StatusMessage   string            `json:"statusMessage,omitempty"`
	K8sNamespace    string            `json:"k8sNamespace,omitempty"`
	K8sPod          string            `json:"k8sPod,omitempty"`
	K8sNode         string            `json:"k8sNode,omitempty"`
	HttpMethod      string            `json:"httpMethod,omitempty"`
	HttpStatusCode  string            `json:"httpStatusCode,omitempty"`
	HttpURL         string            `json:"httpUrl,omitempty"`
	DbSystem        string            `json:"dbSystem,omitempty"`
	DbStatement     string            `json:"dbStatement,omitempty"`
	Attributes      map[string]string `json:"attributes"`
}

// CorootTracesListResponse 调用链 / eBPF 请求分页列表响应
type CorootTracesListResponse struct {
	ProjectID       string                `json:"projectId"`
	Cluster         string                `json:"cluster"`
	Source          string                `json:"source"`
	MetricsReady    bool                  `json:"metricsReady"`
	ClickhouseReady bool                  `json:"clickhouseReady"`
	Services        []string              `json:"services"`
	Heatmap         *CorootTraceHeatmap   `json:"heatmap,omitempty"`
	Page            int                   `json:"page"`
	PageSize        int                   `json:"pageSize"`
	Total           int                   `json:"total"`
	Limit           int                   `json:"limit"`
	Items           []CorootTraceListItem `json:"items"`
}

// CorootAppTracingSourceMeta 单应用双通道可用数据源描述
type CorootAppTracingSourceMeta struct {
	Type     string `json:"type"` // "otel" | "ebpf"
	Name     string `json:"name"`
	Selected bool   `json:"selected"`
	Count    int    `json:"count"`
}

// CorootAppTracingResponse 单应用 Tracing 页签响应体
type CorootAppTracingResponse struct {
	CorootTracesListResponse
	Sources []CorootAppTracingSourceMeta `json:"sources"`
}

// CorootSpanEvent Span 内嵌事件（如 exception 堆栈）
type CorootSpanEvent struct {
	TimestampMs int64             `json:"timestampMs"`
	Name        string            `json:"name"`
	Attributes  map[string]string `json:"attributes"`
}

// CorootTraceSpan 全宽虚拟滚动瀑布图单个 Span 节点
type CorootTraceSpan struct {
	ID                string            `json:"id"`
	TraceID           string            `json:"traceId"`
	ParentID          string            `json:"parentId"`
	Name              string            `json:"name"`
	Service           string            `json:"service"`
	Kind              string            `json:"kind,omitempty"`
	Cluster           string            `json:"cluster"`
	Depth             int               `json:"depth"`
	ChildIDs          []string          `json:"childIds"`
	TimestampMs       int64             `json:"timestampMs"`
	StartOffsetMs     float64           `json:"startOffsetMs"`
	DurationMs        float64           `json:"durationMs"`
	SelfDurationMs    float64           `json:"selfDurationMs"`
	OnCriticalPath    bool              `json:"onCriticalPath"`
	Error             bool              `json:"error"`
	IsLeafError       bool              `json:"isLeafError"`
	StatusMessage     string            `json:"statusMessage,omitempty"`
	ServiceColorIndex int               `json:"serviceColorIndex"`
	K8sNamespace      string            `json:"k8sNamespace,omitempty"`
	K8sPod            string            `json:"k8sPod,omitempty"`
	K8sNode           string            `json:"k8sNode,omitempty"`
	K8sDeployment     string            `json:"k8sDeployment,omitempty"`
	KubeaRef          *KubeaWorkloadRef `json:"kubeaRef,omitempty"`
	HttpMethod        string            `json:"httpMethod,omitempty"`
	HttpStatusCode    string            `json:"httpStatusCode,omitempty"`
	HttpURL           string            `json:"httpUrl,omitempty"`
	DbSystem          string            `json:"dbSystem,omitempty"`
	DbOperation       string            `json:"dbOperation,omitempty"`
	CodeLang          string            `json:"codeLang,omitempty"`
	CodeStatement     string            `json:"codeStatement,omitempty"`
	Attributes        map[string]string `json:"attributes"`
	ResourceAttrs     map[string]string `json:"resourceAttributes,omitempty"`
	Events            []CorootSpanEvent `json:"events"`
}

// CorootTraceServiceStat 瀑布图顶部途经服务耗时占比统计
type CorootTraceServiceStat struct {
	Name           string  `json:"name"`
	SpanCount      int     `json:"spanCount"`
	ErrorCount     int     `json:"errorCount"`
	SelfDurationMs float64 `json:"selfDurationMs"`
	ColorIndex     int     `json:"colorIndex"`
}

// CorootTraceDetailResponse 单条调用链完整瀑布树响应
type CorootTraceDetailResponse struct {
	ProjectID       string                   `json:"projectId"`
	Cluster         string                   `json:"cluster"`
	TraceID         string                   `json:"traceId"`
	RootService     string                   `json:"rootService"`
	RootSpanName    string                   `json:"rootSpanName"`
	StartedAtMs     int64                    `json:"startedAtMs"`
	TotalDurationMs float64                  `json:"totalDurationMs"`
	SpanCount       int                      `json:"spanCount"`
	ServiceCount    int                      `json:"serviceCount"`
	ErrorCount      int                      `json:"errorCount"`
	Services        []CorootTraceServiceStat `json:"services"`
	Spans           []CorootTraceSpan        `json:"spans"`
}

var apmTraceHistBoundsMs = []float64{0, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, math.Inf(1)}

var apmTraceHistBucketTitles = []string{
	"0–5ms", "5–10ms", "10–25ms", "25–50ms",
	"50–100ms", "100–250ms", "250–500ms", "500ms–1s",
	"1–2.5s", "2.5–5s", "5–10s", ">10s",
}

// ApmTracesEngine 直连 ClickHouse 的双通道（OTel 分布式链路 + eBPF L7 协议请求）查询引擎
type ApmTracesEngine struct {
	chResolver *ApmClickHouseResolver

	mvMu        sync.Mutex
	mvCreatedAt map[string]time.Time
}

// NewApmTracesEngine 创建原生 ClickHouse 链路查询引擎
func NewApmTracesEngine(chResolver *ApmClickHouseResolver) *ApmTracesEngine {
	return &ApmTracesEngine{
		chResolver:  chResolver,
		mvCreatedAt: make(map[string]time.Time),
	}
}

// NormalizeTraceSource 归一化通道标识（兼容旧 agent 参数）
func NormalizeTraceSource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ebpf", "agent":
		return "ebpf"
	default:
		return "otel"
	}
}

// ValidateApmTraceID 校验 trace_id 格式合法性，拒绝注入或路径穿越字符
func ValidateApmTraceID(traceID string) error {
	s := strings.TrimSpace(traceID)
	if s == "" {
		return fmt.Errorf("trace_id 参数不能为空")
	}
	if len(s) > 128 || strings.Contains(s, "..") || strings.ContainsAny(s, "/\\ \t\r\n'\"`;") {
		return fmt.Errorf("非法的 trace_id 参数: %q", traceID)
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-' || r == '_' || r == ':') {
			return fmt.Errorf("非法的 trace_id 参数: %q", traceID)
		}
	}
	return nil
}

func normalizeTraceFilterField(field string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(field)) {
	case "servicename", "service", "service_name", "root service name":
		return "ServiceName", true
	case "spanname", "span", "span_name", "root span name":
		return "SpanName", true
	case "traceid", "trace_id", "trace id", "trace":
		return "TraceId", true
	default:
		return "", false
	}
}

func normalizeTraceFilterOp(op string) string {
	switch strings.TrimSpace(op) {
	case "!=":
		return "!="
	case "~":
		return "~"
	case "!~":
		return "!~"
	default:
		return "="
	}
}

func resolveTraceQueryBounds(opts CorootTraceQueryOptions, now time.Time) (winFrom, winTo, selFrom, selTo time.Time, hasSubSelection bool) {
	winFrom, winTo, _ = ParseApmTimeWindow(opts.From, opts.To, now)
	selFrom, selTo = winFrom, winTo
	if opts.TsFromMs > 0 {
		t := time.UnixMilli(opts.TsFromMs)
		if t.After(winFrom) && t.Before(winTo) {
			selFrom = t
			hasSubSelection = true
		} else if !t.IsZero() {
			selFrom = t
		}
	}
	if opts.TsToMs > 0 {
		t := time.UnixMilli(opts.TsToMs)
		if t.Before(winTo) && t.After(selFrom) {
			selTo = t
			hasSubSelection = true
		} else if t.After(selFrom) {
			selTo = t
		}
	}
	if (opts.DurFromMs != nil && *opts.DurFromMs > 0) || (opts.DurToMs != nil && *opts.DurToMs > 0) || opts.ErrorsOnly {
		hasSubSelection = true
	}
	return winFrom, winTo, selFrom, selTo, hasSubSelection
}

func buildTraceSQLFilters(
	source string,
	opts CorootTraceQueryOptions,
	w *ApmWorld,
	includeDurationAndError bool,
	fromMV bool,
	hasNetSockCol bool,
) ([]string, []any) {
	conds := make([]string, 0, 8)
	args := make([]any, 0, 8)

	if source == "ebpf" {
		conds = append(conds, "startsWith(ServiceName, '/')")
	} else {
		conds = append(conds, "NOT startsWith(ServiceName, '/')")
	}

	for i, f := range opts.Filters {
		val := strings.TrimSpace(f.Value)
		if val == "" {
			continue
		}
		col, ok := normalizeTraceFilterField(f.Field)
		if !ok {
			continue
		}
		if fromMV && col == "TraceId" {
			continue
		}
		paramName := fmt.Sprintf("flt_%d", i)
		switch normalizeTraceFilterOp(f.Op) {
		case "=":
			conds = append(conds, fmt.Sprintf("%s = @%s", col, paramName))
		case "!=":
			conds = append(conds, fmt.Sprintf("%s != @%s", col, paramName))
		case "~":
			conds = append(conds, fmt.Sprintf("match(%s, @%s)", col, paramName))
		case "!~":
			conds = append(conds, fmt.Sprintf("NOT match(%s, @%s)", col, paramName))
		}
		args = append(args, clickhouse.Named(paramName, val))
	}

	if opts.ExcludeAux && w != nil {
		if source != "ebpf" && len(w.AuxServiceNames) > 0 {
			conds = append(conds, "ServiceName NOT IN (@auxSvcs)")
			args = append(args, clickhouse.Named("auxSvcs", w.AuxServiceNames))
		}
		if len(w.AuxPodIPs) > 0 {
			if fromMV || hasNetSockCol {
				conds = append(conds, "NetSockPeerAddr NOT IN (@auxIPs)")
			} else {
				conds = append(conds, "SpanAttributes['net.sock.peer.addr'] NOT IN (@auxIPs)")
			}
			args = append(args, clickhouse.Named("auxIPs", w.AuxPodIPs))
		}
	}

	if includeDurationAndError && !fromMV {
		var durFromNs, durToNs int64
		if opts.DurFromMs != nil && *opts.DurFromMs > 0 {
			durFromNs = int64(*opts.DurFromMs * 1e6)
		}
		if opts.DurToMs != nil && *opts.DurToMs > 0 {
			durToNs = int64(*opts.DurToMs * 1e6)
		}
		switch {
		case durFromNs > 0 && durToNs > 0 && opts.ErrorsOnly:
			conds = append(conds, "(Duration BETWEEN @durFrom AND @durTo OR StatusCode = 'STATUS_CODE_ERROR')")
		case durFromNs == 0 && durToNs > 0 && opts.ErrorsOnly:
			conds = append(conds, "(Duration <= @durTo OR StatusCode = 'STATUS_CODE_ERROR')")
		case durFromNs > 0 && durToNs == 0 && opts.ErrorsOnly:
			conds = append(conds, "(Duration >= @durFrom OR StatusCode = 'STATUS_CODE_ERROR')")
		case durFromNs == 0 && durToNs == 0 && opts.ErrorsOnly:
			conds = append(conds, "StatusCode = 'STATUS_CODE_ERROR'")
		case durFromNs > 0 && durToNs > 0:
			conds = append(conds, "Duration BETWEEN @durFrom AND @durTo")
		case durFromNs == 0 && durToNs > 0:
			conds = append(conds, "Duration <= @durTo")
		case durFromNs > 0 && durToNs == 0:
			conds = append(conds, "Duration >= @durFrom")
		}
		if durFromNs > 0 {
			args = append(args, clickhouse.Named("durFrom", durFromNs))
		}
		if durToNs > 0 {
			args = append(args, clickhouse.Named("durTo", durToNs))
		}
	}

	return conds, args
}

func (e *ApmTracesEngine) canUseHistogramMV(ctx context.Context, client *ResolvedApmClickHouse, opts CorootTraceQueryOptions, from time.Time) bool {
	if client == nil || !client.HasHistogramMV {
		return false
	}
	for _, f := range opts.Filters {
		col, ok := normalizeTraceFilterField(f.Field)
		if !ok {
			continue
		}
		if col == "TraceId" {
			return false
		}
	}
	key := client.Cluster + "|" + client.Database
	e.mvMu.Lock()
	created, cached := e.mvCreatedAt[key]
	e.mvMu.Unlock()
	if !cached {
		err := client.Conn.QueryRow(
			ctx,
			"SELECT metadata_modification_time FROM system.tables WHERE database = @db AND name = 'otel_traces_histogram_mv'",
			clickhouse.Named("db", client.Database),
		).Scan(&created)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return false
			}
			return false
		}
		e.mvMu.Lock()
		e.mvCreatedAt[key] = created
		e.mvMu.Unlock()
	}
	return !created.IsZero() && from.After(created)
}

func (e *ApmTracesEngine) queryTraceServices(ctx context.Context, client *ResolvedApmClickHouse, source string, from time.Time, w *ApmWorld) []string {
	if client == nil || !client.HasOtelTraces {
		return []string{}
	}
	var svcs []string
	{
		q := fmt.Sprintf(
			"SELECT DISTINCT ServiceName FROM %s WHERE LastSeen >= @from ORDER BY ServiceName ASC LIMIT 500",
			client.Table("otel_traces_service_name"),
		)
		if rows, err := client.Conn.Query(ctx, q, clickhouse.DateNamed("from", from, clickhouse.NanoSeconds)); err == nil {
			defer rows.Close()
			for rows.Next() {
				var s string
				if rows.Scan(&s) == nil && s != "" {
					svcs = append(svcs, s)
				}
			}
		}
	}
	if len(svcs) == 0 {
		q := fmt.Sprintf(
			"SELECT DISTINCT ServiceName FROM %s WHERE Timestamp >= @from LIMIT 500",
			client.Table("otel_traces"),
		)
		if rows, err := client.Conn.Query(ctx, q, clickhouse.DateNamed("from", from, clickhouse.NanoSeconds)); err == nil {
			defer rows.Close()
			for rows.Next() {
				var s string
				if rows.Scan(&s) == nil && s != "" {
					svcs = append(svcs, s)
				}
			}
		}
	}

	out := make([]string, 0, len(svcs))
	seen := make(map[string]struct{}, len(svcs))
	for _, s := range svcs {
		isEbpf := strings.HasPrefix(s, "/")
		if source == "ebpf" && !isEbpf {
			continue
		}
		if source != "ebpf" && isEbpf {
			continue
		}
		label := s
		if isEbpf {
			label = humanizeEbpfServiceName(s, w)
		}
		if label == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func computeHeatmapStepSec(from, to time.Time, useMV bool) int64 {
	spanSec := int64(to.Sub(from).Seconds())
	if spanSec < 60 {
		spanSec = 60
	}
	step := spanSec / 60
	if step < 15 {
		step = 15
	}
	if useMV {
		if step < 60 {
			step = 60
		} else if rem := step % 60; rem != 0 {
			step += 60 - rem
		}
	}
	return step
}

func bucketIndexForFloorMs(floorMs float64) int {
	for i := len(apmTraceHistBoundsMs) - 2; i >= 0; i-- {
		if floorMs >= apmTraceHistBoundsMs[i]-1e-6 {
			return i
		}
	}
	return 0
}

func (e *ApmTracesEngine) buildTraceHeatmap(
	ctx context.Context,
	client *ResolvedApmClickHouse,
	source string,
	opts CorootTraceQueryOptions,
	from, to time.Time,
	w *ApmWorld,
) (*CorootTraceHeatmap, error) {
	return e.buildTraceHeatmapScoped(ctx, client, source, opts, from, to, nil, w)
}

func (e *ApmTracesEngine) buildTraceHeatmapScoped(
	ctx context.Context,
	client *ResolvedApmClickHouse,
	source string,
	opts CorootTraceQueryOptions,
	from, to time.Time,
	ebpfScope *ebpfAppMatchScope,
	w *ApmWorld,
) (*CorootTraceHeatmap, error) {
	if client == nil || !client.HasOtelTraces {
		return nil, nil
	}
	useMV := ebpfScope == nil && e.canUseHistogramMV(ctx, client, opts, from)
	stepSec := computeHeatmapStepSec(from, to, useMV)
	alignedFrom := (from.Unix() / stepSec) * stepSec
	alignedTo := (to.Unix() / stepSec) * stepSec
	if alignedTo < alignedFrom {
		alignedTo = alignedFrom
	}
	slotCount := int((alignedTo-alignedFrom)/stepSec) + 1
	if slotCount > 180 {
		stepSec = ((alignedTo - alignedFrom) / 120) + 1
		if useMV && stepSec%60 != 0 {
			stepSec += 60 - (stepSec % 60)
		}
		alignedFrom = (from.Unix() / stepSec) * stepSec
		alignedTo = (to.Unix() / stepSec) * stepSec
		slotCount = int((alignedTo-alignedFrom)/stepSec) + 1
	}

	timestampsMs := make([]int64, slotCount)
	for i := 0; i < slotCount; i++ {
		timestampsMs[i] = (alignedFrom + int64(i)*stepSec) * 1000
	}

	conds, args := buildTraceSQLFilters(source, opts, w, false, useMV, client.HasNetSockPeerAddr)
	if ebpfScope != nil {
		var ok bool
		conds, args, ok = appendEbpfScopeCondition(ebpfScope, conds, args)
		if !ok {
			return nil, nil
		}
	}
	// 热力图默认统计入口 Span（OTel 统计 SERVER/CONSUMER/Root，eBPF 统计全部捕获请求）
	if source != "ebpf" {
		if useMV {
			conds = append(conds, "(Root = 1 OR SpanKind IN ('SPAN_KIND_SERVER', 'SPAN_KIND_CONSUMER'))")
		} else {
			conds = append(conds, "(ParentSpanId = '' OR SpanKind IN ('SPAN_KIND_SERVER', 'SPAN_KIND_CONSUMER'))")
		}
	}
	hmFrom := from
	if useMV {
		hmFrom = from.Truncate(time.Minute)
	}
	conds = append(conds, "Timestamp >= @hmFrom AND Timestamp <= @hmTo")
	args = append(args,
		clickhouse.Named("stepSec", stepSec),
		clickhouse.DateNamed("hmFrom", hmFrom, clickhouse.NanoSeconds),
		clickhouse.DateNamed("hmTo", to, clickhouse.NanoSeconds),
	)

	var query string
	if useMV {
		query = fmt.Sprintf(
			"SELECT toStartOfInterval(Timestamp, INTERVAL @stepSec second), toFloat64(Bucket), sum(Total), sum(Failed) FROM %s WHERE %s GROUP BY 1, 2",
			client.Table("otel_traces_histogram"),
			strings.Join(conds, " AND "),
		)
	} else {
		args = append(args, clickhouse.Named("buckets", apmTraceHistBoundsMs[:len(apmTraceHistBoundsMs)-1]))
		query = fmt.Sprintf(
			"SELECT toStartOfInterval(Timestamp, INTERVAL @stepSec second), toFloat64(roundDown(Duration / 1000000.0, @buckets)), toUInt64(count(1)), toUInt64(countIf(StatusCode = 'STATUS_CODE_ERROR')) FROM %s WHERE %s GROUP BY 1, 2",
			client.Table("otel_traces"),
			strings.Join(conds, " AND "),
		)
	}

	rows, err := client.Conn.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	numBuckets := len(apmTraceHistBucketTitles)
	buckets := make([]CorootHeatmapBucket, numBuckets)
	for b := 0; b < numBuckets; b++ {
		maxMs := apmTraceHistBoundsMs[b+1]
		if math.IsInf(maxMs, 1) {
			maxMs = 60000
		}
		buckets[b] = CorootHeatmapBucket{
			Name:      strconv.Itoa(b),
			Title:     apmTraceHistBucketTitles[b],
			MinMs:     apmTraceHistBoundsMs[b],
			MaxMs:     maxMs,
			Counts:    make([]float64, slotCount),
			RawCounts: make([]int64, slotCount),
		}
	}
	errCounts := make([]float64, slotCount)
	errRawCounts := make([]int64, slotCount)

	for rows.Next() {
		var ts time.Time
		var bVal float64
		var total, failed uint64
		if err := rows.Scan(&ts, &bVal, &total, &failed); err != nil {
			return nil, err
		}
		slot := int((ts.Unix() - alignedFrom) / stepSec)
		if slot < 0 || slot >= slotCount {
			continue
		}
		bIdx := bucketIndexForFloorMs(bVal)
		// 使用 += 累加，严禁覆盖同槽位相邻子分桶计数
		buckets[bIdx].RawCounts[slot] += int64(total)
		buckets[bIdx].Counts[slot] += round3(float64(total) / float64(stepSec))
		errRawCounts[slot] += int64(failed)
		errCounts[slot] += round3(float64(failed) / float64(stepSec))
	}

	p50Ms := make([]float64, slotCount)
	p95Ms := make([]float64, slotCount)
	slotHist := make([]float64, numBuckets)
	for s := 0; s < slotCount; s++ {
		for b := 0; b < numBuckets; b++ {
			slotHist[b] = float64(buckets[b].RawCounts[s])
		}
		p50Ms[s] = EstimateHistogramQuantileMs(0.50, slotHist)
		p95Ms[s] = EstimateHistogramQuantileMs(0.95, slotHist)
	}

	return &CorootTraceHeatmap{
		Title:          "请求延迟与错误热力分布 (req/s)",
		TimestampsMs:   timestampsMs,
		StepMs:         stepSec * 1000,
		Buckets:        buckets,
		Errors:         errCounts,
		ErrorRawCounts: errRawCounts,
		P50Ms:          p50Ms,
		P95Ms:          p95Ms,
	}, nil
}

// EstimateHistogramQuantileMs 从对数直方图分桶计数线性插值估算分位延迟（毫秒）
func EstimateHistogramQuantileMs(q float64, bucketCounts []float64) float64 {
	var total float64
	for _, c := range bucketCounts {
		total += c
	}
	if total <= 0 {
		return 0
	}
	target := total * q
	var cum float64
	for i, c := range bucketCounts {
		if c <= 0 {
			continue
		}
		prev := cum
		cum += c
		if cum >= target {
			lo := apmTraceHistBoundsMs[i]
			hi := apmTraceHistBoundsMs[i+1]
			if math.IsInf(hi, 1) {
				hi = lo * 2.0
			}
			frac := (target - prev) / c
			return round1(lo + frac*(hi-lo))
		}
	}
	return 0
}

// GetTracesOverview 查询全局双通道（OTel / eBPF）热力图、接口 RED 排行、错误根因聚合与慢调用属性差分
func (e *ApmTracesEngine) GetTracesOverview(
	ctx context.Context,
	cluster string,
	opts CorootTraceQueryOptions,
	w *ApmWorld,
) (CorootTracesOverviewResponse, error) {
	source := NormalizeTraceSource(opts.Source)
	metricsReady := w != nil && w.MetricsReady
	winFrom, winTo, selFrom, selTo, hasSub := resolveTraceQueryBounds(opts, time.Now())

	out := CorootTracesOverviewResponse{
		ProjectID:       cluster,
		Cluster:         cluster,
		Source:          source,
		MetricsReady:    metricsReady,
		ClickhouseReady: false,
		Services:        []string{},
		Routes:          []CorootTraceRouteStat{},
		ErrorCauses:     []ApmTraceErrorCause{},
		AttrDiffs:       []ApmTraceAttrDiff{},
	}

	if e == nil || e.chResolver == nil {
		return out, nil
	}
	client, err := e.chResolver.ResolveReadOnly(ctx, cluster)
	if err != nil {
		// 未配置或 ClickHouse 不可达时优雅返回 clickhouseReady=false，不触发前端 500 红框崩溃
		return out, nil
	}
	out.ClickhouseReady = true
	out.Services = e.queryTraceServices(ctx, client, source, winFrom, w)

	hm, err := e.buildTraceHeatmap(ctx, client, source, opts, winFrom, winTo, w)
	if err != nil {
		return out, err
	}
	out.Heatmap = hm

	// 统计选中区间（或全窗口）下的接口级 RED 指标
	windowSec := selTo.Sub(selFrom).Seconds()
	if windowSec < 1 {
		windowSec = 1
	}
	conds, args := buildTraceSQLFilters(source, opts, w, true, false, client.HasNetSockPeerAddr)
	if source != "ebpf" {
		conds = append(conds, "(ParentSpanId = '' OR SpanKind IN ('SPAN_KIND_SERVER', 'SPAN_KIND_CONSUMER'))")
	}
	conds = append(conds, "Timestamp >= @selFrom AND Timestamp <= @selTo")
	args = append(args,
		clickhouse.DateNamed("selFrom", selFrom, clickhouse.NanoSeconds),
		clickhouse.DateNamed("selTo", selTo, clickhouse.NanoSeconds),
		clickhouse.Named("buckets", apmTraceHistBoundsMs[:len(apmTraceHistBoundsMs)-1]),
	)

	routeSQL := fmt.Sprintf(
		`SELECT ServiceName, SpanName, toFloat64(roundDown(Duration / 1000000.0, @buckets)), toUInt64(count(1)), toUInt64(countIf(StatusCode = 'STATUS_CODE_ERROR'))
		 FROM %s
		 WHERE %s
		 GROUP BY 1, 2, 3`,
		client.Table("otel_traces"),
		strings.Join(conds, " AND "),
	)
	rows, err := client.Conn.Query(ctx, routeSQL, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	type routeAcc struct {
		svc    string
		span   string
		total  uint64
		failed uint64
		hist   []float64
	}
	byRoute := make(map[string]*routeAcc)
	overallHist := make([]float64, len(apmTraceHistBucketTitles))
	var overallTotal, overallFailed uint64

	for rows.Next() {
		var svc, sp string
		var bVal float64
		var tot, fail uint64
		if err := rows.Scan(&svc, &sp, &bVal, &tot, &fail); err != nil {
			return out, err
		}
		if source == "ebpf" {
			svc = humanizeEbpfServiceName(svc, w)
		}
		key := svc + "\x00" + sp
		acc := byRoute[key]
		if acc == nil {
			acc = &routeAcc{svc: svc, span: sp, hist: make([]float64, len(apmTraceHistBucketTitles))}
			byRoute[key] = acc
		}
		bIdx := bucketIndexForFloorMs(bVal)
		acc.total += tot
		acc.failed += fail
		acc.hist[bIdx] += float64(tot)
		overallTotal += tot
		overallFailed += fail
		overallHist[bIdx] += float64(tot)
	}

	if overallTotal > 0 {
		out.Overall = CorootTraceOverallStat{
			TotalRPS:     round2(float64(overallTotal) / windowSec),
			FailedRPS:    round2(float64(overallFailed) / windowSec),
			ErrorRatePct: round2((float64(overallFailed) / float64(overallTotal)) * 100.0),
			P50Ms:        EstimateHistogramQuantileMs(0.50, overallHist),
			P95Ms:        EstimateHistogramQuantileMs(0.95, overallHist),
			P99Ms:        EstimateHistogramQuantileMs(0.99, overallHist),
		}
	}

	routes := make([]CorootTraceRouteStat, 0, len(byRoute))
	for _, acc := range byRoute {
		if acc.total == 0 {
			continue
		}
		routes = append(routes, CorootTraceRouteStat{
			Cluster:      cluster,
			ServiceName:  acc.svc,
			SpanName:     acc.span,
			TotalCount:   acc.total,
			TotalRPS:     round2(float64(acc.total) / windowSec),
			FailedRPS:    round2(float64(acc.failed) / windowSec),
			ErrorRatePct: round2((float64(acc.failed) / float64(acc.total)) * 100.0),
			P50Ms:        EstimateHistogramQuantileMs(0.50, acc.hist),
			P95Ms:        EstimateHistogramQuantileMs(0.95, acc.hist),
			P99Ms:        EstimateHistogramQuantileMs(0.99, acc.hist),
		})
	}
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].FailedRPS != routes[j].FailedRPS {
			return routes[i].FailedRPS > routes[j].FailedRPS
		}
		return routes[i].TotalRPS > routes[j].TotalRPS
	})
	if len(routes) > 100 {
		routes = routes[:100]
	}
	out.Routes = routes

	// OTel 模式下附带错误根因聚合与慢调用/选区属性差分；若当前无 OTel 流量则轻量探测同时间窗是否存在 eBPF L7 请求
	if source == "otel" {
		if overallTotal > 0 {
			out.ErrorCauses = e.queryErrorCauses(ctx, client, opts, selFrom, selTo, w)
			out.AttrDiffs = e.queryAttributeDiffs(ctx, client, opts, winFrom, winTo, selFrom, selTo, hasSub, out.Overall.P95Ms, w)
		} else if client.HasOtelTraces && len(out.Services) == 0 {
			var hasEbpf uint8
			probeSQL := fmt.Sprintf(
				"SELECT toUInt8(count(1) > 0) FROM (SELECT 1 FROM %s WHERE Timestamp >= @winFrom AND Timestamp <= @winTo AND startsWith(ServiceName, '/') LIMIT 1)",
				client.Table("otel_traces"),
			)
			if err := client.Conn.QueryRow(
				ctx,
				probeSQL,
				clickhouse.DateNamed("winFrom", winFrom, clickhouse.NanoSeconds),
				clickhouse.DateNamed("winTo", winTo, clickhouse.NanoSeconds),
			).Scan(&hasEbpf); err == nil && hasEbpf > 0 {
				out.EbpfAvailable = true
			}
		}
	}

	return out, nil
}

func buildErrorCausesQuery(
	tableRef string,
	opts CorootTraceQueryOptions,
	selFrom, selTo time.Time,
	w *ApmWorld,
	hasNetSockCol bool,
) (string, []any) {
	conds, args := buildTraceSQLFilters("otel", opts, w, false, false, hasNetSockCol)
	conds = append(
		conds,
		"Timestamp >= @errFrom AND Timestamp <= @errTo",
		"StatusCode = 'STATUS_CODE_ERROR'",
		fmt.Sprintf(
			"(TraceId, SpanId) GLOBAL NOT IN (SELECT TraceId, ParentSpanId FROM %s WHERE Timestamp >= @errFrom AND Timestamp <= @errTo AND NOT startsWith(ServiceName, '/') AND StatusCode = 'STATUS_CODE_ERROR' AND ParentSpanId != '' AND ParentSpanId != SpanId)",
			tableRef,
		),
	)
	args = append(args,
		clickhouse.DateNamed("errFrom", selFrom, clickhouse.NanoSeconds),
		clickhouse.DateNamed("errTo", selTo, clickhouse.NanoSeconds),
	)
	excExpr := "arrayFirst(x -> x != '', arrayMap(m -> if(m['exception.message'] != '', m['exception.message'], m['exception.type']), Events.Attributes))"
	q := fmt.Sprintf(
		`SELECT
			ServiceName,
			SpanName,
			multiIf(
				StatusMessage != '', StatusMessage,
				%s != '', %s,
				SpanAttributes['http.status_code'] != '', concat('HTTP ', SpanAttributes['http.status_code']),
				SpanAttributes['http.response.status_code'] != '', concat('HTTP ', SpanAttributes['http.response.status_code']),
				'STATUS_CODE_ERROR'
			) AS errSummary,
			toUInt64(count(1)) AS cnt,
			any(TraceId) AS sampleTid
		 FROM %s
		 WHERE %s
		 ORDER BY cnt DESC
		 LIMIT 30`,
		excExpr,
		excExpr,
		tableRef,
		strings.Join(conds, " AND "),
	)
	// 插入 GROUP BY 1, 2, 3（保持与原查询分组一致）
	q = strings.Replace(q, "ORDER BY cnt DESC", "GROUP BY 1, 2, 3\n\t\t ORDER BY cnt DESC", 1)
	return q, args
}

func (e *ApmTracesEngine) queryErrorCauses(
	ctx context.Context,
	client *ResolvedApmClickHouse,
	opts CorootTraceQueryOptions,
	selFrom, selTo time.Time,
	w *ApmWorld,
) []ApmTraceErrorCause {
	q, args := buildErrorCausesQuery(client.Table("otel_traces"), opts, selFrom, selTo, w, client.HasNetSockPeerAddr)
	rows, err := client.Conn.Query(ctx, q, args...)
	if err != nil {
		return []ApmTraceErrorCause{}
	}
	defer rows.Close()

	list := []ApmTraceErrorCause{}
	var sum uint64
	for rows.Next() {
		var item ApmTraceErrorCause
		if err := rows.Scan(&item.ServiceName, &item.SpanName, &item.ErrorMessage, &item.Count, &item.SampleTraceID); err == nil {
			sum += item.Count
			list = append(list, item)
		}
	}
	for i := range list {
		if sum > 0 {
			list[i].SharePct = round1((float64(list[i].Count) / float64(sum)) * 100.0)
		}
	}
	return list
}

func (e *ApmTracesEngine) queryAttributeDiffs(
	ctx context.Context,
	client *ResolvedApmClickHouse,
	opts CorootTraceQueryOptions,
	winFrom, winTo, selFrom, selTo time.Time,
	hasSub bool,
	p95Ms float64,
	w *ApmWorld,
) []ApmTraceAttrDiff {
	baseConds, baseArgs := buildTraceSQLFilters("otel", opts, w, false, false, client.HasNetSockPeerAddr)
	baseConds = append(baseConds, "Timestamp >= @winFrom AND Timestamp <= @winTo")
	baseArgs = append(baseArgs,
		clickhouse.DateNamed("winFrom", winFrom, clickhouse.NanoSeconds),
		clickhouse.DateNamed("winTo", winTo, clickhouse.NanoSeconds),
	)

	// 若用户已在热力图框选异常子区间/耗时阈值，对比「选区 vs 全窗非选区」；否则自动对比「慢/错 Span (>= P95 或 ERROR) vs 正常基线」
	var anomalyExpr string
	if hasSub {
		subParts := []string{"Timestamp >= @subFrom AND Timestamp <= @subTo"}
		baseArgs = append(baseArgs,
			clickhouse.DateNamed("subFrom", selFrom, clickhouse.NanoSeconds),
			clickhouse.DateNamed("subTo", selTo, clickhouse.NanoSeconds),
		)
		if opts.DurFromMs != nil && *opts.DurFromMs > 0 {
			subParts = append(subParts, "Duration >= @subDurFrom")
			baseArgs = append(baseArgs, clickhouse.Named("subDurFrom", int64(*opts.DurFromMs*1e6)))
		}
		if opts.DurToMs != nil && *opts.DurToMs > 0 {
			subParts = append(subParts, "Duration <= @subDurTo")
			baseArgs = append(baseArgs, clickhouse.Named("subDurTo", int64(*opts.DurToMs*1e6)))
		}
		if opts.ErrorsOnly {
			subParts = append(subParts, "StatusCode = 'STATUS_CODE_ERROR'")
		}
		anomalyExpr = "(" + strings.Join(subParts, " AND ") + ")"
	} else {
		threshNs := int64(math.Max(p95Ms, 250.0) * 1e6)
		baseArgs = append(baseArgs, clickhouse.Named("autoThreshNs", threshNs))
		anomalyExpr = "(Duration >= @autoThreshNs OR StatusCode = 'STATUS_CODE_ERROR')"
	}

	q := fmt.Sprintf(
		`SELECT
			%s AS isSel,
			ServiceName,
			ResourceAttributes['k8s.pod.name'] AS podName,
			ResourceAttributes['k8s.node.name'] AS nodeName,
			SpanAttributes['http.status_code'] AS httpCode,
			SpanAttributes['db.system'] AS dbSys,
			SpanAttributes['net.peer.name'] AS peerName
		 FROM %s
		 WHERE %s
		 ORDER BY Timestamp DESC
		 LIMIT 1200`,
		anomalyExpr,
		client.Table("otel_traces"),
		strings.Join(baseConds, " AND "),
	)
	rows, err := client.Conn.Query(ctx, q, baseArgs...)
	if err != nil {
		return []ApmTraceAttrDiff{}
	}
	defer rows.Close()

	dims := []string{"service.name", "k8s.pod.name", "k8s.node.name", "http.status_code", "db.system", "net.peer.name"}
	selCounts := make(map[string]map[string]int, len(dims))
	baseCounts := make(map[string]map[string]int, len(dims))
	for _, d := range dims {
		selCounts[d] = make(map[string]int)
		baseCounts[d] = make(map[string]int)
	}
	var selTotal, baseTotal int

	for rows.Next() {
		var isSel uint8
		var svc, pod, node, code, dbSys, peer string
		if err := rows.Scan(&isSel, &svc, &pod, &node, &code, &dbSys, &peer); err != nil {
			continue
		}
		target := baseCounts
		if isSel == 1 {
			target = selCounts
			selTotal++
		} else {
			baseTotal++
		}
		vals := [6]string{svc, pod, node, code, dbSys, peer}
		for idx, val := range vals {
			if val != "" {
				target[dims[idx]][val]++
			}
		}
	}
	if selTotal == 0 || baseTotal == 0 {
		return []ApmTraceAttrDiff{}
	}

	out := make([]ApmTraceAttrDiff, 0, len(dims))
	for _, d := range dims {
		valSet := make(map[string]struct{})
		for v := range selCounts[d] {
			valSet[v] = struct{}{}
		}
		for v := range baseCounts[d] {
			valSet[v] = struct{}{}
		}
		if len(valSet) == 0 {
			continue
		}
		top := make([]ApmTraceAttrDiffValue, 0, len(valSet))
		var maxDelta float64
		for v := range valSet {
			sPct := (float64(selCounts[d][v]) / float64(selTotal)) * 100.0
			bPct := (float64(baseCounts[d][v]) / float64(baseTotal)) * 100.0
			delta := sPct - bPct
			if math.Abs(delta) > maxDelta {
				maxDelta = math.Abs(delta)
			}
			top = append(top, ApmTraceAttrDiffValue{
				Value:        v,
				SelectionPct: round1(sPct),
				BaselinePct:  round1(bPct),
				DeltaPct:     round1(delta),
			})
		}
		if maxDelta < 3.0 {
			continue
		}
		sort.Slice(top, func(i, j int) bool {
			return math.Abs(top[i].DeltaPct) > math.Abs(top[j].DeltaPct)
		})
		if len(top) > 5 {
			top = top[:5]
		}
		out = append(out, ApmTraceAttrDiff{
			Key:       d,
			MaxDelta:  round1(maxDelta),
			TopValues: top,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MaxDelta > out[j].MaxDelta })
	return out
}

// GetTracesList 查询全局 OTel 调用链分页列表（3 步全链路聚合）或 eBPF L7 协议请求表
func (e *ApmTracesEngine) GetTracesList(
	ctx context.Context,
	cluster string,
	opts CorootTraceQueryOptions,
	w *ApmWorld,
) (CorootTracesListResponse, error) {
	source := NormalizeTraceSource(opts.Source)
	page := opts.Page
	if page < 1 {
		page = 1
	}
	pageSize := opts.PageSize
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 200 {
		pageSize = 200
	}

	out := CorootTracesListResponse{
		ProjectID:       cluster,
		Cluster:         cluster,
		Source:          source,
		MetricsReady:    w != nil && w.MetricsReady,
		ClickhouseReady: false,
		Services:        []string{},
		Page:            page,
		PageSize:        pageSize,
		Limit:           pageSize,
		Items:           []CorootTraceListItem{},
	}
	if e == nil || e.chResolver == nil {
		return out, nil
	}
	client, err := e.chResolver.ResolveReadOnly(ctx, cluster)
	if err != nil {
		return out, nil
	}
	out.ClickhouseReady = true

	winFrom, _, selFrom, selTo, _ := resolveTraceQueryBounds(opts, time.Now())
	out.Services = e.queryTraceServices(ctx, client, source, winFrom, w)

	if source == "ebpf" {
		items, total, err := e.queryEbpfProtocolRequests(ctx, client, cluster, opts, selFrom, selTo, page, pageSize, nil, w)
		if err != nil {
			return out, err
		}
		out.Items = items
		out.Total = total
		return out, nil
	}

	items, total, err := e.queryOtelTracesPage(ctx, client, cluster, opts, selFrom, selTo, page, pageSize, w)
	if err != nil {
		return out, err
	}
	out.Items = items
	out.Total = total
	return out, nil
}

func resolveTraceOrderClause(sortMode string, aliasTs, aliasDur string) string {
	switch strings.ToLower(strings.TrimSpace(sortMode)) {
	case "duration_desc", "duration":
		return aliasDur + " DESC, " + aliasTs + " DESC"
	case "duration_asc":
		return aliasDur + " ASC, " + aliasTs + " DESC"
	default:
		return aliasTs + " DESC"
	}
}

func (e *ApmTracesEngine) queryOtelTracesPage(
	ctx context.Context,
	client *ResolvedApmClickHouse,
	cluster string,
	opts CorootTraceQueryOptions,
	selFrom, selTo time.Time,
	page, pageSize int,
	w *ApmWorld,
) ([]CorootTraceListItem, int, error) {
	conds, args := buildTraceSQLFilters("otel", opts, w, true, false, client.HasNetSockPeerAddr)
	conds = append(conds, "Timestamp >= @selFrom AND Timestamp <= @selTo", "TraceId != ''")
	args = append(args,
		clickhouse.DateNamed("selFrom", selFrom, clickhouse.NanoSeconds),
		clickhouse.DateNamed("selTo", selTo, clickhouse.NanoSeconds),
	)
	whereSQL := strings.Join(conds, " AND ")
	tableRef := client.Table("otel_traces")

	// Step 1a: 查询符合条件的去重 Trace 总数（上限 10000 保护大表计数）
	var totalCnt uint64
	countSQL := fmt.Sprintf(
		"SELECT toUInt64(count(1)) FROM (SELECT TraceId FROM %s WHERE %s GROUP BY TraceId LIMIT 10000)",
		tableRef, whereSQL,
	)
	if err := client.Conn.QueryRow(ctx, countSQL, args...).Scan(&totalCnt); err != nil {
		return nil, 0, err
	}
	if totalCnt == 0 {
		return []CorootTraceListItem{}, 0, nil
	}

	// Step 1b: 查询当前页有序 TraceId 列表
	orderSQL := resolveTraceOrderClause(opts.Sort, "minTs", "maxDur")
	offset := (page - 1) * pageSize
	pageSQL := fmt.Sprintf(
		"SELECT TraceId FROM (SELECT TraceId, min(Timestamp) AS minTs, max(Duration) AS maxDur FROM %s WHERE %s GROUP BY TraceId ORDER BY %s LIMIT %d OFFSET %d)",
		tableRef, whereSQL, orderSQL, pageSize, offset,
	)
	rows, err := client.Conn.Query(ctx, pageSQL, args...)
	if err != nil {
		return nil, 0, err
	}
	traceIDs := make([]string, 0, pageSize)
	for rows.Next() {
		var tid string
		if rows.Scan(&tid) == nil && tid != "" {
			traceIDs = append(traceIDs, tid)
		}
	}
	_ = rows.Close()
	if len(traceIDs) == 0 {
		return []CorootTraceListItem{}, int(totalCnt), nil
	}

	// Step 2: 通过 otel_traces_trace_id_ts 获取精确的跨分区时间边界
	minTs := selFrom.Add(-2 * time.Minute)
	maxTs := selTo.Add(2 * time.Minute)
	if client.HasTraceIdTs {
		var idxMin, idxMax time.Time
		tsSQL := fmt.Sprintf(
			"SELECT min(Start), addSeconds(max(End), 1) FROM %s WHERE TraceId IN (@tids)",
			client.Table("otel_traces_trace_id_ts"),
		)
		if err := client.Conn.QueryRow(ctx, tsSQL, clickhouse.Named("tids", traceIDs)).Scan(&idxMin, &idxMax); err == nil && !idxMin.IsZero() && idxMin.Unix() > 0 {
			minTs = idxMin.Add(-time.Second)
			maxTs = idxMax.Add(time.Second)
		}
	}

	// Step 3: 单次 GROUP BY TraceId 聚合完整全链路摘要（SpanCount / ErrorSpanCount / 途经服务流向 / 真实端到端耗时）
	enrichSQL := fmt.Sprintf(
		`SELECT
			TraceId,
			if(argMinIf(SpanId, Timestamp, ParentSpanId = '') != '', argMinIf(SpanId, Timestamp, ParentSpanId = ''), argMin(SpanId, Timestamp)) AS rootSpanId,
			if(argMinIf(ServiceName, Timestamp, ParentSpanId = '') != '', argMinIf(ServiceName, Timestamp, ParentSpanId = ''), argMin(ServiceName, Timestamp)) AS rootSvc,
			if(argMinIf(SpanName, Timestamp, ParentSpanId = '') != '', argMinIf(SpanName, Timestamp, ParentSpanId = ''), argMin(SpanName, Timestamp)) AS rootName,
			min(Timestamp) AS startTs,
			toInt64(max(toInt64(toUnixTimestamp64Nano(Timestamp)) + toInt64(Duration)) - min(toInt64(toUnixTimestamp64Nano(Timestamp)))) AS wallNs,
			toInt64(max(Duration)) AS maxSpanNs,
			toUInt64(count(1)) AS spanCnt,
			toUInt64(countIf(StatusCode = 'STATUS_CODE_ERROR')) AS errCnt,
			groupArray(ServiceName) AS rawSvcs,
			anyIf(StatusMessage, StatusCode = 'STATUS_CODE_ERROR' AND StatusMessage != '') AS errMsg,
			anyIf(SpanAttributes['http.method'], SpanAttributes['http.method'] != '') AS httpMethod,
			anyIf(SpanAttributes['http.status_code'], SpanAttributes['http.status_code'] != '') AS httpStatus,
			anyIf(SpanAttributes['db.system'], SpanAttributes['db.system'] != '') AS dbSystem,
			anyIf(ResourceAttributes['k8s.namespace.name'], ResourceAttributes['k8s.namespace.name'] != '') AS k8sNs,
			anyIf(ResourceAttributes['k8s.pod.name'], ResourceAttributes['k8s.pod.name'] != '') AS k8sPod
		 FROM (
			SELECT * FROM %s
			WHERE Timestamp >= @minTs AND Timestamp <= @maxTs AND TraceId IN (@tids) AND NOT startsWith(ServiceName, '/')
			ORDER BY Timestamp ASC
		 )
		 GROUP BY TraceId`,
		tableRef,
	)

	eRows, err := client.Conn.Query(
		ctx,
		enrichSQL,
		clickhouse.DateNamed("minTs", minTs, clickhouse.NanoSeconds),
		clickhouse.DateNamed("maxTs", maxTs, clickhouse.NanoSeconds),
		clickhouse.Named("tids", traceIDs),
	)
	if err != nil {
		return nil, 0, err
	}
	defer eRows.Close()

	byID := make(map[string]CorootTraceListItem, len(traceIDs))
	for eRows.Next() {
		var (
			tid, spID, rootSvc, rootName string
			startTs                      time.Time
			wallNs, maxSpanNs            int64
			spanCnt, errCnt              uint64
			rawSvcs                      []string
			errMsg, httpM, httpCode, dbS string
			k8sNS, k8sPod                string
		)
		if err := eRows.Scan(
			&tid, &spID, &rootSvc, &rootName, &startTs, &wallNs, &maxSpanNs,
			&spanCnt, &errCnt, &rawSvcs, &errMsg, &httpM, &httpCode, &dbS, &k8sNS, &k8sPod,
		); err != nil {
			return nil, 0, err
		}
		durNs := wallNs
		if maxSpanNs > durNs {
			durNs = maxSpanNs
		}
		orderedSvcs := dedupeOrderedServices(rawSvcs, 8)
		byID[tid] = CorootTraceListItem{
			TraceID:        tid,
			SpanID:         spID,
			Source:         "otel",
			Service:        rootSvc,
			Name:           rootName,
			Cluster:        cluster,
			TimestampMs:    startTs.UnixMilli(),
			DurationMs:     round2(float64(durNs) / 1e6),
			SpanCount:      int(spanCnt),
			SpanCountSnake: int(spanCnt),
			ErrorSpanCount: int(errCnt),
			Services:       orderedSvcs,
			Error:          errCnt > 0,
			StatusMessage:  errMsg,
			K8sNamespace:   k8sNS,
			K8sPod:         k8sPod,
			HttpMethod:     httpM,
			HttpStatusCode: httpCode,
			DbSystem:       dbS,
			Attributes:     map[string]string{},
		}
	}

	// 严格保持 Step 1 分页排序顺序（如按真实端到端耗时排序则再精确修正页内顺序）
	items := make([]CorootTraceListItem, 0, len(traceIDs))
	for _, tid := range traceIDs {
		if it, ok := byID[tid]; ok {
			items = append(items, it)
		}
	}
	if strings.HasPrefix(strings.ToLower(opts.Sort), "duration") {
		asc := strings.HasSuffix(strings.ToLower(opts.Sort), "_asc")
		sort.SliceStable(items, func(i, j int) bool {
			if asc {
				return items[i].DurationMs < items[j].DurationMs
			}
			return items[i].DurationMs > items[j].DurationMs
		})
	}
	return items, int(totalCnt), nil
}

type ebpfAppMatchScope struct {
	callerServices []string
	callerPodRegex string
	serverIPs      []string
	hostNodeIPs    []string
	listenPorts    []string
}

func buildEbpfAppMatchScope(app *ApmAppSnapshot, w *ApmWorld) *ebpfAppMatchScope {
	if app == nil {
		return nil
	}
	sc := &ebpfAppMatchScope{}
	if app.Namespace != "" && app.Namespace != "_" {
		sc.callerServices = appendUniqueStr(sc.callerServices, fmt.Sprintf("/k8s/%s/%s", app.Namespace, app.Name))
		if app.Kind == "CronJob" {
			sc.callerServices = appendUniqueStr(sc.callerServices, fmt.Sprintf("/k8s-cronjob/%s/%s", app.Namespace, app.Name))
		}
	}
	if app.Kind == "HostService" {
		sc.callerServices = appendUniqueStr(sc.callerServices, fmt.Sprintf("/system.slice/%s.service", app.Name))
	}
	cidRe, _ := buildContainerRegexForApp(app)
	sc.callerPodRegex = cidRe

	sc.serverIPs = appendUniqueSlice(sc.serverIPs, app.ServiceVIPs)
	sc.listenPorts = appendUniqueSlice(sc.listenPorts, app.ListenPorts)
	for _, inst := range app.Instances {
		if inst.PodIP != "" && !inst.HostNetwork {
			sc.serverIPs = appendUniqueStr(sc.serverIPs, inst.PodIP)
		} else if w != nil && inst.NodeName != "" {
			if nd := w.Nodes[inst.NodeName]; nd != nil {
				sc.hostNodeIPs = appendUniqueSlice(sc.hostNodeIPs, nd.IPs)
			}
		}
	}
	return sc
}

func appendEbpfScopeCondition(appScope *ebpfAppMatchScope, conds []string, args []any) ([]string, []any, bool) {
	if appScope == nil {
		return conds, args, true
	}
	subOr := make([]string, 0, 4)
	if len(appScope.callerServices) > 0 {
		subOr = append(subOr, "ServiceName IN (@appCallerSvcs)")
		args = append(args, clickhouse.Named("appCallerSvcs", appScope.callerServices))
	}
	if appScope.callerPodRegex != "" {
		subOr = append(subOr, "match(ResourceAttributes['container.id'], @appCidRe)")
		args = append(args, clickhouse.Named("appCidRe", appScope.callerPodRegex))
	}
	if len(appScope.serverIPs) > 0 {
		subOr = append(subOr, "SpanAttributes['net.peer.name'] IN (@appSrvIPs)")
		args = append(args, clickhouse.Named("appSrvIPs", appScope.serverIPs))
	}
	if len(appScope.hostNodeIPs) > 0 && len(appScope.listenPorts) > 0 {
		subOr = append(subOr, "(SpanAttributes['net.peer.name'] IN (@appNodeIPs) AND SpanAttributes['net.peer.port'] IN (@appListenPorts))")
		args = append(args,
			clickhouse.Named("appNodeIPs", appScope.hostNodeIPs),
			clickhouse.Named("appListenPorts", appScope.listenPorts),
		)
	}
	if len(subOr) == 0 {
		return conds, args, false
	}
	conds = append(conds, "("+strings.Join(subOr, " OR ")+")")
	return conds, args, true
}

func (e *ApmTracesEngine) queryEbpfProtocolRequests(
	ctx context.Context,
	client *ResolvedApmClickHouse,
	cluster string,
	opts CorootTraceQueryOptions,
	selFrom, selTo time.Time,
	page, pageSize int,
	appScope *ebpfAppMatchScope,
	w *ApmWorld,
) ([]CorootTraceListItem, int, error) {
	conds, args := buildTraceSQLFilters("ebpf", opts, w, true, false, client.HasNetSockPeerAddr)
	conds = append(conds, "Timestamp >= @selFrom AND Timestamp <= @selTo")
	args = append(args,
		clickhouse.DateNamed("selFrom", selFrom, clickhouse.NanoSeconds),
		clickhouse.DateNamed("selTo", selTo, clickhouse.NanoSeconds),
	)
	var ok bool
	conds, args, ok = appendEbpfScopeCondition(appScope, conds, args)
	if !ok {
		return []CorootTraceListItem{}, 0, nil
	}

	whereSQL := strings.Join(conds, " AND ")
	tableRef := client.Table("otel_traces")

	var totalCnt uint64
	countSQL := fmt.Sprintf("SELECT toUInt64(count(1)) FROM (SELECT 1 FROM %s WHERE %s LIMIT 10000)", tableRef, whereSQL)
	if err := client.Conn.QueryRow(ctx, countSQL, args...).Scan(&totalCnt); err != nil {
		return nil, 0, err
	}
	if totalCnt == 0 {
		return []CorootTraceListItem{}, 0, nil
	}

	orderCol := "Timestamp DESC"
	switch strings.ToLower(strings.TrimSpace(opts.Sort)) {
	case "duration_desc", "duration":
		orderCol = "Duration DESC, Timestamp DESC"
	case "duration_asc":
		orderCol = "Duration ASC, Timestamp DESC"
	}
	offset := (page - 1) * pageSize
	dataSQL := fmt.Sprintf(
		`SELECT
			Timestamp, TraceId, SpanId, SpanName, ServiceName, toInt64(Duration), StatusCode, StatusMessage,
			ResourceAttributes, SpanAttributes
		 FROM %s
		 WHERE %s
		 ORDER BY %s
		 LIMIT %d OFFSET %d`,
		tableRef, whereSQL, orderCol, pageSize, offset,
	)

	rows, err := client.Conn.Query(ctx, dataSQL, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	items := make([]CorootTraceListItem, 0, pageSize)
	for rows.Next() {
		var (
			ts                             time.Time
			tid, spID, spName, rawSvc      string
			durNs                          int64
			stCode, stMsg                  string
			resAttrs, spanAttrs            map[string]string
		)
		if err := rows.Scan(&ts, &tid, &spID, &spName, &rawSvc, &durNs, &stCode, &stMsg, &resAttrs, &spanAttrs); err != nil {
			return nil, 0, err
		}
		callerSvc, callerNS, callerPod := resolveEbpfCallerIdentity(rawSvc, resAttrs, w)
		peerHost := strings.TrimSpace(spanAttrs["net.peer.name"])
		peerPort := strings.TrimSpace(spanAttrs["net.peer.port"])
		targetSvc := resolveEbpfTargetService(peerHost, peerPort, w)

		httpM := strings.TrimSpace(spanAttrs["http.method"])
		httpCode := strings.TrimSpace(spanAttrs["http.status_code"])
		httpURL := strings.TrimSpace(spanAttrs["http.url"])
		if httpURL == "" {
			httpURL = strings.TrimSpace(spanAttrs["http.target"])
		}
		dbSys := strings.TrimSpace(spanAttrs["db.system"])
		dbStmt := strings.TrimSpace(spanAttrs["db.statement"])
		proto := detectEbpfProtocol(dbSys, httpM, spName, spanAttrs)

		mergedAttrs := make(map[string]string, len(resAttrs)+len(spanAttrs))
		for k, v := range resAttrs {
			mergedAttrs[k] = v
		}
		for k, v := range spanAttrs {
			mergedAttrs[k] = v
		}

		items = append(items, CorootTraceListItem{
			TraceID:        tid,
			SpanID:         spID,
			Source:         "ebpf",
			Service:        callerSvc,
			Client:         callerSvc,
			TargetService:  targetSvc,
			Protocol:       proto,
			Name:           spName,
			Cluster:        cluster,
			TimestampMs:    ts.UnixMilli(),
			DurationMs:     round2(float64(durNs) / 1e6),
			SpanCount:      1,
			SpanCountSnake: 1,
			ErrorSpanCount: func() int { if stCode == "STATUS_CODE_ERROR" { return 1 }; return 0 }(),
			Services:       dedupeOrderedServices([]string{callerSvc, targetSvc}, 2),
			Error:          stCode == "STATUS_CODE_ERROR",
			StatusMessage:  stMsg,
			K8sNamespace:   callerNS,
			K8sPod:         callerPod,
			HttpMethod:     httpM,
			HttpStatusCode: httpCode,
			HttpURL:        httpURL,
			DbSystem:       dbSys,
			DbStatement:    dbStmt,
			Attributes:     mergedAttrs,
		})
	}
	e.hydrateEbpfTraceSpanCounts(ctx, client, tableRef, selFrom, selTo, items)
	return items, int(totalCnt), nil
}

func (e *ApmTracesEngine) hydrateEbpfTraceSpanCounts(
	ctx context.Context,
	client *ResolvedApmClickHouse,
	tableRef string,
	selFrom, selTo time.Time,
	items []CorootTraceListItem,
) {
	if client == nil || client.Conn == nil || len(items) == 0 {
		return
	}
	seen := make(map[string]struct{}, len(items))
	tids := make([]string, 0, len(items))
	for _, it := range items {
		if it.TraceID != "" {
			if _, ok := seen[it.TraceID]; !ok {
				seen[it.TraceID] = struct{}{}
				tids = append(tids, it.TraceID)
			}
		}
	}
	if len(tids) == 0 {
		return
	}
	scSQL := fmt.Sprintf(
		"SELECT TraceId, toUInt64(count(1)) FROM %s WHERE Timestamp >= @scFrom AND Timestamp <= @scTo AND TraceId IN (@tids) GROUP BY TraceId",
		tableRef,
	)
	scRows, err := client.Conn.Query(
		ctx,
		scSQL,
		clickhouse.DateNamed("scFrom", selFrom.Add(-5*time.Minute), clickhouse.NanoSeconds),
		clickhouse.DateNamed("scTo", selTo.Add(5*time.Minute), clickhouse.NanoSeconds),
		clickhouse.Named("tids", tids),
	)
	if err != nil || scRows == nil {
		return
	}
	defer scRows.Close()
	counts := make(map[string]int, len(tids))
	for scRows.Next() {
		var tid string
		var cnt uint64
		if scRows.Scan(&tid, &cnt) == nil && tid != "" && cnt > 0 {
			counts[tid] = int(cnt)
		}
	}
	for i := range items {
		if c := counts[items[i].TraceID]; c > 1 {
			items[i].SpanCount = c
			items[i].SpanCountSnake = c
		}
	}
}

// GetApplicationTracing 查询单个应用的双通道链路（自动识别 OTel / eBPF 并在 OTel 为空时智能切换到 eBPF）
func (e *ApmTracesEngine) GetApplicationTracing(
	ctx context.Context,
	cluster string,
	app *ApmAppSnapshot,
	opts CorootTraceQueryOptions,
	w *ApmWorld,
) (CorootAppTracingResponse, error) {
	out := CorootAppTracingResponse{
		CorootTracesListResponse: CorootTracesListResponse{
			ProjectID:       cluster,
			Cluster:         cluster,
			MetricsReady:    w != nil && w.MetricsReady,
			ClickhouseReady: false,
			Services:        []string{},
			Page:            maxInt(opts.Page, 1),
			PageSize:        clampPageInt(opts.PageSize, 1, 200, 50),
			Limit:           clampPageInt(opts.PageSize, 1, 200, 50),
			Items:           []CorootTraceListItem{},
		},
		Sources: []CorootAppTracingSourceMeta{},
	}
	if app == nil || e == nil || e.chResolver == nil {
		return out, nil
	}
	client, err := e.chResolver.ResolveReadOnly(ctx, cluster)
	if err != nil {
		return out, nil
	}
	out.ClickhouseReady = true

	winFrom, winTo, selFrom, selTo, _ := resolveTraceQueryBounds(opts, time.Now())

	// 探测当前应用的 OTel 服务名匹配
	allOtelSvcs := e.queryTraceServices(ctx, client, "otel", winFrom, w)
	matchedOtelSvc := matchOtelServiceForApp(app, allOtelSvcs)

	var otelCount int
	if matchedOtelSvc != "" {
		otelOpts := opts
		otelOpts.Filters = append([]CorootTraceFilter{{Field: "ServiceName", Op: "=", Value: matchedOtelSvc}}, opts.Filters...)
		_, cnt, _ := e.queryOtelTracesPage(ctx, client, cluster, otelOpts, selFrom, selTo, 1, 1, w)
		otelCount = cnt
	}

	ebpfScope := buildEbpfAppMatchScope(app, w)
	_, ebpfCount, _ := e.queryEbpfProtocolRequests(ctx, client, cluster, opts, selFrom, selTo, 1, 1, ebpfScope, w)

	selected := strings.ToLower(strings.TrimSpace(opts.Source))
	switch selected {
	case "ebpf", "agent":
		selected = "ebpf"
	case "otel":
		selected = "otel"
	default:
		if otelCount > 0 {
			selected = "otel"
		} else if ebpfCount > 0 {
			selected = "ebpf"
		} else {
			selected = "otel"
		}
	}

	out.Source = selected
	out.Sources = []CorootAppTracingSourceMeta{
		{Type: "otel", Name: "OpenTelemetry 分布式调用链", Selected: selected == "otel", Count: otelCount},
		{Type: "ebpf", Name: "eBPF L7 协议请求 (SQL/HTTP/Redis)", Selected: selected == "ebpf", Count: ebpfCount},
	}

	page := out.Page
	pageSize := out.PageSize
	if selected == "otel" {
		if matchedOtelSvc == "" {
			return out, nil
		}
		otelOpts := opts
		otelOpts.Source = "otel"
		otelOpts.Filters = append([]CorootTraceFilter{{Field: "ServiceName", Op: "=", Value: matchedOtelSvc}}, opts.Filters...)
		hm, _ := e.buildTraceHeatmap(ctx, client, "otel", otelOpts, winFrom, winTo, w)
		items, tot, qErr := e.queryOtelTracesPage(ctx, client, cluster, otelOpts, selFrom, selTo, page, pageSize, w)
		if qErr != nil {
			return out, qErr
		}
		out.Heatmap = hm
		out.Items = items
		out.Total = tot
		out.Services = []string{matchedOtelSvc}
		return out, nil
	}

	ebpfOpts := opts
	ebpfOpts.Source = "ebpf"
	hm, _ := e.buildTraceHeatmapScoped(ctx, client, "ebpf", ebpfOpts, winFrom, winTo, ebpfScope, w)
	items, tot, qErr := e.queryEbpfProtocolRequests(ctx, client, cluster, opts, selFrom, selTo, page, pageSize, ebpfScope, w)
	if qErr != nil {
		return out, qErr
	}
	out.Heatmap = hm
	out.Items = items
	out.Total = tot
	return out, nil
}

func matchOtelServiceForApp(app *ApmAppSnapshot, candidates []string) string {
	if app == nil || len(candidates) == 0 {
		return ""
	}
	lowName := strings.ToLower(app.Name)
	lowNSName := strings.ToLower(app.Namespace + "-" + app.Name)
	for _, c := range candidates {
		lc := strings.ToLower(c)
		if lc == lowName || lc == lowNSName || lc == strings.ToLower(app.Namespace+"."+app.Name) {
			return c
		}
	}
	for _, c := range candidates {
		lc := strings.ToLower(c)
		if strings.Contains(lc, lowName) || strings.Contains(lowName, lc) {
			return c
		}
	}
	return ""
}

// GetTraceDetail 查询单条 Trace 的完整 Span 瀑布树（含时钟偏移夹紧、净自耗时、关键路径与叶子错误根因标记）
func (e *ApmTracesEngine) GetTraceDetail(
	ctx context.Context,
	cluster, traceID, fromRaw, toRaw string,
	w *ApmWorld,
) (CorootTraceDetailResponse, error) {
	if err := ValidateApmTraceID(traceID); err != nil {
		return CorootTraceDetailResponse{}, err
	}
	traceID = strings.TrimSpace(traceID)
	out := CorootTraceDetailResponse{
		ProjectID: cluster,
		Cluster:   cluster,
		TraceID:   traceID,
		Services:  []CorootTraceServiceStat{},
		Spans:     []CorootTraceSpan{},
	}
	if e == nil || e.chResolver == nil {
		return out, fmt.Errorf("ClickHouse 链路解析器未初始化")
	}
	client, err := e.chResolver.ResolveReadOnly(ctx, cluster)
	if err != nil {
		return out, err
	}

	winFrom, winTo, _ := ParseApmTimeWindow(fromRaw, toRaw, time.Now())
	minTs := winFrom.Add(-15 * time.Minute)
	maxTs := winTo.Add(15 * time.Minute)
	if client.HasTraceIdTs {
		var idxMin, idxMax time.Time
		tsSQL := fmt.Sprintf(
			"SELECT min(Start), addSeconds(max(End), 1) FROM %s WHERE TraceId = @tid",
			client.Table("otel_traces_trace_id_ts"),
		)
		if err := client.Conn.QueryRow(ctx, tsSQL, clickhouse.Named("tid", traceID)).Scan(&idxMin, &idxMax); err == nil && !idxMin.IsZero() && idxMin.Unix() > 0 {
			minTs = idxMin.Add(-time.Second)
			maxTs = idxMax.Add(time.Second)
		}
	}

	q := fmt.Sprintf(
		`SELECT
			Timestamp, TraceId, SpanId, ParentSpanId, SpanName, SpanKind, ServiceName,
			toInt64(Duration), StatusCode, StatusMessage, ResourceAttributes, SpanAttributes,
			Events.Timestamp, Events.Name, Events.Attributes
		 FROM %s
		 WHERE Timestamp >= @minTs AND Timestamp <= @maxTs AND TraceId = @tid
		 ORDER BY Timestamp ASC
		 LIMIT 5000`,
		client.Table("otel_traces"),
	)
	rows, err := client.Conn.Query(
		ctx,
		q,
		clickhouse.DateNamed("minTs", minTs, clickhouse.NanoSeconds),
		clickhouse.DateNamed("maxTs", maxTs, clickhouse.NanoSeconds),
		clickhouse.Named("tid", traceID),
	)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	var rawSpans []rawClickHouseSpan
	for rows.Next() {
		var rs rawClickHouseSpan
		if err := rows.Scan(
			&rs.Timestamp, &rs.TraceID, &rs.SpanID, &rs.ParentSpanID, &rs.SpanName, &rs.SpanKind, &rs.ServiceName,
			&rs.DurationNs, &rs.StatusCode, &rs.StatusMessage, &rs.ResourceAttrs, &rs.SpanAttrs,
			&rs.EventsTs, &rs.EventsName, &rs.EventsAttrs,
		); err != nil {
			return out, err
		}
		rawSpans = append(rawSpans, rs)
	}
	if len(rawSpans) == 0 {
		return out, nil
	}
	return BuildTraceDetailFromRawSpans(cluster, traceID, rawSpans, w), nil
}

type rawClickHouseSpan struct {
	Timestamp     time.Time
	TraceID       string
	SpanID        string
	ParentSpanID  string
	SpanName      string
	SpanKind      string
	ServiceName   string
	DurationNs    int64
	StatusCode    string
	StatusMessage string
	ResourceAttrs map[string]string
	SpanAttrs     map[string]string
	EventsTs      []time.Time
	EventsName    []string
	EventsAttrs   []map[string]string
}

// BuildTraceDetailFromRawSpans 纯函数组装瀑布树：计算层级深度、净自耗时（合并重叠子区间）、关键路径与叶子错误根因
func BuildTraceDetailFromRawSpans(cluster, traceID string, raw []rawClickHouseSpan, w *ApmWorld) CorootTraceDetailResponse {
	res := CorootTraceDetailResponse{
		ProjectID: cluster,
		Cluster:   cluster,
		TraceID:   traceID,
		Services:  []CorootTraceServiceStat{},
		Spans:     []CorootTraceSpan{},
	}
	if len(raw) == 0 {
		return res
	}

	minStartNs := raw[0].Timestamp.UnixNano()
	maxEndNs := minStartNs + raw[0].DurationNs
	for _, r := range raw[1:] {
		st := r.Timestamp.UnixNano()
		en := st + r.DurationNs
		if st < minStartNs {
			minStartNs = st
		}
		if en > maxEndNs {
			maxEndNs = en
		}
	}
	if maxEndNs < minStartNs {
		maxEndNs = minStartNs
	}
	totalDurMs := float64(maxEndNs-minStartNs) / 1e6

	svcColors := make(map[string]int)
	nextColor := 0
	spanByID := make(map[string]*CorootTraceSpan, len(raw))
	childrenMap := make(map[string][]string)

	nodes := make([]*CorootTraceSpan, 0, len(raw))
	for idx, r := range raw {
		spID := r.SpanID
		if spID == "" {
			spID = fmt.Sprintf("span-%d", idx)
		}
		svcName := r.ServiceName
		k8sNS := strings.TrimSpace(r.ResourceAttrs["k8s.namespace.name"])
		k8sPod := strings.TrimSpace(r.ResourceAttrs["k8s.pod.name"])
		k8sNode := strings.TrimSpace(r.ResourceAttrs["k8s.node.name"])
		k8sDeploy := strings.TrimSpace(r.ResourceAttrs["k8s.deployment.name"])

		if strings.HasPrefix(svcName, "/") {
			cSvc, cNS, cPod := resolveEbpfCallerIdentity(svcName, r.ResourceAttrs, w)
			svcName = cSvc
			if k8sNS == "" {
				k8sNS = cNS
			}
			if k8sPod == "" {
				k8sPod = cPod
			}
		}
		if _, ok := svcColors[svcName]; !ok {
			svcColors[svcName] = nextColor % 8
			nextColor++
		}

		startNs := r.Timestamp.UnixNano()
		offsetMs := float64(startNs-minStartNs) / 1e6
		if offsetMs < 0 {
			offsetMs = 0
		}
		durMs := math.Max(0, float64(r.DurationNs)/1e6)

		events := make([]CorootSpanEvent, 0, len(r.EventsName))
		for ei := 0; ei < len(r.EventsName) && ei < len(r.EventsTs) && ei < len(r.EventsAttrs); ei++ {
			events = append(events, CorootSpanEvent{
				TimestampMs: r.EventsTs[ei].UnixMilli(),
				Name:        r.EventsName[ei],
				Attributes:  nonNilMap(r.EventsAttrs[ei]),
			})
		}

		httpM := strings.TrimSpace(r.SpanAttrs["http.method"])
		httpCode := strings.TrimSpace(r.SpanAttrs["http.status_code"])
		httpURL := strings.TrimSpace(r.SpanAttrs["http.url"])
		if httpURL == "" {
			httpURL = strings.TrimSpace(r.SpanAttrs["http.target"])
		}
		dbSys := strings.TrimSpace(r.SpanAttrs["db.system"])
		dbOp := strings.TrimSpace(r.SpanAttrs["db.operation"])
		dbStmt := strings.TrimSpace(r.SpanAttrs["db.statement"])
		codeLang := ""
		codeStmt := ""
		if dbStmt != "" {
			codeLang = "sql"
			codeStmt = dbStmt
		} else if httpURL != "" {
			codeLang = "http"
			if httpM != "" {
				codeStmt = httpM + " " + httpURL
			} else {
				codeStmt = httpURL
			}
		}

		var ref *KubeaWorkloadRef
		if k8sDeploy != "" && k8sNS != "" {
			ref = buildKubeaWorkloadRef("Deployment", k8sNS, k8sDeploy)
		} else if k8sPod != "" && k8sNS != "" {
			ref = buildKubeaWorkloadRef("Pod", k8sNS, k8sPod)
		}

		mergedAttrs := make(map[string]string, len(r.SpanAttrs))
		for k, v := range r.SpanAttrs {
			mergedAttrs[k] = v
		}

		sp := &CorootTraceSpan{
			ID:                spID,
			TraceID:           traceID,
			ParentID:          r.ParentSpanID,
			Name:              r.SpanName,
			Service:           svcName,
			Kind:              strings.TrimPrefix(r.SpanKind, "SPAN_KIND_"),
			Cluster:           cluster,
			ChildIDs:          []string{},
			TimestampMs:       r.Timestamp.UnixMilli(),
			StartOffsetMs:     round3(offsetMs),
			DurationMs:        round3(durMs),
			SelfDurationMs:    round3(durMs),
			Error:             r.StatusCode == "STATUS_CODE_ERROR",
			StatusMessage:     r.StatusMessage,
			ServiceColorIndex: svcColors[svcName],
			K8sNamespace:      k8sNS,
			K8sPod:            k8sPod,
			K8sNode:           k8sNode,
			K8sDeployment:     k8sDeploy,
			KubeaRef:          ref,
			HttpMethod:        httpM,
			HttpStatusCode:    httpCode,
			HttpURL:           httpURL,
			DbSystem:          dbSys,
			DbOperation:       dbOp,
			CodeLang:          codeLang,
			CodeStatement:     codeStmt,
			Attributes:        mergedAttrs,
			ResourceAttrs:     nonNilMap(r.ResourceAttrs),
			Events:            events,
		}
		spanByID[spID] = sp
		nodes = append(nodes, sp)
	}

	var roots []string
	for _, sp := range nodes {
		if sp.ParentID != "" && sp.ParentID != sp.ID {
			if _, exists := spanByID[sp.ParentID]; exists {
				childrenMap[sp.ParentID] = append(childrenMap[sp.ParentID], sp.ID)
				continue
			}
		}
		roots = append(roots, sp.ID)
	}

	// 计算重叠子区间合并后的净自耗时 SelfDurationMs 与叶子错误标记 IsLeafError
	for _, sp := range nodes {
		cids := childrenMap[sp.ID]
		sp.ChildIDs = cids
		if len(cids) == 0 {
			if sp.Error {
				sp.IsLeafError = true
			}
			continue
		}
		type iv struct{ s, e float64 }
		ivs := make([]iv, 0, len(cids))
		parentStart := sp.StartOffsetMs
		parentEnd := sp.StartOffsetMs + sp.DurationMs
		for _, cid := range cids {
			ch := spanByID[cid]
			if ch == nil {
				continue
			}
			cs := math.Max(parentStart, ch.StartOffsetMs)
			ce := math.Min(parentEnd, ch.StartOffsetMs+ch.DurationMs)
			if ce > cs {
				ivs = append(ivs, iv{s: cs, e: ce})
			}
		}
		if len(ivs) > 0 {
			sort.Slice(ivs, func(i, j int) bool { return ivs[i].s < ivs[j].s })
			merged := []iv{ivs[0]}
			for _, cur := range ivs[1:] {
				last := &merged[len(merged)-1]
				if cur.s <= last.e {
					if cur.e > last.e {
						last.e = cur.e
					}
				} else {
					merged = append(merged, cur)
				}
			}
			var covered float64
			for _, m := range merged {
				covered += m.e - m.s
			}
			sp.SelfDurationMs = round3(math.Max(0, sp.DurationMs-covered))
		}
	}

	// 标记叶子错误（自身 Error 且无任何子孙节点 Error）
	var hasErrorDescendant func(id string, visited map[string]bool) bool
	hasErrorDescendant = func(id string, visited map[string]bool) bool {
		if visited[id] {
			return false
		}
		visited[id] = true
		for _, cid := range childrenMap[id] {
			ch := spanByID[cid]
			if ch == nil {
				continue
			}
			if ch.Error || hasErrorDescendant(cid, visited) {
				return true
			}
		}
		return false
	}
	for _, sp := range nodes {
		if sp.Error && !hasErrorDescendant(sp.ID, map[string]bool{}) {
			sp.IsLeafError = true
		}
	}

	// 标记关键路径 OnCriticalPath（沿驱动最大完成时刻的子树递归标记）
	var markCritical func(id string, visited map[string]bool)
	markCritical = func(id string, visited map[string]bool) {
		if visited[id] {
			return
		}
		visited[id] = true
		sp := spanByID[id]
		if sp == nil {
			return
		}
		sp.OnCriticalPath = true
		var bestChild string
		bestEnd := -1.0
		for _, cid := range sp.ChildIDs {
			if ch := spanByID[cid]; ch != nil {
				end := ch.StartOffsetMs + ch.DurationMs
				if end > bestEnd {
					bestEnd = end
					bestChild = cid
				}
			}
		}
		if bestChild != "" {
			markCritical(bestChild, visited)
		}
	}
	if len(roots) > 0 {
		bestRoot := roots[0]
		bestEnd := -1.0
		for _, rid := range roots {
			if r := spanByID[rid]; r != nil && r.StartOffsetMs+r.DurationMs > bestEnd {
				bestEnd = r.StartOffsetMs + r.DurationMs
				bestRoot = rid
			}
		}
		markCritical(bestRoot, map[string]bool{})
	}

	// DFS 先序遍历展平瀑布树并统计各服务自耗时占比
	ordered := make([]CorootTraceSpan, 0, len(nodes))
	visitedDFS := make(map[string]bool, len(nodes))
	var dfs func(id string, depth int)
	dfs = func(id string, depth int) {
		if visitedDFS[id] {
			return
		}
		visitedDFS[id] = true
		sp := spanByID[id]
		if sp == nil {
			return
		}
		sp.Depth = depth
		// 时钟偏移保护：若子 Span 起始略早于父 Span，保证 StartOffsetMs 不小于 0
		if sp.ParentID != "" {
			if p := spanByID[sp.ParentID]; p != nil && sp.StartOffsetMs < p.StartOffsetMs {
				sp.StartOffsetMs = p.StartOffsetMs
			}
		}
		cids := append([]string{}, sp.ChildIDs...)
		sort.Slice(cids, func(i, j int) bool {
			return spanByID[cids[i]].StartOffsetMs < spanByID[cids[j]].StartOffsetMs
		})
		sp.ChildIDs = cids
		idx := len(ordered)
		ordered = append(ordered, *sp)
		for _, cid := range cids {
			dfs(cid, depth+1)
		}
		_ = idx
	}
	sort.Slice(roots, func(i, j int) bool {
		return spanByID[roots[i]].StartOffsetMs < spanByID[roots[j]].StartOffsetMs
	})
	for _, rid := range roots {
		dfs(rid, 0)
	}
	for _, sp := range nodes {
		if !visitedDFS[sp.ID] {
			dfs(sp.ID, 0)
		}
	}

	svcStatMap := make(map[string]*CorootTraceServiceStat)
	var errCount int
	for _, sp := range ordered {
		if sp.Error {
			errCount++
		}
		st := svcStatMap[sp.Service]
		if st == nil {
			st = &CorootTraceServiceStat{
				Name:       sp.Service,
				ColorIndex: sp.ServiceColorIndex,
			}
			svcStatMap[sp.Service] = st
		}
		st.SpanCount++
		if sp.Error {
			st.ErrorCount++
		}
		st.SelfDurationMs = round2(st.SelfDurationMs + sp.SelfDurationMs)
	}
	svcList := make([]CorootTraceServiceStat, 0, len(svcStatMap))
	for _, st := range svcStatMap {
		svcList = append(svcList, *st)
	}
	sort.Slice(svcList, func(i, j int) bool { return svcList[i].SelfDurationMs > svcList[j].SelfDurationMs })

	rootSvc := ordered[0].Service
	rootSpanName := ordered[0].Name
	res.RootService = rootSvc
	res.RootSpanName = rootSpanName
	res.StartedAtMs = minStartNs / 1e6
	res.TotalDurationMs = round2(totalDurMs)
	res.SpanCount = len(ordered)
	res.ServiceCount = len(svcList)
	res.ErrorCount = errCount
	res.Services = svcList
	res.Spans = ordered
	return res
}

// HasApplicationTraces 快速探测单个应用在给定时间窗内是否存在 OTel 或 eBPF 链路数据（LIMIT 1 短路，供应用详情页签状态灯使用）
func (e *ApmTracesEngine) HasApplicationTraces(
	ctx context.Context,
	client *ResolvedApmClickHouse,
	app *ApmAppSnapshot,
	w *ApmWorld,
	from, to time.Time,
) bool {
	if e == nil || client == nil || client.Conn == nil || !client.HasOtelTraces || app == nil {
		return false
	}
	tableRef := client.Table("otel_traces")

	allOtelSvcs := e.queryTraceServices(ctx, client, "otel", from, w)
	if matchedOtelSvc := matchOtelServiceForApp(app, allOtelSvcs); matchedOtelSvc != "" {
		qOtel := fmt.Sprintf(
			`SELECT 1 FROM %s WHERE Timestamp >= @selFrom AND Timestamp <= @selTo AND NOT startsWith(ServiceName, '/') AND ServiceName = @svc LIMIT 1`,
			tableRef,
		)
		if rows, err := client.Conn.Query(ctx, qOtel,
			clickhouse.DateNamed("selFrom", from, clickhouse.NanoSeconds),
			clickhouse.DateNamed("selTo", to, clickhouse.NanoSeconds),
			clickhouse.Named("svc", matchedOtelSvc),
		); err == nil && rows != nil {
			found := rows.Next()
			_ = rows.Close()
			if found {
				return true
			}
		}
	}

	ebpfScope := buildEbpfAppMatchScope(app, w)
	if ebpfScope == nil {
		return false
	}
	conds, args := buildTraceSQLFilters("ebpf", CorootTraceQueryOptions{}, w, true, false, client.HasNetSockPeerAddr)
	conds = append(conds, "Timestamp >= @selFrom AND Timestamp <= @selTo")
	args = append(args,
		clickhouse.DateNamed("selFrom", from, clickhouse.NanoSeconds),
		clickhouse.DateNamed("selTo", to, clickhouse.NanoSeconds),
	)
	var ok bool
	conds, args, ok = appendEbpfScopeCondition(ebpfScope, conds, args)
	if !ok {
		return false
	}
	qEbpf := fmt.Sprintf("SELECT 1 FROM %s WHERE %s LIMIT 1", tableRef, strings.Join(conds, " AND "))
	if rows, err := client.Conn.Query(ctx, qEbpf, args...); err == nil && rows != nil {
		found := rows.Next()
		_ = rows.Close()
		return found
	}
	return false
}
