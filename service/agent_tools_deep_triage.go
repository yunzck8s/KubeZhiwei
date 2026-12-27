package service

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ===== 深度告警分诊只读 MCP 工具（SLA 错误明细 / K8s Pod 日志 / 脱敏 K8s 资源） =====

const (
	k8sLogDefaultTailLines int64 = 100
	k8sLogMaxTailLines     int64 = 300
	k8sLogLimitBytes       int64 = 64 * 1024
	k8sLogResponseMaxBytes       = 5500
)


type agentGetSLAErrorDetailsInput struct {
	Cluster    string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Domain     string `json:"domain,omitempty" jsonschema:"入口域名或 IP；留空聚合全入口，传 __EMPTY__ 精确筛选宿主机空域名入口"`
	Path       string `json:"path,omitempty" jsonschema:"可选：精确请求路径过滤（如 /api/v1/orders）"`
	TimeRange  string `json:"time_range,omitempty" jsonschema:"时间窗口：15m/1h/6h/24h/7d；默认 1h"`
	OnlyErrors *bool  `json:"only_errors,omitempty" jsonschema:"是否仅查非 2xx/3xx 错误请求，默认 true；传 false 可查看全部状态码（含 2xx 成功基线）"`
	ClientIP   string `json:"client_ip,omitempty" jsonschema:"可选：按客户端 IP 过滤（便于串联同设备/同客户端在告警前后的相邻请求）"`
	Limit      int    `json:"limit,omitempty" jsonschema:"最近样本返回条数，默认 20，最大 50"`
}

type agentGetPodLogsK8sInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace string `json:"namespace" jsonschema:"命名空间，必填"`
	Pod       string `json:"pod" jsonschema:"Pod 名称，必填"`
	Container string `json:"container,omitempty" jsonschema:"容器名；单容器 Pod 可留空自动识别"`
	Previous  bool   `json:"previous,omitempty" jsonschema:"为 true 时读取前一个已终止/OOM/崩溃容器的日志（CrashLoopBackOff 必查）"`
	TailLines int    `json:"tail_lines,omitempty" jsonschema:"返回末尾行数，默认 100，最大 300"`
}

type agentGetK8sResourceInput struct {
	Cluster       string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Kind          string `json:"kind" jsonschema:"资源类型（必填）：deployment/statefulset/daemonset/replicaset/job/cronjob/hpa/pdb/service/endpoints/endpointslice/ingress/networkpolicy/configmap/pvc/pv/storageclass/pod/node/namespace（禁止 secret）"`
	Namespace     string `json:"namespace,omitempty" jsonschema:"命名空间；查询单个命名空间级资源时必填，列表模式留空按权限过滤，node/namespace/pv/storageclass 为集群级忽略"`
	Name          string `json:"name,omitempty" jsonschema:"资源名称；留空返回摘要列表（最多 50 条），传入返回脱敏详情"`
	LabelSelector string `json:"label_selector,omitempty" jsonschema:"可选标签选择器（列表模式生效，如 app:nginx-proxy）"`
}

func (s *AgentService) registerDeepTriageTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_sla_error_details",
		Description: "查询网关 SLA/Nginx 访问的 HTTP 状态码分布、Top Referer、Top User-Agent、Top 后端上游、Top Client IP 与最新原始请求样本（含 trace_id/query）。" +
			"排查 404/405/499/5xx 等入口与接口异常时优先调用，也可传 client_ip + only_errors=false 还原同客户端相邻调用链。",
	}, s.toolGetSLAErrorDetails)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_pod_logs_k8s",
		Description: "直连 K8s API 读取单个 Pod 容器标准输出日志（支持 previous=true 读取上次已终止/崩溃容器的日志）。" +
			"当日志后端无数据、Pod 刚重启 CrashLoopBackOff 或刚发生 OOMKilled 时优先调用。",
	}, s.toolGetPodLogsK8s)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_k8s_resource",
		Description: "只读查询 K8s 核心资源摘要列表或脱敏详情（支持 deployment/statefulset/daemonset/replicaset/job/cronjob/hpa/pdb/service/endpoints/endpointslice/ingress/networkpolicy/configmap/pvc/pv/storageclass/pod/node/namespace）。" +
			"Deployment 详情自动附带最近 5 个 ReplicaSet 版本记录；ConfigMap、StorageClass 参数与容器 env 敏感键已全角色脱敏；严禁读取 Secret。",
	}, s.toolGetK8sResource)
}

