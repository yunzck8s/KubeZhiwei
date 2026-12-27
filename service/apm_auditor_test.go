package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestApmAuditor_DualTrackStatusAndApplicationDetail(t *testing.T) {
	w := &ApmWorld{
		Cluster:      "TST-1",
		MetricsReady: true,
		Nodes: map[string]*ApmWorldNode{
			"node-1": {Name: "node-1", CPUUsagePct: 45.0},
		},
		Apps: map[string]*ApmAppSnapshot{
			"TST-1:prod:Deployment:healthy-with-logs": {
				ID:              "TST-1:prod:Deployment:healthy-with-logs",
				Cluster:         "TST-1",
				Namespace:       "prod",
				Kind:            "Deployment",
				Name:            "healthy-with-logs",
				Category:        "application",
				TierHint:        "application",
				DesiredReplicas: 2,
				ReadyInstances:  2,
				InboundRPS:      20.0,
				InboundErrorRPS: 0.0,
				InboundP95Ms:    45.0,
				LogErrorCount:   8,
				HasMetrics:      true,
				Instances: []*ApmInstanceSnapshot{
					{ID: "prod/pod-1", Name: "pod-1", PodName: "pod-1", NodeName: "node-1", Phase: "Running", Ready: true, Restarts: 1, CPUUsageCores: 0.2, CPULimitCores: 1.0, MemRSSBytes: 256 * 1024 * 1024, MemLimitBytes: 1024 * 1024 * 1024},
					{ID: "prod/pod-2", Name: "pod-2", PodName: "pod-2", NodeName: "node-1", Phase: "Running", Ready: true, Restarts: 0, CPUUsageCores: 0.25, CPULimitCores: 1.0, MemRSSBytes: 300 * 1024 * 1024, MemLimitBytes: 1024 * 1024 * 1024},
				},
			},
			"TST-1:prod:StatefulSet:redis": {
				ID:              "TST-1:prod:StatefulSet:redis",
				Cluster:         "TST-1",
				Namespace:       "prod",
				Kind:            "StatefulSet",
				Name:            "redis",
				Category:        "application",
				TierHint:        "datastore",
				DesiredReplicas: 1,
				ReadyInstances:  0, // 0/1 实例宕机 -> critical
				Instances: []*ApmInstanceSnapshot{
					{ID: "prod/redis-0", Name: "redis-0", PodName: "redis-0", NodeName: "node-1", Phase: "Pending", Ready: false, WaitingReason: "CrashLoopBackOff"},
				},
			},
			"TST-1:prod:CronJob:batch-sync": {
				ID:              "TST-1:prod:CronJob:batch-sync",
				Cluster:         "TST-1",
				Namespace:       "prod",
				Kind:            "CronJob",
				Name:            "batch-sync",
				Category:        "application",
				IsBatchIsolated: true,
				DesiredReplicas: 1,
				ReadyInstances:  1,
			},
		},
		Edges: map[string]*ApmEdgeSnapshot{
			"TST-1:prod:Deployment:healthy-with-logs->TST-1:prod:StatefulSet:redis": {
				ID:            "TST-1:prod:Deployment:healthy-with-logs->TST-1:prod:StatefulSet:redis",
				SourceID:      "TST-1:prod:Deployment:healthy-with-logs",
				TargetID:      "TST-1:prod:StatefulSet:redis",
				Protocols:     map[string]struct{}{"redis": {}},
				TotalRPS:      5.0,
				ErrorRPS:      0.0,
				P95LatencyMs:  2.5,
				TxBytesPerSec: 4096,
				RxBytesPerSec: 8192,
			},
		},
	}

	smap := AuditWorldServiceMap(w, true)
	if smap.Summary.NodeCount != 2 {
		t.Fatalf("孤立 CronJob 应从 ServiceMap 过滤，期望 2 个节点, got %d", smap.Summary.NodeCount)
	}
	for _, nd := range smap.Nodes {
		if nd.ID == "TST-1:prod:Deployment:healthy-with-logs" && nd.Status != "ok" {
			t.Fatalf("核心可用性健康的服务在拓扑上不应被历史日志染黄: got status=%s", nd.Status)
		}
		if nd.ID == "TST-1:prod:StatefulSet:redis" && nd.Status != "critical" {
			t.Fatalf("0/1 就绪实例应在拓扑上标记 critical: got status=%s", nd.Status)
		}
	}

	appsResp := AuditWorldApplications(w, true)
	if appsResp.Summary.Total != 3 || appsResp.Summary.Critical != 1 || appsResp.Summary.LogErrors != 1 {
		t.Fatalf("应用全景汇总不符: %+v", appsResp.Summary)
	}
	var healthyRow *CorootApplicationItem
	for i := range appsResp.Items {
		if appsResp.Items[i].ID == "TST-1:prod:Deployment:healthy-with-logs" {
			healthyRow = &appsResp.Items[i]
			break
		}
	}
	if healthyRow == nil || !healthyRow.HasLogErrors || healthyRow.Metrics.Logs.Value != "8 错误" || healthyRow.Metrics.Restarts.Value != "1 次" {
		t.Fatalf("12 维指标单元格未保留日志与重启提示: %+v", healthyRow)
	}

	// 验证单应用详情：0 入向流量应用的 SLO 页签状态为 unknown（供前端智能默认切到 Instances）
	detail, err := BuildApplicationDetail(
		context.Background(),
		w,
		nil,
		"TST-1:prod:StatefulSet:redis",
		time.Unix(1699996400, 0),
		time.Unix(1700000000, 0),
		time.Minute,
		true,
	)
	if err != nil {
		t.Fatalf("BuildApplicationDetail 失败: %v", err)
	}
	if len(detail.Nodes) != 2 || len(detail.Edges) != 1 || len(detail.Reports) != 7 {
		t.Fatalf("详情微拓扑或 7 大巡检页签数量不符: nodes=%d edges=%d reports=%d", len(detail.Nodes), len(detail.Edges), len(detail.Reports))
	}
	if detail.Reports[0].Name != "SLO" || detail.Reports[0].Status != "unknown" {
		t.Fatalf("无入向流量的应用 SLO 报告状态应为 unknown: %+v", detail.Reports[0])
	}
	if detail.Reports[1].Name != "Instances" || detail.Reports[1].Status != "critical" {
		t.Fatalf("Instances 报告状态应为 critical: %+v", detail.Reports[1])
	}
}

