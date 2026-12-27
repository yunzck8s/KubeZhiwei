package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ===== 全集群与业务全景巡检 MCP 工具（只读聚合，5 域并发、15s 预算、8KB 紧凑输出）=====

const (
	inspectionSnapshotTimeout = 15 * time.Second
	defaultInspectionWindow   = "24h"

	InspectionDomainCluster     = "cluster"
	InspectionDomainWorkloads   = "workloads"
	InspectionDomainAlerts      = "alerts"
	InspectionDomainSLAAPM      = "sla_apm"
	InspectionDomainBackupHosts = "backup_hosts"
)

var allInspectionDomains = []string{
	InspectionDomainCluster,
	InspectionDomainWorkloads,
	InspectionDomainAlerts,
	InspectionDomainSLAAPM,
	InspectionDomainBackupHosts,
}

type agentGetInspectionSnapshotInput struct {
	Cluster string   `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群，单集群查询请直接留空勿填 default）"`
	Domains []string `json:"domains,omitempty" jsonschema:"可选：指定采集的巡检域列表（cluster/workloads/alerts/sla_apm/backup_hosts），留空采集全部 5 域"`
	Window  string   `json:"window,omitempty" jsonschema:"可选：最近终止、Warning、Dump、网关 SLA 与 APM 观测时间窗（1h/6h/24h/7d/30d），默认 24h"`
}

// registerInspectionTools 注册巡检只读聚合工具
func (s *AgentService) registerInspectionTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_inspection_snapshot",
		Description: "一次并发采集全集群与业务 5 大领域健康全景快照（15 秒总超时，各域独立容错降级，输出控制在 8KB 内）：" +
			"cluster（集群元信息、资源计数、节点就绪/压力与 CPU/内存/磁盘高水位）、" +
			"workloads（Pod 的 restarts 是累计值，recent_termination 是窗口内上次终止证据，精确增量用 query_metrics 核实；未就绪 Deployment、近期 Warning 事件与 OOM Dump）、" +
			"alerts（当前 firing/silenced 活跃告警与 Top 列表）、" +
			"sla_apm（网关 SLA 5xx/404/499 拆分、P95、Top 5xx/慢/错误接口、SLA v2 策略与告警评估态势及 APM 应用健康汇总，triggers 列出异常指标及其等级和值）、" +
			"backup_hosts（Velero 备份策略/24h 失败记录与纳管主机连通/资源高水位）。" +
			"执行全局或定时巡检时首选本工具一次拿全线索，再针对异常项做小范围下钻。",
	}, s.toolGetInspectionSnapshot)
}

type inspectionSnapshotResponse struct {
	Cluster     string                    `json:"cluster"`
	Window      string                    `json:"window"`
	GeneratedAt string                    `json:"generated_at"`
	Domains     map[string]map[string]any `json:"domains"`
	Warnings    []string                  `json:"warnings"`
}

type inspectionDeps struct {
	collectors map[string]func(ctx context.Context, window string) map[string]any
}

func defaultInspectionDeps() inspectionDeps {
	return inspectionDeps{
		collectors: map[string]func(ctx context.Context, window string) map[string]any{
			InspectionDomainCluster:     collectInspectionClusterDomain,
			InspectionDomainWorkloads:   collectInspectionWorkloadsDomain,
			InspectionDomainAlerts:      collectInspectionAlertsDomain,
			InspectionDomainSLAAPM:      collectInspectionSLAAPMDomain,
			InspectionDomainBackupHosts: collectInspectionBackupHostsDomain,
		},
	}
}

func (s *AgentService) toolGetInspectionSnapshot(ctx context.Context, _ *mcp.CallToolRequest, in agentGetInspectionSnapshotInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_inspection_snapshot", in.Cluster, "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	return s.runInspectionSnapshot(withMCPAuthzDecision(ctx, dec), in, defaultInspectionDeps())
}

func (s *AgentService) runInspectionSnapshot(ctx context.Context, in agentGetInspectionSnapshotInput, deps inspectionDeps) (*mcp.CallToolResult, any, error) {
	resp, err := collectInspectionSnapshotData(ctx, in, deps)
	if err != nil {
		return agentToolError("%v", err)
	}
	budget := config.AgentDefaultToolResultMaxBytes
	if s != nil && s.cfg != nil && s.cfg.ToolResultMaxBytes > 0 {
		budget = s.cfg.ToolResultMaxBytes
	}
	if !trimInspectionSnapshotToBudget(resp, budget) {
		return agentTruncatedText(nil, budget)
	}
	return s.toolResult(*resp)
}

