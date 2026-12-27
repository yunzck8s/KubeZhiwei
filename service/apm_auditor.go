package service

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// KubeaWorkloadRef 指向 KubeZhiwei 原生工作负载详情页的跳转引用
type KubeaWorkloadRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Route     string `json:"route"`
}

// CorootMetricCell 应用全景列表单个高密度指标单元格
type CorootMetricCell struct {
	Value  string     `json:"value"`
	Status string     `json:"status"`
	Chart  []*float64 `json:"chart,omitempty"`
}

// CorootTechType 应用技术栈标识与跳转报告提示
type CorootTechType struct {
	Name   string `json:"name"`
	Icon   string `json:"icon"`
	Report string `json:"report"`
	Status string `json:"status"`
}

// CorootAppMetrics 应用全景 12 维健康指标矩阵
type CorootAppMetrics struct {
	Instances  CorootMetricCell `json:"instances"`
	Latency    CorootMetricCell `json:"latency"`
	Errors     CorootMetricCell `json:"errors"`
	Upstreams  CorootMetricCell `json:"upstreams"`
	Restarts   CorootMetricCell `json:"restarts"`
	CPU        CorootMetricCell `json:"cpu"`
	Memory     CorootMetricCell `json:"memory"`
	DiskIOLoad CorootMetricCell `json:"diskIoLoad"`
	DiskUsage  CorootMetricCell `json:"diskUsage"`
	Network    CorootMetricCell `json:"network"`
	DNS        CorootMetricCell `json:"dns"`
	Logs       CorootMetricCell `json:"logs"`
}

// CorootApplicationItem 应用全景单行应用条目
type CorootApplicationItem struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Namespace        string            `json:"namespace"`
	Kind             string            `json:"kind"`
	Cluster          string            `json:"cluster"`
	Category         string            `json:"category"`
	Tier             string            `json:"tier,omitempty"`
	SourceKind       string            `json:"source_kind,omitempty"`
	UpstreamCount    int               `json:"upstream_count"`
	DownstreamCount  int               `json:"downstream_count"`
	Status           string            `json:"status"`
	External         bool              `json:"external"`
	TechType         CorootTechType    `json:"techType"`
	Labels           map[string]string `json:"labels"`
	IPs              []string          `json:"ips,omitempty"`
	ServiceVIPs      []string          `json:"serviceVips,omitempty"`
	ListenPorts      []string          `json:"listenPorts,omitempty"`
	PrimaryEndpoint  string            `json:"primaryEndpoint,omitempty"`
	KubeaRef         *KubeaWorkloadRef `json:"kubeaRef,omitempty"`
	Metrics          CorootAppMetrics  `json:"metrics"`
	HasLogErrors     bool              `json:"hasLogErrors"`
	NeedsIntegration bool              `json:"needsIntegration"`
}

// CorootAppsSummary 应用全景顶部状态汇总
type CorootAppsSummary struct {
	Total            int `json:"total"`
	Critical         int `json:"critical"`
	Warning          int `json:"warning"`
	OK               int `json:"ok"`
	Info             int `json:"info"`
	Unknown          int `json:"unknown"`
	LogErrors        int `json:"logErrors"`
	NeedsIntegration int `json:"needsIntegration"`
}

// CorootApplicationsResponse 应用全景响应体
type CorootApplicationsResponse struct {
	ProjectID       string                  `json:"projectId"`
	Cluster         string                  `json:"cluster"`
	MetricsReady    bool                    `json:"metricsReady"`
	ClickhouseReady bool                    `json:"clickhouseReady"`
	MetricsError    string                  `json:"metricsError,omitempty"`
	Summary         CorootAppsSummary       `json:"summary"`
	Categories      []string                `json:"categories"`
	Namespaces      []string                `json:"namespaces"`
	Items           []CorootApplicationItem `json:"items"`
}

// CorootIndicator 服务节点核心健康指示条目
type CorootIndicator struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

// CorootMapNode 服务拓扑节点（兼容全局 ServiceMap 与详情页微拓扑）
type CorootMapNode struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace"`
	Kind            string            `json:"kind"`
	Cluster         string            `json:"cluster"`
	Category        string            `json:"category"`
	Tier            string            `json:"tier,omitempty"`
	TechName        string            `json:"tech_name,omitempty"`
	RuntimeKind     string            `json:"runtime_kind,omitempty"`
	SourceKind      string            `json:"source_kind,omitempty"`
	Status          string            `json:"status"`
	Icon            string            `json:"icon"`
	External        bool              `json:"external"`
	Custom          bool              `json:"custom"`
	TierHint        string            `json:"tierHint"`
	ReadyInstances  int               `json:"readyInstances"`
	DesiredReplicas int               `json:"desiredReplicas"`
	InboundRPS      float64           `json:"inboundRps"`
	ErrorRatePct    float64           `json:"errorRatePct"`
	P95LatencyMs    float64           `json:"p95LatencyMs"`
	Labels          map[string]string `json:"labels"`
	IPs             []string          `json:"ips,omitempty"`
	ServiceVIPs     []string          `json:"serviceVips,omitempty"`
	ListenPorts     []string          `json:"listenPorts,omitempty"`
	PrimaryEndpoint string            `json:"primaryEndpoint,omitempty"`
	Indicators      []CorootIndicator `json:"indicators"`
	KubeaRef        *KubeaWorkloadRef `json:"kubeaRef,omitempty"`
}

// CorootMapEdge 服务拓扑有向调用边（Source -> Target）
type CorootMapEdge struct {
	ID            string   `json:"id"`
	Source        string   `json:"source"`
	Target        string   `json:"target"`
	Status        string   `json:"status"`
	StatusReason  string   `json:"statusReason,omitempty"`
	Protocols     []string `json:"protocols,omitempty"`
	Weight        float64  `json:"weight"`
	RPS           *float64 `json:"rps,omitempty"`
	ErrorRatePct  *float64 `json:"errorRatePct,omitempty"`
	LatencyMs     *float64 `json:"latencyMs,omitempty"`
	TCPFailedRPS  *float64 `json:"tcpFailedRps,omitempty"`
	TxBytesPerSec *float64 `json:"txBytesPerSec,omitempty"`
	RxBytesPerSec *float64 `json:"rxBytesPerSec,omitempty"`
	StatsLabel    string   `json:"statsLabel,omitempty"`
	IsInfraNoise  bool     `json:"is_infra_noise,omitempty"`
}

// CorootServiceMapSummary 服务地图汇总统计
type CorootServiceMapSummary struct {
	NodeCount     int `json:"nodeCount"`
	EdgeCount     int `json:"edgeCount"`
	CriticalNodes int `json:"criticalNodes"`
	WarningNodes  int `json:"warningNodes"`
	ErrorEdges    int `json:"errorEdges"`
}

// CorootServiceMapResponse 服务地图响应体
type CorootServiceMapResponse struct {
	ProjectID       string                  `json:"projectId"`
	Cluster         string                  `json:"cluster"`
	MetricsReady    bool                    `json:"metricsReady"`
	ClickhouseReady bool                    `json:"clickhouseReady"`
	MetricsError    string                  `json:"metricsError,omitempty"`
	Summary         CorootServiceMapSummary `json:"summary"`
	Categories      []string                `json:"categories"`
	Namespaces      []string                `json:"namespaces"`
	Nodes           []CorootMapNode         `json:"nodes"`
	Edges           []CorootMapEdge         `json:"edges"`
}

// CorootAppInstance 单应用详情页实例条目（支撑顶部微拓扑实例矩阵与 Instances 页签）
type CorootAppInstance struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	PodName       string            `json:"podName,omitempty"`
	NodeName      string            `json:"nodeName,omitempty"`
	PodIP         string            `json:"podIp,omitempty"`
	Phase         string            `json:"phase,omitempty"`
	Ready         bool              `json:"ready"`
	Status        string            `json:"status"`
	Restarts      int64             `json:"restarts"`
	OOMKills      int64             `json:"oomKills"`
	CPUUsageCores float64           `json:"cpuUsageCores"`
	CPULimitCores float64           `json:"cpuLimitCores"`
	MemRSSBytes   float64           `json:"memRssBytes"`
	MemLimitBytes float64           `json:"memLimitBytes"`
	Labels        map[string]string `json:"labels"`
	KubeaRef      *KubeaWorkloadRef `json:"kubeaRef,omitempty"`
}

// CorootAuditCheck 巡检报告单项审计规则结果
type CorootAuditCheck struct {
	ID                      string  `json:"id"`
	Title                   string  `json:"title"`
	Status                  string  `json:"status"`
	Message                 string  `json:"message"`
	Threshold               float64 `json:"threshold"`
	Unit                    string  `json:"unit"`
	ConditionFormatTemplate string  `json:"conditionFormatTemplate"`
}

// CorootChartSeries ECharts 兼容折线/面积图序列
type CorootChartSeries struct {
	Name  string     `json:"name"`
	Title string     `json:"title,omitempty"`
	Color string     `json:"color,omitempty"`
	Fill  bool       `json:"fill,omitempty"`
	Data  []*float64 `json:"data"`
}

// CorootChart 时序图表数据模型
type CorootChart struct {
	Title        string              `json:"title"`
	Stacked      bool                `json:"stacked"`
	TimestampsMs []int64             `json:"timestampsMs"`
	Series       []CorootChartSeries `json:"series"`
}

