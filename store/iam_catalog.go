package store

import (
	"sort"
	"strings"
)

// 权限与角色作用域常量
const (
	ScopePlatform  = "platform"
	ScopeCluster   = "cluster"
	ScopeNamespace = "namespace"
)

// PermissionMeta 描述权限矩阵中的单个原子权限项
type PermissionMeta struct {
	Code          string   `json:"code"`
	Name          string   `json:"name"`
	Group         string   `json:"group"`
	ScopeLevel    string   `json:"scope_level"`              // platform | cluster | namespace
	AllowedScopes []string `json:"allowed_scopes,omitempty"` // 多作用域权限允许分配的角色层级（为空时仅允许 ScopeLevel）
	Description   string   `json:"description"`
}

// AllowsScope 判断该权限是否允许直接分配给指定作用域层级的角色。
func (m PermissionMeta) AllowsScope(scopeLevel string) bool {
	s := strings.TrimSpace(scopeLevel)
	if len(m.AllowedScopes) > 0 {
		for _, allowed := range m.AllowedScopes {
			if allowed == s {
				return true
			}
		}
		return false
	}
	return m.ScopeLevel == s
}

// BuiltinRoleSpec 描述内置系统角色及其固定权限集合
type BuiltinRoleSpec struct {
	ID          string
	Code        string
	Name        string
	Description string
	ScopeLevel  string
	Permissions []string
}