func normalizeInspectionWindow(raw string) (string, error) {
	w := strings.ToLower(strings.TrimSpace(raw))
	if w == "" {
		return defaultInspectionWindow, nil
	}
	switch w {
	case "1h", "6h", "24h", "7d", "30d":
		return w, nil
	default:
		return "", fmt.Errorf("无效的时间窗 %q（支持 1h/6h/24h/7d/30d）", raw)
	}
}

func resolveInspectionDomains(requested []string) (selected []string, unknown []string) {
	if len(requested) == 0 {
		return append([]string{}, allInspectionDomains...), nil
	}
	seen := make(map[string]bool, len(allInspectionDomains))
	for _, raw := range requested {
		key := strings.ToLower(strings.TrimSpace(raw))
		if key == "" {
			continue
		}
		var canonical string
		switch key {
		case "cluster", "nodes", "node":
			canonical = InspectionDomainCluster
		case "workloads", "workload", "pods", "events", "oom":
			canonical = InspectionDomainWorkloads
		case "alerts", "alert":
			canonical = InspectionDomainAlerts
		case "sla_apm", "sla", "apm", "gateway", "traffic":
			canonical = InspectionDomainSLAAPM
		case "backup_hosts", "backup", "velero", "hosts", "host":
			canonical = InspectionDomainBackupHosts
		default:
			unknown = append(unknown, raw)
			continue
		}
		if !seen[canonical] {
			seen[canonical] = true
			selected = append(selected, canonical)
		}
	}
	return selected, unknown
}

// ---- 5 大领域采集器 ----

func getInspectionK8sClient(ctx context.Context) (kubernetes.Interface, *kubernetes.Clientset, string, error) {
	cluster := K8s.Normalize("")
	if dec := mcpAuthzDecisionFromContext(ctx); dec != nil && dec.Scope != nil && dec.EffCluster != "" {
		cluster = K8s.Normalize(dec.EffCluster)
	}
	cs, err := K8s.GetClient(cluster)
	if err != nil {
		return nil, nil, cluster, err
	}
	if cs == nil {
		return nil, nil, cluster, fmt.Errorf("集群客户端为空")
	}
	return cs, cs, cluster, nil
}

func collectInspectionClusterDomain(ctx context.Context, _ string) map[string]any {
	dec := mcpAuthzDecisionFromContext(ctx)
	out := map[string]any{"available": true}
	k8sClient, _, cluster, err := getInspectionK8sClient(ctx)
	if err != nil {
		out["k8s_connected"], out["k8s_error"] = false, err.Error()
	} else {
		out["k8s_connected"] = true
		if _, ver, verr := fetchClusterVersionContext(ctx, cluster); verr == nil {
			out["k8s_version"] = ver
		}
		if cluster != "" && InformerMgr.IsSynced(cluster) {
			allowAllRes := dec == nil || dec.Scope == nil || dec.IsSuperAdmin || dec.isSystem()
			if !allowAllRes && dec.CanClusterPerm("cluster.read") {
				allClusterNS, _ := dec.FilterNamespacesByPerm("cluster.read")
				allowAllRes = allClusterNS
			}
			if allowAllRes {
				if counts, cerr := AllResCache.GetAllNumCached(cluster); cerr == nil && len(counts) > 0 {
					out["resources"] = counts
				}
			}
		}
		if dec != nil && dec.Scope != nil && !dec.CanClusterPerm("cluster.node.read") {
			out["nodes_error"] = "权限不足: 缺少 cluster.node.read 权限"
		} else {
			if nodeList, nerr := k8sClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); nerr != nil {
				out["nodes_error"] = nerr.Error()
			} else {
				out["nodes"] = summarizeInspectionNodes(nodeList.Items)
			}
			if nm, merr := NodeMetrics.GetNodeMetricsContext(ctx, k8sClient); merr == nil {
				out["node_metrics_top"] = topInspectionNodeMetrics(nm, 5)
				out["node_metrics_top_coverage"] = evidenceCoverage(len(nm), min(5, len(nm)), "usage_desc")
			} else {
				out["node_metrics_error"] = merr.Error()
			}
		}
	}
	targetCluster := cluster
	if dec != nil && dec.Scope != nil {
		targetCluster = dec.queryCluster()
	}
	if dec == nil || dec.Scope == nil || dec.CanClusterPerm("cluster.node.read") || dec.CanClusterPerm("monitor.observability.read") {
		if usage, uerr := GetNodeUsageForCluster(targetCluster); uerr == nil {
			out["vm_node_usage_top"] = topInspectionVMNodeUsage(usage, 5)
			out["vm_node_usage_top_coverage"] = evidenceCoverage(len(usage), min(5, len(usage)), "usage_desc")
		} else {
			out["vm_node_usage_error"] = uerr.Error()
		}
		if disk, derr := GetDiskUsageForCluster(targetCluster, ""); derr == nil && disk != nil {
			out["disk_usage"] = summarizeInspectionDiskUsage(disk, 5)
		} else if derr != nil {
			out["disk_usage_error"] = derr.Error()
		}
	}
	if ok, _ := out["k8s_connected"].(bool); !ok && out["vm_node_usage_top"] == nil && out["disk_usage"] == nil {
		out["available"] = false
	}
	return out
}

