package service

import (
	"net/http"
	"strings"
)

func normalizeKindLabel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "deployment":
		return "Deployment"
	case "statefulset":
		return "StatefulSet"
	case "daemonset":
		return "DaemonSet"
	case "pod":
		return "Pod"
	case "service":
		return "Service"
	case "ingress":
		return "Ingress"
	case "secret":
		return "Secret"
	case "configmap":
		return "ConfigMap"
	case "pvc", "persistentvolumeclaim":
		return "PVC"
	case "pv", "persistentvolume":
		return "PV"
	case "storageclass":
		return "StorageClass"
	case "job":
		return "Job"
	case "cronjob":
		return "CronJob"
	case "node":
		return "Node"
	case "namespace":
		return "Namespace"
	case "helm":
		return "HelmRelease"
	case "host", "hosts":
		return "Host"
	default:
		return raw
	}
}

func mapRouteActionAndKind(method, routeKey, rawPath, bodyKind string) (string, string) {
	switch routeKey {
	case "/api/login":
		return "控制台登录", "Auth"
	case "/api/k8s/apply":
		return "应用 YAML", normalizeKindLabel(bodyKind)
	case "/api/k8s/workload/yaml":
		return "应用工作负载 YAML", normalizeKindLabel(bodyKind)
	case "/api/k8s/workload/scale":
		return "扩缩容工作负载", normalizeKindLabel(bodyKind)
	case "/api/k8s/workload/restart":
		return "滚动重启工作负载", normalizeKindLabel(bodyKind)
	case "/api/k8s/pod/del":
		return "删除 Pod", "Pod"
	case "/api/k8s/pod/update":
		return "更新 Pod", "Pod"
	case "/api/k8s/deployment/create":
		return "创建 Deployment", "Deployment"
	case "/api/k8s/deployment/del":
		return "删除 Deployment", "Deployment"
	case "/api/k8s/deployment/update":
		return "更新 Deployment", "Deployment"
	case "/api/k8s/deployment/scale":
		return "扩缩容 Deployment", "Deployment"
	case "/api/k8s/deployment/restart":
		return "滚动重启 Deployment", "Deployment"
	case "/api/k8s/deployment/rollback":
		return "回滚 Deployment", "Deployment"
	case "/api/k8s/deployment/updateimage":
		return "修改 Deployment 镜像", "Deployment"
	case "/api/k8s/statefulset/del":
		return "删除 StatefulSet", "StatefulSet"
	case "/api/k8s/statefulset/update":
		return "更新 StatefulSet", "StatefulSet"
	case "/api/k8s/daemonset/del":
		return "删除 DaemonSet", "DaemonSet"
	case "/api/k8s/daemonset/update":
		return "更新 DaemonSet", "DaemonSet"
	case "/api/k8s/service/create":
		return "创建 Service", "Service"
	case "/api/k8s/service/del":
		return "删除 Service", "Service"
	case "/api/k8s/ingress/del":
		return "删除 Ingress", "Ingress"
	case "/api/k8s/configmap/update":
		return "更新 ConfigMap", "ConfigMap"
	case "/api/k8s/configmap/del":
		return "删除 ConfigMap", "ConfigMap"
	case "/api/k8s/secret/update":
		return "更新 Secret", "Secret"
	case "/api/k8s/secret/del":
		return "删除 Secret", "Secret"
	case "/api/k8s/pvc/del":
		return "删除 PVC", "PVC"
	case "/api/k8s/pvc/expand":
		return "扩容 PVC", "PVC"
	case "/api/k8s/pv/del":
		return "删除 PV", "PV"
	case "/api/k8s/storageclasses/default":
		return "设置默认 StorageClass", "StorageClass"
	case "/api/k8s/crds/item/create":
		return "创建自定义资源", resolveCRDAuditKind(bodyKind)
	case "/api/k8s/crds/item/update":
		return "更新自定义资源", resolveCRDAuditKind(bodyKind)
	case "/api/k8s/crds/item/metadata":
		return "更新自定义资源元数据", resolveCRDAuditKind(bodyKind)
	case "/api/k8s/crds/item/del":
		return "删除自定义资源", resolveCRDAuditKind(bodyKind)
	case "/api/k8s/namespace/create":
		return "创建 Namespace", "Namespace"
	case "/api/k8s/namespace/del":
		return "删除 Namespace", "Namespace"
	case "/api/k8s/job/trigger":
		return "触发 Job", "Job"
	case "/api/k8s/job/del":
		return "删除 Job", "Job"
	case "/api/k8s/cronjob/suspend":
		return "暂停/恢复 CronJob", "CronJob"
	case "/api/k8s/cronjob/trigger":
		return "触发 CronJob", "CronJob"
	case "/api/k8s/cronjob/del":
		return "删除 CronJob", "CronJob"
	case "/api/k8s/node/cordon":
		return "节点隔离/恢复调度", "Node"
	case "/api/k8s/node/drain":
		return "节点排水", "Node"
	case "/api/k8s/node/labels":
		return "更新节点标签", "Node"
	case "/api/k8s/node/taints/set", "/api/k8s/node/taint/remove":
		return "更新节点污点", "Node"
	case "/api/k8s/node/yaml":
		return "应用节点 YAML", "Node"
	case "/api/k8s/node/retire/execute":
		return "执行节点退役", "Node"
	case "/api/k8s/helm/release/rollback":
		return "回滚 Helm Release", "HelmRelease"
	case "/api/k8s/helm/release/uninstall":
		return "卸载 Helm Release", "HelmRelease"
	case "/api/k8s/dump/trigger":
		return "触发 OOM Dump", "Pod"
	case "/api/k8s/hosts":
		return "新增主机资产", "Host"
	case "/api/k8s/hosts/import-k8s", "/api/k8s/hosts/import-k8s-nodes":
		return "从 K8s 节点导入主机", "Host"
	case "/api/k8s/hosts/probe-all":
		return "批量探测主机连通性", "Host"
	case "/api/k8s/hosts/test-connection":
		return "测试主机 SSH 连通性", "Host"
	case "/api/k8s/hosts/credentials":
		return "新增主机托管凭据", "HostCredential"
	case "/api/k8s/hosts/quick-commands":
		return "新增主机快捷命令", "HostQuickCommand"
	case "/api/k8s/apm/settings", "/api/k8s/coroot/settings":
		if method == http.MethodDelete {
			return "删除 APM 数据源配置", "ApmDatasource"
		}
		return "更新 APM 数据源配置", "ApmDatasource"
	case "/api/k8s/apm/settings/test", "/api/k8s/coroot/settings/test":
		return "测试 APM 数据源连通性", "ApmDatasource"
	case "/api/agent/settings":
		return "更新 AI 与受控自愈设置", "AgentSettings"
	case "/api/agent/sidecar-settings":
		return "更新 AI 运行时设置", "AgentSettings"
	case "/api/agent/providers":
		switch method {
		case http.MethodPost:
			return "新增 AI 模型供应商", "AgentProvider"
		case http.MethodDelete:
			return "删除 AI 模型供应商", "AgentProvider"
		default:
			return "更新 AI 模型供应商", "AgentProvider"
		}
	case "/api/agent/providers/fetch-models":
		return "拉取 AI 模型列表", "AgentProvider"
	case "/api/agent/providers/:id/sharing":
		return "更新 AI 供应商共享与配额配置", "AgentProvider"
	case "/api/agent/preferences":
		return "更新个人 AI 模型偏好", "AgentPreferences"
	case "/api/agent/chat":
		return "发起 AI 诊断对话", "AgentChat"
	case "/api/agent/chat/stop":
		return "停止 AI 诊断对话", "AgentChat"
	case "/api/agent/chat/confirm":
		return "确认/回答 AI 工具调用", "AgentChat"
	case "/api/agent/sessions", "/api/agent/sessions/title", "/api/agent/sessions/summarize":
		return "管理 AI 对话会话", "AgentSession"
	case "/api/agent/sessions/:id/fork":
		return "派生系统会话为个人诊断会话", "AgentSession"
	case "/api/agent/sessions/:id/branch":
		return "切换/分叉 AI 会话分支", "AgentSession"
	case "/api/agent/sessions/:id/checkpoints", "/api/agent/sessions/:id/checkpoints/:cid/restore":
		return "管理 AI 会话工作区快照", "AgentCheckpoint"
	case "/api/agent/sessions/:id/watches", "/api/agent/sessions/:id/watches/:wid/cancel":
		return "管理 AI 会话监测任务", "AgentWatch"
	case "/api/agent/plugins/:id":
		return "更新 AI 内置插件配置", "AgentPlugin"
	case "/api/agent/external-mcp-servers", "/api/agent/external-mcp-servers/:id":
		return "管理外部 MCP 服务器", "AgentExternalMCPServer"
	case "/api/agent/skills", "/api/agent/skills/file", "/api/agent/skills/enabled", "/api/agent/skills/upload", "/api/agent/skills/install":
		return "管理 AI 诊断技能", "AgentSkill"
	case "/api/agent/memory/claude-md", "/api/agent/memory/file":
		return "管理 AI 诊断记忆", "AgentMemory"
	case "/api/agent/sessions/:id/memory":
		return "设置会话记忆", "AgentSession"
	case "/api/agent/memories/undo":
		return "撤销个人记忆变更", "AgentPersonalMemory"
	case "/api/agent/memories/personal/:id/resolve-conflict":
		return "核对个人记忆", "AgentPersonalMemory"
	case "/api/agent/memories/personal/:id/restore":
		return "恢复个人记忆", "AgentPersonalMemory"
	case "/api/agent/memories/personal/:id/rollback":
		return "回滚个人记忆", "AgentPersonalMemory"
	case "/api/agent/memories/dream/preference":
		return "调整个人记忆偏好", "AgentPersonalMemory"
	case "/api/agent/memories/dream/run":
		return "发起记忆整理", "AgentMemory"
	case "/api/agent/experiences/:id/quarantine":
		return "隔离团队排障经验", "AgentExperience"
	case "/api/agent/experiences/:id/reference":
		return "反馈团队排障经验", "AgentExperience"
	case "/api/agent/memories/personal", "/api/agent/memories/personal/:id":
		if method == http.MethodDelete {
			return "删除个人长期记忆", "AgentPersonalMemory"
		}
		return "保存个人长期记忆", "AgentPersonalMemory"
	case "/api/agent/experiences", "/api/agent/experiences/:id":
		if method == http.MethodDelete {
			return "删除团队排障经验", "AgentExperience"
		}
		return "保存团队排障经验", "AgentExperience"
	case "/api/agent/experiences/:id/publish":
		return "发布团队排障经验", "AgentExperience"
	case "/api/agent/experiences/:id/deprecate":
		return "废弃团队排障经验", "AgentExperience"
	case "/api/agent/files", "/api/agent/files/rename", "/api/agent/files/write", "/api/agent/files/upload", "/api/agent/files/mkdir":
		return "管理 AI 工作区文件", "AgentWorkspace"
	case "/api/agent/schedules":
		return "创建 AI 定时巡检任务", "AgentSchedule"
	case "/api/agent/schedules/:id":
		if method == http.MethodDelete {
			return "删除 AI 定时巡检任务", "AgentSchedule"
		}
		return "更新 AI 定时巡检任务", "AgentSchedule"
	case "/api/agent/schedules/:id/toggle":
		return "启停 AI 定时巡检任务", "AgentSchedule"
	case "/api/agent/schedules/:id/run":
		return "立即执行 AI 定时巡检任务", "AgentSchedule"
	case "/api/agent/schedules/:id/reset":
		return "重置内置 AI 定时巡检任务", "AgentSchedule"
	case "/api/agent/schedules/runs/:runId/cancel":
		return "取消 AI 定时巡检运行", "AgentScheduleRun"
	case "/api/agent/schedules/runs/:runId/push":
		return "补推 AI 定时巡检报告至企微", "AgentScheduleRun"
	case "/api/alerts/resolve":
		return "手动解除告警", "Alert"
	case "/api/alerts/silences":
		return "创建告警静默规则", "AlertSilence"
	case "/api/alerts/silences/:id":
		if method == http.MethodDelete {
			return "删除告警静默规则", "AlertSilence"
		}
		return "更新告警静默规则", "AlertSilence"
	case "/api/alerts/reports":
		if method == http.MethodDelete {
			return "批量删除告警分诊报告", "AlertReport"
		}
		return "发起告警 AI 分诊", "AlertReport"
	case "/api/alerts/reports/:id":
		return "删除告警分诊报告", "AlertReport"
	case "/api/alerts/reports/:id/push":
		return "推送告警分诊报告", "AlertReport"
	case "/api/alerts/reports/:id/actions/:actionId/approve":
		return "批准告警受控自愈动作", "AlertRemediation"
	case "/api/alerts/reports/:id/actions/:actionId/reject":
		return "拒绝告警受控自愈动作", "AlertRemediation"
	case "/api/notifiers":
		return "新增通知渠道地址", "Notifier"
	case "/api/notifiers/:id":
		return "删除通知渠道地址", "Notifier"
	case "/api/k8s/hosts/:id":
		if method == http.MethodDelete {
			return "删除主机资产", "Host"
		}
		return "更新主机资产", "Host"
	case "/api/k8s/hosts/:id/probe":
		return "探测主机连通性", "Host"
	case "/api/k8s/hosts/:id/sftp/write":
		return "SFTP 编辑主机文件", "Host"
	case "/api/k8s/hosts/:id/sftp/upload":
		return "SFTP 上传主机文件", "Host"
	case "/api/k8s/hosts/:id/sftp/mkdir":
		return "SFTP 新建主机目录", "Host"
	case "/api/k8s/hosts/:id/sftp/rename":
		return "SFTP 重命名主机文件", "Host"
	case "/api/k8s/hosts/:id/sftp/remove":
		return "SFTP 删除主机文件", "Host"
	case "/api/k8s/hosts/credentials/:id":
		if method == http.MethodDelete {
			return "删除主机托管凭据", "HostCredential"
		}
		return "更新主机托管凭据", "HostCredential"
	case "/api/k8s/hosts/quick-commands/:id":
		if method == http.MethodDelete {
			return "删除主机快捷命令", "HostQuickCommand"
		}
		return "更新主机快捷命令", "HostQuickCommand"
	case "/api/k8s/logs/views":
		return "创建日志保存视图", "LogSavedView"
	case "/api/k8s/logs/views/:id":
		if method == http.MethodDelete {
			return "删除日志保存视图", "LogSavedView"
		}
		return "更新日志保存视图", "LogSavedView"
	case "/api/market/apps/:appId":
		return "删除应用市场应用", "MarketApp"
	case "/api/market/apps/:appId/charts/:version":
		return "删除应用市场 Chart 版本", "MarketChart"
	case "/api/market/apps/:appId/charts/:version/status":
		return "更新应用市场 Chart 状态", "MarketChart"
	case "/api/market/images/:imageId/sync":
		return "同步镜像到集群仓库", "MarketImage"
	case "/api/market/images/:imageId/pin":
		return "设置镜像归档保护状态", "MarketImage"
	case "/api/market/settings/storage":
		return "更新应用市场存储策略", "MarketStorage"
	case "/api/market/settings/storage/cleanup":
		return "执行应用市场存储清理", "MarketStorage"
	case "/api/market/packages/upload":
		return "上传应用市场离线包", "MarketBundle"
	case "/api/market/packages/uploads/init":
		return "初始化离线包分片上传", "MarketBundle"
	case "/api/market/packages/uploads/:uploadId/parts/:partNum":
		return "上传离线包分片", "MarketBundle"
	case "/api/market/packages/uploads/:uploadId/complete":
		return "合并解析应用市场离线包", "MarketBundle"
	case "/api/market/packages/uploads/:uploadId":
		return "取消离线包分片上传", "MarketBundle"
	case "/api/market/registries":
		return "更新集群镜像仓库配置", "MarketRegistry"
	case "/api/market/registries/test":
		return "测试集群镜像仓库连通性", "MarketRegistry"
	case "/api/market/releases/adopt":
		return "纳管 Helm Release 到应用市场", "MarketRelease"
	case "/api/market/releases/preview":
		return "预览应用市场发布变更", "MarketRelease"
	case "/api/market/releases/install":
		return "安装应用市场应用", "MarketRelease"
	case "/api/market/releases/upgrade-image":
		return "升级应用市场应用镜像", "MarketRelease"
	case "/api/market/releases/upgrade-chart":
		return "升级应用市场 Chart 版本", "MarketRelease"
	case "/api/market/releases/patch-values":
		return "更新应用市场 Release 配置", "MarketRelease"
	case "/api/market/stacks/preview":
		return "预览应用市场套装变更", "MarketStack"
	case "/api/market/stacks/install":
		return "安装应用市场套装", "MarketStack"
	case "/api/market/stacks/conflicts/cleanup":
		return "清理应用市场套装冲突 Release", "MarketStack"
	case "/api/market/stacks/:instanceId/upgrade":
		return "升级应用市场套装实例", "MarketStack"
	case "/api/market/stacks/:instanceId/retry":
		return "断点续装应用市场套装实例", "MarketStack"
	case "/api/market/stacks/:instanceId":
		if method == http.MethodDelete {
			return "卸载应用市场套装实例", "MarketStack"
		}
		return "操作应用市场套装实例", "MarketStack"
	case "/api/k8s/nginx-gateway/preview":
		return "预览 Nginx 网关配置", "NginxGateway"
	case "/api/k8s/nginx-gateway/apply":
		return "应用 Nginx 网关配置", "NginxGateway"
	case "/api/k8s/nginx-gateway/rollback":
		return "回滚 Nginx 网关配置", "NginxGateway"
	case "/api/k8s/nginx-gateway/reload":
		return "滚动重载 Nginx 网关", "NginxGateway"
	case "/api/k8s/nginx-gateway/auto-reload":
		return "设置 Nginx 网关证书自动重载", "NginxGateway"
	case "/api/k8s/nginx-gateway/certificates":
		if method == http.MethodDelete {
			return "删除 Nginx 网关证书", "NginxCertificate"
		}
		return "创建/更新 Nginx 网关证书", "NginxCertificate"
	case "/api/k8s/nginx-gateway/certificates/renew":
		return "手动触发 Nginx 网关证书续签", "NginxCertificate"
	}

	if strings.HasPrefix(rawPath, "/api/k8s/logs/views/") {
		if method == http.MethodDelete {
			return "删除日志保存视图", "LogSavedView"
		}
		return "更新日志保存视图", "LogSavedView"
	}

	if strings.HasPrefix(rawPath, "/api/agent/schedules/runs/") {
		if strings.HasSuffix(rawPath, "/cancel") {
			return "取消 AI 定时巡检运行", "AgentScheduleRun"
		}
		if strings.HasSuffix(rawPath, "/push") {
			return "补推 AI 定时巡检报告至企微", "AgentScheduleRun"
		}
	}
	if strings.HasPrefix(rawPath, "/api/agent/schedules/") {
		switch {
		case strings.HasSuffix(rawPath, "/toggle"):
			return "启停 AI 定时巡检任务", "AgentSchedule"
		case strings.HasSuffix(rawPath, "/run"):
			return "立即执行 AI 定时巡检任务", "AgentSchedule"
		case strings.HasSuffix(rawPath, "/reset"):
			return "重置内置 AI 定时巡检任务", "AgentSchedule"
		case method == http.MethodDelete:
			return "删除 AI 定时巡检任务", "AgentSchedule"
		case method == http.MethodPut:
			return "更新 AI 定时巡检任务", "AgentSchedule"
		}
	}
	if strings.HasPrefix(rawPath, "/api/agent/providers/") {
		if strings.HasSuffix(rawPath, "/sharing") {
			return "更新 AI 供应商共享与配额配置", "AgentProvider"
		}
	}
	if strings.HasPrefix(rawPath, "/api/agent/sessions/") && strings.HasSuffix(rawPath, "/fork") {
		return "派生系统会话为个人诊断会话", "AgentSession"
	}
	if strings.HasPrefix(rawPath, "/api/agent/memories/personal/") {
		if method == http.MethodDelete {
			return "删除个人长期记忆", "AgentPersonalMemory"
		}
		return "保存个人长期记忆", "AgentPersonalMemory"
	}
	if strings.HasPrefix(rawPath, "/api/agent/experiences/") {
		switch {
		case strings.HasSuffix(rawPath, "/publish"):
			return "发布团队排障经验", "AgentExperience"
		case strings.HasSuffix(rawPath, "/deprecate"):
			return "废弃团队排障经验", "AgentExperience"
		case method == http.MethodDelete:
			return "删除团队排障经验", "AgentExperience"
		default:
			return "保存团队排障经验", "AgentExperience"
		}
	}

	if strings.HasPrefix(rawPath, "/api/alerts/reports/") {
		if strings.HasSuffix(rawPath, "/approve") {
			return "批准告警受控自愈动作", "AlertRemediation"
		}
		if strings.HasSuffix(rawPath, "/reject") {
			return "拒绝告警受控自愈动作", "AlertRemediation"
		}
	}

	if strings.HasPrefix(rawPath, "/api/k8s/hosts/") {
		switch {
		case strings.HasPrefix(rawPath, "/api/k8s/hosts/credentials/"):
			if method == http.MethodDelete {
				return "删除主机托管凭据", "HostCredential"
			}
			return "更新主机托管凭据", "HostCredential"
		case strings.HasPrefix(rawPath, "/api/k8s/hosts/quick-commands/"):
			if method == http.MethodDelete {
				return "删除主机快捷命令", "HostQuickCommand"
			}
			return "更新主机快捷命令", "HostQuickCommand"
		case strings.HasSuffix(rawPath, "/probe"):
			return "探测主机连通性", "Host"
		case strings.HasSuffix(rawPath, "/sftp/write"):
			return "SFTP 编辑主机文件", "Host"
		case strings.HasSuffix(rawPath, "/sftp/upload"):
			return "SFTP 上传主机文件", "Host"
		case strings.HasSuffix(rawPath, "/sftp/mkdir"):
			return "SFTP 新建主机目录", "Host"
		case strings.HasSuffix(rawPath, "/sftp/rename"):
			return "SFTP 重命名主机文件", "Host"
		case strings.HasSuffix(rawPath, "/sftp/remove"):
			return "SFTP 删除主机文件", "Host"
		default:
			if method == http.MethodDelete {
				return "删除主机资产", "Host"
			}
			if method == http.MethodPut {
				return "更新主机资产", "Host"
			}
		}
	}

	if bodyKind != "" {
		return method + " " + rawPath, normalizeKindLabel(bodyKind)
	}
	segs := strings.Split(strings.TrimPrefix(rawPath, "/api/"), "/")
	if len(segs) >= 2 && segs[0] == "k8s" {
		return method + " " + rawPath, normalizeKindLabel(segs[1])
	}
	if len(segs) >= 1 {
		return method + " " + rawPath, normalizeKindLabel(segs[0])
	}
	return method + " " + rawPath, ""
}