// CorootChartGroup 多图表分组模型
type CorootChartGroup struct {
	Title  string        `json:"title"`
	Charts []CorootChart `json:"charts"`
}

// CorootTableCell 诊断报告内嵌表格单元格
type CorootTableCell struct {
	Text   string     `json:"text"`
	Status string     `json:"status,omitempty"`
	Unit   string     `json:"unit,omitempty"`
	AppID  string     `json:"appId,omitempty"`
	Chart  []*float64 `json:"chart,omitempty"`
}

// CorootTableRow 诊断报告内嵌表格行
type CorootTableRow struct {
	ID    string            `json:"id"`
	Cells []CorootTableCell `json:"cells"`
}

// CorootTableWidget 诊断报告内嵌表格组件
type CorootTableWidget struct {
	Header []string         `json:"header"`
	Rows   []CorootTableRow `json:"rows"`
}

// CorootLogPattern 错误日志采样模式
type CorootLogPattern struct {
	Severity string     `json:"severity"`
	Sample   string     `json:"sample"`
	Messages int        `json:"messages"`
	Sum      string     `json:"sum,omitempty"`
	Chart    []*float64 `json:"chart,omitempty"`
}

// CorootHeatmapBucket 延迟热力图单个耗时分桶序列
type CorootHeatmapBucket struct {
	Name      string    `json:"name"`
	Title     string    `json:"title"`
	MinMs     float64   `json:"minMs"`
	MaxMs     float64   `json:"maxMs"`
	Counts    []float64 `json:"counts"`
	RawCounts []int64   `json:"raw_counts,omitempty"`
}

// CorootTraceHeatmap 延迟与错误热力图数据模型
type CorootTraceHeatmap struct {
	Title          string                `json:"title"`
	TimestampsMs   []int64               `json:"timestampsMs"`
	StepMs         int64                 `json:"stepMs"`
	Buckets        []CorootHeatmapBucket `json:"buckets"`
	Errors         []float64             `json:"errors"`
	ErrorRawCounts []int64               `json:"error_raw_counts,omitempty"`
	P50Ms          []float64             `json:"p50_ms,omitempty"`
	P95Ms          []float64             `json:"p95_ms,omitempty"`
}

// CorootReportWidget 巡检报告通用微件联合体
type CorootReportWidget struct {
	Kind        string             `json:"kind"`
	Width       string             `json:"width,omitempty"`
	Title       string             `json:"title,omitempty"`
	Chart       *CorootChart       `json:"chart,omitempty"`
	ChartGroup  *CorootChartGroup  `json:"chartGroup,omitempty"`
	Heatmap     *CorootTraceHeatmap `json:"heatmap,omitempty"`
	Table       *CorootTableWidget `json:"table,omitempty"`
	LogPatterns []CorootLogPattern `json:"logPatterns,omitempty"`
}

// CorootAppReport 单应用巡检页签报告
type CorootAppReport struct {
	Name    string               `json:"name"`
	Status  string               `json:"status"`
	Checks  []CorootAuditCheck   `json:"checks"`
	Widgets []CorootReportWidget `json:"widgets"`
}

// CorootAppDetailResponse 单应用诊断详情响应体（含三列微拓扑与 7 大巡检页签）
type CorootAppDetailResponse struct {
	ProjectID       string              `json:"projectId"`
	Cluster         string              `json:"cluster"`
	MetricsReady    bool                `json:"metricsReady"`
	ClickhouseReady bool                `json:"clickhouseReady"`
	TracingStatus   string              `json:"tracingStatus,omitempty"`
	ProfilingStatus string              `json:"profilingStatus,omitempty"`
	MetricsError    string              `json:"metricsError,omitempty"`
	Application     CorootMapNode       `json:"application"`
	Instances       []CorootAppInstance `json:"instances"`
	Nodes           []CorootMapNode     `json:"nodes"`
	Edges           []CorootMapEdge     `json:"edges"`
	Reports         []CorootAppReport   `json:"reports"`
}

var apmStatusRank = map[string]int{
	"critical": 4,
	"warning":  3,
	"info":     2,
	"ok":       1,
	"unknown":  0,
}

func worseApmStatus(a, b string) string {
	if apmStatusRank[b] > apmStatusRank[a] {
		return b
	}
	if a == "" {
		return "unknown"
	}
	return a
}

// evaluateTopologyNodeStatus 仅按核心服务可用性（实例存活、SLO 错误率/延迟、关键下游断连）计算拓扑节点状态，避免历史日志/重启把全图染黄
func evaluateTopologyNodeStatus(app *ApmAppSnapshot, outgoing []*ApmEdgeSnapshot) (string, []CorootIndicator) {
	if app == nil {
		return "unknown", []CorootIndicator{}
	}
	if app.External {
		return "ok", []CorootIndicator{}
	}
	status := "ok"
	indicators := make([]CorootIndicator, 0, 3)

	if app.DesiredReplicas > 0 {
		if app.ReadyInstances == 0 {
			status = worseApmStatus(status, "critical")
			indicators = append(indicators, CorootIndicator{
				Status:  "critical",
				Message: fmt.Sprintf("实例全部不可用 (%d/%d)", app.ReadyInstances, app.DesiredReplicas),
			})
		} else {
			ratio := float64(app.ReadyInstances) / float64(app.DesiredReplicas)
			if ratio < 0.5 {
				status = worseApmStatus(status, "critical")
				indicators = append(indicators, CorootIndicator{
					Status:  "critical",
					Message: fmt.Sprintf("就绪实例严重不足 (%d/%d)", app.ReadyInstances, app.DesiredReplicas),
				})
			} else if ratio < 0.75 {
				status = worseApmStatus(status, "warning")
				indicators = append(indicators, CorootIndicator{
					Status:  "warning",
					Message: fmt.Sprintf("部分实例未就绪 (%d/%d)", app.ReadyInstances, app.DesiredReplicas),
				})
			}
		}
	}
	for _, inst := range app.Instances {
		if inst.WaitingReason == "CrashLoopBackOff" || inst.WaitingReason == "ImagePullBackOff" || inst.WaitingReason == "ErrImagePull" {
			status = worseApmStatus(status, "warning")
			indicators = append(indicators, CorootIndicator{
				Status:  "warning",
				Message: fmt.Sprintf("%s: %s", inst.Name, inst.WaitingReason),
			})
			break
		}
	}

	if app.InboundRPS >= 0.05 {
		errPct := (app.InboundErrorRPS / app.InboundRPS) * 100.0
		if errPct >= 5.0 {
			status = worseApmStatus(status, "critical")
			indicators = append(indicators, CorootIndicator{
				Status:  "critical",
				Message: fmt.Sprintf("SLO 错误率 %.1f%% (>= 5%%)", errPct),
			})
		} else if errPct >= 1.0 {
			status = worseApmStatus(status, "warning")
			indicators = append(indicators, CorootIndicator{
				Status:  "warning",
				Message: fmt.Sprintf("SLO 错误率 %.1f%% (>= 1%%)", errPct),
			})
		}
		if app.InboundP95Ms >= 2000 {
			status = worseApmStatus(status, "critical")
			indicators = append(indicators, CorootIndicator{
				Status:  "critical",
				Message: fmt.Sprintf("P95 响应耗时 %.0fms (>= 2s)", app.InboundP95Ms),
			})
		} else if app.InboundP95Ms >= 800 {
			status = worseApmStatus(status, "warning")
			indicators = append(indicators, CorootIndicator{
				Status:  "warning",
				Message: fmt.Sprintf("P95 响应耗时 %.0fms (>= 800ms)", app.InboundP95Ms),
			})
		}
	}

	for _, ed := range outgoing {
		if ed.TCPFailedRPS >= 0.05 {
			status = worseApmStatus(status, "warning")
			indicators = append(indicators, CorootIndicator{
				Status:  "warning",
				Message: fmt.Sprintf("下游连接失败 %.2f/s", ed.TCPFailedRPS),
			})
			break
		}
	}

	return status, indicators
}

func roundLatencyMs(ms float64) float64 {
	if ms <= 0 {
		return 0
	}
	if ms < 1.0 {
		v := round2(ms)
		if v < 0.01 {
			return 0.01
		}
		return v
	}
	return round1(ms)
}

func buildMapNode(app *ApmAppSnapshot, outgoing []*ApmEdgeSnapshot) CorootMapNode {
	st, indicators := evaluateTopologyNodeStatus(app, outgoing)
	var errPct float64
	if app.InboundRPS > 0 {
		errPct = round2((app.InboundErrorRPS / app.InboundRPS) * 100.0)
	}
	lbls := app.Labels
	if lbls == nil {
		lbls = map[string]string{}
	}
	ips, vips, listenPorts, primaryEP := buildAppEndpointMetadata(app)
	return CorootMapNode{
		ID:              app.ID,
		Name:            app.Name,
		Namespace:       app.Namespace,
		Kind:            app.Kind,
		Cluster:         app.Cluster,
		Category:        app.Category,
		Tier:            app.TierHint,
		TechName:        app.TechName,
		RuntimeKind:     app.RuntimeKind,
		SourceKind:      resolveAppSourceKind(app.Kind, app.External),
		Status:          st,
		Icon:            app.Icon,
		External:        app.External,
		Custom:          app.Kind == "HostService" || app.Kind == "DockerContainer",
		TierHint:        app.TierHint,
		ReadyInstances:  app.ReadyInstances,
		DesiredReplicas: app.DesiredReplicas,
		InboundRPS:      round2(app.InboundRPS),
		ErrorRatePct:    errPct,
		P95LatencyMs:    roundLatencyMs(app.InboundP95Ms),
		Labels:          lbls,
		IPs:             ips,
		ServiceVIPs:     vips,
		ListenPorts:     listenPorts,
		PrimaryEndpoint: primaryEP,
		Indicators:      indicators,
		KubeaRef:        app.KubeaRef,
	}
}