func summarizeInspectionNodes(nodes []corev1.Node) map[string]any {
	var ready, notReady, unschedulable, pressure, abnormalCount int
	abnormal := make([]map[string]any, 0)
	for i := range nodes {
		n := &nodes[i]
		isReady := false
		var pressures []string
		for _, cond := range n.Status.Conditions {
			switch cond.Type {
			case corev1.NodeReady:
				isReady = cond.Status == corev1.ConditionTrue
			case corev1.NodeMemoryPressure, corev1.NodeDiskPressure, corev1.NodePIDPressure, corev1.NodeNetworkUnavailable:
				if cond.Status == corev1.ConditionTrue {
					pressures = append(pressures, string(cond.Type))
				}
			}
		}
		if isReady {
			ready++
		} else {
			notReady++
		}
		if n.Spec.Unschedulable {
			unschedulable++
		}
		if len(pressures) > 0 {
			pressure++
		}
		if !isReady || n.Spec.Unschedulable || len(pressures) > 0 {
			abnormalCount++
			if len(abnormal) >= 8 {
				continue
			}
			abnormal = append(abnormal, map[string]any{
				"name": n.Name, "ready": isReady, "unschedulable": n.Spec.Unschedulable, "pressures": nonNilStrings(pressures),
			})
		}
	}
	return map[string]any{
		"total": len(nodes), "ready": ready, "not_ready": notReady,
		"unschedulable": unschedulable, "pressure_nodes": pressure, "abnormal_nodes": abnormal,
		"abnormal_nodes_coverage": evidenceCoverage(abnormalCount, len(abnormal), "abnormal"),
	}
}

func topInspectionNodeMetrics(items []NodeMetric, limit int) []NodeMetric {
	cp := make([]NodeMetric, len(items))
	copy(cp, items)
	sort.Slice(cp, func(i, j int) bool {
		mI, mJ := maxInt(cp[i].CPUPercent, cp[i].MemPercent), maxInt(cp[j].CPUPercent, cp[j].MemPercent)
		if mI != mJ {
			return mI > mJ
		}
		return cp[i].Name < cp[j].Name
	})
	if len(cp) > limit {
		cp = cp[:limit]
	}
	return cp
}

func topInspectionVMNodeUsage(items []NodeUsage, limit int) []NodeUsage {
	cp := make([]NodeUsage, len(items))
	copy(cp, items)
	sort.Slice(cp, func(i, j int) bool {
		mI := max(cp[i].CPUPercent, cp[i].MemPercent)
		mJ := max(cp[j].CPUPercent, cp[j].MemPercent)
		if mI != mJ {
			return mI > mJ
		}
		return cp[i].IP < cp[j].IP
	})
	if len(cp) > limit {
		cp = cp[:limit]
	}
	return cp
}

func summarizeInspectionDiskUsage(disk *DiskUsageResponse, limit int) map[string]any {
	highHosts := 0
	cp := append([]HostDiskUsage{}, disk.Hosts...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].MaxUsagePercent > cp[j].MaxUsagePercent })
	topHosts := make([]map[string]any, 0, minInt(limit, len(cp)))
	for i, h := range cp {
		if h.MaxUsagePercent >= 80 {
			highHosts++
		}
		if i < limit {
			topMount := ""
			if len(h.Partitions) > 0 {
				topMount = h.Partitions[0].Mountpoint
			}
			topHosts = append(topHosts, map[string]any{
				"ip": h.IP, "max_pct": h.MaxUsagePercent, "top_mount": topMount, "part_count": len(h.Partitions),
			})
		}
	}
	return map[string]any{"total_hosts": disk.TotalHosts, "high_disk_hosts": highHosts, "top_hosts": topHosts,
		"top_hosts_coverage": evidenceCoverage(disk.TotalHosts, len(topHosts), "usage_desc")}
}

func collectInspectionWorkloadsDomain(ctx context.Context, window string) map[string]any {
	period := newInspectionPeriod(window, time.Now())
	out := map[string]any{"available": true}
	k8sClient, cs, cluster, err := getInspectionK8sClient(ctx)
	if err != nil {
		out["k8s_connected"], out["k8s_error"] = false, err.Error()
	} else {
		out["k8s_connected"] = true
		collectWorkloadsK8sParts(ctx, k8sClient, cs, cluster, out, period)
	}
	out["oom"] = collectInspectionOOMSummary(ctx, period)
	return out
}