var builtinPermissionCatalog = []PermissionMeta{
	// ===== 平台级权限（19） =====
	{Code: "iam.read", Name: "查看用户与角色", Group: "iam", ScopeLevel: ScopePlatform, Description: "查看平台用户列表、角色权限矩阵与绑定关系"},
	{Code: "iam.write", Name: "管理用户与角色", Group: "iam", ScopeLevel: ScopePlatform, Description: "创建/编辑/启停用户、管理自定义角色与角色绑定"},
	{Code: "host.read", Name: "查看纳管主机", Group: "host", ScopeLevel: ScopePlatform, Description: "查看纳管主机资产列表、快捷命令与凭据元信息"},
	{Code: "host.write", Name: "管理纳管主机", Group: "host", ScopeLevel: ScopePlatform, Description: "新增/编辑/探测主机资产、托管凭据与快捷命令"},
	{Code: "host.ssh.exec", Name: "主机 SSH 终端", Group: "host", ScopeLevel: ScopePlatform, Description: "连接宿主机 Web SSH 终端并执行命令（隐含 host.exec.readonly 与 host.exec.operate）"},
	{Code: "host.exec.readonly", Name: "主机只读诊断执行", Group: "host", ScopeLevel: ScopePlatform, Description: "在绑定主机范围内通过 AI 执行经 AST 校验的 Tier 0 只读宿主机诊断命令（不开放 Web SSH 终端）"},
	{Code: "host.exec.operate", Name: "主机受控运维执行", Group: "host", ScopeLevel: ScopePlatform, Description: "在绑定主机范围内通过 AI 执行经分级审批的 Tier 0/1/2 宿主机运维命令（拦截高危 Tier 3，不开放 Web SSH 终端）"},
	{Code: "host.sftp.read", Name: "读取主机 SFTP 文件", Group: "host", ScopeLevel: ScopePlatform, Description: "浏览目录、读取或下载宿主机文件"},
	{Code: "host.sftp.write", Name: "变更主机 SFTP 文件", Group: "host", ScopeLevel: ScopePlatform, Description: "上传、编辑、新建、重命名或删除宿主机文件"},
	{Code: "agent.shell.exec", Name: "AI 平台侧车 Shell", Group: "agent", ScopeLevel: ScopePlatform, Description: "允许在 AI 对话中使用侧车本地 Bash、! 直通终端与遗留集群级 K8s MCP（仅建议授予超级管理员）"},
	{Code: "agent.settings.manage", Name: "AI 全局设置", Group: "agent", ScopeLevel: ScopePlatform, Description: "管理 AI 模型供应商、场景策略、受控自愈与 Sidecar 参数"},
	{Code: "agent.skill.manage", Name: "AI 技能与记忆管理", Group: "agent", ScopeLevel: ScopePlatform, Description: "管理 AI 诊断手册（Skills）与共享记忆（Memory）"},
	{Code: "agent.schedule.read", Name: "查看 AI 定时巡检", Group: "agent", ScopeLevel: ScopePlatform, Description: "查看 AI 定时巡检任务配置与运行报告"},
	{Code: "agent.schedule.write", Name: "管理 AI 定时巡检", Group: "agent", ScopeLevel: ScopePlatform, Description: "创建、启停、触发或推送 AI 定时巡检任务"},
	{Code: "platform.notifier.read", Name: "查看通知渠道", Group: "platform", ScopeLevel: ScopePlatform, Description: "查看平台告警与定时通知渠道配置"},
	{Code: "platform.notifier.write", Name: "管理通知渠道", Group: "platform", ScopeLevel: ScopePlatform, Description: "新增/删除自定义通知渠道并主动发送测试通知"},
	{Code: "platform.audit.read", Name: "查看审计日志", Group: "platform", ScopeLevel: ScopePlatform, Description: "查询平台操作审计、主机命令审计与 AI 工具审计记录"},
	{Code: "market.read", Name: "查看应用市场", Group: "market", ScopeLevel: ScopePlatform, Description: "查看应用市场应用列表、版本详情、镜像仓库配置与部署任务"},
	{Code: "market.write", Name: "管理应用市场", Group: "market", ScopeLevel: ScopePlatform, Description: "上传应用包、管理镜像仓库、同步镜像及发布/升级/卸载应用市场版本"},

	// ===== 集群级权限（16） =====
	{Code: "agent.chat", Name: "AI 诊断对话", Group: "agent", ScopeLevel: ScopeCluster, AllowedScopes: []string{ScopePlatform, ScopeCluster, ScopeNamespace}, Description: "在授权平台、集群或命名空间范围内发起 AI 智能诊断对话及管理个人会话与工作区"},
	{Code: "cluster.read", Name: "查看集群概览", Group: "cluster", ScopeLevel: ScopeCluster, Description: "查看集群列表、版本、资源总览与命名空间列表"},
	{Code: "cluster.node.read", Name: "查看集群节点", Group: "cluster", ScopeLevel: ScopeCluster, Description: "查看节点列表、详情、指标与污点信息"},
	{Code: "cluster.node.write", Name: "操作集群节点", Group: "cluster", ScopeLevel: ScopeCluster, Description: "节点隔离/恢复、排水、编辑标签/污点/YAML 与节点退役"},
	{Code: "cluster.namespace.write", Name: "管理命名空间", Group: "cluster", ScopeLevel: ScopeCluster, Description: "创建与删除 Kubernetes 命名空间"},
	{Code: "cluster.storage.read", Name: "查看集群存储", Group: "cluster", ScopeLevel: ScopeCluster, Description: "查看 PV 与 StorageClass 资源"},
	{Code: "cluster.storage.write", Name: "管理集群存储", Group: "cluster", ScopeLevel: ScopeCluster, Description: "删除 PV 与设置默认 StorageClass"},
	{Code: "cluster.crd.read", Name: "查看 CRD 与自定义资源", Group: "cluster", ScopeLevel: ScopeCluster, Description: "查看 CRD 定义与自定义资源列表及脱敏详情"},
	{Code: "cluster.crd.write", Name: "变更自定义资源", Group: "cluster", ScopeLevel: ScopeCluster, Description: "创建、更新与删除自定义资源（受高危组拦截保护）"},
	{Code: "monitor.sla.read", Name: "查看网关 SLA 与流量", Group: "monitor", ScopeLevel: ScopeCluster, Description: "查看网关 SLO/SLA 指标、错误明细与 Nginx 流量分析"},
	{Code: "monitor.sla.write", Name: "修改 SLA/SLO 配置", Group: "monitor", ScopeLevel: ScopeCluster, Description: "在线修改默认/域名 SLO 与 SLA 告警阈值设置"},
	{Code: "monitor.observability.read", Name: "查看可观测与 APM", Group: "monitor", ScopeLevel: ScopeCluster, Description: "查看 VM 指标、Grafana 大盘与原生 APM 拓扑链路及火焰图"},
	{Code: "monitor.observability.write", Name: "管理可观测配置", Group: "monitor", ScopeLevel: ScopeCluster, Description: "管理 APM 数据源覆盖配置"},
	{Code: "alert.read", Name: "查看告警与分诊报告", Group: "alert", ScopeLevel: ScopeCluster, Description: "查看活跃告警、静默规则与告警 AI 分诊报告"},
	{Code: "alert.write", Name: "管理告警与静默", Group: "alert", ScopeLevel: ScopeCluster, Description: "手动解除告警、维护静默规则与触发/管理分诊报告"},
	{Code: "alert.remediate.approve", Name: "审批自愈动作", Group: "alert", ScopeLevel: ScopeCluster, Description: "批准或拒绝告警自动分诊拟定的受控自愈动作"},

	// ===== 命名空间级权限（26） =====
	{Code: "workload.read", Name: "查看工作负载", Group: "workload", ScopeLevel: ScopeNamespace, Description: "查看 Deployment/StatefulSet/DaemonSet/Job/CronJob 与 HPA"},
	{Code: "workload.write", Name: "操作工作负载", Group: "workload", ScopeLevel: ScopeNamespace, Description: "创建/更新/扩缩容/重启/回滚/删除与优雅发布工作负载"},
	{Code: "pod.read", Name: "查看 Pod", Group: "workload", ScopeLevel: ScopeNamespace, Description: "查看 Pod 列表、详情、容器指标与优雅发布状态"},
	{Code: "pod.write", Name: "管理 Pod", Group: "workload", ScopeLevel: ScopeNamespace, Description: "更新/删除 Pod 与执行 Pod 优雅上线/下线"},
	{Code: "pod.log.read", Name: "查看 Pod 日志", Group: "workload", ScopeLevel: ScopeNamespace, Description: "查看 Pod 容器历史与实时 WebSocket 日志流"},
	{Code: "pod.exec", Name: "Pod 终端与诊断", Group: "workload", ScopeLevel: ScopeNamespace, Description: "连接 Pod Web 终端（exec）及向容器推送 Arthas 诊断包"},
	{Code: "service.read", Name: "查看服务与路由", Group: "network", ScopeLevel: ScopeNamespace, Description: "查看 Service 与 Ingress 列表及详情"},
	{Code: "service.write", Name: "管理服务与路由", Group: "network", ScopeLevel: ScopeNamespace, Description: "创建/删除 Service 与删除 Ingress"},
	{Code: "configmap.read", Name: "查看 ConfigMap", Group: "config", ScopeLevel: ScopeNamespace, Description: "查看 ConfigMap 列表与详情"},
	{Code: "configmap.write", Name: "管理 ConfigMap", Group: "config", ScopeLevel: ScopeNamespace, Description: "更新与删除 ConfigMap"},
	{Code: "secret.read", Name: "查看 Secret 元信息", Group: "config", ScopeLevel: ScopeNamespace, Description: "查看 Secret 列表与键名列表（不含明文值）"},
	{Code: "secret.value.read", Name: "查看 Secret 明文", Group: "config", ScopeLevel: ScopeNamespace, Description: "解密查看 Secret 明文键值（记录平台敏感审计）"},
	{Code: "secret.write", Name: "管理 Secret", Group: "config", ScopeLevel: ScopeNamespace, Description: "更新与删除 Secret"},
	{Code: "pvc.read", Name: "查看 PVC", Group: "storage", ScopeLevel: ScopeNamespace, Description: "查看 PVC 列表与详情"},
	{Code: "pvc.write", Name: "管理 PVC", Group: "storage", ScopeLevel: ScopeNamespace, Description: "扩容与删除 PVC"},
	{Code: "event.read", Name: "查看 K8s 事件", Group: "ops", ScopeLevel: ScopeNamespace, Description: "查看命名空间内 Kubernetes 事件列表"},
	{Code: "log.read", Name: "检索统一日志", Group: "ops", ScopeLevel: ScopeNamespace, Description: "在统一日志探索器中检索业务/中间件日志与生成摘要"},
	{Code: "log.view.write", Name: "管理日志保存视图", Group: "ops", ScopeLevel: ScopeNamespace, Description: "创建、编辑与删除团队共享日志保存视图"},
	{Code: "oom.read", Name: "查看 OOM Dump", Group: "ops", ScopeLevel: ScopeNamespace, Description: "查看 OOM Dump 记录、状态与自动抓包配置"},
	{Code: "oom.manage", Name: "管理 OOM Dump", Group: "ops", ScopeLevel: ScopeNamespace, Description: "触发/清理 OOM Dump 与启停自动抓包策略"},
	{Code: "oom.download", Name: "下载 OOM Dump", Group: "ops", ScopeLevel: ScopeNamespace, Description: "下载堆转储文件与获取 MinIO 预签名下载链接"},
	{Code: "helm.read", Name: "查看 Helm 发布", Group: "ops", ScopeLevel: ScopeNamespace, Description: "查看 Helm Release 列表、详情与关联工作负载"},
	{Code: "helm.write", Name: "管理 Helm 发布", Group: "ops", ScopeLevel: ScopeNamespace, Description: "回滚与卸载 Helm Release"},
	{Code: "velero.read", Name: "查看 Velero 备份", Group: "ops", ScopeLevel: ScopeNamespace, Description: "查看备份存储位置、备份策略、备份与恢复记录"},
	{Code: "velero.write", Name: "管理 Velero 备份", Group: "ops", ScopeLevel: ScopeNamespace, Description: "创建、暂停与删除 Velero 备份与恢复任务"},
	{Code: "apply.yaml", Name: "通用 YAML 应用", Group: "ops", ScopeLevel: ScopeNamespace, Description: "执行多文档 YAML Apply（受高危组别与命名空间边界约束）"},
}