func buildMapEdge(ed *ApmEdgeSnapshot) CorootMapEdge {
	protos := make([]string, 0, len(ed.Protocols))
	for p := range ed.Protocols {
		protos = append(protos, p)
	}
	sort.Strings(protos)

	status := "ok"
	var reason string
	var rpsPtr, errPctPtr, latPtr, tcpFailPtr, txPtr, rxPtr *float64

	effectiveRPS := ed.TotalRPS
	if effectiveRPS <= 0 && ed.TCPConnectRPS > 0 {
		effectiveRPS = ed.TCPConnectRPS
	}
	if effectiveRPS > 0 {
		v := round2(effectiveRPS)
		rpsPtr = &v
	}
	if ed.TotalRPS > 0 {
		ep := round2((ed.ErrorRPS / ed.TotalRPS) * 100.0)
		errPctPtr = &ep
		if ep >= 5.0 && ed.TotalRPS >= 0.05 {
			status = worseApmStatus(status, "critical")
			reason = fmt.Sprintf("错误率 %.1f%%", ep)
		} else if ep >= 1.0 && ed.TotalRPS >= 0.05 {
			status = worseApmStatus(status, "warning")
			reason = fmt.Sprintf("错误率 %.1f%%", ep)
		}
	}

	latMs := ed.P95LatencyMs
	if latMs <= 0 && ed.LatencyReqRPS > 0 && ed.LatencySumSec > 0 {
		latMs = (ed.LatencySumSec / ed.LatencyReqRPS) * 1000.0
	}
	if latMs <= 0 && ed.NetRTTSeconds > 0 {
		latMs = ed.NetRTTSeconds * 1000.0
	}
	if latMs > 0 {
		v := roundLatencyMs(latMs)
		latPtr = &v
		if latMs >= 1500 && status == "ok" {
			status = "warning"
			reason = fmt.Sprintf("延迟 %.0fms", latMs)
		}
	}

	if ed.TCPFailedRPS > 0 {
		v := round2(ed.TCPFailedRPS)
		tcpFailPtr = &v
		if ed.TCPFailedRPS >= 0.1 {
			status = worseApmStatus(status, "critical")
			reason = fmt.Sprintf("TCP 建连失败 %.2f/s", ed.TCPFailedRPS)
		} else if ed.TCPFailedRPS >= 0.01 {
			status = worseApmStatus(status, "warning")
			if reason == "" {
				reason = fmt.Sprintf("TCP 建连失败 %.2f/s", ed.TCPFailedRPS)
			}
		}
	}

	if ed.TxBytesPerSec > 0 {
		v := math.Round(ed.TxBytesPerSec)
		txPtr = &v
	}
	if ed.RxBytesPerSec > 0 {
		v := math.Round(ed.RxBytesPerSec)
		rxPtr = &v
	}

	weight := effectiveRPS
	if weight <= 0 && ed.TCPActiveConn > 0 {
		weight = ed.TCPActiveConn * 0.1
	}
	if weight <= 0 {
		weight = 0.01
	}

	labelParts := make([]string, 0, 3)
	if rpsPtr != nil {
		labelParts = append(labelParts, fmt.Sprintf("%s rps", formatCompactFloat(*rpsPtr)))
	}
	if latPtr != nil {
		labelParts = append(labelParts, formatDurationMsShort(*latPtr))
	}
	if errPctPtr != nil && *errPctPtr > 0 {
		labelParts = append(labelParts, fmt.Sprintf("%.1f%% err", *errPctPtr))
	}

	return CorootMapEdge{
		ID:            ed.ID,
		Source:        ed.SourceID,
		Target:        ed.TargetID,
		Status:        status,
		StatusReason:  reason,
		Protocols:     protos,
		Weight:        round2(weight),
		RPS:           rpsPtr,
		ErrorRatePct:  errPctPtr,
		LatencyMs:     latPtr,
		TCPFailedRPS:  tcpFailPtr,
		TxBytesPerSec: txPtr,
		RxBytesPerSec: rxPtr,
		StatsLabel:    strings.Join(labelParts, " · "),
		IsInfraNoise:  ed.IsInfraNoise,
	}
}

// AuditWorldServiceMap 从世界快照构建全局服务拓扑地图响应（剔除 0 边孤立 CronJob/Job 批处理噪音）
func AuditWorldServiceMap(w *ApmWorld, clickhouseReady bool) CorootServiceMapResponse {
	res := CorootServiceMapResponse{
		ProjectID:       w.Cluster,
		Cluster:         w.Cluster,
		MetricsReady:    w.MetricsReady,
		ClickhouseReady: clickhouseReady,
		MetricsError:    w.MetricsError,
		Categories:      []string{},
		Namespaces:      []string{},
		Nodes:           []CorootMapNode{},
		Edges:           []CorootMapEdge{},
	}

	outgoingBySrc := make(map[string][]*ApmEdgeSnapshot)
	connected := make(map[string]bool)
	for _, ed := range w.Edges {
		outgoingBySrc[ed.SourceID] = append(outgoingBySrc[ed.SourceID], ed)
		connected[ed.SourceID] = true
		connected[ed.TargetID] = true
	}

	catSet := make(map[string]struct{})
	nsSet := make(map[string]struct{})
	includedNodes := make(map[string]bool)

	appIDs := make([]string, 0, len(w.Apps))
	for id := range w.Apps {
		appIDs = append(appIDs, id)
	}
	sort.Strings(appIDs)

	for _, id := range appIDs {
		app := w.Apps[id]
		if app.IsBatchIsolated {
			continue
		}
		if app.External && !connected[id] {
			continue
		}
		node := buildMapNode(app, outgoingBySrc[id])
		res.Nodes = append(res.Nodes, node)
		includedNodes[id] = true
		if node.Category != "" {
			catSet[node.Category] = struct{}{}
		}
		if node.Namespace != "" && node.Namespace != "_" && node.Namespace != "external" {
			nsSet[node.Namespace] = struct{}{}
		}
		switch node.Status {
		case "critical":
			res.Summary.CriticalNodes++
		case "warning":
			res.Summary.WarningNodes++
		}
	}

	edgeIDs := make([]string, 0, len(w.Edges))
	for id := range w.Edges {
		edgeIDs = append(edgeIDs, id)
	}
	sort.Strings(edgeIDs)
	for _, id := range edgeIDs {
		ed := w.Edges[id]
		if !includedNodes[ed.SourceID] || !includedNodes[ed.TargetID] {
			continue
		}
		me := buildMapEdge(ed)
		res.Edges = append(res.Edges, me)
		if me.Status == "critical" || me.Status == "warning" {
			res.Summary.ErrorEdges++
		}
	}

	res.Summary.NodeCount = len(res.Nodes)
	res.Summary.EdgeCount = len(res.Edges)
	res.Categories = sortedKeys(catSet)
	res.Namespaces = sortedKeys(nsSet)
	return res
}

// AuditWorldApplications 从世界快照构建 12 维应用健康巡检列表（不含冗余行内折线数组）
func AuditWorldApplications(w *ApmWorld, clickhouseReady bool) CorootApplicationsResponse {
	res := CorootApplicationsResponse{
		ProjectID:       w.Cluster,
		Cluster:         w.Cluster,
		MetricsReady:    w.MetricsReady,
		ClickhouseReady: clickhouseReady,
		MetricsError:    w.MetricsError,
		Categories:      []string{},
		Namespaces:      []string{},
		Items:           []CorootApplicationItem{},
	}

	outgoingBySrc := make(map[string][]*ApmEdgeSnapshot)
	incomingByDst := make(map[string][]*ApmEdgeSnapshot)
	for _, ed := range w.Edges {
		outgoingBySrc[ed.SourceID] = append(outgoingBySrc[ed.SourceID], ed)
		incomingByDst[ed.TargetID] = append(incomingByDst[ed.TargetID], ed)
	}

	catSet := make(map[string]struct{})
	nsSet := make(map[string]struct{})

	appIDs := make([]string, 0, len(w.Apps))
	for id := range w.Apps {
		appIDs = append(appIDs, id)
	}
	sort.Strings(appIDs)

	for _, id := range appIDs {
		app := w.Apps[id]
		if app.External {
			// 外部域名仅在有真实调用流量时展示于应用列表
			hasTraffic := app.InboundRPS > 0
			if !hasTraffic {
				for _, ed := range w.Edges {
					if ed.TargetID == id && (ed.TotalRPS > 0 || ed.TCPConnectRPS > 0 || ed.TCPFailedRPS > 0) {
						hasTraffic = true
						break
					}
				}
			}
			if !hasTraffic {
				continue
			}
		}

		item := buildApplicationMatrixItem(w, app, incomingByDst[id], outgoingBySrc[id])
		res.Items = append(res.Items, item)
		if item.Category != "" {
			catSet[item.Category] = struct{}{}
		}
		if item.Namespace != "" && item.Namespace != "_" && item.Namespace != "external" {
			nsSet[item.Namespace] = struct{}{}
		}

		res.Summary.Total++
		switch item.Status {
		case "critical":
			res.Summary.Critical++
		case "warning":
			res.Summary.Warning++
		case "ok":
			res.Summary.OK++
		case "info":
			res.Summary.Info++
		default:
			res.Summary.Unknown++
		}
		if item.HasLogErrors {
			res.Summary.LogErrors++
		}
		if item.NeedsIntegration {
			res.Summary.NeedsIntegration++
		}
	}

	// 按故障严重度优先排序，同等级按名称排序
	sort.Slice(res.Items, func(i, j int) bool {
		ri, rj := apmStatusRank[res.Items[i].Status], apmStatusRank[res.Items[j].Status]
		if ri != rj {
			return ri > rj
		}
		if res.Items[i].Namespace != res.Items[j].Namespace {
			return res.Items[i].Namespace < res.Items[j].Namespace
		}
		return res.Items[i].Name < res.Items[j].Name
	})

	res.Categories = sortedKeys(catSet)
	res.Namespaces = sortedKeys(nsSet)
	return res
}

