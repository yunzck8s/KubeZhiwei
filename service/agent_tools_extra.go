package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
)

// ===== 诊断工具第二批：告警、资源用量、拓扑、SLO、OOM dump =====
// 与 agent_tools.go 同一套约定：错误文本化、结果有预算。

// registerDiagnosticTools 注册告警/拓扑/SLO 等诊断工具
func (s *AgentService) registerDiagnosticTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "list_active_alerts",
		Description: "列出当前全部 firing 告警（含标签、首见时间）。诊断入口：用户描述模糊时先看现在有什么告警。",
	}, s.toolListActiveAlerts)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_alert_context",
		Description: "聚合单条告警的诊断上下文：告警详情 + 关联命名空间事件 + 关联 Pod 状态 + 近 1 小时错误日志计数。" +
			"一次调用给足上下文，优先于逐个单查。按 fingerprint 或 alertname 定位告警。",
	}, s.toolGetAlertContext)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "get_pod_metrics",
		Description: "查询命名空间内全部 Pod 的实时 CPU/内存用量（metrics-server）。配合 OOM/资源瓶颈诊断。",
	}, s.toolGetPodMetrics)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "get_node_metrics",
		Description: "查询集群全部节点的实时 CPU/内存用量与容量百分比。节点级资源耗尽诊断。",
	}, s.toolGetNodeMetrics)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_pod_detail",
		Description: "查询单个 Pod 的关键状态：phase、重启次数、容器状态/上次退出原因、资源 requests/limits、所在节点。" +
			"返回已裁剪（非完整 YAML）。",
	}, s.toolGetPodDetail)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_workload_topology",
		Description: "还原「服务→控制器→Pod」链路：给定 helm release 列出其控制器及各控制器的 Pod；" +
			"或给定 kind+name 直接列出某工作负载的 Pod。服务定位的第一步。",
	}, s.toolGetWorkloadTopology)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_slo_status",
		Description: "聚合某域名的接口 SLA 状态：可用率/5xx与全口径错误率/状态码拆分/P95 等总览 + Top 5xx/慢/错误接口 + 已去噪接口 SLO 列表与 SLA v2 策略。" +
			"注意 overview.err_5xx_rate 为服务端 5xx 错误率，overview.error_rate 与 interface_slos[].error_rate 为全口径非 2xx/3xx（含 404/499）。",
	}, s.toolGetSloStatus)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "list_oom_dumps",
		Description: "列出 OOM heap dump 记录（items 含 pod/容器/触发方式/文件大小/object_name；出于安全脱敏不返回下载链接，需引导到控制台「诊断」页下载）。total 为已授权范围记录数，未获全量时为 null；时间范围不随巡检窗口自动过滤。",
	}, s.toolListOOMDumps)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "list_crds",
		Description: "列出集群中已注册的自定义资源定义（CRD）及其生态分组和实例数（如 VictoriaMetrics/Cilium/Istio/Cert-Manager）。",
	}, s.toolListCRDs)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "get_custom_resource",
		Description: "只读查询自定义资源（CR）实例详情或实例列表（含 clean YAML、status、conditions 与 printer columns）。",
	}, s.toolGetCustomResource)
}

// ----- 输入参数 -----

type agentListActiveAlertsInput struct {
	Cluster string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
}

type agentAlertContextInput struct {
	Cluster     string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Fingerprint string `json:"fingerprint,omitempty" jsonschema:"告警 fingerprint（list_active_alerts 返回）；与 alertname 二选一"`
	AlertName   string `json:"alertname,omitempty" jsonschema:"告警名（labels.alertname）；与 fingerprint 二选一"`
}

type agentGetPodMetricsInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace string `json:"namespace" jsonschema:"命名空间，必填"`
}

type agentGetNodeMetricsInput struct {
	Cluster string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群，单集群查询请直接留空勿填 default）"`
}

type agentGetPodDetailInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace string `json:"namespace" jsonschema:"命名空间，必填"`
	Pod       string `json:"pod" jsonschema:"Pod 名，必填"`
}

type agentGetWorkloadTopologyInput struct {
	Cluster     string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace   string `json:"namespace" jsonschema:"命名空间，必填"`
	ReleaseName string `json:"release_name,omitempty" jsonschema:"helm release 名；与 kind+name 二选一"`
	Kind        string `json:"kind,omitempty" jsonschema:"工作负载类型（Deployment/StatefulSet/DaemonSet），配合 name 使用"`
	Name        string `json:"name,omitempty" jsonschema:"工作负载名，配合 kind 使用"`
}

type agentGetSloStatusInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（仅默认集群或超管可用）"`
	Domain    string `json:"domain" jsonschema:"域名，必填（如 api.example.com）"`
	TimeRange string `json:"time_range,omitempty" jsonschema:"时间窗口：1h/6h/24h/7d/30d；默认 24h"`
}

type agentListOOMDumpsInput struct {
	Cluster     string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace   string `json:"namespace,omitempty" jsonschema:"命名空间过滤；为空查全部"`
	ServiceName string `json:"service_name,omitempty" jsonschema:"服务名过滤"`
}

type agentListCRDsInput struct {
	Cluster           string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace         string `json:"namespace,omitempty" jsonschema:"按命名空间统计实例数；为空统计全集群"`
	Group             string `json:"group,omitempty" jsonschema:"按 API Group 关键词过滤（如 victoriametrics.com / cilium.io）"`
	OnlyWithInstances bool   `json:"only_with_instances,omitempty" jsonschema:"仅返回存在至少 1 个实例的 CRD"`
}

type agentGetCustomResourceInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	CRD       string `json:"crd" jsonschema:"CRD 全名（如 vmrules.operator.victoriametrics.com），必填"`
	Namespace string `json:"namespace,omitempty" jsonschema:"命名空间（Cluster-scoped 资源留空）"`
	Name      string `json:"name,omitempty" jsonschema:"CR 实例名；为空时列出该 CRD 下的实例列表"`
}

// ----- 工具实现 -----

func (s *AgentService) toolListActiveAlerts(ctx context.Context, _ *mcp.CallToolRequest, in agentListActiveAlertsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "list_active_alerts", in.Cluster, "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if AlertPipe == nil {
		return agentToolError("告警管道未初始化")
	}
	return s.toolResult(dec.FilterAlerts(AlertPipe.ActiveAlerts()))
}

func (s *AgentService) toolGetAlertContext(ctx context.Context, _ *mcp.CallToolRequest, in agentAlertContextInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_alert_context", in.Cluster, "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if AlertPipe == nil {
		return agentToolError("告警管道未初始化")
	}
	// 定位告警
	allAlerts := AlertPipe.ActiveAlerts()
	var found *ActiveAlertView
	for _, a := range allAlerts {
		a := a
		if in.Fingerprint != "" && a.Fingerprint == in.Fingerprint {
			found = &a
			break
		}
		if in.AlertName != "" && a.Labels["alertname"] == in.AlertName {
			found = &a
			break
		}
	}
	if found != nil && !dec.AllowsAlertEntry(found.Labels["cluster"], found.Labels["namespace"]) {
		return agentToolError("权限不足: 无权访问该告警所属集群或命名空间")
	}
	if found == nil {
		names := make([]string, 0)
		for _, a := range dec.FilterAlerts(allAlerts) {
			names = append(names, fmt.Sprintf("%s(fingerprint=%s)", a.Labels["alertname"], a.Fingerprint))
		}
		return agentToolError("未找到该告警。当前 firing 告警: %s", strings.Join(names, ", "))
	}

	out := map[string]any{"alert": found}
	labels := map[string]string(found.Labels)
	namespace := labels["namespace"]
	podName := firstNonEmpty(labels["pod"], labels["pod_name"])

	allEventNS, allowedEventNS := dec.FilterNamespacesByPerm("event.read")
	allLogNS, _ := dec.FilterNamespacesByPerm("log.read")
	canReadEvents := allEventNS || (namespace != "" && len(allowedEventNS) > 0 && dec.CanNamespacePerm(namespace, "event.read"))
	canReadPod := dec.Scope == nil || (namespace != "" && dec.CanNamespacePerm(namespace, "pod.read"))
	canReadLogs := dec.Scope == nil || (namespace != "" && dec.CanNamespacePerm(namespace, "log.read")) || (namespace == "" && allLogNS)

	// 关联事件与 Pod
	if canReadEvents || (canReadPod && podName != "" && namespace != "") {
		if client, err := dec.k8sClient(); err == nil {
			if canReadEvents {
				if events, err := Event.GetEventsWithFilter(ctx, client, EventListFilter{Namespace: namespace, AllowedNamespaces: allowedEventNS, Limit: 50}); err == nil {
					out["events"] = map[string]any{
						"total": events.Total, "items": events.Items,
						"items_coverage": evidenceCoverage(events.Total, len(events.Items), "latest_event"),
					}
				} else {
					out["events_error"] = err.Error()
				}
			} else {
				out["events_error"] = "权限不足: 缺少 event.read 权限"
			}
			if podName != "" && namespace != "" {
				if canReadPod {
					if pod, err := Pod.GetPodDetail(client, podName, namespace); err == nil {
						out["pod"] = trimPodForAgent(pod)
					} else {
						out["pod_error"] = err.Error()
					}
				} else {
					out["pod_error"] = "权限不足: 缺少 pod.read 权限"
				}
			}
		} else {
			if canReadEvents {
				out["events_error"] = err.Error()
			}
			if canReadPod && podName != "" && namespace != "" {
				out["pod_error"] = err.Error()
			}
		}
	} else {
		out["events_error"] = "权限不足: 缺少 event.read 权限"
		if podName != "" && namespace != "" {
			out["pod_error"] = "权限不足: 缺少 pod.read 权限"
		}
	}

	// 近 1 小时错误日志计数（只给计数，不给全文——全文用 query_logs 按需查）
	if LogQuery != nil {
		if canReadLogs {
			end := time.Now()
			entries, err := LogQuery.QueryLogs(ctx, dec.queryCluster(), LogQueryParams{
				Namespace:   namespace,
				Pod:         podName,
				KeywordExpr: NewKeywordOrTerms("ERROR", "Exception", "panic", "OOM"),
				Start:       end.Add(-time.Hour),
				End:         end,
				Limit:       1000,
			})
			if err == nil {
				entries = dec.FilterLogEntries(entries)
				out["error_log_count_1h"] = len(entries)
				if len(entries) >= 1000 {
					out["error_log_count_1h_note"] = "已达计数上限 1000，实际可能更多"
				}
			} else {
				out["error_log_count_1h_error"] = err.Error()
			}
		} else {
			out["error_log_count_1h_error"] = "权限不足: 缺少 log.read 权限"
		}
	}
	return s.agentAggregateResult(out)
}