func collectWorkloadsK8sParts(ctx context.Context, k8sClient kubernetes.Interface, cs *kubernetes.Clientset, cluster string, out map[string]any, period inspectionPeriod) {
	dec := mcpAuthzDecisionFromContext(ctx)
	synced := cluster != "" && InformerMgr.IsSynced(cluster)
	allPodNS, allowedPodNS := dec.FilterNamespacesByPerm("pod.read")
	if dec == nil || dec.Scope == nil || allPodNS || len(allowedPodNS) > 0 {
		var pods []corev1.Pod
		if synced {
			if resp, err := Pod.GetPodsWithOptions(cs, PodListOptions{}); err == nil && resp != nil {
				pods = resp.Items
			}
		}
		if pods == nil {
			if list, err := k8sClient.CoreV1().Pods("").List(ctx, metav1.ListOptions{}); err == nil && list != nil {
				pods = list.Items
			} else if err != nil {
				out["pods_error"] = err.Error()
			}
		}
		if pods != nil {
			if dec != nil && dec.Scope != nil && !allPodNS {
				filteredPods := make([]corev1.Pod, 0, len(pods))
				for i := range pods {
					if stringSliceContains(allowedPodNS, pods[i].Namespace) {
						filteredPods = append(filteredPods, pods[i])
					}
				}
				pods = filteredPods
			}
			out["pods"] = summarizeInspectionPods(pods, period)
		}
	} else {
		out["pods_error"] = "权限不足: 缺少 pod.read 权限"
	}

	allWLNS, allowedWLNS := dec.FilterNamespacesByPerm("workload.read")
	if dec == nil || dec.Scope == nil || allWLNS || len(allowedWLNS) > 0 {
		var deploys []appsv1.Deployment
		var dErr error
		if synced {
			if resp, err := Deployment.GetDeployments(cs, "", "", 0, 0); err == nil && resp != nil {
				deploys = resp.Items
			} else {
				dErr = err
			}
		} else if list, err := k8sClient.AppsV1().Deployments("").List(ctx, metav1.ListOptions{}); err != nil {
			dErr = err
		} else if list != nil {
			deploys = list.Items
		}
		if dErr != nil {
			out["deployments_error"] = dErr.Error()
		} else if deploys != nil {
			if dec != nil && dec.Scope != nil && !allWLNS {
				filteredDeploys := make([]appsv1.Deployment, 0, len(deploys))
				for i := range deploys {
					if stringSliceContains(allowedWLNS, deploys[i].Namespace) {
						filteredDeploys = append(filteredDeploys, deploys[i])
					}
				}
				deploys = filteredDeploys
			}
			out["deployments"] = summarizeInspectionDeployments(deploys)
		}
	} else {
		out["deployments_error"] = "权限不足: 缺少 workload.read 权限"
	}

	allEventNS, allowedEventNS := dec.FilterNamespacesByPerm("event.read")
	if !allEventNS && len(allowedEventNS) == 0 {
		out["events_error"] = "权限不足: 缺少 event.read 权限"
		return
	}
	filter := EventListFilter{Type: "Warning", Limit: math.MaxInt}
	if !allEventNS {
		filter.AllowedNamespaces = allowedEventNS
	}
	if evResp, eerr := Event.GetEventsWithFilter(ctx, k8sClient, filter); eerr == nil && evResp != nil {
		out["warning_events"] = summarizeInspectionWarningEvents(evResp.Items, period)
	} else if eerr != nil {
		out["events_error"] = eerr.Error()
	}
}

func summarizeInspectionWarningEvents(events []EventItem, period inspectionPeriod) map[string]any {
	warnings := make([]map[string]any, 0)
	count := 0
	for _, ev := range events {
		if ev.Type != "Warning" {
			continue
		}
		if ts, err := time.Parse(time.RFC3339, ev.LastTimestamp); err != nil || !period.contains(ts) {
			continue
		}
		count++
		if len(warnings) < 6 {
			warnings = append(warnings, map[string]any{
				"namespace": ev.Namespace, "object": ev.Object, "reason": ev.Reason,
				"count": ev.Count, "message": truncateInspectionRunes(ev.Message, 90), "last_ts": ev.LastTimestamp,
			})
		}
	}
	return map[string]any{"count": count, "items": warnings, "items_coverage": evidenceCoverage(count, len(warnings), "retained_warning_latest")}
}