func buildApplicationMatrixItem(w *ApmWorld, app *ApmAppSnapshot, incoming, outgoing []*ApmEdgeSnapshot) CorootApplicationItem {
	cells := CorootAppMetrics{
		Instances:  CorootMetricCell{Value: "—", Status: "unknown"},
		Latency:    CorootMetricCell{Value: "—", Status: "unknown"},
		Errors:     CorootMetricCell{Value: "—", Status: "unknown"},
		Upstreams:  CorootMetricCell{Value: "—", Status: "unknown"},
		Restarts:   CorootMetricCell{Value: "—", Status: "unknown"},
		CPU:        CorootMetricCell{Value: "—", Status: "unknown"},
		Memory:     CorootMetricCell{Value: "—", Status: "unknown"},
		DiskIOLoad: CorootMetricCell{Value: "—", Status: "unknown"},
		DiskUsage:  CorootMetricCell{Value: "—", Status: "unknown"},
		Network:    CorootMetricCell{Value: "—", Status: "unknown"},
		DNS:        CorootMetricCell{Value: "—", Status: "unknown"},
		Logs:       CorootMetricCell{Value: "—", Status: "unknown"},
	}

	overall := "ok"
	if app.External {
		overall = "ok"
	} else if app.DesiredReplicas > 0 {
		cells.Instances.Value = fmt.Sprintf("%d/%d", app.ReadyInstances, app.DesiredReplicas)
		switch {
		case app.ReadyInstances == 0:
			cells.Instances.Status = "critical"
		case app.ReadyInstances < app.DesiredReplicas:
			cells.Instances.Status = "warning"
		default:
			cells.Instances.Status = "ok"
		}
		overall = worseApmStatus(overall, cells.Instances.Status)
	}

	// Errors & Latency (SLO)
	if app.InboundRPS > 0 {
		errPct := (app.InboundErrorRPS / app.InboundRPS) * 100.0
		cells.Errors.Value = fmt.Sprintf("%.1f%%", errPct)
		switch {
		case errPct >= 5.0 && app.InboundRPS >= 0.05:
			cells.Errors.Status = "critical"
		case errPct >= 1.0 && app.InboundRPS >= 0.05:
			cells.Errors.Status = "warning"
		default:
			cells.Errors.Status = "ok"
		}
		overall = worseApmStatus(overall, cells.Errors.Status)
	}
	if app.InboundP95Ms > 0 {
		cells.Latency.Value = formatDurationMsShort(app.InboundP95Ms)
		switch {
		case app.InboundP95Ms >= 2000 && app.InboundRPS >= 0.05:
			cells.Latency.Status = "critical"
		case app.InboundP95Ms >= 800 && app.InboundRPS >= 0.05:
			cells.Latency.Status = "warning"
		default:
			cells.Latency.Status = "ok"
		}
		overall = worseApmStatus(overall, cells.Latency.Status)
	}

	// Upstreams (outgoing dependencies)
	if len(outgoing) > 0 {
		upSt := "ok"
		badCnt := 0
		for _, ed := range outgoing {
			me := buildMapEdge(ed)
			if me.Status == "critical" || me.Status == "warning" {
				badCnt++
				upSt = worseApmStatus(upSt, me.Status)
			}
		}
		if badCnt > 0 {
			cells.Upstreams = CorootMetricCell{Value: fmt.Sprintf("%d/%d 异常", badCnt, len(outgoing)), Status: upSt}
		} else {
			cells.Upstreams = CorootMetricCell{Value: fmt.Sprintf("%d 正常", len(outgoing)), Status: "ok"}
		}
		overall = worseApmStatus(overall, upSt)
	}

	// Aggregates across instances
	var (
		totalRestarts int64
		totalOOM      int64
		sumCPU        float64
		sumCPULim     float64
		maxCPUPct     float64
		maxThrottle   float64
		sumMem        float64
		maxDiskPct    float64
		maxIOPress    float64
		maxNetRTTMs   float64
		nodeHighCPU   bool
	)
	for _, inst := range app.Instances {
		totalRestarts += inst.Restarts
		totalOOM += inst.OOMKills
		sumCPU += inst.CPUUsageCores
		sumCPULim += inst.CPULimitCores
		if inst.CPULimitCores > 0 {
			if pct := (inst.CPUUsageCores / inst.CPULimitCores) * 100.0; pct > maxCPUPct {
				maxCPUPct = pct
			}
		}
		if inst.CPUThrottledSec > maxThrottle {
			maxThrottle = inst.CPUThrottledSec
		}
		sumMem += inst.MemRSSBytes
		if inst.DiskSizeBytes > 0 {
			if pct := (inst.DiskUsedBytes / inst.DiskSizeBytes) * 100.0; pct > maxDiskPct {
				maxDiskPct = pct
			}
		}
		if inst.IOPressureSec > maxIOPress {
			maxIOPress = inst.IOPressureSec
		}
		if inst.NetRTTSeconds*1000.0 > maxNetRTTMs {
			maxNetRTTMs = inst.NetRTTSeconds * 1000.0
		}
		if nd := w.Nodes[inst.NodeName]; nd != nil && nd.CPUUsagePct >= 92.0 {
			nodeHighCPU = true
		}
	}

	if !app.External && len(app.Instances) > 0 {
		switch {
		case totalOOM > 0:
			cells.Restarts = CorootMetricCell{Value: fmt.Sprintf("OOM ×%d", totalOOM), Status: "warning"}
			overall = worseApmStatus(overall, "warning")
		case totalRestarts >= 5:
			cells.Restarts = CorootMetricCell{Value: fmt.Sprintf("%d 次", totalRestarts), Status: "warning"}
			overall = worseApmStatus(overall, "warning")
		case totalRestarts > 0:
			cells.Restarts = CorootMetricCell{Value: fmt.Sprintf("%d 次", totalRestarts), Status: "info"}
		default:
			cells.Restarts = CorootMetricCell{Value: "0", Status: "ok"}
		}

		if sumCPU > 0 || app.HasMetrics {
			cpuSt := "ok"
			val := formatCPUCores(sumCPU)
			if maxCPUPct > 0 {
				val = fmt.Sprintf("%s (%.0f%%)", formatCPUCores(sumCPU), maxCPUPct)
			}
			if maxCPUPct >= 95.0 || maxThrottle >= 0.15 || nodeHighCPU {
				cpuSt = "warning"
				overall = worseApmStatus(overall, "warning")
			}
			cells.CPU = CorootMetricCell{Value: val, Status: cpuSt}
		}

		if sumMem > 0 || app.HasMetrics {
			memSt := "ok"
			val := formatBytesIEC(sumMem)
			peak := app.memoryPeak()
			if peak.pct > 0 {
				val += " (" + peak.label() + ")"
			}
			if peak.pct >= 92.0 {
				memSt = "critical"
				overall = worseApmStatus(overall, "critical")
			} else if peak.pct >= 82.0 {
				memSt = "warning"
				overall = worseApmStatus(overall, "warning")
			}
			cells.Memory = CorootMetricCell{Value: val, Status: memSt}
		}

		if maxDiskPct > 0 {
			dSt := "ok"
			if maxDiskPct >= 90.0 {
				dSt = "critical"
				overall = worseApmStatus(overall, "critical")
			} else if maxDiskPct >= 80.0 {
				dSt = "warning"
				overall = worseApmStatus(overall, "warning")
			}
			cells.DiskUsage = CorootMetricCell{Value: fmt.Sprintf("%.0f%%", maxDiskPct), Status: dSt}
		}
		if maxIOPress > 0 {
			ioSt := "ok"
			if maxIOPress >= 0.2 {
				ioSt = "critical"
				overall = worseApmStatus(overall, "critical")
			} else if maxIOPress >= 0.05 {
				ioSt = "warning"
				overall = worseApmStatus(overall, "warning")
			}
			cells.DiskIOLoad = CorootMetricCell{Value: fmt.Sprintf("%.0fms/s", maxIOPress*1000.0), Status: ioSt}
		}
	}

	var sumTCPFail float64
	for _, ed := range outgoing {
		sumTCPFail += ed.TCPFailedRPS
	}
	if sumTCPFail > 0 || maxNetRTTMs > 0 {
		netSt := "ok"
		val := formatDurationMsShort(maxNetRTTMs)
		if sumTCPFail >= 0.05 {
			netSt = "warning"
			val = fmt.Sprintf("断连 %.2f/s", sumTCPFail)
			overall = worseApmStatus(overall, "warning")
		} else if maxNetRTTMs >= 100.0 {
			netSt = "warning"
			overall = worseApmStatus(overall, "warning")
		}
		cells.Network = CorootMetricCell{Value: val, Status: netSt}
	}

	if app.DNSRequestsRPS > 0 || app.DNSP95Ms > 0 {
		dnsSt := "ok"
		val := fmt.Sprintf("%.1f/s", app.DNSRequestsRPS)
		if app.DNSP95Ms > 0 {
			val = formatDurationMsShort(app.DNSP95Ms)
		}
		if app.DNSErrorRPS >= 0.05 || app.DNSP95Ms >= 250.0 {
			dnsSt = "warning"
			overall = worseApmStatus(overall, "warning")
		}
		cells.DNS = CorootMetricCell{Value: val, Status: dnsSt}
	}

	hasLogErr := app.LogErrorCount > 0
	if hasLogErr {
		logSt := "info"
		if app.LogErrorCount >= 20 {
			logSt = "warning"
		}
		cells.Logs = CorootMetricCell{
			Value:  fmt.Sprintf("%.0f 错误", app.LogErrorCount),
			Status: logSt,
		}
	}

	techReport := "Instances"
	if app.RuntimeKind != "" {
		techReport = "Runtime"
	} else if app.InboundRPS > 0 {
		techReport = "SLO"
	}
	lbls := app.Labels
	if lbls == nil {
		lbls = map[string]string{}
	}
	ips, vips, listenPorts, primaryEP := buildAppEndpointMetadata(app)

	return CorootApplicationItem{
		ID:              app.ID,
		Name:            app.Name,
		Namespace:       app.Namespace,
		Kind:            app.Kind,
		Cluster:         app.Cluster,
		Category:        app.Category,
		Tier:            app.TierHint,
		SourceKind:      resolveAppSourceKind(app.Kind, app.External),
		UpstreamCount:   len(incoming),
		DownstreamCount: len(outgoing),
		Status:          overall,
		External:        app.External,
		TechType: CorootTechType{
			Name:   app.TechName,
			Icon:   app.Icon,
			Report: techReport,
			Status: "ok",
		},
		Labels:           lbls,
		IPs:              ips,
		ServiceVIPs:      vips,
		ListenPorts:      listenPorts,
		PrimaryEndpoint:  primaryEP,
		KubeaRef:         app.KubeaRef,
		Metrics:          cells,
		HasLogErrors:     hasLogErr,
		NeedsIntegration: !w.MetricsReady && !app.External,
	}
}