func (s *AgentService) toolGetSLAErrorDetails(ctx context.Context, _ *mcp.CallToolRequest, in agentGetSLAErrorDetailsInput) (*mcp.CallToolResult, any, error) {
	if _, authErr := authorizeMCPTool(ctx, "get_sla_error_details", in.Cluster, ""); authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ch := GetClickHouse()
	if ch == nil {
		return agentToolError("ClickHouse 服务未初始化，SLA 错误明细查询不可用")
	}
	onlyErrors := true
	if in.OnlyErrors != nil {
		onlyErrors = *in.OnlyErrors
	}
	resp, err := ch.GetSLAErrorDetailsForAgent(ctx, SLAErrorDetailsQuery{
		Domain:     in.Domain,
		Path:       in.Path,
		TimeRange:  in.TimeRange,
		OnlyErrors: onlyErrors,
		ClientIP:   in.ClientIP,
		Limit:      in.Limit,
	})
	if err != nil {
		return agentToolError("查询 SLA 错误明细失败: %v", err)
	}
	return s.toolResult(resp)
}

func (s *AgentService) toolGetPodLogsK8s(ctx context.Context, _ *mcp.CallToolRequest, in agentGetPodLogsK8sInput) (*mcp.CallToolResult, any, error) {
	ns := strings.TrimSpace(in.Namespace)
	podName := strings.TrimSpace(in.Pod)
	if ns == "" || podName == "" {
		return agentToolError("参数缺失：namespace 与 pod 均为必填")
	}
	dec, authErr := authorizeMCPTool(ctx, "get_pod_logs_k8s", in.Cluster, ns)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	tail := int64(in.TailLines)
	if tail <= 0 {
		tail = k8sLogDefaultTailLines
	}
	if tail > k8sLogMaxTailLines {
		tail = k8sLogMaxTailLines
	}

	logCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	container := strings.TrimSpace(in.Container)
	if container == "" {
		if podObj, pErr := client.CoreV1().Pods(ns).Get(logCtx, podName, metav1.GetOptions{}); pErr == nil {
			if len(podObj.Spec.Containers) == 1 {
				container = podObj.Spec.Containers[0].Name
			} else if len(podObj.Spec.Containers) > 1 {
				names := make([]string, 0, len(podObj.Spec.Containers))
				for _, c := range podObj.Spec.Containers {
					names = append(names, c.Name)
				}
				return agentToolError("Pod %s/%s 包含多个容器 %v，请通过 container 参数指定", ns, podName, names)
			}
		}
	}

	limitBytes := k8sLogLimitBytes
	opts := &corev1.PodLogOptions{
		Container:  container,
		Previous:   in.Previous,
		TailLines:  &tail,
		LimitBytes: &limitBytes,
	}
	stream, err := client.CoreV1().Pods(ns).GetLogs(podName, opts).Stream(logCtx)
	if err != nil {
		return agentToolError("读取 Pod 日志失败: %v", err)
	}
	defer stream.Close()

	raw, err := io.ReadAll(io.LimitReader(stream, limitBytes))
	if err != nil {
		return agentToolError("读取 Pod 日志流失败: %v", err)
	}
	text := string(raw)
	truncatedHead := false
	if len(text) > k8sLogResponseMaxBytes {
		text = tailUTF8Safe(text, k8sLogResponseMaxBytes)
		truncatedHead = true
	}
	return s.toolResult(map[string]any{
		"namespace":      ns,
		"pod":            podName,
		"container":      container,
		"previous":       in.Previous,
		"tail_lines":     tail,
		"truncated_head": truncatedHead,
		"logs":           text,
	})
}