func collectInspectionOOMSummary(ctx context.Context, period inspectionPeriod) map[string]any {
	dec := mcpAuthzDecisionFromContext(ctx)
	allOOM, allowedOOM := dec.FilterNamespacesByPerm("oom.read")
	if dec != nil && dec.Scope != nil && !allOOM && len(allowedOOM) == 0 {
		return map[string]any{"available": false, "error": "权限不足: 缺少 oom.read 权限", "recent_dumps": []map[string]any{}}
	}
	oomInfo := map[string]any{"auto_dump_enabled": LogOOMAutoDump != nil, "recent_dumps": []map[string]any{}}
	if LogOOMAutoDump != nil {
		st := LogOOMAutoDump.GetStatus()
		oomInfo["auto_dump_running"] = st["status"] == "running"
	}
	if OOMDump != nil {
		queryCluster := ""
		if dec != nil {
			// 巡检按目标集群统计，不将全局管理员可见的未署名转储归给当前集群。
			queryCluster = dec.EffCluster
		}
		recs, complete, err := agentOOMRecords(ctx, dec, queryCluster, "", "")
		if err != nil {
			return map[string]any{"available": false, "error": "读取 OOM 转储失败"}
		}
		inWindow := recs[:0]
		for _, rec := range recs {
			if period.contains(rec.OccurredAt) {
				inWindow = append(inWindow, rec)
			}
		}
		recs = inWindow
		sort.Slice(recs, func(i, j int) bool { return recs[i].OccurredAt.After(recs[j].OccurredAt) })
		total := len(recs)
		if complete {
			oomInfo["total_dumps"] = total
		} else {
			oomInfo["observed_dumps"] = total
			total = -1
		}
		recent := make([]map[string]any, 0, minInt(5, len(recs)))
		for i, safe := range recs {
			if i >= 5 {
				break
			}
			recent = append(recent, map[string]any{
				"id": safe.ID, "namespace": safe.Namespace, "pod": safe.PodName, "service": safe.ServiceName,
				"dump_type": safe.DumpType, "status": safe.Status, "occurred_at": safe.OccurredAt.UTC().Format(time.RFC3339),
			})
		}
		oomInfo["recent_dumps"] = recent
		oomInfo["recent_dumps_coverage"] = evidenceCoverage(total, len(recent), "latest")
	}
	return oomInfo
}

func summarizeInspectionDeployments(deploys []appsv1.Deployment) map[string]any {
	degraded := make([]map[string]any, 0)
	for i := range deploys {
		d := &deploys[i]
		desired := int32(1)
		if d.Spec.Replicas != nil {
			desired = *d.Spec.Replicas
		}
		if desired > 0 && d.Status.AvailableReplicas < desired {
			degraded = append(degraded, map[string]any{
				"namespace": d.Namespace, "name": d.Name, "desired": desired,
				"available": d.Status.AvailableReplicas, "ready": d.Status.ReadyReplicas,
			})
		}
	}
	totalDegraded := len(degraded)
	if len(degraded) > 5 {
		degraded = degraded[:5]
	}
	return map[string]any{"total": len(deploys), "degraded_count": totalDegraded, "degraded": degraded, "degraded_coverage": evidenceCoverage(totalDegraded, len(degraded), "degraded")}
}

