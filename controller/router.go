package controller

import (
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// 实例化router对象，可使用该对象点出首字母大写的方法（跨包调用）
var Router router

// 定义router结构体
type router struct{}

// 初始化路由，创建测试api接口
func (*router) InitApiRouter(r *gin.Engine) {
	// StorageClass相关接口
	storageClassGroup := r.Group("/api/k8s/storageclasses")
	{
		// 获取所有StorageClass信息
		storageClassGroup.GET("", StorageClass.GetStorageClassesInfo)
		// 获取默认StorageClass
		storageClassGroup.GET("/default", StorageClass.GetDefaultStorageClass)
		// 设置默认StorageClass
		storageClassGroup.POST("/default", StorageClass.SetDefaultStorageClass)
		// 根据名称获取StorageClass
		storageClassGroup.GET("/name", StorageClass.GetStorageClassByName)
	}

	// 自定义资源（CRD / CR）发现与全生命周期管理接口
	crdGroup := r.Group("/api/k8s/crds")
	{
		crdGroup.GET("", CRD.ListCRDs)
		crdGroup.GET("/detail", CRD.GetCRDDetail)
		crdGroup.GET("/items", CRD.ListCRItems)
		crdGroup.GET("/item/detail", CRD.GetCRItemDetail)
		crdGroup.POST("/item/create", CRD.CreateCRItem)
		crdGroup.PUT("/item/update", CRD.UpdateCRItem)
		crdGroup.POST("/item/metadata", CRD.UpdateCRItemMetadata)
		crdGroup.DELETE("/item/del", CRD.DeleteCRItem)
	}

	// 总览大盘态势带聚合（分项 TTL 缓存 + 独立降级）
	r.GET("/api/k8s/overview/summary", OverviewSummary.GetOverviewSummary)
	r.GET("/api/k8s/overview/pods-summary", OverviewPodsSummary.GetOverviewPodsSummary)

	r.GET("/healthz", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	r.GET("/readyz", Auth.Readyz)

	r.GET("/testapi", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{
			"msg":  "testapi success!",
			"data": nil,
		})
	}).
		//登录验证
		POST("/api/login", Login.Auth).
		//集群
		GET("/api/k8s/clusters", Cluster.GetClusters).
		//节点列表
		GET("/api/k8s/node/list", Deployment.GetNodes).
		// 版本
		GET("/api/k8s/version", Deployment.GetVersion).
		// 节点污点操作
		GET("/api/k8s/node/taints", Deployment.GetNodeTaints).
		POST("/api/k8s/node/taint/remove", Deployment.RemoveNodeTaint).
		//pod操作
		GET("/api/k8s/pods", Pod.GetPods).
		GET("/api/k8s/pod/metrics", Pod.GetPodMetrics).
		GET("/api/k8s/pod/detail", Pod.GetPodDetail).
		POST("/api/k8s/pod/del", Pod.DeletePod).
		POST("/api/k8s/pod/update", Pod.UpdatePod).
		GET("/api/k8s/pod/container", Pod.GetPodContainer).
		GET("/api/k8s/pod/log", Pod.GetPodLog).
		GET("/api/k8s/pod/arthas/versions", Arthas.GetVersions).
		GET("/api/k8s/pod/arthas/upload", Arthas.Upload).
		// Helm release 管理与控制器 / 工作负载 Pod
		GET("/api/k8s/helm/releases", Helm.ListReleases).
		GET("/api/k8s/helm/release/detail", Helm.GetReleaseDetail).
		POST("/api/k8s/helm/release/rollback", Helm.RollbackRelease).
		DELETE("/api/k8s/helm/release/uninstall", Helm.UninstallRelease).
		GET("/api/k8s/helm/release/controllers", Helm.GetReleaseControllers).
		GET("/api/k8s/helm/workload/pods", Helm.GetWorkloadPods).
		GET("/api/k8s/ingress", Ingress.CheckIngress).
		//deployment操作
		GET("/api/k8s/deployments", Deployment.GetDeployments).
		GET("/api/k8s/deployment/detail", Deployment.GetDeploymentDetail).
		GET("/api/k8s/deployment/status", Deployment.GetDeploymentStatus).
		GET("/api/k8s/deployment/tag-status", Deployment.GetDeploymentTagAndStatus).
		POST("/api/k8s/deployment/del", Deployment.DeleteDeployment).
		PUT("/api/k8s/deployment/update", Deployment.UpdateDeployment).
		POST("/api/k8s/deployment/scale", Deployment.ScaleDeployment).
		POST("/api/k8s/deployment/restart", Deployment.RestartDeployment).
		POST("/api/k8s/deployment/create", Deployment.CreateDeployment).
		POST("/api/k8s/deployment/affinity", Deployment.SetDeploymentNode).
		POST("/api/k8s/deployment/affinity/remove", Deployment.RemoveDeploymentAffinity).
		POST("/api/k8s/deployment/updateenv", Deployment.UpdateDeploymentEnv).
		//POST("/api/k8s/deployment/updateresource", Deployment.UpdateDeploymentResources).
		POST("/api/k8s/deployment/deleteresource", Deployment.DeleteDeploymentEnv).
		POST("/api/k8s/deployment/UpdateDeploymentHostAlias", Deployment.UpdateDeploymentHostAlias).
		POST("/api/k8s/deployment/updateimage", Deployment.UpdateDeployImage).
		POST("/api/k8s/deployment/updatehealthcheck", Deployment.UpdateDeploymentHealthCheck).
		POST("/api/k8s/deployment/batchupdate", Deployment.BatchUpdateDeployment).
		//statefulset操作
		GET("/api/k8s/statefulsets", StatefulSet.GetStatefulSets).
		GET("/api/k8s/statefulset/detail", StatefulSet.GetStatefulSetDetail).
		GET("/api/k8s/statefulset/status", StatefulSet.GetStatefulSetStatus).
		DELETE("/api/k8s/statefulset/del", StatefulSet.DeleteStatefulSet).
		PUT("/api/k8s/statefulset/update", StatefulSet.UpdateStatefulSet).
		//daemonset操作
		GET("/api/k8s/daemonsets", DaemonSet.GetDaemonSets).
		GET("/api/k8s/daemonset/detail", DaemonSet.GetDaemonSetDetail).
		GET("/api/k8s/daemonset/status", DaemonSet.GetDaemonSetStatus).
		DELETE("/api/k8s/daemonset/del", DaemonSet.DeleteDaemonSet).
		PUT("/api/k8s/daemonset/update", DaemonSet.UpdateDaemonSet).
		//service操作
		POST("/api/k8s/service/create", Servicev1.CreateService).
		//allres
		GET("/api/k8s/allres", AllRes.GetAllNum).
		//configmap
		GET("/api/k8s/configmaps", ConfigMap.GetConfigMaps).
		GET("/api/k8s/configmap/detail", ConfigMap.GetConfigMapDetail).
		DELETE("/api/k8s/configmap/del", ConfigMap.DeleteConfigMap).
		PUT("/api/k8s/configmap/update", ConfigMap.UpdateConfigMap).
		// vm
		GET("/api/k8s/vm/getmemory", Vm.GetMemoryUsage).
		GET("/api/k8s/vm/getcpu", Vm.GetCPUUsage).
		GET("/api/k8s/vm/getdisk", Vm.GetDiskUsage).
		// OOM Dump相关接口
		POST("/api/k8s/dump/trigger", OOMDump.TriggerDump).
		GET("/api/k8s/dump/status", OOMDump.GetDumpStatus).
		GET("/api/k8s/dump/list", OOMDump.ListDumps).
		GET("/api/k8s/dump/download", OOMDump.DownloadDump).
		GET("/api/k8s/dump/url", OOMDump.GetPresignedURL).
		POST("/api/k8s/dump/callback", OOMDump.DumpCallback).
		GET("/api/k8s/dump/config", OOMDump.GetDumpConfig).
		PUT("/api/k8s/dump/config", OOMDump.UpdateDumpConfig).
		GET("/api/k8s/dump/test", OOMDump.TestMinIOConnection).
		DELETE("/api/k8s/dump/delete", OOMDump.DeleteDump).
		POST("/api/k8s/dump/cleanup", OOMDump.CleanupOldDumps).
		GET("/api/k8s/dump/records", OOMDump.ListDumpRecords).
		GET("/api/k8s/dump/namespaces", OOMDump.GetNamespaces).
		GET("/api/k8s/dump/pods", OOMDump.GetPodsByNamespace).
		GET("/api/k8s/dump/containers", OOMDump.GetContainersByPod).
		// Auto Dump相关接口
		GET("/api/k8s/dump/autodump/status", OOMDump.GetAutoDumpStatus).
		GET("/api/k8s/dump/autodump/stats", OOMDump.GetAutoDumpStats).
		POST("/api/k8s/dump/autodump/start", OOMDump.StartAutoDump).
		POST("/api/k8s/dump/autodump/stop", OOMDump.StopAutoDump).
		POST("/api/k8s/dump/autodump/test-loki", OOMDump.TestLokiConnection).
		GET("/api/k8s/dump/autodump/labels", OOMDump.GetLokiLabels).
		// 企业微信通知接口
		POST("/api/notify/wecom", Notify.SendWecom).
		// 网站访问监控接口 (基于 ClickHouse)
		GET("/api/k8s/monitor/overview", NginxMonitor.GetMonitorOverview).
		GET("/api/k8s/monitor/trend", NginxMonitor.GetMonitorTrend).
		GET("/api/k8s/monitor/top", NginxMonitor.GetMonitorTop).
		GET("/api/k8s/monitor/domains", NginxMonitor.GetMonitorDomains).
		GET("/api/k8s/monitor/domains/summary", NginxMonitor.GetMonitorDomainSummaries).
		GET("/api/k8s/monitor/slo-config", NginxMonitor.GetMonitorSLOConfig).
		PUT("/api/k8s/monitor/slo-config", NginxMonitor.UpdateMonitorSLOConfig).
		GET("/api/k8s/monitor/paths", NginxMonitor.GetMonitorPaths).
		GET("/api/k8s/monitor/interfaces", NginxMonitor.GetMonitorInterfaces).
		GET("/api/k8s/monitor/burnrate", NginxMonitor.GetMonitorBurnRate).
		GET("/api/k8s/monitor/sla-settings", NginxMonitor.GetMonitorSLASettings).
		PUT("/api/k8s/monitor/sla-settings", NginxMonitor.UpdateMonitorSLASettings).
		GET("/api/k8s/monitor/services", NginxMonitor.GetMonitorServices).
		GET("/api/k8s/monitor/service-release", NginxMonitor.GetMonitorServiceRelease).
		GET("/api/k8s/monitor/alert-eval", NginxMonitor.GetMonitorAlertEval).
		GET("/api/k8s/monitor/requests", NginxMonitor.GetMonitorRequests)

	// ===== 前端控制台新增的只读列表接口（独立注册，不改动以上任何现有路由）=====
	r.GET("/api/k8s/services", Servicev1.GetServices)
	r.GET("/api/k8s/ingresses", Ingress.GetIngresses)
	r.GET("/api/k8s/ingress/detail", Ingress.GetIngressDetail)
	r.DELETE("/api/k8s/ingress/del", Ingress.DeleteIngress)
	r.GET("/api/k8s/secrets", Secret.GetSecrets)
	r.GET("/api/k8s/secret/detail", Secret.GetSecretDetail)
	r.PUT("/api/k8s/secret/update", Secret.UpdateSecret)
	r.DELETE("/api/k8s/secret/del", Secret.DeleteSecret)
	r.GET("/api/k8s/pv", PV.GetPVs)
	r.GET("/api/k8s/pv/detail", PV.GetPVDetail)
	r.DELETE("/api/k8s/pv/del", PV.DeletePV)
	r.GET("/api/k8s/pvc", PVC.GetPVCs)
	r.GET("/api/k8s/pvc/detail", PVC.GetPVCDetail)
	r.DELETE("/api/k8s/pvc/del", PVC.DeletePVC)
	r.POST("/api/k8s/pvc/expand", PVC.ExpandPVC)
	r.GET("/api/k8s/namespaces", Namespace.GetNamespaces)
	r.GET("/api/k8s/events", Event.GetEvents)
	r.GET("/api/k8s/node/detail", Deployment.GetNodeDetail)
	r.GET("/api/k8s/node/metrics", Deployment.GetNodeMetrics)
	// 全部节点（含带污点/已隔离节点）—— 与 /node/list（仅可调度节点）区分
	r.GET("/api/k8s/node/all", Deployment.GetAllNodes)
	// Job / CronJob 只读列表
	r.GET("/api/k8s/jobs", Batch.GetJobs)
	r.GET("/api/k8s/cronjobs", Batch.GetCronJobs)
	// 工作负载 YAML 双向应用（deployment/statefulset/daemonset）
	r.POST("/api/k8s/workload/yaml", Workload.ApplyYaml)
	r.POST("/api/k8s/workload/scale", Workload.ScaleWorkload)
	r.POST("/api/k8s/workload/restart", Workload.RestartWorkload)
	// Deployment 版本历史与回滚
	r.GET("/api/k8s/deployment/revisions", Workload.GetDeploymentRevisions)
	r.POST("/api/k8s/deployment/rollback", Workload.RollbackDeployment)
	// Deployment HPA 水平自动伸缩
	r.GET("/api/k8s/deployment/hpa", Workload.GetHpa)
	r.POST("/api/k8s/deployment/hpa", Workload.ApplyHpa)
	r.POST("/api/k8s/deployment/hpa/delete", Workload.DeleteHpa)
	// 节点写操作：隔离/恢复、排水、标签/污点编辑、YAML 应用
	r.POST("/api/k8s/node/cordon", Deployment.CordonNode)
	r.POST("/api/k8s/node/drain", Deployment.DrainNode)
	r.POST("/api/k8s/node/labels", Deployment.UpdateNodeLabels)
	r.POST("/api/k8s/node/taints/set", Deployment.UpdateNodeTaints)
	r.POST("/api/k8s/node/yaml", Deployment.ApplyNodeYaml)
	// 节点退役：永久 NoSchedule 污点 + 按名单驱逐 + 钉死负载补容忍（绝不删除节点）
	r.POST("/api/k8s/node/retire/preview", Deployment.RetireNodePreview)
	r.POST("/api/k8s/node/retire/execute", Deployment.RetireNodeExecute)
	r.GET("/api/k8s/node/retire/status", Deployment.GetRetireNodeStatus)
	// 通用日志查询与单流精确上下文（通过 LogBackendResolver 自动探测集群日志 Service，与 K8s 版本及 OOM dump 解耦）
	r.GET("/api/k8s/logs/query", LogQuery.QueryLogs)
	r.GET("/api/k8s/logs/context", LogQuery.QueryLogContext)
	// 统一日志探索器（K8s 与中间件跨源检索、直方图、分面、聚类、多维分析、AI NLQ/摘要与团队共享视图）
	r.GET("/api/k8s/logs/meta", LogExplorer.GetMeta)
	r.GET("/api/k8s/logs/export", LogExplorer.ExportLogs)
	r.GET("/api/k8s/logs/unified/query", LogExplorer.QueryUnified)
	r.GET("/api/k8s/logs/unified/histogram", LogExplorer.GetHistogram)
	r.GET("/api/k8s/logs/unified/facets", LogExplorer.GetFacets)
	r.GET("/api/k8s/logs/unified/fields", LogExplorer.GetFields)
	r.GET("/api/k8s/logs/unified/patterns", LogExplorer.GetPatterns)
	r.GET("/api/k8s/logs/unified/analytics", LogExplorer.GetAnalytics)
	r.POST("/api/k8s/logs/nlq", LogExplorer.AskNLQ)
	r.POST("/api/k8s/logs/summarize", LogExplorer.Summarize)
	r.GET("/api/k8s/logs/views", LogExplorer.ListViews)
	r.POST("/api/k8s/logs/views", LogExplorer.CreateView)
	r.PUT("/api/k8s/logs/views/:id", LogExplorer.UpdateView)
	r.DELETE("/api/k8s/logs/views/:id", LogExplorer.DeleteView)
	// 告警静默管理（统一告警管道）
	r.GET("/api/alerts/active", AlertCenter.ListActiveAlerts)
	r.POST("/api/alerts/resolve", AlertCenter.ResolveAlert)
	r.GET("/api/alerts/silences", AlertSilence.ListSilences)
	r.GET("/api/alerts/silences/service-targets", AlertSilence.ListServiceTargets)
	r.POST("/api/alerts/silences", AlertSilence.CreateSilence)
	r.PUT("/api/alerts/silences/:id", AlertSilence.UpdateSilence)
	r.POST("/api/alerts/silences/preview", AlertSilence.PreviewSilence)
	r.DELETE("/api/alerts/silences/:id", AlertSilence.DeleteSilence)
	// 告警 AI 分诊报告（P2：自动分诊 + 手动触发）
	r.GET("/api/alerts/reports", AlertReports.ListReports)
	r.GET("/api/alerts/reports/lookup", AlertReports.LookupReport)
	r.GET("/api/alerts/reports/:id", AlertReports.GetReport)
	r.GET("/api/alerts/reports/:id/pdf", AlertReports.DownloadReportPDF)
	r.POST("/api/alerts/reports", AlertReports.CreateReport)
	r.POST("/api/alerts/reports/:id/push", AlertReports.PushReport)
	r.POST("/api/alerts/reports/:id/actions/:actionId/approve", AlertReports.ApproveRemediationAction)
	r.POST("/api/alerts/reports/:id/actions/:actionId/reject", AlertReports.RejectRemediationAction)
	r.DELETE("/api/alerts/reports/:id", AlertReports.DeleteReport)
	r.DELETE("/api/alerts/reports", AlertReports.DeleteReports)
	// 通知渠道管理（配置文件地址为默认只读，平台可增删自定义地址）
	r.GET("/api/notifiers", NotifyCenter.ListNotifiers)
	r.POST("/api/notifiers", NotifyCenter.CreateNotifier)
	r.DELETE("/api/notifiers/:id", NotifyCenter.DeleteNotifier)
	// 通用多文档 YAML 应用（任意资源：SSA + create/update 回退，逐文档返回结果）
	r.POST("/api/k8s/apply", Apply.ApplyYaml)
	// Secret 明文查看（每次调用记录审计日志）
	r.GET("/api/k8s/secret/value", Secret.GetSecretValue)
	// Job 写操作与详情（trigger 二选一：job_name 重跑 / cronjob_name 从模板创建）
	r.POST("/api/k8s/job/trigger", Batch.TriggerJob)
	r.DELETE("/api/k8s/job/del", Batch.DeleteJob)
	r.GET("/api/k8s/job/detail", Batch.GetJobDetail)
	// CronJob 写操作
	r.POST("/api/k8s/cronjob/suspend", Batch.SuspendCronJob)
	r.POST("/api/k8s/cronjob/trigger", Batch.TriggerCronJob)
	r.DELETE("/api/k8s/cronjob/del", Batch.DeleteCronJob)
	// Service 详情与删除
	r.GET("/api/k8s/service/detail", Servicev1.GetServiceDetail)
	r.DELETE("/api/k8s/service/del", Servicev1.DeleteService)
	// Namespace 创建与删除（系统命名空间保护）
	r.POST("/api/k8s/namespace/create", Namespace.CreateNamespace)
	r.DELETE("/api/k8s/namespace/del", Namespace.DeleteNamespace)
	// 节点 CPU/内存趋势（VictoriaMetrics query_range）
	r.GET("/api/k8s/vm/node_range", Vm.GetNodeRange)
	r.GET("/api/k8s/vm/node_usage", Vm.GetNodeUsage)
	r.GET("/api/k8s/vm/workload_range", Vm.GetWorkloadRange)
	// 多集群异构版本 Grafana（9.4.7 / 11.1.5 / 13.0.1）自动识别与原生大盘只读代理
	r.GET("/api/k8s/grafana/status", Grafana.Status)
	r.GET("/api/k8s/grafana/dashboards", Grafana.ListDashboards)
	r.GET("/api/k8s/grafana/dashboard", Grafana.GetDashboard)
	r.GET("/api/k8s/grafana/var-values", Grafana.GetVarValues)
	r.GET("/api/k8s/grafana/panel-query", Grafana.QueryPanel)
	// 原生多集群 APM 应用全景、服务地图、双通道链路追踪、持续剖析与数据源设置（主路由 /api/k8s/apm/*）
	r.GET("/api/k8s/apm/settings", Coroot.GetSettings)
	r.PUT("/api/k8s/apm/settings", Coroot.UpsertSettings)
	r.DELETE("/api/k8s/apm/settings", Coroot.DeleteSettings)
	r.POST("/api/k8s/apm/settings/test", Coroot.TestSettings)
	r.GET("/api/k8s/apm/status", Coroot.Status)
	r.GET("/api/k8s/apm/applications", Coroot.Applications)
	r.GET("/api/k8s/apm/application", Coroot.ApplicationDetail)
	r.GET("/api/k8s/apm/application/profiling", Coroot.ApplicationProfiling)
	r.GET("/api/k8s/apm/application/tracing", Coroot.ApplicationTracing)
	r.GET("/api/k8s/apm/application/tracing/detail", Coroot.ApplicationTraceDetail)
	r.GET("/api/k8s/apm/map", Coroot.ServiceMap)
	r.GET("/api/k8s/apm/traces/overview", Coroot.TracesOverview)
	r.GET("/api/k8s/apm/traces/list", Coroot.TracesList)
	r.GET("/api/k8s/apm/traces/detail", Coroot.TraceDetail)
	// 跨集群受保护的 OTLP Trace 与 pprof 上报入口（由 handler 内部校验 collector_token 或管理员令牌）
	r.POST("/api/v1/traces", service.GinAuthenticatedTraceIngestHandler())
	r.POST("/api/v1/profiles", service.GinAuthenticatedProfileIngestHandler())
	// 兼容旧版路由别名 /api/k8s/coroot/*（与 /api/k8s/apm/* 指向同一原生控制器）
	r.GET("/api/k8s/coroot/settings", Coroot.GetSettings)
	r.PUT("/api/k8s/coroot/settings", Coroot.UpsertSettings)
	r.DELETE("/api/k8s/coroot/settings", Coroot.DeleteSettings)
	r.POST("/api/k8s/coroot/settings/test", Coroot.TestSettings)
	r.GET("/api/k8s/coroot/status", Coroot.Status)
	r.GET("/api/k8s/coroot/applications", Coroot.Applications)
	r.GET("/api/k8s/coroot/application", Coroot.ApplicationDetail)
	r.GET("/api/k8s/coroot/application/profiling", Coroot.ApplicationProfiling)
	r.GET("/api/k8s/coroot/application/tracing", Coroot.ApplicationTracing)
	r.GET("/api/k8s/coroot/application/tracing/detail", Coroot.ApplicationTraceDetail)
	r.GET("/api/k8s/coroot/map", Coroot.ServiceMap)
	r.GET("/api/k8s/coroot/traces/overview", Coroot.TracesOverview)
	r.GET("/api/k8s/coroot/traces/list", Coroot.TracesList)
	r.GET("/api/k8s/coroot/traces/detail", Coroot.TraceDetail)
	// 原生 ClickHouse Nginx 流量深度分析只读接口（对 readonly 账号开放）
	r.GET("/api/k8s/monitor/nginx-analytics/options", NginxAnalytics.GetOptions)
	r.GET("/api/k8s/monitor/nginx-analytics/overview", NginxAnalytics.GetOverview)
	r.GET("/api/k8s/monitor/nginx-analytics/upstreams", NginxAnalytics.GetUpstreams)
	r.GET("/api/k8s/monitor/nginx-analytics/uris", NginxAnalytics.GetURIs)
	r.GET("/api/k8s/monitor/nginx-analytics/clients", NginxAnalytics.GetClients)
	// 平台人工写操作与敏感读取审计查询（不受 AI Agent 开关限制）
	r.GET("/api/audit/platform", AuditCenter.ListPlatformAudit)
	// Pod 日志 WebSocket 流（与 main.go 的 /ws 终端同一引擎，低延迟逐帧推送）
	r.GET("/ws/log", LogWs.Stream)
	// 统一日志探索器 Live Tail WebSocket 流
	r.GET("/ws/logs/tail", LogExplorer.TailWS)
	// AI agent：MCP 工具端点（Streamable HTTP，供 sidecar / 外部 MCP host 消费）
	if service.Agent != nil && service.Agent.Enabled() {
		r.Any("/api/agent/mcp", gin.WrapH(service.Agent.MCPHandler()))
		r.Any("/api/agent/internal/llm-router/:turnToken/*path", Agent.InternalLLMRouter)
		// provider registry 与共享/配额/用量分析及场景设置管理
		r.GET("/api/agent/providers", Agent.ListProviders)
		r.POST("/api/agent/providers", Agent.CreateProvider)
		r.PUT("/api/agent/providers", Agent.UpdateProvider)
		r.DELETE("/api/agent/providers", Agent.DeleteProvider)
		r.POST("/api/agent/providers/fetch-models", Agent.FetchProviderModels)
		r.GET("/api/agent/providers/share-candidates", Agent.ListProviderShareCandidates)
		r.GET("/api/agent/providers/:id/sharing", Agent.GetProviderSharing)
		r.PUT("/api/agent/providers/:id/sharing", Agent.PutProviderSharing)
		r.GET("/api/agent/providers/:id/usage", Agent.GetProviderUsageAnalytics)
		r.GET("/api/agent/preferences", Agent.GetPreferences)
		r.PUT("/api/agent/preferences", Agent.PutPreferences)
		r.GET("/api/agent/events", Agent.StreamUserEvents)
		r.GET("/api/agent/settings", Agent.GetSettings)
		r.PUT("/api/agent/settings", Agent.UpdateSettings)
		// sidecar 运行时参数（UI 可配，随 /chat 请求体下发）
		r.GET("/api/agent/sidecar-settings", Agent.GetSidecarSettings)
		r.PUT("/api/agent/sidecar-settings", Agent.UpdateSidecarSettings)
		// 内置插件设置、会话能力/斜杠命令与受管归档召回
		r.GET("/api/agent/plugins", Agent.ListPlugins)
		r.PUT("/api/agent/plugins/:id", Agent.UpdatePlugin)
		r.GET("/api/agent/capabilities", Agent.GetCapabilities)
		r.GET("/api/agent/sessions/:id/capabilities", Agent.GetSessionCapabilities)
		r.POST("/api/agent/sessions/:id/commands", Agent.ExecuteSessionCommand)
		r.POST("/api/agent/sessions/:id/archives/recall", Agent.RecallSessionArchive)
		r.GET("/api/agent/sessions/:id/log-exports/:refId/download", Agent.DownloadAgentLogExport)
		// 对话 BFF（SSE）与会话管理。回合由 service.Turns 托管，脱离发起它的 HTTP 请求存活：
		// chat = 起回合并 tail；attach = 重接已有回合（全量重放）；stop = 唯一的停止入口
		r.POST("/api/agent/chat", Agent.Chat)
		r.GET("/api/agent/chat/attach", Agent.AttachChat)
		r.POST("/api/agent/chat/stop", Agent.StopChat)
		r.POST("/api/agent/chat/steer", Agent.SteerChat)
		r.GET("/api/agent/chat/running", Agent.ListRunningTurns)
		r.POST("/api/agent/chat/confirm", Agent.ConfirmTool)
		r.POST("/api/agent/k8s/preview", AgentK8sOps.Preview)
		r.POST("/api/agent/k8s/secret-changes/prepare", AgentK8sOps.PrepareSecretChange)
		r.POST("/api/agent/k8s/secret-changes/:ticketId/commit", AgentK8sOps.CommitSecretChange)
		r.POST("/api/agent/sessions", Agent.CreateSession)
		r.GET("/api/agent/sessions", Agent.ListSessions)
		r.GET("/api/agent/session/detail", Agent.GetSession)
		r.DELETE("/api/agent/sessions", Agent.DeleteSession)
		r.PUT("/api/agent/sessions/title", Agent.RenameSession)
		r.POST("/api/agent/sessions/summarize", Agent.SummarizeSessionTitles)
		r.POST("/api/agent/sessions/:id/fork", Agent.ForkSession)
		// Skill 管理（SDK 原生 skill：文件落在 CLI 自动发现的目录，启用名单经 options.skills 下发）
		r.GET("/api/agent/skills", Agent.ListSkills)
		r.GET("/api/agent/skills/file", Agent.ReadSkillFile)
		r.PUT("/api/agent/skills/file", Agent.WriteSkillFile)
		r.PUT("/api/agent/skills/enabled", Agent.SetSkillEnabled)
		r.DELETE("/api/agent/skills", Agent.DeleteSkill)
		r.POST("/api/agent/skills/upload", Agent.UploadSkill)
		r.POST("/api/agent/skills/install", Agent.InstallSkill)

		// Memory 管理（Layer 1 CLAUDE.md 硬规则 + Layer 2 全局排障经验 + Layer 3 个人长期记忆）
		r.GET("/api/agent/memory", Agent.GetMemory)
		r.PUT("/api/agent/memory/claude-md", Agent.PutClaudeMd)
		r.GET("/api/agent/memory/file", Agent.GetMemoryFile)
		r.PUT("/api/agent/memory/file", Agent.PutMemoryFile)
		r.DELETE("/api/agent/memory/file", Agent.DeleteMemoryFile)
		r.GET("/api/agent/memories/personal", Agent.ListPersonalMemories)
		r.POST("/api/agent/memories/personal", Agent.CreatePersonalMemory)
		r.PUT("/api/agent/memories/personal/:id", Agent.UpdatePersonalMemory)
		r.DELETE("/api/agent/memories/personal/:id", Agent.DeletePersonalMemory)
		r.POST("/api/agent/memories/undo", Agent.UndoTurnMemory)
		r.PUT("/api/agent/sessions/:id/memory", Agent.PutSessionMemory)
		r.GET("/api/agent/memories/personal/:id/revisions", Agent.MemoryRevisions)
		r.POST("/api/agent/memories/personal/:id/restore", Agent.RestoreMemory)
		r.POST("/api/agent/memories/personal/:id/resolve-conflict", Agent.ResolveMemoryConflict)
		r.POST("/api/agent/memories/personal/:id/rollback", Agent.RollbackMemory)
		r.GET("/api/agent/experiences", Agent.ListExperiences)
		r.POST("/api/agent/experiences", Agent.CreateExperience)
		r.PUT("/api/agent/experiences/:id", Agent.UpdateExperience)
		r.DELETE("/api/agent/experiences/:id", Agent.DeleteExperience)
		r.POST("/api/agent/experiences/:id/publish", Agent.PublishExperience)
		r.POST("/api/agent/experiences/:id/deprecate", Agent.DeprecateExperience)
		r.POST("/api/agent/experiences/:id/quarantine", Agent.QuarantineExperience)
		registerAgentMemoryInboxRoutes(r)
		// 工具调用审计查询（确认决策 + 执行记录）
		r.GET("/api/agent/audit", Agent.ListAudit)
		// sidecar → Go 审计回调（共享 token 校验）
		r.POST("/api/agent/internal/audit", Agent.InternalAudit)
		// sidecar → Go 无状态会话条目存取（fail-closed SIDECAR_TOKEN Bearer 校验）
		r.GET("/api/agent/internal/sessions/:sdkSessionID/entries", Agent.InternalListSessionEntries)
		r.POST("/api/agent/internal/sessions/:sdkSessionID/entries", Agent.InternalAppendSessionEntries)
		// sidecar → Go 受管归档写入与受限召回
		r.POST("/api/agent/internal/artifacts", Agent.InternalPutArtifact)
		r.POST("/api/agent/internal/artifacts/recall", Agent.InternalRecallArtifact)
		registerAgentSubagentTaskRoutes(r)
		registerAgentReliabilityRoutes(r)
		registerAgentTreeCheckpointsWatchRoutes(r)
		registerAgentExternalMCPRoutes(r)
		// 会话工作目录文件管理
		r.GET("/api/agent/files/list", Agent.ListFiles)
		r.GET("/api/agent/files/read", Agent.ReadFile)
		r.GET("/api/agent/files/download", Agent.DownloadFile)
		r.GET("/api/agent/files/raw", Agent.RawFile)
		r.POST("/api/agent/files/rename", Agent.RenameFile)
		r.POST("/api/agent/files/write", Agent.WriteFile)
		r.POST("/api/agent/files/upload", Agent.UploadFile)
		r.POST("/api/agent/files/mkdir", Agent.MkdirFiles)
		r.DELETE("/api/agent/files", Agent.DeleteFile)
		// AI 定时巡检任务与运行历史
		r.GET("/api/agent/schedules", AgentSchedules.List)
		r.POST("/api/agent/schedules", AgentSchedules.Create)
		r.POST("/api/agent/schedules/preview-cron", AgentSchedules.PreviewCron)
		r.GET("/api/agent/schedules/runs", AgentSchedules.ListRuns)
		r.POST("/api/agent/schedules/runs/:runId/cancel", AgentSchedules.CancelRun)
		r.POST("/api/agent/schedules/runs/:runId/push", AgentSchedules.PushRun)
		r.GET("/api/agent/schedules/runs/:runId/report", AgentSchedules.GetReportHTML)
		r.PUT("/api/agent/schedules/:id", AgentSchedules.Update)
		r.DELETE("/api/agent/schedules/:id", AgentSchedules.Delete)
		r.POST("/api/agent/schedules/:id/toggle", AgentSchedules.Toggle)
		r.POST("/api/agent/schedules/:id/run", AgentSchedules.RunNow)
		r.POST("/api/agent/schedules/:id/reset", AgentSchedules.Reset)
	}
	// Velero 备份管理（策略/手动备份/恢复，CR 位于 KUBEA_VELERO_NAMESPACE，默认 middle）
	r.GET("/api/k8s/velero/locations", Velero.GetLocations)
	r.GET("/api/k8s/velero/schedules", Velero.GetSchedules)
	r.GET("/api/k8s/velero/schedule/detail", Velero.GetScheduleDetail)
	r.POST("/api/k8s/velero/schedule/create", Velero.CreateSchedule)
	r.POST("/api/k8s/velero/schedule/pause", Velero.PauseSchedule)
	r.DELETE("/api/k8s/velero/schedule/del", Velero.DeleteSchedule)
	r.GET("/api/k8s/velero/backups", Velero.GetBackups)
	r.GET("/api/k8s/velero/backup/detail", Velero.GetBackupDetail)
	r.GET("/api/k8s/velero/backup/log", Velero.GetBackupLog)
	r.GET("/api/k8s/velero/backup/contents", Velero.GetBackupContents)
	r.POST("/api/k8s/velero/backup/create", Velero.CreateBackup)
	r.DELETE("/api/k8s/velero/backup/del", Velero.DeleteBackup)
	r.GET("/api/k8s/velero/restores", Velero.GetRestores)
	r.POST("/api/k8s/velero/restore/create", Velero.CreateRestore)
	r.DELETE("/api/k8s/velero/restore/del", Velero.DeleteRestore)

	// 主机管理与 Web SSH 终端工作台（资产/凭据库/快捷排障命令/SFTP/命令审计）
	r.GET("/api/k8s/hosts", Host.ListHosts)
	r.POST("/api/k8s/hosts", Host.CreateHost)
	r.POST("/api/k8s/hosts/probe-all", Host.ProbeAllHosts)
	r.POST("/api/k8s/hosts/import-k8s", Host.ImportFromK8s)
	r.POST("/api/k8s/hosts/import-k8s-nodes", Host.ImportFromK8s)
	r.POST("/api/k8s/hosts/test-connection", Host.TestConnection)
	r.GET("/api/k8s/hosts/credentials", Host.ListCredentials)
	r.POST("/api/k8s/hosts/credentials", Host.CreateCredential)
	r.PUT("/api/k8s/hosts/credentials/:id", Host.UpdateCredential)
	r.DELETE("/api/k8s/hosts/credentials/:id", Host.DeleteCredential)
	r.GET("/api/k8s/hosts/quick-commands", Host.ListQuickCommands)
	r.POST("/api/k8s/hosts/quick-commands", Host.CreateQuickCommand)
	r.PUT("/api/k8s/hosts/quick-commands/:id", Host.UpdateQuickCommand)
	r.DELETE("/api/k8s/hosts/quick-commands/:id", Host.DeleteQuickCommand)
	r.GET("/api/k8s/hosts/audit", Host.ListAudit)
	r.PUT("/api/k8s/hosts/:id", Host.UpdateHost)
	r.DELETE("/api/k8s/hosts/:id", Host.DeleteHost)
	r.POST("/api/k8s/hosts/:id/probe", Host.ProbeHost)
	r.GET("/api/k8s/hosts/:id/sftp/list", Host.SftpListDir)
	r.GET("/api/k8s/hosts/:id/sftp/read", Host.SftpReadFile)
	r.POST("/api/k8s/hosts/:id/sftp/write", Host.SftpWriteFile)
	r.PUT("/api/k8s/hosts/:id/sftp/write", Host.SftpWriteFile)
	r.POST("/api/k8s/hosts/:id/sftp/upload", Host.SftpUploadFile)
	r.GET("/api/k8s/hosts/:id/sftp/download", Host.SftpDownloadFile)
	r.POST("/api/k8s/hosts/:id/sftp/mkdir", Host.SftpMkdir)
	r.POST("/api/k8s/hosts/:id/sftp/rename", Host.SftpRename)
	r.DELETE("/api/k8s/hosts/:id/sftp/remove", Host.SftpRemove)

	// 认证与当前用户自服务接口（/api/auth/*）
	authGroup := r.Group("/api/auth")
	{
		authGroup.POST("/logout", Auth.Logout)
		authGroup.GET("/me", Auth.Me)
		authGroup.PUT("/password", Auth.ChangePassword)
		authGroup.POST("/ticket", Auth.IssueTicket)
		authGroup.GET("/sessions", Auth.ListSessions)
		authGroup.DELETE("/sessions/:id", Auth.RevokeSession)
		authGroup.GET("/tokens", Auth.ListTokens)
		authGroup.POST("/tokens", Auth.CreateToken)
		authGroup.DELETE("/tokens/:id", Auth.RevokeToken)
	}

	// IAM 多租户用户、角色与细粒度 RBAC 授权管理接口（/api/iam/*）
	iamGroup := r.Group("/api/iam")
	{
		iamGroup.GET("/permissions", IAM.ListPermissions)
		iamGroup.GET("/clusters", IAM.ListClusters)
		iamGroup.GET("/namespaces", IAM.ListNamespaces)
		iamGroup.GET("/roles", IAM.ListRoles)
		iamGroup.POST("/roles", IAM.CreateRole)
		iamGroup.PUT("/roles/:id", IAM.UpdateRole)
		iamGroup.DELETE("/roles/:id", IAM.DeleteRole)
		iamGroup.GET("/users", IAM.ListUsers)
		iamGroup.POST("/users", IAM.CreateUser)
		iamGroup.PUT("/users/:id", IAM.UpdateUser)
		iamGroup.DELETE("/users/:id", IAM.DeleteUser)
		iamGroup.POST("/users/:id/status", IAM.UpdateUserStatus)
		iamGroup.POST("/users/:id/reset-password", IAM.ResetUserPassword)
		iamGroup.POST("/users/:id/kick", IAM.KickUserSessions)
		iamGroup.GET("/users/:id/bindings", IAM.GetUserBindings)
		iamGroup.PUT("/users/:id/bindings", IAM.PutUserBindings)
	}

	// 应用市场与离线包托管、集群镜像仓库及 Helm 发布编排接口（/api/market/*）
	marketGroup := r.Group("/api/market")
	{
		marketGroup.GET("/status", Market.GetStatus)
		marketGroup.GET("/settings/storage", Market.GetStorageSettings)
		marketGroup.PUT("/settings/storage", Market.UpdateStorageSettings)
		marketGroup.POST("/settings/storage/cleanup", Market.RunStorageCleanup)
		marketGroup.GET("/apps", Market.ListApps)
		marketGroup.GET("/apps/:appId", Market.GetAppDetail)
		marketGroup.DELETE("/apps/:appId", Market.DeleteApp)
		marketGroup.GET("/apps/:appId/charts/:version", Market.GetChartDetail)
		marketGroup.PUT("/apps/:appId/charts/:version/status", Market.UpdateChartStatus)
		marketGroup.DELETE("/apps/:appId/charts/:version", Market.DeleteChartVersion)
		marketGroup.GET("/apps/:appId/images", Market.ListAppImages)
		marketGroup.POST("/apps/:appId/images/sync-all", Market.SyncAppImagesAll)
		marketGroup.POST("/images/:imageId/sync", Market.SyncImage)
		marketGroup.PUT("/images/:imageId/pin", Market.SetImagePin)
		marketGroup.GET("/clusters/env-hints", Market.GetClusterEnvHints)
		marketGroup.POST("/packages/upload", Market.UploadPackage)
		marketGroup.POST("/packages/uploads/init", Market.InitChunkUpload)
		marketGroup.GET("/packages/uploads/:uploadId", Market.GetChunkUploadSession)
		marketGroup.PUT("/packages/uploads/:uploadId/parts/:partNum", Market.UploadChunkPart)
		marketGroup.POST("/packages/uploads/:uploadId/complete", Market.CompleteChunkUpload)
		marketGroup.DELETE("/packages/uploads/:uploadId", Market.AbortChunkUpload)
		marketGroup.GET("/packages/:bundleId", Market.GetBundleDetail)
		marketGroup.GET("/stacks", Market.ListStacks)
		marketGroup.GET("/stacks/:instanceId", Market.GetStack)
		marketGroup.POST("/stacks/preview", Market.PreviewStack)
		marketGroup.POST("/stacks/install", Market.InstallStack)
		marketGroup.POST("/stacks/conflicts/cleanup", Market.CleanupStackConflicts)
		marketGroup.POST("/stacks/:instanceId/upgrade", Market.UpgradeStack)
		marketGroup.POST("/stacks/:instanceId/retry", Market.RetryStack)
		marketGroup.DELETE("/stacks/:instanceId", Market.UninstallStack)
		marketGroup.GET("/registries", Market.GetClusterRegistry)
		marketGroup.PUT("/registries", Market.UpdateClusterRegistry)
		marketGroup.POST("/registries/test", Market.TestClusterRegistry)
		marketGroup.GET("/releases", Market.ListReleases)
		marketGroup.POST("/releases/adopt", Market.AdoptRelease)
		marketGroup.POST("/releases/preview", Market.PreviewRelease)
		marketGroup.POST("/releases/install", Market.InstallRelease)
		marketGroup.POST("/releases/upgrade-image", Market.UpgradeImage)
		marketGroup.POST("/releases/upgrade-chart", Market.UpgradeChart)
		marketGroup.POST("/releases/patch-values", Market.PatchValues)
		marketGroup.GET("/tasks", Market.ListTasks)
		marketGroup.GET("/tasks/:taskId", Market.GetTask)
	}

	// Nginx 网关全生命周期与 TLS 证书管理接口（/api/k8s/nginx-gateway/*）
	nginxGWGroup := r.Group("/api/k8s/nginx-gateway")
	{
		nginxGWGroup.GET("/instances", NginxGateway.ListInstances)
		nginxGWGroup.GET("/detail", NginxGateway.GetDetail)
		nginxGWGroup.POST("/preview", NginxGateway.Preview)
		nginxGWGroup.POST("/apply", NginxGateway.Apply)
		nginxGWGroup.GET("/history", NginxGateway.GetHistory)
		nginxGWGroup.POST("/rollback", NginxGateway.Rollback)
		nginxGWGroup.POST("/reload", NginxGateway.ReloadDaemonSet)
		nginxGWGroup.PUT("/auto-reload", NginxGateway.SetAutoReload)
		nginxGWGroup.GET("/certificates", NginxGateway.ListCertificates)
		nginxGWGroup.GET("/cert-issuers", NginxGateway.ListCertIssuers)
		nginxGWGroup.POST("/certificates", NginxGateway.UpsertCertificate)
		nginxGWGroup.POST("/certificates/renew", NginxGateway.RenewCertificate)
		nginxGWGroup.DELETE("/certificates", NginxGateway.DeleteCertificate)
	}
}