// FindAppInWorld 在世界快照中按完整 ID 或去集群前缀匹配目标应用
func FindAppInWorld(w *ApmWorld, appID string) *ApmAppSnapshot {
	if w == nil || appID == "" {
		return nil
	}
	if app, ok := w.Apps[appID]; ok {
		return app
	}
	// 兼容集群别名差异：匹配后三段 :<ns>:<Kind>:<name>
	parts := strings.SplitN(appID, ":", 4)
	if len(parts) == 4 {
		suffix := ":" + parts[1] + ":" + parts[2] + ":" + parts[3]
		for id, cand := range w.Apps {
			if strings.HasSuffix(id, suffix) {
				return cand
			}
		}
	}
	return nil
}

// BuildApplicationDetail 构建单应用完整诊断详情（三列微拓扑 + 7 大巡检页签按需时序图）
func BuildApplicationDetail(
	ctx context.Context,
	w *ApmWorld,
	metricsResolver *ApmMetricsResolver,
	appID string,
	from, to time.Time,
	step time.Duration,
	clickhouseReady bool,
) (CorootAppDetailResponse, error) {
	app := FindAppInWorld(w, appID)
	if app == nil {
		return CorootAppDetailResponse{}, fmt.Errorf("未找到目标资源: %s", appID)
	}

	outgoingBySrc := make(map[string][]*ApmEdgeSnapshot)
	for _, ed := range w.Edges {
		outgoingBySrc[ed.SourceID] = append(outgoingBySrc[ed.SourceID], ed)
	}

	// 1. 构建 1-Hop 微拓扑（Clients -> App -> Dependencies，默认排除采集器/控制面噪音并按异常+流量优先排序）
	peerIDs := map[string]bool{app.ID: true}
	var appIncoming, appOutgoing []*ApmEdgeSnapshot
	for _, ed := range w.Edges {
		if ed.SourceID != app.ID && ed.TargetID != app.ID {
			continue
		}
		if app.Category == "application" && isInfraNoiseEdge(w.Apps[ed.SourceID], w.Apps[ed.TargetID], ed) {
			continue
		}
		peerIDs[ed.SourceID] = true
		peerIDs[ed.TargetID] = true
		if ed.TargetID == app.ID {
			appIncoming = append(appIncoming, ed)
		}
		if ed.SourceID == app.ID {
			appOutgoing = append(appOutgoing, ed)
		}
	}

	nodeMap := make(map[string]CorootMapNode, len(peerIDs))
	for pid := range peerIDs {
		if pApp := w.Apps[pid]; pApp != nil {
			nodeMap[pid] = buildMapNode(pApp, outgoingBySrc[pid])
		}
	}
	selfNode := nodeMap[app.ID]

	edgeTrafficScore := func(ed *ApmEdgeSnapshot) float64 {
		rps := ed.TotalRPS
		if rps <= 0 {
			rps = ed.TCPConnectRPS
		}
		return rps + (ed.TxBytesPerSec+ed.RxBytesPerSec)/1024.0 + ed.TCPActiveConn*0.01
	}
	builtEdgeByID := make(map[string]CorootMapEdge, len(appIncoming)+len(appOutgoing))
	for _, ed := range appIncoming {
		builtEdgeByID[ed.ID] = buildMapEdge(ed)
	}
	for _, ed := range appOutgoing {
		builtEdgeByID[ed.ID] = buildMapEdge(ed)
	}
	edgePriority := func(ed *ApmEdgeSnapshot) (int, float64) {
		me := builtEdgeByID[ed.ID]
		peerID := ed.TargetID
		if ed.TargetID == app.ID {
			peerID = ed.SourceID
		}
		st := worseApmStatus(me.Status, nodeMap[peerID].Status)
		return apmStatusRank[st], edgeTrafficScore(ed)
	}
	sortEdgeSlice := func(list []*ApmEdgeSnapshot) {
		sort.Slice(list, func(i, j int) bool {
			ri, ti := edgePriority(list[i])
			rj, tj := edgePriority(list[j])
			if ri != rj {
				return ri > rj
			}
			if ti != tj {
				return ti > tj
			}
			return list[i].ID < list[j].ID
		})
	}
	sortEdgeSlice(appIncoming)
	sortEdgeSlice(appOutgoing)

	combinedEdges := make([]*ApmEdgeSnapshot, 0, len(appIncoming)+len(appOutgoing))
	combinedEdges = append(combinedEdges, appIncoming...)
	combinedEdges = append(combinedEdges, appOutgoing...)
	sortEdgeSlice(combinedEdges)

	subEdges := make([]CorootMapEdge, 0, len(combinedEdges))
	peerRank := make(map[string]int, len(peerIDs))
	peerTraffic := make(map[string]float64, len(peerIDs))
	for _, ed := range combinedEdges {
		me := builtEdgeByID[ed.ID]
		subEdges = append(subEdges, me)
		peerID := ed.TargetID
		if ed.TargetID == app.ID {
			peerID = ed.SourceID
		}
		rk, tr := edgePriority(ed)
		if rk > peerRank[peerID] {
			peerRank[peerID] = rk
		}
		peerTraffic[peerID] += tr
	}
	subNodes := make([]CorootMapNode, 0, len(nodeMap))
	for _, nd := range nodeMap {
		subNodes = append(subNodes, nd)
	}
	sort.Slice(subNodes, func(i, j int) bool {
		if subNodes[i].ID == app.ID {
			return true
		}
		if subNodes[j].ID == app.ID {
			return false
		}
		ri, rj := peerRank[subNodes[i].ID], peerRank[subNodes[j].ID]
		if ri != rj {
			return ri > rj
		}
		ti, tj := peerTraffic[subNodes[i].ID], peerTraffic[subNodes[j].ID]
		if ti != tj {
			return ti > tj
		}
		return subNodes[i].ID < subNodes[j].ID
	})

	// 2. 构建实例健康矩阵
	instances := make([]CorootAppInstance, 0, len(app.Instances))
	for _, inst := range app.Instances {
		instSt := "ok"
		if !inst.Ready {
			instSt = "critical"
		} else if inst.OOMKills > 0 || inst.WaitingReason != "" || inst.memoryPeak().pct >= 85 {
			instSt = "warning"
		}
		instances = append(instances, CorootAppInstance{
			ID:            inst.ID,
			Name:          inst.Name,
			PodName:       inst.PodName,
			NodeName:      inst.NodeName,
			PodIP:         inst.PodIP,
			Phase:         inst.Phase,
			Ready:         inst.Ready,
			Status:        instSt,
			Restarts:      inst.Restarts,
			OOMKills:      inst.OOMKills,
			CPUUsageCores: round3(inst.CPUUsageCores),
			CPULimitCores: round3(inst.CPULimitCores),
			MemRSSBytes:   math.Round(inst.MemRSSBytes),
			MemLimitBytes: math.Round(inst.MemLimitBytes),
			Labels: map[string]string{
				"node":   inst.NodeName,
				"pod_ip": inst.PodIP,
				"phase":  inst.Phase,
			},
			KubeaRef: inst.KubeaRef,
		})
	}

	// 3. 按需并发查询当前应用的区间时序曲线（SLO / CPU / Memory / Network / Runtime）
	charts := queryAppDetailRangeCharts(ctx, w.Cluster, app, metricsResolver, from, to, step)

	// 4. 生成 7 大诊断巡检报告（SLO / Instances / CPU / Memory / Storage / Network / Runtime）
	reports := buildSevenDiagnosticReports(w, app, instances, appIncoming, appOutgoing, charts)

	return CorootAppDetailResponse{
		ProjectID:       w.Cluster,
		Cluster:         w.Cluster,
		MetricsReady:    w.MetricsReady,
		ClickhouseReady: clickhouseReady,
		MetricsError:    w.MetricsError,
		Application:     selfNode,
		Instances:       instances,
		Nodes:           subNodes,
		Edges:           subEdges,
		Reports:         reports,
	}, nil
}