func summarizeInspectionPods(pods []corev1.Pod, period inspectionPeriod) map[string]any {
	var running, succeeded, pending, failed, unhealthy int
	highRestart := &highRestartStats{Window: period.window, Zone: inspectionBeijing.String(), Dates: map[string]int{}}
	var recentPods, recentOOMPods int
	type podIssue struct {
		ns, name, phase, ready, reason string
		restarts                       int32
		score                          int
		last                           *inspectionTermination
	}
	issues := make([]podIssue, 0)
	for i := range pods {
		p := &pods[i]
		readyCnt, totalCnt := PodReadyAndTotalCounts(p)
		restarts := PodTotalRestarts(p)
		reason := extractPodIssueReason(p)
		last := lastInspectionTermination(p, period)
		recent := last != nil && last.InWindow
		if recent {
			recentPods++
			if last.Reason == "OOMKilled" {
				recentOOMPods++
			}
		}
		abnormal, highRestartOnly, score := false, false, 0
		switch p.Status.Phase {
		case corev1.PodRunning:
			running++
			if totalCnt > 0 && readyCnt < totalCnt {
				abnormal, score = true, 80
			} else if restarts >= 3 {
				highRestartOnly, score = true, 40
				if reason == "" {
					reason = "累计高重启(已就绪)"
				}
			}
		case corev1.PodSucceeded:
			succeeded++
		case corev1.PodPending:
			pending++
			abnormal, score = true, 90
		case corev1.PodFailed:
			failed++
			abnormal, score = true, 100
		default:
			abnormal, score = true, 70
		}
		if abnormal {
			unhealthy++
		} else if highRestartOnly {
			highRestart.add(p, period)
		}
		if recent {
			score += 110
			if last.Reason == "OOMKilled" {
				score += 120
			}
		}
		if abnormal || highRestartOnly || recent {
			issues = append(issues, podIssue{
				last: last,
				ns:   p.Namespace, name: p.Name, phase: string(p.Status.Phase),
				ready: fmt.Sprintf("%d/%d", readyCnt, totalCnt), restarts: restarts, reason: reason, score: score,
			})
		}
	}
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].score != issues[j].score {
			return issues[i].score > issues[j].score
		}
		if issues[i].restarts != issues[j].restarts {
			return issues[i].restarts > issues[j].restarts
		}
		return issues[i].name < issues[j].name
	})
	top := make([]map[string]any, 0, minInt(10, len(issues)))
	for i, it := range issues {
		if i >= 10 {
			break
		}
		sample := map[string]any{
			"namespace": it.ns, "name": it.name, "phase": it.phase, "ready": it.ready, "restarts": it.restarts, "reason": it.reason,
		}
		if it.last != nil {
			sample["last_termination"] = it.last
			sample["recent_termination"] = it.last.InWindow
		}
		top = append(top, sample)
	}
	return map[string]any{
		"total": len(pods), "running": running, "succeeded": succeeded, "pending": pending, "failed": failed,
		"unhealthy_count": unhealthy, "high_restart_count": highRestart.Total, "high_restart": highRestart, "unhealthy_sample": top,
		"unhealthy_sample_coverage": evidenceCoverage(len(issues), len(top), "severity_desc"),
		"recent_termination_pods":   recentPods, "recent_oom_pods": recentOOMPods,
	}
}

func extractPodIssueReason(p *corev1.Pod) string {
	for _, cs := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return cs.State.Waiting.Reason
		}
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 && cs.State.Terminated.Reason != "" {
			return cs.State.Terminated.Reason
		}
	}
	return ""
}

func collectInspectionAlertsDomain(ctx context.Context, _ string) map[string]any {
	dec := mcpAuthzDecisionFromContext(ctx)
	if dec != nil && dec.Scope != nil && !dec.CanClusterPerm("alert.read") {
		return map[string]any{"available": false, "error": "权限不足: 缺少 alert.read 权限", "items": []map[string]any{}}
	}
	if AlertPipe == nil {
		return map[string]any{"available": false, "error": "告警管道未初始化", "items": []map[string]any{}}
	}
	active := dec.FilterAlerts(AlertPipe.ActiveAlerts())
	var firing, silenced, inhibited, critical, warning, info int
	items := make([]map[string]any, 0, minInt(10, len(active)))
	for _, a := range active {
		switch a.Status {
		case "firing":
			firing++
			// 仅统计未静默/未抑制的 Firing 告警严重度，避免已静默告警误计入 Critical/Warning 扣分
			switch strings.ToLower(a.Labels["severity"]) {
			case "critical":
				critical++
			case "warning":
				warning++
			case "info":
				info++
			}
		case "silenced":
			silenced++
		case "inhibited":
			inhibited++
		}
		if a.Status == "firing" && len(items) < 10 {
			items = append(items, map[string]any{
				"alertname": a.Labels["alertname"], "severity": a.Labels["severity"], "namespace": a.Labels["namespace"],
				"instance":  firstNonEmpty(a.Labels["pod"], a.Labels["instance"], a.Labels["path"]),
				"starts_at": a.StartsAt.UTC().Format(time.RFC3339),
				"summary":   truncateInspectionRunes(firstNonEmpty(a.Annotations["summary"], a.Annotations["description"]), 90),
			})
		}
	}
	return map[string]any{
		"available": true, "total": len(active), "firing": firing, "silenced": silenced, "inhibited": inhibited,
		"critical": critical, "warning": warning, "info": info, "items": items, "items_coverage": evidenceCoverage(firing, len(items), "firing"),
	}
}

func collectInspectionSLAAPMDomain(ctx context.Context, window string) map[string]any {
	sla := collectInspectionSLASection(ctx, window)
	apmOut := collectInspectionAPMSection(ctx, window)
	slaOK, _ := sla["available"].(bool)
	apmOK, _ := apmOut["available"].(bool)
	return map[string]any{"available": slaOK || apmOK, "sla": sla, "apm": apmOut}
}