func tailUTF8Safe(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	// 跳过 UTF-8 续字节，避免截断半个多字节字符
	for start < len(s) && (s[start]&0xC0) == 0x80 {
		start++
	}
	if nl := strings.IndexByte(s[start:], '\n'); nl >= 0 && nl < 200 {
		start += nl + 1
	}
	return s[start:]
}

// checkDeepTriageToolPolicy 校验新增 4 个深度只读分诊工具的实时 IAM 主体权限（由 agent_tools_authz.go 委托调用）。
func checkDeepTriageToolPolicy(ctx context.Context, dec *mcpAuthzDecision, toolName, reqNS string) error {
	p := dec.Principal
	c := dec.EffCluster
	switch toolName {
	case "get_sla_error_details":
		if !PrincipalHasClusterPerm(p, c, "monitor.sla.read") {
			return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 的 monitor.sla.read 权限", toolName, c)
		}
		def := NormalizeClusterForRBAC("")
		if def != "" && c != "" && c != def {
			return fmt.Errorf("权限不足: SLA 明细仅允许在默认集群(%s)或由超级管理员查询", def)
		}
		return nil
	case "get_pod_logs_k8s":
		targetNS := reqNS
		if targetNS == "" {
			targetNS = "default"
		}
		if !dec.CanNamespacePerm(targetNS, "pod.log.read") {
			return fmt.Errorf("权限不足: 缺少集群 %s 命名空间 %s 的 pod.log.read 权限", c, targetNS)
		}
		return nil
	case "get_k8s_resource":
		perms := []string{"workload.read", "service.read", "configmap.read", "pvc.read", "pod.read", "cluster.node.read", "cluster.read", "cluster.storage.read"}
		if reqNS != "" {
			for _, perm := range perms {
				if perm == "cluster.node.read" || perm == "cluster.read" || perm == "cluster.storage.read" {
					continue
				}
				if dec.CanNamespacePerm(reqNS, perm) {
					return nil
				}
			}
			return fmt.Errorf("权限不足: 缺少集群 %s 命名空间 %s 的资源只读权限", c, reqNS)
		}
		for _, perm := range perms {
			if PrincipalHasClusterPerm(p, c, perm) || principalHasClusterOrNSPerm(p, c, perm) {
				return nil
			}
		}
		return fmt.Errorf("权限不足: 工具 %s 缺少集群 %s 的资源只读权限", toolName, c)
	case "http_probe_readonly":
		def := NormalizeClusterForRBAC("")
		if (def == "" || c == "" || c == def) && PrincipalHasClusterPerm(p, c, "monitor.sla.read") {
			return nil
		}
		if principalHasClusterOrNSPerm(p, c, "service.read") {
			return nil
		}
		return fmt.Errorf("权限不足: 工具 %s 需要 monitor.sla.read 或 service.read 权限", toolName)
	default:
		return fmt.Errorf("权限不足: 未识别的深度分诊工具 %s", toolName)
	}
}

// checkDeepTriageToolScopeOnly 在无实时 Principal 时校验证书作用域的命名空间与默认集群限制。
func checkDeepTriageToolScopeOnly(dec *mcpAuthzDecision, toolName, reqNS string) error {
	switch toolName {
	case "get_sla_error_details":
		def := NormalizeClusterForRBAC("")
		if def != "" && dec.EffCluster != "" && dec.EffCluster != def {
			return fmt.Errorf("权限不足: SLA 明细仅允许在默认集群(%s)或由超级管理员查询", def)
		}
	case "get_pod_logs_k8s":
		targetNS := reqNS
		if targetNS == "" {
			targetNS = "default"
		}
		if !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, targetNS) {
			return fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", targetNS)
		}
	case "get_k8s_resource":
		if reqNS != "" && !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, reqNS) {
			return fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", reqNS)
		}
	}
	return nil
}