type appDetailRangeCharts struct {
	rpsChart      *CorootChart
	latencyChart  *CorootChart
	cpuChart      *CorootChart
	throttleChart *CorootChart
	memChart      *CorootChart
	netBytesChart *CorootChart
	jvmHeapChart  *CorootChart
	jvmGCChart    *CorootChart
	goAllocChart  *CorootChart
}

func buildContainerRegexForApp(app *ApmAppSnapshot) (cidRegex, podRegex string) {
	if app == nil || app.External {
		return "", ""
	}
	if app.Kind == "HostService" {
		esc := regexp.QuoteMeta(app.Name)
		return fmt.Sprintf(`.*/%s\.service`, esc), ""
	}
	if app.Kind == "DockerContainer" {
		esc := regexp.QuoteMeta(app.Name)
		return fmt.Sprintf(`.*%s.*`, esc), ""
	}
	if len(app.Instances) > 0 {
		pods := make([]string, 0, len(app.Instances))
		for _, inst := range app.Instances {
			if inst.PodName != "" {
				pods = append(pods, regexp.QuoteMeta(inst.PodName))
			}
		}
		if len(pods) > 0 {
			joined := strings.Join(pods, "|")
			return fmt.Sprintf(`/k8s/%s/(%s)/.*`, regexp.QuoteMeta(app.Namespace), joined), joined
		}
	}
	escNS := regexp.QuoteMeta(app.Namespace)
	escName := regexp.QuoteMeta(app.Name)
	return fmt.Sprintf(`/k8s/%s/%s(-[a-z0-9]+)*(/.*)?`, escNS, escName), fmt.Sprintf(`%s(-[a-z0-9]+)*`, escName)
}

func queryAppDetailRangeCharts(
	ctx context.Context,
	cluster string,
	app *ApmAppSnapshot,
	mr *ApmMetricsResolver,
	from, to time.Time,
	step time.Duration,
) appDetailRangeCharts {
	var out appDetailRangeCharts
	if mr == nil || app == nil || app.External {
		return out
	}
	cidRe, podRe := buildContainerRegexForApp(app)
	if cidRe == "" {
		return out
	}
	r := promRangeLiteral(from, to)

	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	g, gctx := errgroup.WithContext(qCtx)
	g.SetLimit(apmPromBatchConcurrency)

	g.Go(func() error {
		q := fmt.Sprintf(`sum by (status) (rate(container_http_inbound_requests_total{container_id=~"%s"}[%s]))`, cidRe, r)
		if sers, err := mr.QueryRange(gctx, cluster, q, from, to, step); err == nil && len(sers) > 0 {
			out.rpsChart = promSeriesToCorootChart("入向请求速率 (RPS)", true, sers, func(m map[string]string) string {
				if st := m["status"]; st != "" {
					return "status=" + st
				}
				return "requests/s"
			}, 1.0)
		}
		return nil
	})
	g.Go(func() error {
		q := fmt.Sprintf(`histogram_quantile(0.95, sum by (le) (rate(container_http_inbound_requests_duration_seconds_total_bucket{container_id=~"%s"}[%s])))`, cidRe, r)
		if sers, err := mr.QueryRange(gctx, cluster, q, from, to, step); err == nil && len(sers) > 0 {
			out.latencyChart = promSeriesToCorootChart("入向 P95 响应耗时 (ms)", false, sers, func(_ map[string]string) string {
				return "P95 (ms)"
			}, 1000.0)
		}
		return nil
	})
	g.Go(func() error {
		q := fmt.Sprintf(`sum by (container_id) (rate(container_resources_cpu_usage_seconds_total{container_id=~"%s"}[%s]))`, cidRe, r)
		sers, err := mr.QueryRange(gctx, cluster, q, from, to, step)
		if (err != nil || len(sers) == 0) && podRe != "" && app.Namespace != "_" {
			qFallback := fmt.Sprintf(`sum by (pod) (rate(container_cpu_usage_seconds_total{namespace="%s",pod=~"%s",container!="",container!="POD"}[%s]))`, app.Namespace, podRe, r)
			sers, _ = mr.QueryRange(gctx, cluster, qFallback, from, to, step)
		}
		if len(sers) > 0 {
			out.cpuChart = promSeriesToCorootChart("实例 CPU 使用量 (Cores)", false, sers, shortInstanceLabel, 1.0)
		}
		return nil
	})
	g.Go(func() error {
		q := fmt.Sprintf(`sum by (container_id) (rate(container_resources_cpu_throttled_seconds_total{container_id=~"%s"}[%s]))`, cidRe, r)
		if sers, err := mr.QueryRange(gctx, cluster, q, from, to, step); err == nil && len(sers) > 0 {
			out.throttleChart = promSeriesToCorootChart("CFS CPU 限流等待时间 (s/s)", false, sers, shortInstanceLabel, 1.0)
		}
		return nil
	})
	g.Go(func() error {
		q := fmt.Sprintf(`sum by (container_id) (container_resources_memory_rss_bytes{container_id=~"%s"})`, cidRe)
		sers, err := mr.QueryRange(gctx, cluster, q, from, to, step)
		if (err != nil || len(sers) == 0) && podRe != "" && app.Namespace != "_" {
			qFallback := fmt.Sprintf(`sum by (pod) (container_memory_working_set_bytes{namespace="%s",pod=~"%s",container!="",container!="POD"})`, app.Namespace, podRe)
			sers, _ = mr.QueryRange(gctx, cluster, qFallback, from, to, step)
		}
		if len(sers) > 0 {
			out.memChart = promSeriesToCorootChart("实例常驻内存 RSS (MiB)", false, sers, shortInstanceLabel, 1.0/(1024.0*1024.0))
		}
		return nil
	})
	g.Go(func() error {
		q := fmt.Sprintf(
			`label_replace(sum(rate(container_net_tcp_bytes_sent_total{container_id=~"%s"}[%s])), "dir", "TX 发送", "", "") or label_replace(sum(rate(container_net_tcp_bytes_received_total{container_id=~"%s"}[%s])), "dir", "RX 接收", "", "")`,
			cidRe, r, cidRe, r,
		)
		if sers, err := mr.QueryRange(gctx, cluster, q, from, to, step); err == nil && len(sers) > 0 {
			out.netBytesChart = promSeriesToCorootChart("TCP 网络吞吐 (KiB/s)", false, sers, func(m map[string]string) string {
				if d := m["dir"]; d != "" {
					return d
				}
				return "吞吐"
			}, 1.0/1024.0)
		}
		return nil
	})

	if app.RuntimeKind == "jvm" {
		g.Go(func() error {
			q := fmt.Sprintf(`sum by (container_id) (container_jvm_heap_used_bytes{container_id=~"%s"})`, cidRe)
			if sers, err := mr.QueryRange(gctx, cluster, q, from, to, step); err == nil && len(sers) > 0 {
				out.jvmHeapChart = promSeriesToCorootChart("JVM 堆内存使用量 (MiB)", false, sers, shortInstanceLabel, 1.0/(1024.0*1024.0))
			}
			return nil
		})
		g.Go(func() error {
			q := fmt.Sprintf(`sum by (gc) (rate(container_jvm_gc_time_seconds{container_id=~"%s"}[%s]))`, cidRe, r)
			if sers, err := mr.QueryRange(gctx, cluster, q, from, to, step); err == nil && len(sers) > 0 {
				out.jvmGCChart = promSeriesToCorootChart("JVM GC 耗时速率 (ms/s)", false, sers, func(m map[string]string) string {
					if g := m["gc"]; g != "" {
						return g
					}
					return "GC"
				}, 1000.0)
			}
			return nil
		})
	} else if app.RuntimeKind == "go" {
		g.Go(func() error {
			q := fmt.Sprintf(`sum by (container_id) (rate(container_go_alloc_bytes_total{container_id=~"%s"}[%s]))`, cidRe, r)
			if sers, err := mr.QueryRange(gctx, cluster, q, from, to, step); err == nil && len(sers) > 0 {
				out.goAllocChart = promSeriesToCorootChart("Go 堆分配速率 (MiB/s)", false, sers, shortInstanceLabel, 1.0/(1024.0*1024.0))
			}
			return nil
		})
	}

	_ = g.Wait()
	return out
}