func collectInspectionSLASection(ctx context.Context, window string) map[string]any {
	dec := mcpAuthzDecisionFromContext(ctx)
	if dec != nil && dec.Scope != nil && !dec.IsSuperAdmin && !dec.isSystem() {
		def := NormalizeClusterForRBAC("")
		if !dec.CanClusterPerm("monitor.sla.read") || (def != "" && dec.EffCluster != "" && dec.EffCluster != def) {
			return map[string]any{"available": false, "error": "权限不足: 缺少默认集群 monitor.sla.read 权限"}
		}
	}
	ch := GetClickHouse()
	if ch == nil {
		return map[string]any{"available": false, "error": "ClickHouse 未连接"}
	}
	sla := map[string]any{"available": true}
	var (
		overview *MonitorOverview
		errPaths []map[string]any
	)
	if ov, err := ch.GetOverviewContext(ctx, "", "", window); err == nil && ov != nil {
		overview = ov
		sla["overview"] = map[string]any{
			"total_requests": ov.TotalRequests, "availability_pct": ov.Availability * 100, "error_rate_pct": ov.ErrorRate * 100,
			"p95_ms": ov.LatencyP95 * 1000, "p99_ms": ov.LatencyP99 * 1000,
			"error_budget_remain_pct": ov.ErrorBudgetRemaining * 100, "burn_rate": ov.BurnRate,
		}
	} else if err != nil {
		sla["overview_error"] = err.Error()
	}
	if top, err := ch.GetTopContext(ctx, "", "", window); err == nil && top != nil {
		slow := make([]map[string]any, 0, minInt(5, len(top.SlowPaths)))
		for i, it := range top.SlowPaths {
			if i >= 5 {
				break
			}
			slow = append(slow, map[string]any{
				"path": it.Path, "count": it.Count, "p95_ms": it.P95Latency * 1000, "error_rate_pct": it.ErrorRate * 100,
			})
		}
		errPaths = make([]map[string]any, 0, minInt(5, len(top.ErrorPaths)))
		for i, it := range top.ErrorPaths {
			if i >= 5 {
				break
			}
			errPaths = append(errPaths, map[string]any{
				"path": it.Path, "count": it.Count, "error_count": it.ErrorCount, "error_rate_pct": it.ErrorRate * 100,
			})
		}
		sla["top_slow_paths"], sla["top_error_paths"] = slow, errPaths
		sla["top_slow_paths_coverage"] = evidenceCoverage(-1, len(slow), "top_slow")
		sla["top_error_paths_coverage"] = evidenceCoverage(-1, len(errPaths), "top_errors")
	} else if err != nil {
		sla["top_error"] = err.Error()
	}
	enrichInspectionSLASection(ctx, ch, window, overview, errPaths, sla)
	if paths, ok := sla["top_5xx_paths"].([]map[string]any); ok {
		sla["top_5xx_paths_coverage"] = evidenceCoverage(-1, len(paths), "top_5xx")
	}
	if domains, err := ch.GetMonitorDomainsContext(ctx); err == nil {
		sla["domain_count"] = len(domains)
		sla["domains_sample_coverage"] = evidenceCoverage(len(domains), min(8, len(domains)), "first")
		if len(domains) > 8 {
			domains = domains[:8]
		}
		sla["domains_sample"] = nonNilStrings(domains)
	}
	return sla
}

func collectInspectionAPMSection(ctx context.Context, window string) map[string]any {
	dec := mcpAuthzDecisionFromContext(ctx)
	cluster := ""
	allApmNS := true
	var allowedApmNS []string
	if dec != nil && dec.Scope != nil {
		cluster = dec.queryCluster()
		hasObs := dec.CanClusterPerm("monitor.observability.read")
		allWL, allowedWL := dec.FilterNamespacesByPerm("workload.read")
		if !hasObs && !allWL && len(allowedWL) == 0 {
			return map[string]any{"available": false, "error": "权限不足: 缺少 workload.read 或 monitor.observability.read 权限"}
		}
		if hasObs {
			allApmNS, allowedApmNS = dec.FilterNamespacesByPerm("")
		} else {
			allApmNS, allowedApmNS = allWL, allowedWL
		}
	}
	apm := GetApmService()
	if apm == nil {
		return map[string]any{"available": false, "error": "APM 服务未初始化"}
	}
	st := apm.GetStatus(ctx, cluster)
	apmOut := map[string]any{
		"available": st.MetricsReady, "metrics_ready": st.MetricsReady, "clickhouse_ready": st.ClickhouseReady,
	}
	if appsResp, err := apm.GetApplications(ctx, cluster, "now-"+window, "now"); err == nil {
		if dec != nil && dec.Scope != nil && !allApmNS {
			appsResp = FilterApmApplicationsByNamespaces(appsResp, allowedApmNS)
		}
		apmOut["summary"] = appsResp.Summary
		var graph CorootServiceMapResponse
		// 只在上游严重异常时读取一次同窗口拓扑。额外查询失败仍保留矩阵证据。
		for _, app := range appsResp.Items {
			if app.Metrics.Upstreams.Status != "critical" {
				continue
			}
			mapCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			graph, err = apm.GetServiceMap(mapCtx, cluster, "now-"+window, "now")
			cancel()
			if err != nil {
				graph = CorootServiceMapResponse{}
				apmOut["upstreams_unavailable"] = true
			} else if !allApmNS {
				graph = FilterApmServiceMapByNamespaces(graph, allowedApmNS)
			}
			break
		}
		abnormal := inspectionAbnormalApps(appsResp.Items, graph)
		count := 0
		for _, app := range appsResp.Items {
			if app.Status == "critical" || app.Status == "warning" || app.HasLogErrors {
				count++
			}
		}
		apmOut["abnormal_apps"] = abnormal
		apmOut["abnormal_apps_coverage"] = evidenceCoverage(count, len(abnormal), "critical_first")
	} else {
		apmOut["apps_error"] = err.Error()
	}
	return apmOut
}