var builtinPermIndex = func() map[string]PermissionMeta {
	m := make(map[string]PermissionMeta, len(builtinPermissionCatalog))
	for _, p := range builtinPermissionCatalog {
		m[p.Code] = p
	}
	return m
}()

// BuiltinPermissionCatalog 返回内置 61 项权限元数据目录（非 nil 切片深拷贝）
func BuiltinPermissionCatalog() []PermissionMeta {
	out := make([]PermissionMeta, len(builtinPermissionCatalog))
	for i, p := range builtinPermissionCatalog {
		if len(p.AllowedScopes) > 0 {
			scopesCopy := make([]string, len(p.AllowedScopes))
			copy(scopesCopy, p.AllowedScopes)
			p.AllowedScopes = scopesCopy
		}
		out[i] = p
	}
	return out
}

// LookupPermissionMeta 按权限码检索元数据
func LookupPermissionMeta(code string) (PermissionMeta, bool) {
	m, ok := builtinPermIndex[strings.TrimSpace(code)]
	if ok && len(m.AllowedScopes) > 0 {
		scopesCopy := make([]string, len(m.AllowedScopes))
		copy(scopesCopy, m.AllowedScopes)
		m.AllowedScopes = scopesCopy
	}
	return m, ok
}

func collectPermsByScope(scopes ...string) []string {
	allow := make(map[string]bool, len(scopes))
	for _, s := range scopes {
		allow[s] = true
	}
	out := make([]string, 0)
	for _, p := range builtinPermissionCatalog {
		if allow[p.ScopeLevel] {
			out = append(out, p.Code)
		}
	}
	return out
}