// addDeepTriageAllowedMCPTools 为交互式非超管账号按实时权限追加 4 个深度只读分诊工具。
func addDeepTriageAllowedMCPTools(p *store.Principal, scopeClusters []string, targetCluster, defCluster string, add func(...string)) {
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "monitor.sla.read") &&
		(defCluster == "" || normalizeExplicitCluster(targetCluster) == "" || normalizeExplicitCluster(targetCluster) == defCluster) {
		if defCluster == "" || PrincipalHasClusterPerm(p, defCluster, "monitor.sla.read") {
			add("get_sla_error_details", "http_probe_readonly")
		}
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "service.read") {
		add("http_probe_readonly")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "pod.log.read") {
		add("get_pod_logs_k8s")
	}
	for _, perm := range []string{"workload.read", "service.read", "configmap.read", "pvc.read", "pod.read", "cluster.node.read", "cluster.read", "cluster.storage.read"} {
		if principalHasClusterOrNSPermAcross(p, scopeClusters, perm) {
			add("get_k8s_resource")
			break
		}
	}
}

func (d *mcpAuthzDecision) FilterEventsResp(resp *EventsResp, limit int) *EventsResp {
	if resp == nil {
		return nil
	}
	allAllowed, allowed := d.FilterNamespacesByPerm("event.read")
	if allAllowed {
		return resp
	}
	filtered := make([]EventItem, 0, len(resp.Items))
	for _, ev := range resp.Items {
		if stringSliceContains(allowed, ev.Namespace) {
			filtered = append(filtered, ev)
			if limit > 0 && len(filtered) >= limit {
				break
			}
		}
	}
	return &EventsResp{Items: filtered, Total: len(filtered)}
}

func (d *mcpAuthzDecision) FilterLogEntries(entries []*LogEntry) []*LogEntry {
	allAllowed, allowed := d.FilterNamespacesByPerm("log.read")
	if allAllowed {
		return entries
	}
	filtered := make([]*LogEntry, 0, len(entries))
	for _, e := range entries {
		if e != nil && stringSliceContains(allowed, e.Namespace) {
			filtered = append(filtered, e)
		}
	}
	return filtered
}

func (d *mcpAuthzDecision) FilterPodMetrics(metrics []PodMetric) []PodMetric {
	allAllowed, allowed := d.FilterNamespacesByPerm("pod.read")
	if allAllowed {
		return metrics
	}
	filtered := make([]PodMetric, 0, len(metrics))
	for _, m := range metrics {
		if stringSliceContains(allowed, m.Namespace) {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

func (d *mcpAuthzDecision) FilterOOMRecords(records []*model.DumpRecord) []*model.DumpRecord {
	allAllowed, allowed := d.FilterNamespacesByPerm("oom.read")
	restricted := d.isClusterRestricted()
	filtered := make([]*model.DumpRecord, 0, len(records))
	for _, r := range records {
		if r == nil {
			continue
		}
		recCluster := strings.TrimSpace(r.Cluster)
		if restricted {
			if recCluster == "" {
				continue
			}
			if d.EffCluster != "" && !SameRBACCluster(recCluster, d.EffCluster) {
				continue
			}
			if d.EffCluster == "" && d.Principal != nil && !PrincipalHasExactClusterPerm(d.Principal, recCluster, "agent.chat") {
				continue
			}
		} else if d != nil && d.Scope != nil && d.EffCluster != "" && recCluster != "" {
			if !SameRBACCluster(recCluster, d.EffCluster) {
				continue
			}
		}
		if !allAllowed && !stringSliceContains(allowed, r.Namespace) {
			continue
		}
		filtered = append(filtered, r.WithoutDownloadURL())
	}
	return filtered
}

func (d *mcpAuthzDecision) FilterAlerts(alerts []ActiveAlertView) []ActiveAlertView {
	if d == nil || d.Scope == nil || d.IsSuperAdmin {
		return alerts
	}
	filtered := make([]ActiveAlertView, 0, len(alerts))
	for _, a := range alerts {
		if d.AllowsAlertEntry(a.Labels["cluster"], a.Labels["namespace"]) {
			filtered = append(filtered, a)
		}
	}
	return filtered
}