func (s *AgentService) toolGetPodMetrics(ctx context.Context, _ *mcp.CallToolRequest, in agentGetPodMetricsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_pod_metrics", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}
	metrics, err := PodMetrics.GetPodMetrics(client, in.Namespace)
	if err != nil {
		return agentToolError("查询 Pod 指标失败: %v（集群可能未安装 metrics-server）", err)
	}
	if strings.TrimSpace(in.Namespace) == "" {
		metrics = dec.FilterPodMetrics(metrics)
	}
	return s.toolResult(metrics)
}

func (s *AgentService) toolGetNodeMetrics(ctx context.Context, _ *mcp.CallToolRequest, in agentGetNodeMetricsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_node_metrics", in.Cluster, "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}
	metrics, err := NodeMetrics.GetNodeMetrics(client)
	if err != nil {
		return agentToolError("查询节点指标失败: %v（集群可能未安装 metrics-server）", err)
	}
	return s.toolResult(metrics)
}

func (s *AgentService) toolGetPodDetail(ctx context.Context, _ *mcp.CallToolRequest, in agentGetPodDetailInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_pod_detail", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}
	pod, err := Pod.GetPodDetail(client, in.Pod, in.Namespace)
	if err != nil {
		return agentToolError("查询 Pod 详情失败: %v", err)
	}
	return s.toolResult(trimPodForAgent(pod))
}

func (s *AgentService) toolGetWorkloadTopology(ctx context.Context, _ *mcp.CallToolRequest, in agentGetWorkloadTopologyInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_workload_topology", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}
	if in.ReleaseName != "" {
		controllers, err := Helm.ListReleaseControllers(client, in.Namespace, in.ReleaseName)
		if err != nil {
			return agentToolError("查询 release 控制器失败: %v", err)
		}
		out := map[string]any{"release": controllers}
		// 每个控制器带 Pod 列表
		pods := map[string]any{}
		for _, c := range controllers.Items {
			if resp, err := Helm.ListWorkloadPods(client, in.Namespace, c.Kind, c.Name); err == nil {
				pods[c.Kind+"/"+c.Name] = resp
			}
		}
		out["pods"] = pods
		return s.toolResult(out)
	}
	if in.Kind != "" && in.Name != "" {
		pods, err := Helm.ListWorkloadPods(client, in.Namespace, in.Kind, in.Name)
		if err != nil {
			return agentToolError("查询工作负载 Pod 失败: %v", err)
		}
		return s.toolResult(pods)
	}
	return agentToolError("参数不足：请提供 release_name，或 kind + name")
}