func collectInspectionBackupHostsDomain(ctx context.Context, window string) map[string]any {
	dec := mcpAuthzDecisionFromContext(ctx)
	backup := collectInspectionBackupSection(ctx)
	bOK, _ := backup["available"].(bool)
	if dec != nil && dec.Scope != nil && !dec.CanReadPlatformHost() {
		return map[string]any{"available": bOK, "backup": backup}
	}
	hostsOut := collectInspectionHostsSection(newInspectionPeriod(window, time.Now()))
	hOK, _ := hostsOut["available"].(bool)
	return map[string]any{"available": bOK || hOK, "backup": backup, "hosts": hostsOut}
}

func collectInspectionBackupSection(ctx context.Context) map[string]any {
	dec := mcpAuthzDecisionFromContext(ctx)
	cluster := ""
	if dec != nil && dec.Scope != nil {
		cluster = dec.queryCluster()
		if !dec.IsSuperAdmin && !dec.isSystem() {
			allVelero, _ := dec.FilterNamespacesByPerm("velero.read")
			if !dec.CanClusterPerm("velero.read") && !allVelero {
				return map[string]any{"available": false, "error": "权限不足: 缺少 velero.read 权限"}
			}
		}
	}
	dyn, err := Velero.GetDyn(cluster)
	if err != nil {
		return map[string]any{"available": false, "error": err.Error()}
	}
	backup := map[string]any{"available": true}
	if schedules, serr := Velero.ListSchedulesContext(ctx, dyn); serr == nil {
		paused := 0
		for _, sc := range schedules {
			if sc.Paused {
				paused++
			}
		}
		backup["total_schedules"], backup["paused_schedules"] = len(schedules), paused
	} else {
		backup["schedules_error"] = serr.Error()
	}
	if backups, berr := Velero.ListBackupsContext(ctx, dyn, ""); berr == nil {
		cutoff := time.Now().Add(-24 * time.Hour)
		var successes []string
		failedRecent := make([]map[string]any, 0)
		failedCount := 0
		for _, b := range backups {
			switch b.Phase {
			case "Completed":
				if b.CompletedAt != "" {
					successes = append(successes, b.CompletedAt)
				}
			case "Failed", "PartiallyFailed":
				if t, terr := time.Parse(time.RFC3339, b.CreatedAt); terr == nil && t.After(cutoff) {
					failedCount++
					if len(failedRecent) < 5 {
						failedRecent = append(failedRecent, map[string]any{
							"name": b.Name, "schedule": b.ScheduleName, "phase": b.Phase, "errors": b.Errors, "created_at": b.CreatedAt,
						})
					}
				}
			}
		}
		sort.Strings(successes)
		if len(successes) > 0 {
			backup["last_success_at"] = successes[len(successes)-1]
		}
		backup["total_backups"], backup["failed_recent_24h"], backup["failed_recent_items"] = len(backups), failedCount, failedRecent
		backup["failed_recent_items_coverage"] = evidenceCoverage(failedCount, len(failedRecent), "failed_24h")
	} else {
		backup["backups_error"] = berr.Error()
	}
	if bsls, lerr := Velero.ListStorageLocationsContext(ctx, dyn); lerr == nil {
		unhealthy := make([]string, 0)
		for _, l := range bsls {
			if !strings.EqualFold(l.Phase, "Available") {
				unhealthy = append(unhealthy, fmt.Sprintf("%s(%s)", l.Name, l.Phase))
			}
		}
		backup["unhealthy_locations"] = unhealthy
	}
	return backup
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func truncateInspectionRunes(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 || s == "" {
		return s
	}
	if rs := []rune(s); len(rs) > maxLen {
		return string(rs[:maxLen]) + "…"
	}
	return s
}