func collectReadonlyPermsByScope(scopes ...string) []string {
	allow := make(map[string]bool, len(scopes))
	for _, s := range scopes {
		allow[s] = true
	}
	out := make([]string, 0)
	for _, p := range builtinPermissionCatalog {
		if allow[p.ScopeLevel] && !isWritePerm(p.Code) {
			out = append(out, p.Code)
		}
	}
	return out
}

func excludePerms(perms []string, excluded ...string) []string {
	deny := make(map[string]bool, len(excluded))
	for _, e := range excluded {
		deny[strings.TrimSpace(e)] = true
	}
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		if !deny[strings.TrimSpace(p)] {
			out = append(out, p)
		}
	}
	return out
}

// BuiltinRoleCatalog 返回内置 8 个系统角色定义（非 nil 切片）
func BuiltinRoleCatalog() []BuiltinRoleSpec {
	allPerms := collectPermsByScope(ScopePlatform, ScopeCluster, ScopeNamespace)
	// platform-admin 显式剔除 agent.shell.exec（仅 super-admin 默认持有侧车本地 Shell 权限），并默认开通 agent.chat
	platformAdminPerms := dedupeSortStrings(append(excludePerms(collectPermsByScope(ScopePlatform), "agent.shell.exec"), "agent.chat"))
	clusterAndNSAll := collectPermsByScope(ScopeCluster, ScopeNamespace)
	clusterAndNSReadonly := collectReadonlyPermsByScope(ScopeCluster, ScopeNamespace)
	nsAll := dedupeSortStrings(append(collectPermsByScope(ScopeNamespace), "agent.chat"))
	nsReadonly := dedupeSortStrings(append(collectReadonlyPermsByScope(ScopeNamespace), "agent.chat"))

	return []BuiltinRoleSpec{
		{
			ID:          "role-super-admin",
			Code:        "super-admin",
			Name:        "超级管理员",
			Description: "拥有平台、全部集群与全部命名空间的完全控制权限",
			ScopeLevel:  ScopePlatform,
			Permissions: allPerms,
		},
		{
			ID:          "role-platform-admin",
			Code:        "platform-admin",
			Name:        "平台管理员",
			Description: "管理 IAM 用户角色、纳管主机与 SSH/SFTP、AI 设置与巡检、通知渠道及审计日志",
			ScopeLevel:  ScopePlatform,
			Permissions: platformAdminPerms,
		},
		{
			ID:          "role-platform-viewer",
			Code:        "platform-viewer",
			Name:        "平台只读观测员",
			Description: "只读查看平台用户角色、主机清单、应用市场、AI 巡检报告、通知渠道与审计日志",
			ScopeLevel:  ScopePlatform,
			Permissions: []string{"agent.chat", "iam.read", "host.read", "market.read", "agent.schedule.read", "platform.notifier.read", "platform.audit.read"},
		},
		{
			ID:          "role-audit-viewer",
			Code:        "audit-viewer",
			Name:        "安全审计员",
			Description: "只读审计平台变更、主机终端命令、AI 工具调用与用户权限配置",
			ScopeLevel:  ScopePlatform,
			Permissions: []string{"platform.audit.read", "iam.read", "host.read", "agent.schedule.read"},
		},
		{
			ID:          "role-cluster-admin",
			Code:        "cluster-admin",
			Name:        "集群管理员",
			Description: "拥有目标集群的节点、存储、CRD、可观测、告警自愈及全命名空间完全管理权限",
			ScopeLevel:  ScopeCluster,
			Permissions: clusterAndNSAll,
		},
		{
			ID:          "role-cluster-viewer",
			Code:        "cluster-viewer",
			Name:        "集群只读观测员",
			Description: "只读查看目标集群节点、监控大盘、告警报告及全命名空间工作负载与脱敏配置",
			ScopeLevel:  ScopeCluster,
			Permissions: clusterAndNSReadonly,
		},
		{
			ID:          "role-namespace-operator",
			Code:        "namespace-operator",
			Name:        "命名空间运维开发",
			Description: "在授权命名空间内执行工作负载发布、Pod 终端、日志探索、OOM 抓包、Helm 与 YAML 应用",
			ScopeLevel:  ScopeNamespace,
			Permissions: nsAll,
		},
		{
			ID:          "role-namespace-viewer",
			Code:        "namespace-viewer",
			Name:        "命名空间只读观测员",
			Description: "在授权命名空间内只读查看工作负载、Pod、日志、事件与脱敏配置信息",
			ScopeLevel:  ScopeNamespace,
			Permissions: nsReadonly,
		},
	}
}