func (s *AgentService) toolGetSloStatus(ctx context.Context, _ *mcp.CallToolRequest, in agentGetSloStatusInput) (*mcp.CallToolResult, any, error) {
	if _, authErr := authorizeMCPTool(ctx, "get_slo_status", in.Cluster, ""); authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ch := GetClickHouse()
	if ch == nil {
		return agentToolError("ClickHouse 服务未初始化，SLO 查询不可用")
	}
	timeRange := in.TimeRange
	if timeRange == "" {
		timeRange = "24h"
	}
	out := map[string]any{
		"domain":       in.Domain,
		"time_range":   timeRange,
		"alert_policy": BuildInspectionSLAPolicy(ch.currentSLASettings()),
		"metric_note":  "overview.err_5xx_rate 为服务端 5xx 错误率；overview.error_rate 与 interface_slos[].error_rate 为全口径非 2xx/3xx（含 404/499）",
	}
	var overview *MonitorOverview
	if ov, err := ch.GetOverviewContext(ctx, in.Domain, "", timeRange); err == nil {
		overview = ov
		out["overview"] = ov
	} else {
		out["overview_error"] = err.Error()
	}
	if top, err := ch.GetTopContext(ctx, in.Domain, "", timeRange); err == nil && top != nil {
		out["top_paths"] = map[string]any{
			"slow_paths": top.SlowPaths, "slow_paths_coverage": evidenceCoverage(-1, len(top.SlowPaths), "top_slow"),
			"error_paths": top.ErrorPaths, "error_paths_coverage": evidenceCoverage(-1, len(top.ErrorPaths), "top_errors"),
		}
	} else if err != nil {
		out["top_paths_error"] = err.Error()
	}
	if slos, err := ch.GetInterfaceSLOsContext(ctx, in.Domain, timeRange, 30); err == nil {
		views := buildAgentInterfaceSLOViews(slos, 10)
		out["interface_slos"] = views
		out["interface_slos_coverage"] = evidenceCoverage(-1, len(views), "top_slo")
	} else {
		out["interface_slos_error"] = err.Error()
	}
	if summary, err := ch.GetInspectionSLAErrorSummaryContext(ctx, in.Domain, timeRange, nil); err == nil && summary != nil {
		if summary.Breakdown.Available && (summary.Breakdown.TotalErrors() > 0 || (overview != nil && overview.ErrorRate == 0)) {
			bd := summary.Breakdown
			if overview != nil && overview.TotalRequests > 0 {
				bd.FillRates(overview.TotalRequests)
			}
			out["status_breakdown"] = bd
		}
		top5xx := make([]InspectionSLA5xxPath, len(summary.Top5xxPaths))
		copy(top5xx, summary.Top5xxPaths)
		out["top_5xx_paths"] = top5xx
		out["top_5xx_paths_coverage"] = evidenceCoverage(-1, len(top5xx), "top_5xx")
	}
	return s.agentAggregateResult(out)
}

func (s *AgentService) toolListOOMDumps(ctx context.Context, _ *mcp.CallToolRequest, in agentListOOMDumpsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "list_oom_dumps", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if OOMDump == nil {
		return agentToolError("OOM dump 服务未初始化")
	}
	queryCluster := normalizeExplicitCluster(in.Cluster)
	if dec.isClusterRestricted() {
		queryCluster = dec.queryCluster()
	}
	// 不下发预签名下载链接：工具结果会进入会话与分诊报告，只读账号可读、报告还会推送到群；下载走控制台
	records, complete, err := agentOOMRecords(ctx, dec, queryCluster, in.Namespace, in.ServiceName)
	if err != nil {
		return agentToolError("查询 OOM Dump 失败")
	}
	total := len(records)
	if !complete {
		total = -1
	}
	return agentListResult(s, records, total, "dump_records")
}