func TestBuildApplicationDetail_NeverSerializesNullSlicesAcrossAllSevenReports(t *testing.T) {
	w := &ApmWorld{
		Cluster:      "TST-1",
		MetricsReady: true,
		Nodes:        map[string]*ApmWorldNode{},
		Apps: map[string]*ApmAppSnapshot{
			"TST-1:otel-demo:Deployment:agent": {
				ID:              "TST-1:otel-demo:Deployment:agent",
				Cluster:         "TST-1",
				Namespace:       "otel-demo",
				Kind:            "Deployment",
				Name:            "agent",
				Category:        "application",
				DesiredReplicas: 1,
				ReadyInstances:  1,
			},
			"TST-1:external:ExternalService:api.openai.com": {
				ID:       "TST-1:external:ExternalService:api.openai.com",
				Cluster:  "TST-1",
				Kind:     "ExternalService",
				Name:     "api.openai.com",
				External: true,
			},
			"TST-1:otel-demo:Deployment:isolated-go": {
				ID:              "TST-1:otel-demo:Deployment:isolated-go",
				Cluster:         "TST-1",
				Namespace:       "otel-demo",
				Kind:            "Deployment",
				Name:            "isolated-go",
				Category:        "application",
				RuntimeKind:     "go",
				DesiredReplicas: 1,
				ReadyInstances:  1,
			},
			"TST-1:otel-demo:Deployment:isolated-jvm": {
				ID:              "TST-1:otel-demo:Deployment:isolated-jvm",
				Cluster:         "TST-1",
				Namespace:       "otel-demo",
				Kind:            "Deployment",
				Name:            "isolated-jvm",
				Category:        "application",
				RuntimeKind:     "jvm",
				DesiredReplicas: 1,
				ReadyInstances:  1,
			},
		},
		Edges: map[string]*ApmEdgeSnapshot{
			"e1": {
				ID:       "e1",
				SourceID: "TST-1:otel-demo:Deployment:agent",
				TargetID: "TST-1:external:ExternalService:api.openai.com",
			},
		},
	}

	for _, targetAppID := range []string{
		"TST-1:otel-demo:Deployment:agent",
		"TST-1:otel-demo:Deployment:isolated-go",
		"TST-1:otel-demo:Deployment:isolated-jvm",
	} {
		detail, err := BuildApplicationDetail(
			context.Background(),
			w,
			nil,
			targetAppID,
			time.Unix(1699996400, 0),
			time.Unix(1700000000, 0),
			time.Minute,
			true,
		)
		if err != nil {
			t.Fatalf("BuildApplicationDetail(%s) 失败: %v", targetAppID, err)
		}

		raw, err := json.Marshal(detail)
		if err != nil {
			t.Fatalf("json.Marshal(%s) 失败: %v", targetAppID, err)
		}
		jsonStr := string(raw)
		for _, forbidden := range []string{
			`"widgets":null`,
			`"checks":null`,
			`"indicators":null`,
			`"instances":null`,
			`"nodes":null`,
			`"edges":null`,
			`"reports":null`,
		} {
			if strings.Contains(jsonStr, forbidden) {
				t.Fatalf("应用 %s JSON 序列化包含非法 null 数组字段 %s（会导致前端 .length 崩溃）: %s", targetAppID, forbidden, jsonStr)
			}
		}
	}
}