// BuildPrincipalFromBindings 根据用户摘要、角色绑定及角色权限映射聚合计算完整 Principal
func BuildPrincipalFromBindings(user UserSummary, bindings []UserRoleBinding, rolePerms map[string][]string) *Principal {
	p := &Principal{
		User:                user,
		IsSuperAdmin:        user.IsSuperAdmin,
		PlatformPermissions: []string{},
		ClusterGrants:       make(map[string]*ClusterGrant),
		Roles:               make([]RoleBindingSummary, 0, len(bindings)),
	}

	platformSet := make(map[string]struct{})
	for _, b := range bindings {
		nsCopy := nonNilStrings(b.Namespaces)
		var hsCopy *HostScope
		if b.HostScope != nil && !b.HostScope.IsZero() {
			n := b.HostScope.Normalize()
			hsCopy = &n
		}
		p.Roles = append(p.Roles, RoleBindingSummary{
			BindingID:     b.ID,
			RoleID:        b.RoleID,
			RoleCode:      b.RoleCode,
			RoleName:      b.RoleName,
			ScopeType:     b.ScopeType,
			Cluster:       b.Cluster,
			AllNamespaces: b.AllNamespaces,
			Namespaces:    nsCopy,
			HostScope:     hsCopy,
		})
		if b.RoleCode == "super-admin" {
			p.IsSuperAdmin = true
		}
		perms := rolePerms[b.RoleID]
		applyBindingPermsToPrincipal(p, platformSet, b, perms)
	}

	p.PlatformPermissions = setToSortedSlice(platformSet)
	if p.IsSuperAdmin {
		p.PlatformPermissions = dedupeSortStrings(append(collectPermsByScope(ScopePlatform), "agent.chat"))
	}
	p.Normalize()
	return p
}