// trimPodForAgent 把完整 Pod 对象裁剪成诊断需要的关键字段（完整 YAML 太大，会爆工具预算）
func trimPodForAgent(pod *corev1.Pod) map[string]any {
	sidecars := NativeSidecarNames(pod)
	formatStatus := func(cs corev1.ContainerStatus, isInit bool) map[string]any {
		c := map[string]any{
			"name":         cs.Name,
			"ready":        cs.Ready,
			"restartCount": cs.RestartCount,
		}
		if isInit {
			c["isInit"] = true
			if _, ok := sidecars[cs.Name]; ok {
				c["isSidecar"] = true
				if cs.Started != nil {
					c["started"] = *cs.Started
				}
			}
		}
		switch {
		case cs.State.Running != nil:
			c["state"] = "Running"
			c["startedAt"] = cs.State.Running.StartedAt.Format(time.RFC3339)
		case cs.State.Waiting != nil:
			c["state"] = "Waiting"
			c["reason"] = cs.State.Waiting.Reason
			c["message"] = cs.State.Waiting.Message
		case cs.State.Terminated != nil:
			c["state"] = "Terminated"
			c["reason"] = cs.State.Terminated.Reason
			c["exitCode"] = cs.State.Terminated.ExitCode
		}
		if cs.LastTerminationState.Terminated != nil {
			c["lastTerminated"] = map[string]any{
				"reason":   cs.LastTerminationState.Terminated.Reason,
				"exitCode": cs.LastTerminationState.Terminated.ExitCode,
				"finished": cs.LastTerminationState.Terminated.FinishedAt.Format(time.RFC3339),
			}
		}
		return c
	}

	containers := make([]map[string]any, 0, len(pod.Status.InitContainerStatuses)+len(pod.Status.ContainerStatuses))
	for _, cs := range pod.Status.InitContainerStatuses {
		containers = append(containers, formatStatus(cs, true))
	}
	for _, cs := range pod.Status.ContainerStatuses {
		containers = append(containers, formatStatus(cs, false))
	}
	// 资源 requests/limits（含 Init / 原生常驻 Sidecar 容器）
	resources := map[string]any{}
	for _, c := range pod.Spec.InitContainers {
		resources[c.Name] = map[string]any{
			"requests": c.Resources.Requests,
			"limits":   c.Resources.Limits,
		}
	}
	for _, c := range pod.Spec.Containers {
		resources[c.Name] = map[string]any{
			"requests": c.Resources.Requests,
			"limits":   c.Resources.Limits,
		}
	}
	conditions := make([]string, 0, len(pod.Status.Conditions))
	for _, cond := range pod.Status.Conditions {
		if cond.Status == corev1.ConditionTrue {
			conditions = append(conditions, string(cond.Type))
		}
	}
	startTime := ""
	if pod.Status.StartTime != nil {
		startTime = pod.Status.StartTime.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"name":       pod.Name,
		"namespace":  pod.Namespace,
		"phase":      string(pod.Status.Phase),
		"node":       pod.Spec.NodeName,
		"startTime":  startTime,
		"conditions": conditions,
		"containers": containers,
		"resources":  resources,
	}
}

func (s *AgentService) toolListCRDs(ctx context.Context, _ *mcp.CallToolRequest, in agentListCRDsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "list_crds", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	items, err := CRD.ListCRDsWithAuth(dec.queryCluster(), in.Namespace, dec.Principal)
	if err != nil {
		return agentToolError("查询自定义资源定义失败: %v", err)
	}
	groupKw := strings.ToLower(strings.TrimSpace(in.Group))
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if in.OnlyWithInstances && it.InstanceCount <= 0 {
			continue
		}
		if groupKw != "" && !strings.Contains(strings.ToLower(it.Group), groupKw) && !strings.Contains(strings.ToLower(it.Name), groupKw) {
			continue
		}
		out = append(out, map[string]any{
			"name":            it.Name,
			"group":           it.Group,
			"kind":            it.Kind,
			"plural":          it.Plural,
			"scope":           it.Scope,
			"storage_version": it.StorageVersion,
			"ecosystem":       it.Ecosystem,
			"instance_count":  it.InstanceCount,
			"authorized":      it.Authorized,
		})
	}
	return s.toolResult(map[string]any{
		"total": len(out),
		"items": out,
	})
}

func (s *AgentService) toolGetCustomResource(ctx context.Context, _ *mcp.CallToolRequest, in agentGetCustomResourceInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_custom_resource", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	crdName := strings.TrimSpace(in.CRD)
	if crdName == "" {
		return agentToolError("参数缺失：crd 不能为空（例如 vmrules.operator.victoriametrics.com）")
	}
	if strings.TrimSpace(in.Name) == "" {
		resp, err := CRD.ListCRItemsWithAuth(dec.queryCluster(), crdName, in.Namespace, "", "", 1, 50, dec.Principal)
		if err != nil {
			return agentToolError("列出自定义资源实例失败: %v", err)
		}
		return s.toolResult(resp)
	}
	detail, err := CRD.GetCRItemDetailWithAuth(dec.queryCluster(), crdName, in.Namespace, in.Name, dec.Principal)
	if err != nil {
		return agentToolError("查询自定义资源详情失败: %v", err)
	}
	// AI MCP 输出对所有角色（含超级管理员）统一脱敏敏感自定义资源字段，防止密钥明文发往外部大模型。
	return s.toolResult(RedactSensitiveCRDetail(detail))
}