func shortInstanceLabel(m map[string]string) string {
	if p := strings.TrimSpace(m["pod"]); p != "" {
		return p
	}
	cid := strings.TrimSpace(m["container_id"])
	parts := strings.Split(cid, "/")
	if len(parts) >= 4 && parts[1] == "k8s" {
		return parts[3]
	}
	if len(parts) > 0 && parts[len(parts)-1] != "" {
		return strings.TrimSuffix(parts[len(parts)-1], ".service")
	}
	return "instance"
}

func promSeriesToCorootChart(
	title string,
	stacked bool,
	raw []PromMatrixSeries,
	labelFn func(map[string]string) string,
	scale float64,
) *CorootChart {
	tsSet := make(map[int64]struct{})
	for _, s := range raw {
		for _, pt := range s.Values {
			tsSet[pt.TimestampMs] = struct{}{}
		}
	}
	if len(tsSet) == 0 {
		return nil
	}
	timestamps := make([]int64, 0, len(tsSet))
	for ts := range tsSet {
		timestamps = append(timestamps, ts)
	}
	sort.Slice(timestamps, func(i, j int) bool { return timestamps[i] < timestamps[j] })
	tsIdx := make(map[int64]int, len(timestamps))
	for i, ts := range timestamps {
		tsIdx[ts] = i
	}

	series := make([]CorootChartSeries, 0, len(raw))
	for _, s := range raw {
		if len(series) >= 12 {
			break
		}
		name := labelFn(s.Metric)
		data := make([]*float64, len(timestamps))
		for _, pt := range s.Values {
			if idx, ok := tsIdx[pt.TimestampMs]; ok {
				v := round2(pt.Value * scale)
				data[idx] = &v
			}
		}
		series = append(series, CorootChartSeries{
			Name:  name,
			Title: name,
			Fill:  stacked,
			Data:  data,
		})
	}
	return &CorootChart{
		Title:        title,
		Stacked:      stacked,
		TimestampsMs: timestamps,
		Series:       series,
	}
}