func TestApmAuditor_SubMillisecondLatencyAndInstancesMatrixIP(t *testing.T) {
	if got := formatDurationMsShort(0.04); got != "<0.1ms" {
		t.Fatalf("formatDurationMsShort(0.04) 期望 <0.1ms，实际 %q", got)
	}
	if got := formatDurationMsShort(0.35); got != "0.35ms" {
		t.Fatalf("formatDurationMsShort(0.35) 期望 0.35ms，实际 %q", got)
	}

	w := &ApmWorld{
		Cluster:      "TST-1",
		MetricsReady: true,
		Nodes: map[string]*ApmWorldNode{
			"master1": {Name: "master1", PrimaryIP: "10.0.0.155", IPs: []string{"10.0.0.155"}},
		},
		Apps: map[string]*ApmAppSnapshot{
			"TST-1:_:HostService:redis-6379": {
				ID:              "TST-1:_:HostService:redis-6379",
				Cluster:         "TST-1",
				Namespace:       "_",
				Kind:            "HostService",
				Name:            "redis-6379",
				Category:        "application",
				TierHint:        "datastore",
				Icon:            "redis",
				TechName:        "Redis",
				DesiredReplicas: 1,
				ReadyInstances:  1,
				ListenPorts:     []string{"16379", "6379"},
				Instances: []*ApmInstanceSnapshot{
					{
						ID:          "redis-6379@master1",
						Name:        "redis-6379@master1",
						NodeName:    "master1",
						PodIP:       "10.0.0.155",
						HostNetwork: true,
						Phase:       "Running",
						Ready:       true,
					},
				},
			},
		},
	}

	edge := buildMapEdge(&ApmEdgeSnapshot{
		ID:            "app->redis",
		SourceID:      "TST-1:prod:Deployment:app",
		TargetID:      "TST-1:_:HostService:redis-6379",
		TotalRPS:      18.4,
		NetRTTSeconds: 0.00004, // 0.04ms 亚毫秒内网 RTT
	})
	if edge.LatencyMs == nil || *edge.LatencyMs != 0.04 {
		t.Fatalf("亚毫秒 RTT 不应被 round1 抹为 0: got %v", edge.LatencyMs)
	}
	if !strings.Contains(edge.StatsLabel, "<0.1ms") {
		t.Fatalf("亚毫秒边 StatsLabel 应展示 <0.1ms，实际 %q", edge.StatsLabel)
	}

	detail, err := BuildApplicationDetail(
		context.Background(),
		w,
		nil,
		"TST-1:_:HostService:redis-6379",
		time.Unix(1699996400, 0),
		time.Unix(1700000000, 0),
		time.Minute,
		true,
	)
	if err != nil {
		t.Fatalf("BuildApplicationDetail 失败: %v", err)
	}
	if detail.Application.PrimaryEndpoint != "10.0.0.155:6379" {
		t.Fatalf("Application.PrimaryEndpoint 期望 10.0.0.155:6379，实际 %q", detail.Application.PrimaryEndpoint)
	}
	var instReport *CorootAppReport
	for i := range detail.Reports {
		if detail.Reports[i].Name == "Instances" {
			instReport = &detail.Reports[i]
			break
		}
	}
	if instReport == nil || len(instReport.Widgets) == 0 || instReport.Widgets[0].Table == nil || len(instReport.Widgets[0].Table.Rows) != 1 {
		t.Fatalf("Instances 巡检矩阵表缺失: %+v", instReport)
	}
	gotIPCell := instReport.Widgets[0].Table.Rows[0].Cells[3].Text
	if gotIPCell != "10.0.0.155" {
		t.Fatalf("实例运行矩阵「实例 IP」列期望 10.0.0.155，实际 %q", gotIPCell)
	}
}