func applyBindingPermsToPrincipal(p *Principal, platformSet map[string]struct{}, b UserRoleBinding, perms []string) {
	switch b.ScopeType {
	case ScopePlatform:
		hostPerms := make([]string, 0, 4)
		hasSSHExec := false
		hasHostExec := false
		for _, perm := range perms {
			if meta, ok := LookupPermissionMeta(perm); ok && !meta.AllowsScope(ScopePlatform) {
				continue
			}
			platformSet[perm] = struct{}{}
			if strings.HasPrefix(perm, "host.") {
				hostPerms = append(hostPerms, perm)
				if perm == "host.ssh.exec" {
					hasSSHExec = true
				}
				if perm == "host.exec.readonly" || perm == "host.exec.operate" {
					hasHostExec = true
				}
			}
		}
		if b.HostScope != nil && !b.HostScope.IsZero() {
			normHS := b.HostScope.Normalize()
			p.HostScopes = append(p.HostScopes, normHS)
			if len(hostPerms) > 0 {
				p.HostScopeGrants = append(p.HostScopeGrants, HostScopeGrant{
					Permissions: dedupeSortStrings(hostPerms),
					HostScope:   normHS,
				})
			}
		} else if len(hostPerms) > 0 {
			// 兼容迁移 031 前既有平台角色/host.ssh.exec 绑定（host_scope_json='{}'）：
			// 仅对含 host.ssh.exec 或不含新 host.exec.* 权限的存量主机权限保留全主机兼容范围；
			// 新增的 host.exec.readonly / host.exec.operate（无 host.ssh.exec）未配置 HostScope 时严格 Fail-Closed。
			if hasSSHExec || !hasHostExec {
				legacyAll := HostScope{AllHosts: true, AllowControlPlane: true}
				p.HostScopeGrants = append(p.HostScopeGrants, HostScopeGrant{
					Permissions: dedupeSortStrings(hostPerms),
					HostScope:   legacyAll,
				})
			}
		}
	case ScopeCluster:
		cluster := strings.TrimSpace(b.Cluster)
		if cluster == "" {
			return
		}
		cg := getOrCreateClusterGrant(p.ClusterGrants, cluster)
		for _, perm := range perms {
			meta, ok := LookupPermissionMeta(perm)
			if !ok {
				cg.ClusterPermissions = append(cg.ClusterPermissions, perm)
				continue
			}
			if meta.AllowsScope(ScopeCluster) {
				cg.ClusterPermissions = append(cg.ClusterPermissions, perm)
				continue
			}
			if meta.AllowsScope(ScopeNamespace) {
				if b.AllNamespaces {
					cg.AllNamespaces = true
					cg.AllNamespacePermissions = append(cg.AllNamespacePermissions, perm)
				}
			}
		}
	case ScopeNamespace:
		cluster := strings.TrimSpace(b.Cluster)
		if cluster == "" {
			return
		}
		cg := getOrCreateClusterGrant(p.ClusterGrants, cluster)
		for _, perm := range perms {
			if meta, ok := LookupPermissionMeta(perm); ok && !meta.AllowsScope(ScopeNamespace) {
				continue
			}
			if b.AllNamespaces {
				cg.AllNamespaces = true
				cg.AllNamespacePermissions = append(cg.AllNamespacePermissions, perm)
				continue
			}
			for _, ns := range b.Namespaces {
				cleanNS := strings.TrimSpace(ns)
				if cleanNS == "" {
					continue
				}
				cg.NamespacePermissions[cleanNS] = append(cg.NamespacePermissions[cleanNS], perm)
			}
		}
	}
}

func getOrCreateClusterGrant(m map[string]*ClusterGrant, cluster string) *ClusterGrant {
	if cg, ok := m[cluster]; ok && cg != nil {
		return cg
	}
	cg := &ClusterGrant{
		ClusterPermissions:      []string{},
		AllNamespacePermissions: []string{},
		NamespacePermissions:    make(map[string][]string),
	}
	m[cluster] = cg
	return cg
}

func setToSortedSlice(s map[string]struct{}) []string {
	out := make([]string, 0, len(s))
	for k := range s {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