func buildSevenDiagnosticReports(
	w *ApmWorld,
	app *ApmAppSnapshot,
	instances []CorootAppInstance,
	incoming []*ApmEdgeSnapshot,
	outgoing []*ApmEdgeSnapshot,
	charts appDetailRangeCharts,
) []CorootAppReport {
	reports := make([]CorootAppReport, 0, 7)

	// 1. SLO Report
	sloStatus := "unknown"
	sloChecks := []CorootAuditCheck{}
	sloWidgets := []CorootReportWidget{}
	if app.InboundRPS > 0 || charts.rpsChart != nil {
		errPct := 0.0
		if app.InboundRPS > 0 {
			errPct = (app.InboundErrorRPS / app.InboundRPS) * 100.0
		}
		availSt := "ok"
		if errPct >= 5.0 && app.InboundRPS >= 0.05 {
			availSt = "critical"
		} else if errPct >= 1.0 && app.InboundRPS >= 0.05 {
			availSt = "warning"
		}
		latSt := "ok"
		if app.InboundP95Ms >= 2000 && app.InboundRPS >= 0.05 {
			latSt = "critical"
		} else if app.InboundP95Ms >= 800 && app.InboundRPS >= 0.05 {
			latSt = "warning"
		}
		sloStatus = worseApmStatus(availSt, latSt)
		sloChecks = []CorootAuditCheck{
			{
				ID:        "slo_availability",
				Title:     "请求可用性 (Availability)",
				Status:    availSt,
				Message:   fmt.Sprintf("当前吞吐 %.2f rps，错误率 %.2f%%", app.InboundRPS, errPct),
				Threshold: 99.0,
				Unit:      "%",
			},
			{
				ID:        "slo_latency",
				Title:     "请求响应延迟 (Latency P95)",
				Status:    latSt,
				Message:   fmt.Sprintf("当前 P95 响应耗时 %s", formatDurationMsShort(app.InboundP95Ms)),
				Threshold: 800,
				Unit:      "ms",
			},
		}
		if charts.rpsChart != nil {
			sloWidgets = append(sloWidgets, CorootReportWidget{Kind: "chart", Title: charts.rpsChart.Title, Chart: charts.rpsChart})
		}
		if charts.latencyChart != nil {
			sloWidgets = append(sloWidgets, CorootReportWidget{Kind: "chart", Title: charts.latencyChart.Title, Chart: charts.latencyChart})
		}
	} else {
		sloChecks = []CorootAuditCheck{
			{
				ID:      "slo_idle",
				Title:   "SLO 流量观测",
				Status:  "unknown",
				Message: "当前时间窗口内未检测到入向 L7 请求流量",
			},
		}
	}
	if len(app.LogSamples) > 0 {
		sloWidgets = append(sloWidgets, CorootReportWidget{
			Kind:        "log_patterns",
			Title:       "关联错误日志采样",
			LogPatterns: app.LogSamples,
		})
	}
	reports = append(reports, CorootAppReport{Name: "SLO", Status: sloStatus, Checks: sloChecks, Widgets: sloWidgets})

	// 2. Instances Report
	instStatus := "ok"
	if app.DesiredReplicas > 0 {
		if app.ReadyInstances == 0 {
			instStatus = "critical"
		} else if app.ReadyInstances < app.DesiredReplicas {
			instStatus = "warning"
		}
	}
	var sumRestarts, sumOOM int64
	instRows := make([]CorootTableRow, 0, len(instances))
	for _, ins := range instances {
		sumRestarts += ins.Restarts
		sumOOM += ins.OOMKills
		cpuText := formatCPUCores(ins.CPUUsageCores)
		if ins.CPULimitCores > 0 {
			cpuText = fmt.Sprintf("%s / %s", formatCPUCores(ins.CPUUsageCores), formatCPUCores(ins.CPULimitCores))
		}
		memText := formatBytesIEC(ins.MemRSSBytes)
		if ins.MemLimitBytes > 0 {
			memText = fmt.Sprintf("%s / %s", formatBytesIEC(ins.MemRSSBytes), formatBytesIEC(ins.MemLimitBytes))
		}
		instRows = append(instRows, CorootTableRow{
			ID: ins.ID,
			Cells: []CorootTableCell{
				{Text: ins.Name, Status: ins.Status},
				{Text: emptyDash(ins.Phase)},
				{Text: emptyDash(ins.NodeName)},
				{Text: emptyDash(ins.PodIP)},
				{Text: fmt.Sprintf("%d (OOM:%d)", ins.Restarts, ins.OOMKills)},
				{Text: cpuText},
				{Text: memText},
			},
		})
	}
	restartCheckSt := "ok"
	if sumOOM > 0 || sumRestarts >= 5 {
		restartCheckSt = "warning"
		instStatus = worseApmStatus(instStatus, "warning")
	}
	instChecks := []CorootAuditCheck{
		{
			ID:      "instances_availability",
			Title:   "副本就绪率",
			Status:  instStatus,
			Message: fmt.Sprintf("就绪副本 %d / 期望副本 %d", app.ReadyInstances, app.DesiredReplicas),
		},
		{
			ID:      "instances_restarts",
			Title:   "容器重启与 OOM",
			Status:  restartCheckSt,
			Message: fmt.Sprintf("累计重启 %d 次，OOMKilled %d 次", sumRestarts, sumOOM),
		},
	}
	instWidgets := []CorootReportWidget{
		{
			Kind:  "table",
			Title: "实例运行矩阵",
			Table: &CorootTableWidget{
				Header: []string{"实例", "阶段", "宿主机节点", "实例 IP", "重启 / OOM", "CPU (用量/上限)", "内存 (RSS/上限)"},
				Rows:   instRows,
			},
		},
	}
	reports = append(reports, CorootAppReport{Name: "Instances", Status: instStatus, Checks: instChecks, Widgets: instWidgets})

	// 3. CPU Report
	cpuSt := "ok"
	var maxCPULimPct, maxThrottle float64
	for _, ins := range app.Instances {
		if ins.CPULimitCores > 0 {
			if pct := (ins.CPUUsageCores / ins.CPULimitCores) * 100.0; pct > maxCPULimPct {
				maxCPULimPct = pct
			}
		}
		if ins.CPUThrottledSec > maxThrottle {
			maxThrottle = ins.CPUThrottledSec
		}
	}
	if maxCPULimPct >= 90.0 || maxThrottle >= 0.15 {
		cpuSt = "warning"
	}
	cpuWidgets := make([]CorootReportWidget, 0, 2)
	if charts.cpuChart != nil {
		cpuWidgets = append(cpuWidgets, CorootReportWidget{Kind: "chart", Title: charts.cpuChart.Title, Chart: charts.cpuChart})
	}
	if charts.throttleChart != nil {
		cpuWidgets = append(cpuWidgets, CorootReportWidget{Kind: "chart", Title: charts.throttleChart.Title, Chart: charts.throttleChart})
	}
	reports = append(reports, CorootAppReport{
		Name:   "CPU",
		Status: cpuSt,
		Checks: []CorootAuditCheck{
			{
				ID:      "container_cpu_usage",
				Title:   "容器 CPU 配额水位",
				Status:  cpuSt,
				Message: fmt.Sprintf("最高实例配额使用率 %.1f%%，CFS 限流等待 %.3fs/s", maxCPULimPct, maxThrottle),
			},
		},
		Widgets: cpuWidgets,
	})

	// 4. Memory Report
	memSt := "ok"
	peak := app.memoryPeak()
	memSummary := "无可用内存水位"
	if peak.pct > 0 {
		memSummary = "最高内存水位 " + peak.label()
	}
	if peak.pct >= 92.0 {
		memSt = "critical"
	} else if peak.pct >= 82.0 || sumOOM > 0 {
		memSt = "warning"
	}
	memWidgets := make([]CorootReportWidget, 0, 1)
	if charts.memChart != nil {
		memWidgets = append(memWidgets, CorootReportWidget{Kind: "chart", Title: charts.memChart.Title, Chart: charts.memChart})
	}
	reports = append(reports, CorootAppReport{
		Name:   "Memory",
		Status: memSt,
		Checks: []CorootAuditCheck{
			{
				ID:      "memory_rss_limit",
				Title:   "容器内存水位与 OOM 风险",
				Status:  memSt,
				Message: fmt.Sprintf("%s，累计 OOMKilled %d 次", memSummary, sumOOM),
			},
		},
		Widgets: memWidgets,
	})

	// 5. Storage Report
	storageSt := "ok"
	storageRows := []CorootTableRow{}
	for _, ins := range app.Instances {
		if ins.DiskSizeBytes > 0 || ins.IOPressureSec > 0 {
			pct := 0.0
			if ins.DiskSizeBytes > 0 {
				pct = (ins.DiskUsedBytes / ins.DiskSizeBytes) * 100.0
			}
			rowSt := "ok"
			if pct >= 90.0 || ins.IOPressureSec >= 0.2 {
				rowSt = "critical"
				storageSt = worseApmStatus(storageSt, "critical")
			} else if pct >= 80.0 || ins.IOPressureSec >= 0.05 {
				rowSt = "warning"
				storageSt = worseApmStatus(storageSt, "warning")
			}
			storageRows = append(storageRows, CorootTableRow{
				ID: ins.ID,
				Cells: []CorootTableCell{
					{Text: ins.Name, Status: rowSt},
					{Text: fmt.Sprintf("%s / %s (%.1f%%)", formatBytesIEC(ins.DiskUsedBytes), formatBytesIEC(ins.DiskSizeBytes), pct)},
					{Text: fmt.Sprintf("%.1f ms/s", ins.IOPressureSec*1000.0)},
				},
			})
		}
	}
	storageWidgets := []CorootReportWidget{}
	if len(storageRows) > 0 {
		storageWidgets = append(storageWidgets, CorootReportWidget{
			Kind:  "table",
			Title: "挂载卷容量与磁盘 I/O 压力",
			Table: &CorootTableWidget{
				Header: []string{"实例", "容量占用", "I/O PSI 等待"},
				Rows:   storageRows,
			},
		})
	}
	reports = append(reports, CorootAppReport{
		Name:   "Storage",
		Status: storageSt,
		Checks: []CorootAuditCheck{
			{
				ID:      "storage_space_io",
				Title:   "存储空间与磁盘 I/O 饱和度",
				Status:  storageSt,
				Message: fmt.Sprintf("已检测 %d 个挂载卷实例的磁盘水位与 PSI 阻塞", len(storageRows)),
			},
		},
		Widgets: storageWidgets,
	})

	// 6. Network & DNS Report
	netSt := "ok"
	peerRows := make([]CorootTableRow, 0, len(incoming)+len(outgoing))
	for _, ed := range incoming {
		me := buildMapEdge(ed)
		netSt = worseApmStatus(netSt, me.Status)
		peerName := ed.SourceID
		if src := w.Apps[ed.SourceID]; src != nil {
			peerName = src.Name
		}
		peerRows = append(peerRows, CorootTableRow{
			ID: "in:" + ed.ID,
			Cells: []CorootTableCell{
				{Text: "入向 ← " + peerName, Status: me.Status, AppID: ed.SourceID},
				{Text: strings.ToUpper(strings.Join(me.Protocols, ", "))},
				{Text: emptyDash(me.StatsLabel)},
				{Text: fmt.Sprintf("↑%s/s ↓%s/s", formatBytesIEC(ed.TxBytesPerSec), formatBytesIEC(ed.RxBytesPerSec))},
			},
		})
	}
	for _, ed := range outgoing {
		me := buildMapEdge(ed)
		netSt = worseApmStatus(netSt, me.Status)
		peerName := ed.TargetID
		if dst := w.Apps[ed.TargetID]; dst != nil {
			peerName = dst.Name
		}
		peerRows = append(peerRows, CorootTableRow{
			ID: "out:" + ed.ID,
			Cells: []CorootTableCell{
				{Text: "出向 → " + peerName, Status: me.Status, AppID: ed.TargetID},
				{Text: strings.ToUpper(strings.Join(me.Protocols, ", "))},
				{Text: emptyDash(me.StatsLabel)},
				{Text: fmt.Sprintf("↑%s/s ↓%s/s", formatBytesIEC(ed.TxBytesPerSec), formatBytesIEC(ed.RxBytesPerSec))},
			},
		})
	}
	if app.DNSErrorRPS >= 0.05 || app.DNSP95Ms >= 250.0 {
		netSt = worseApmStatus(netSt, "warning")
	}
	netWidgets := []CorootReportWidget{}
	if charts.netBytesChart != nil {
		netWidgets = append(netWidgets, CorootReportWidget{Kind: "chart", Title: charts.netBytesChart.Title, Chart: charts.netBytesChart})
	}
	if len(peerRows) > 0 {
		netWidgets = append(netWidgets, CorootReportWidget{
			Kind:  "table",
			Title: "上下游连接质量与吞吐明细",
			Table: &CorootTableWidget{
				Header: []string{"通信方向与对端", "协议", "速率 / 延迟 / 错误率", "TCP 字节吞吐"},
				Rows:   peerRows,
			},
		})
	}
	reports = append(reports, CorootAppReport{
		Name:   "Network & DNS",
		Status: netSt,
		Checks: []CorootAuditCheck{
			{
				ID:      "network_connectivity",
				Title:   "TCP 建连、RTT 与重传健康度",
				Status:  netSt,
				Message: fmt.Sprintf("活跃上下游连接边 %d 条", len(peerRows)),
			},
			{
				ID:      "dns_latency",
				Title:   "DNS 解析成功率与延迟",
				Status:  func() string { if app.DNSErrorRPS >= 0.05 || app.DNSP95Ms >= 250 { return "warning" }; return "ok" }(),
				Message: fmt.Sprintf("DNS 请求 %.2f/s，错误 %.2f/s，P95 耗时 %s", app.DNSRequestsRPS, app.DNSErrorRPS, formatDurationMsShort(app.DNSP95Ms)),
			},
		},
		Widgets: netWidgets,
	})

	// 7. Runtime Report (JVM / Go / .NET)
	rtStatus := "unknown"
	rtChecks := []CorootAuditCheck{}
	rtWidgets := []CorootReportWidget{}
	switch app.RuntimeKind {
	case "jvm":
		rtStatus = "ok"
		var maxHeapPct, maxGC float64
		for _, ins := range app.Instances {
			if ins.JVMHeapMax > 0 {
				if pct := (ins.JVMHeapUsed / ins.JVMHeapMax) * 100.0; pct > maxHeapPct {
					maxHeapPct = pct
				}
			}
			if ins.JVMGCTimeSec > maxGC {
				maxGC = ins.JVMGCTimeSec
			}
		}
		if maxHeapPct >= 90.0 || maxGC >= 0.15 {
			rtStatus = "warning"
		}
		rtChecks = []CorootAuditCheck{
			{
				ID:      "jvm_heap_gc",
				Title:   "JVM 堆内存与 GC 停顿",
				Status:  rtStatus,
				Message: fmt.Sprintf("Java %s · 最大堆使用率 %.1f%% · GC 耗时 %.1f ms/s", emptyDash(app.RuntimeVersion), maxHeapPct, maxGC*1000.0),
			},
		}
		if charts.jvmHeapChart != nil {
			rtWidgets = append(rtWidgets, CorootReportWidget{Kind: "chart", Title: charts.jvmHeapChart.Title, Chart: charts.jvmHeapChart})
		}
		if charts.jvmGCChart != nil {
			rtWidgets = append(rtWidgets, CorootReportWidget{Kind: "chart", Title: charts.jvmGCChart.Title, Chart: charts.jvmGCChart})
		}
	case "go":
		rtStatus = "ok"
		var sumAlloc float64
		for _, ins := range app.Instances {
			sumAlloc += ins.GoAllocBytesSec
		}
		rtChecks = []CorootAuditCheck{
			{
				ID:      "go_runtime_alloc",
				Title:   "Go Runtime 堆分配速率",
				Status:  "ok",
				Message: fmt.Sprintf("当前总堆分配速率 %s/s", formatBytesIEC(sumAlloc)),
			},
		}
		if charts.goAllocChart != nil {
			rtWidgets = append(rtWidgets, CorootReportWidget{Kind: "chart", Title: charts.goAllocChart.Title, Chart: charts.goAllocChart})
		}
	default:
		rtChecks = []CorootAuditCheck{
			{
				ID:      "runtime_probe",
				Title:   "语言运行时指标",
				Status:  "unknown",
				Message: "未探测到 JVM / Go / .NET 专用运行时指标（可通过 Profiling 页签查看 eBPF 原生火焰图）",
			},
		}
	}
	reports = append(reports, CorootAppReport{Name: "Runtime", Status: rtStatus, Checks: rtChecks, Widgets: rtWidgets})

	return reports
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