func TestApmAuditor_ContractFieldsNoiseExclusionAndPeerSorting(t *testing.T) {
	w := &ApmWorld{
		Cluster:      "TST-SORT",
		MetricsReady: true,
		Nodes:        map[string]*ApmWorldNode{},
		Apps: map[string]*ApmAppSnapshot{
			"TST-SORT:biz:Deployment:api": {
				ID: "TST-SORT:biz:Deployment:api", Cluster: "TST-SORT", Namespace: "biz", Kind: "Deployment", Name: "api",
				Category: "application", TierHint: "application", Icon: "go", TechName: "Go", RuntimeKind: "go",
				DesiredReplicas: 1, ReadyInstances: 1,
			},
			"TST-SORT:biz:Deployment:aaa-low": {
				ID: "TST-SORT:biz:Deployment:aaa-low", Cluster: "TST-SORT", Namespace: "biz", Kind: "Deployment", Name: "aaa-low",
				Category: "application", TierHint: "application", Icon: "java", TechName: "Java", RuntimeKind: "jvm",
				DesiredReplicas: 1, ReadyInstances: 1,
			},
			"TST-SORT:biz:Deployment:zzz-high": {
				ID: "TST-SORT:biz:Deployment:zzz-high", Cluster: "TST-SORT", Namespace: "biz", Kind: "Deployment", Name: "zzz-high",
				Category: "application", TierHint: "datastore", Icon: "postgres", TechName: "PostgreSQL",
				DesiredReplicas: 1, ReadyInstances: 1,
			},
			"TST-SORT:biz:Deployment:mmm-err": {
				ID: "TST-SORT:biz:Deployment:mmm-err", Cluster: "TST-SORT", Namespace: "biz", Kind: "Deployment", Name: "mmm-err",
				Category: "application", TierHint: "application", Icon: "nodejs", TechName: "Node.js",
				DesiredReplicas: 1, ReadyInstances: 0,
			},
			"TST-SORT:vmks:DaemonSet:vmagent": {
				ID: "TST-SORT:vmks:DaemonSet:vmagent", Cluster: "TST-SORT", Namespace: "vmks", Kind: "DaemonSet", Name: "vmagent",
				Category: "monitoring", TierHint: "infra", Icon: "victoriametrics", TechName: "VictoriaMetrics",
				DesiredReplicas: 1, ReadyInstances: 1,
			},
		},
		Edges: map[string]*ApmEdgeSnapshot{
			"TST-SORT:biz:Deployment:api->TST-SORT:biz:Deployment:aaa-low": {
				ID: "TST-SORT:biz:Deployment:api->TST-SORT:biz:Deployment:aaa-low",
				SourceID: "TST-SORT:biz:Deployment:api", TargetID: "TST-SORT:biz:Deployment:aaa-low",
				TotalRPS: 1.0,
			},
			"TST-SORT:biz:Deployment:api->TST-SORT:biz:Deployment:zzz-high": {
				ID: "TST-SORT:biz:Deployment:api->TST-SORT:biz:Deployment:zzz-high",
				SourceID: "TST-SORT:biz:Deployment:api", TargetID: "TST-SORT:biz:Deployment:zzz-high",
				TotalRPS: 120.0,
			},
			"TST-SORT:biz:Deployment:api->TST-SORT:biz:Deployment:mmm-err": {
				ID: "TST-SORT:biz:Deployment:api->TST-SORT:biz:Deployment:mmm-err",
				SourceID: "TST-SORT:biz:Deployment:api", TargetID: "TST-SORT:biz:Deployment:mmm-err",
				TotalRPS: 2.0, ErrorRPS: 0.5,
			},
			"TST-SORT:vmks:DaemonSet:vmagent->TST-SORT:biz:Deployment:api": {
				ID: "TST-SORT:vmks:DaemonSet:vmagent->TST-SORT:biz:Deployment:api",
				SourceID: "TST-SORT:vmks:DaemonSet:vmagent", TargetID: "TST-SORT:biz:Deployment:api",
				TotalRPS: 0.5, IsInfraNoise: true,
			},
		},
	}

	appsResp := AuditWorldApplications(w, true)
	var apiItem *CorootApplicationItem
	for i := range appsResp.Items {
		if appsResp.Items[i].ID == "TST-SORT:biz:Deployment:api" {
			apiItem = &appsResp.Items[i]
			break
		}
	}
	if apiItem == nil || apiItem.Tier != "application" || apiItem.SourceKind != "k8s" || apiItem.UpstreamCount != 1 || apiItem.DownstreamCount != 3 {
		t.Fatalf("CorootApplicationItem 契约字段不符: %+v", apiItem)
	}

	detail, err := BuildApplicationDetail(context.Background(), w, nil, "TST-SORT:biz:Deployment:api", time.Unix(1699996400, 0), time.Unix(1700000000, 0), time.Minute, true)
	if err != nil {
		t.Fatalf("BuildApplicationDetail 失败: %v", err)
	}
	if detail.Application.TechName != "Go" || detail.Application.RuntimeKind != "go" || detail.Application.SourceKind != "k8s" || detail.Application.Tier != "application" {
		t.Fatalf("CorootMapNode 契约字段未导出: %+v", detail.Application)
	}
	if len(detail.Edges) != 3 {
		t.Fatalf("BuildApplicationDetail 应默认剔除 is_infra_noise 监控边，期望 3 条边，实际 %d", len(detail.Edges))
	}
	// 排序断言：异常 mmm-err 第一、高流量 zzz-high 第二、低流量 aaa-low 第三
	if detail.Edges[0].Target != "TST-SORT:biz:Deployment:mmm-err" ||
		detail.Edges[1].Target != "TST-SORT:biz:Deployment:zzz-high" ||
		detail.Edges[2].Target != "TST-SORT:biz:Deployment:aaa-low" {
		t.Fatalf("BuildApplicationDetail 对端排序未按异常+流量降序: %+v", detail.Edges)
	}
}
