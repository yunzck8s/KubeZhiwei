package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"k8s.io/client-go/kubernetes"
	"github.com/yunzck8s/KubeZhiwei/store"
)

// mcpToolPrefix Sidecar/SDK 使用的 Go MCP 工具前缀
const mcpToolPrefix = "mcp__kubea__"

type agentExecutionScopeCtxKey struct{}
type mcpAuthzDecisionCtxKey struct{}

var (
	localScopeSecretOnce sync.Once
	localScopeSecret     string
)

func withAgentExecutionScope(ctx context.Context, scope *AgentExecutionScope) context.Context {
	if scope == nil {
		return ctx
	}
	return context.WithValue(ctx, agentExecutionScopeCtxKey{}, scope)
}

func agentExecutionScopeFromContext(ctx context.Context) *AgentExecutionScope {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(agentExecutionScopeCtxKey{}).(*AgentExecutionScope)
	return v
}

// IsPlaceholderScopeSecret 判断配置密钥是否为未替换的示例占位值。
func IsPlaceholderScopeSecret(secret string) bool {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	for _, pat := range []string{"replace-with", "changeme", "your-secret", "placeholder", "example"} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return strings.HasPrefix(trimmed, "<") && strings.HasSuffix(trimmed, ">")
}

// AgentMCPScopeSigningSecret 返回用于签发/验签 X-Kubea-MCP-Scope 的 HMAC 密钥。
// HA 模式下强制要求共享密钥（agent.mcp_token / agent.sidecar_token / security.secret_key），缺失时返回空串 fail-closed。
func AgentMCPScopeSigningSecret(s *AgentService) string {
	if s != nil {
		if tok := strings.TrimSpace(s.cfg.MCPToken); tok != "" {
			return tok
		}
		if tok := strings.TrimSpace(s.cfg.SidecarToken); tok != "" {
			return tok
		}
	}
	sec := EffectiveSecurityConfig()
	if sk := strings.TrimSpace(sec.SecretKey); !IsPlaceholderScopeSecret(sk) {
		return sk
	}
	if rt := GetHARuntime(); rt != nil && rt.HAEnabled {
		return ""
	}
	localScopeSecretOnce.Do(func() {
		var buf [32]byte
		if _, err := rand.Read(buf[:]); err == nil {
			localScopeSecret = hex.EncodeToString(buf[:])
		}
	})
	return localScopeSecret
}

func normalizeExplicitCluster(cluster string) string {
	trimmed := strings.TrimSpace(cluster)
	if trimmed == "" {
		return ""
	}
	if _, ok := K8s.ClientMap[trimmed]; ok {
		return trimmed
	}
	if _, ok := K8s.KubeConfMap[trimmed]; ok {
		return trimmed
	}
	return trimmed
}

func resolveDefaultAuthorizedCluster(p *store.Principal) string {
	def := NormalizeClusterForRBAC("")
	if def != "" && (p == nil || p.IsSuperAdmin || p.Breakglass || principalHasAgentChatInCluster(p, def)) {
		return def
	}
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return def
	}
	chatClusters := authorizedAgentChatClusters(p)
	if len(chatClusters) == 1 {
		return chatClusters[0]
	}
	return ""
}

func authorizedAgentChatClusters(p *store.Principal) []string {
	if p == nil {
		return nil
	}
	seen := make(map[string]struct{})
	for cl := range p.ClusterGrants {
		clean := strings.TrimSpace(cl)
		if clean == "" || clean == "*" {
			continue
		}
		if principalHasAgentChatInCluster(p, clean) {
			seen[clean] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for cl := range seen {
		out = append(out, cl)
	}
	sort.Strings(out)
	return out
}

func principalHasClusterOrNSPerm(p *store.Principal, cluster, perm string) bool {
	if p == nil {
		return true
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if PrincipalHasClusterPerm(p, cluster, perm) {
		return true
	}
	if PrincipalAllNamespacesAllowed(p, cluster, perm) {
		return true
	}
	return len(PrincipalAllowedNamespaces(p, cluster, perm)) > 0
}

func principalHasClusterOrNSPermAcross(p *store.Principal, clusters []string, perm string) bool {
	if p == nil {
		return true
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if len(clusters) == 0 {
		if p.ClusterGrants["*"] != nil && principalHasClusterOrNSPerm(p, "*", perm) {
			return true
		}
		for cl := range p.ClusterGrants {
			if principalHasClusterOrNSPerm(p, cl, perm) {
				return true
			}
		}
		return false
	}
	for _, cl := range clusters {
		if principalHasClusterOrNSPerm(p, cl, perm) {
			return true
		}
	}
	return false
}

// ComputeAllowedMCPTools 计算当前主体或系统运行模式允许调用的 Go MCP 工具清单（带 mcp__kubea__ 前缀，已去重排序）。
func ComputeAllowedMCPTools(p *store.Principal, targetCluster, systemKind string, hasRemRun, hasSchedNotify bool) []string {
	kind := strings.TrimSpace(systemKind)
	tools := make(map[string]struct{})
	add := func(names ...string) {
		for _, n := range names {
			tools[mcpToolPrefix+n] = struct{}{}
		}
	}

	switch kind {
	case AgentSessionKindSchedule:
		add(
			"get_events", "query_logs", "query_metrics",
			"list_active_alerts", "get_alert_context",
			"get_pod_metrics", "get_node_metrics", "get_pod_detail", "get_workload_topology",
			"get_slo_status", "list_oom_dumps",
			"list_crds", "get_custom_resource",
			"get_inspection_snapshot", "list_hosts", "probe_host",
			"get_sla_error_details", "get_pod_logs_k8s", "get_k8s_resource", "http_probe_readonly",
			"get_secret_metadata",
			"search_troubleshooting_experience",
		)
		addPhase4ReadonlySuperAdminMCPTools(add)
		if hasSchedNotify {
			add("list_wecom_targets", "send_wecom_notification")
		}
	case AgentSessionKindInvestigate:
		add(
			"get_events", "query_logs", "query_metrics",
			"list_active_alerts", "get_alert_context",
			"get_pod_metrics", "get_node_metrics", "get_pod_detail", "get_workload_topology",
			"get_slo_status", "list_oom_dumps",
			"list_crds", "get_custom_resource",
			"list_hosts", "probe_host", "get_inspection_snapshot",
			"get_sla_error_details", "get_pod_logs_k8s", "get_k8s_resource", "http_probe_readonly",
			"get_secret_metadata",
			"search_troubleshooting_experience",
		)
		addPhase4ReadonlySuperAdminMCPTools(add)
		if hasRemRun {
			add(
				"remediate_delete_pod",
				"remediate_rollout_restart",
				"remediate_scale_deployment",
				"remediate_rollback_deployment",
			)
		}
	default:
		if p == nil {
			return nil
		}
		if p.IsSuperAdmin || p.Breakglass {
			add(
				"get_events", "query_logs", "export_logs", "query_metrics",
				"list_active_alerts", "get_alert_context",
				"get_pod_metrics", "get_node_metrics", "get_pod_detail", "get_workload_topology",
				"get_slo_status", "list_oom_dumps",
				"list_hosts", "probe_host", "host_exec", "host_file_read",
				"list_crds", "get_custom_resource",
				"list_wecom_targets", "send_wecom_notification",
				"get_inspection_snapshot",
				"get_sla_error_details", "get_pod_logs_k8s", "get_k8s_resource", "http_probe_readonly",
				"personal_memory_list", "personal_memory_read", "search_troubleshooting_experience",
				"personal_memory_write", "personal_memory_delete", "propose_troubleshooting_experience",
			)
			addPhase4ReadonlySuperAdminMCPTools(add)
			addK8sWriteSuperAdminMCPTools(add)
		} else {
			var scopeClusters []string
			if trimmed := normalizeExplicitCluster(targetCluster); trimmed != "" {
				scopeClusters = []string{trimmed}
			} else {
				scopeClusters = authorizedAgentChatClusters(p)
				if p.AllClustersAllowed() {
					scopeClusters = append(scopeClusters, "*")
				}
			}
			defCluster := NormalizeClusterForRBAC("")

			if principalHasClusterOrNSPermAcross(p, scopeClusters, "event.read") {
				add("get_events")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "log.read") {
				add("query_logs")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "log.read") ||
				principalHasClusterOrNSPermAcross(p, scopeClusters, "pod.log.read") {
				add("export_logs")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "monitor.observability.read") {
				add("query_metrics")
			}
			if HasAnyInspectionDomainReadPerm(p, scopeClusters) {
				add("get_inspection_snapshot")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "alert.read") {
				add("list_active_alerts", "get_alert_context")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "pod.read") {
				add("get_pod_metrics", "get_pod_detail")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "cluster.node.read") {
				add("get_node_metrics")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "workload.read") ||
				principalHasClusterOrNSPermAcross(p, scopeClusters, "helm.read") {
				add("get_workload_topology")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "monitor.sla.read") &&
				(defCluster == "" || normalizeExplicitCluster(targetCluster) == "" || normalizeExplicitCluster(targetCluster) == defCluster) {
				if defCluster == "" || PrincipalHasClusterPerm(p, defCluster, "monitor.sla.read") {
					add("get_slo_status")
				}
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "oom.read") {
				add("list_oom_dumps")
			}
			if principalHasClusterOrNSPermAcross(p, scopeClusters, "cluster.crd.read") ||
				principalHasClusterOrNSPermAcross(p, scopeClusters, "apply.yaml") {
				add("list_crds", "get_custom_resource")
			}
			if p.HasPlatformPerm("host.read") {
				add("list_hosts", "probe_host")
			}
			if p.HasHostExecReadonly() || p.HasHostExecOperate() || p.HasPlatformPerm("host.ssh.exec") {
				add("host_exec")
			}
			if p.HasPlatformPerm("host.sftp.read") {
				add("host_file_read")
			}
			if p.HasPlatformPerm("platform.notifier.read") {
				add("list_wecom_targets")
			}
			if p.HasPlatformPerm("platform.notifier.write") {
				add("send_wecom_notification")
			}
			addDeepTriageAllowedMCPTools(p, scopeClusters, targetCluster, defCluster, add)
			addK8sWriteAllowedMCPTools(p, scopeClusters, add)
			addPhase4AllowedMCPTools(p, scopeClusters, add)
			add("personal_memory_list", "personal_memory_read", "search_troubleshooting_experience")
			appendInteractivePersonalMemoryTools(tools, p)
			if hasAnyWriteMCPToolMap(tools, HostExecPolicyForPrincipal(p), p.HasPlatformPerm("agent.shell.exec")) {
				add("propose_troubleshooting_experience")
			}
		}
	}

	out := make([]string, 0, len(tools))
	for t := range tools {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// BuildAgentExecutionScope 基于已认证主体与目标集群构建单轮 AI 对话执行作用域快照。
func BuildAgentExecutionScope(p *store.Principal, targetCluster string) *AgentExecutionScope {
	if p == nil {
		return nil
	}
	isSuper := p.IsSuperAdmin || p.Breakglass
	effTarget := normalizeExplicitCluster(targetCluster)
	var allowedClusters []string

	if effTarget != "" {
		if !isSuper {
			allowedClusters = []string{effTarget}
		}
	} else {
		effTarget = resolveDefaultAuthorizedCluster(p)
		if !isSuper {
			if effTarget != "" {
				allowedClusters = []string{effTarget}
			} else if p.AllClustersAllowed() && PrincipalHasClusterPerm(p, "*", "agent.chat") {
				allowedClusters = []string{"*"}
			} else {
				allowedClusters = authorizedAgentChatClusters(p)
			}
		}
	}

	var allNS bool
	var allowedNS []string
	if isSuper {
		allNS = true
	} else if effTarget != "" {
		allNS = PrincipalAllNamespacesAllowed(p, effTarget, "")
		allowedNS = PrincipalAllowedNamespaces(p, effTarget, "")
	} else if len(allowedClusters) == 1 && allowedClusters[0] != "*" {
		allNS = PrincipalAllNamespacesAllowed(p, allowedClusters[0], "")
		allowedNS = PrincipalAllowedNamespaces(p, allowedClusters[0], "")
	}

	actor := firstNonEmptyTrimmed(p.User.Username, p.User.DisplayName, p.User.ID)
	allowShell := p.HasPlatformPerm("agent.shell.exec")
	allowedTools := ComputeAllowedMCPTools(p, effTarget, "", false, false)
	hostPolicy := HostExecPolicyForPrincipal(p)
	hasWrite := hasAnyWriteMCPTool(allowedTools, hostPolicy, allowShell)
	return &AgentExecutionScope{
		UserID:              strings.TrimSpace(p.User.ID),
		Actor:               actor,
		IsSuperAdmin:        isSuper,
		TargetCluster:       effTarget,
		AllowedClusters:     allowedClusters,
		AllNamespaces:       allNS,
		AllowedNamespaces:   allowedNS,
		AllowPlatformShell:  allowShell,
		AllowMemoryWrite:    isSuper || p.HasPlatformPerm("agent.skill.manage"),
		AllowedMCPTools:     allowedTools,
		ScopeVersion:        AgentScopeVersionV2,
		AuthMode:            AgentAuthModeInteractive,
		ReadOnlyCeiling:     !isSuper && !hasWrite,
		HasAnyWriteTool:     hasWrite,
		PermissionMode:      "auto",
		HostExecPolicy:      hostPolicy,
		HostExecTier0Policy: EffectiveAgentHostExecTier0Policy(),
		RBACVersion:         CurrentRBACVersionSnapshot(p),
	}
}

// BuildSystemAgentExecutionScope 为无人值守系统会话（investigate/schedule）构建显式最小作用域。
func BuildSystemAgentExecutionScope(systemKind, targetCluster string, hasRemRun, hasSchedNotify bool) *AgentExecutionScope {
	kind := strings.TrimSpace(systemKind)
	effTarget := normalizeExplicitCluster(targetCluster)
	if effTarget == "" {
		effTarget = NormalizeClusterForRBAC("")
	}
	var allowedClusters []string
	if effTarget != "" {
		allowedClusters = []string{effTarget}
	}
	return &AgentExecutionScope{
		UserID:          "system:" + kind,
		Actor:           "system:" + kind,
		SystemKind:      kind,
		TargetCluster:   effTarget,
		AllowedClusters: allowedClusters,
		AllNamespaces:   true,
		AllowedMCPTools: ComputeAllowedMCPTools(nil, effTarget, kind, hasRemRun, hasSchedNotify),
		ScopeVersion:    AgentScopeVersionV2,
		AuthMode:        kind,
		PermissionMode:  agentUnattendedPermissionMode,
		HostExecPolicy:  HostExecPolicyNone,
	}
}

type mcpAuthzDecision struct {
	Scope        *AgentExecutionScope
	Principal    *store.Principal
	SystemKind   string
	IsSuperAdmin bool
	EffCluster   string
	Actor        string
	UserID       string
}

func (d *mcpAuthzDecision) isSystem() bool {
	return d != nil && d.SystemKind != ""
}

func (d *mcpAuthzDecision) isClusterRestricted() bool {
	if d == nil || d.Scope == nil || d.IsSuperAdmin || d.isSystem() {
		return false
	}
	if d.Principal != nil {
		return !d.Principal.AllClustersAllowed()
	}
	return !stringSliceContains(d.Scope.AllowedClusters, "*")
}

func (d *mcpAuthzDecision) allowSystemTool(toolName string) bool {
	if !d.isSystem() {
		return false
	}
	allowed := ComputeAllowedMCPTools(nil, d.EffCluster, d.SystemKind, d.SystemKind == AgentSessionKindInvestigate, d.SystemKind == AgentSessionKindSchedule)
	for _, t := range allowed {
		if t == toolName || t == mcpToolPrefix+toolName {
			return true
		}
	}
	return false
}

// CanClusterPerm 判断当前作用域/主体在目标集群是否拥有指定集群级权限。
func (d *mcpAuthzDecision) CanClusterPerm(perm string) bool {
	if d == nil || d.Scope == nil || d.IsSuperAdmin {
		return true
	}
	if d.isSystem() {
		return d.SystemKind == AgentSessionKindSchedule || d.SystemKind == AgentSessionKindInvestigate
	}
	if d.Principal != nil {
		return PrincipalHasClusterPerm(d.Principal, d.EffCluster, perm)
	}
	return true
}

// CanNamespacePerm 判断当前作用域/主体在目标集群与命名空间是否拥有指定权限。
func (d *mcpAuthzDecision) CanNamespacePerm(ns, perm string) bool {
	if d == nil || d.Scope == nil || d.IsSuperAdmin {
		return true
	}
	if d.isSystem() {
		return d.SystemKind == AgentSessionKindSchedule || d.SystemKind == AgentSessionKindInvestigate
	}
	trimmedNS := strings.TrimSpace(ns)
	if d.Principal != nil {
		return PrincipalHasNamespacePerm(d.Principal, d.EffCluster, trimmedNS, perm)
	}
	if d.Scope.AllNamespaces {
		return true
	}
	return stringSliceContains(d.Scope.AllowedNamespaces, trimmedNS)
}

// FilterNamespacesByPerm 返回当前主体在目标集群指定权限下的命名空间过滤集合。
func (d *mcpAuthzDecision) FilterNamespacesByPerm(perm string) (allAllowed bool, allowed []string) {
	if d == nil || d.Scope == nil || d.IsSuperAdmin || d.isSystem() {
		return true, nil
	}
	if d.Principal != nil {
		if PrincipalAllNamespacesAllowed(d.Principal, d.EffCluster, perm) {
			return true, nil
		}
		return false, PrincipalAllowedNamespaces(d.Principal, d.EffCluster, perm)
	}
	if d.Scope.AllNamespaces {
		return true, nil
	}
	return false, d.Scope.AllowedNamespaces
}

// CanReadPlatformHost 是否允许读取平台宿主机清单。
func (d *mcpAuthzDecision) CanReadPlatformHost() bool {
	if d == nil || d.Scope == nil || d.IsSuperAdmin {
		return true
	}
	if d.SystemKind == AgentSessionKindSchedule || d.SystemKind == AgentSessionKindInvestigate {
		return true
	}
	if d.isSystem() {
		return false
	}
	if d.Principal != nil {
		return d.Principal.HasPlatformPerm("host.read")
	}
	return scopeAllowsMCPTool(d.Scope, "list_hosts")
}

// CanReadSecretsIn 判断是否允许查看指定命名空间 CR 中的敏感凭据（系统会话与无 secret.value.read 的用户一律脱敏）。
func (d *mcpAuthzDecision) CanReadSecretsIn(ns string) bool {
	if d == nil || d.Scope == nil {
		return false
	}
	if d.isSystem() {
		return false
	}
	if d.IsSuperAdmin {
		return true
	}
	if d.Principal == nil {
		return false
	}
	trimmedNS := strings.TrimSpace(ns)
	if trimmedNS == "" {
		return PrincipalHasClusterPerm(d.Principal, d.EffCluster, "secret.value.read")
	}
	return PrincipalHasNamespacePerm(d.Principal, d.EffCluster, trimmedNS, "secret.value.read")
}

// AllowsAlertEntry 判断一条告警是否在当前作用域授权的集群与命名空间内。
func (d *mcpAuthzDecision) AllowsAlertEntry(alertCluster, alertNS string) bool {
	if d == nil || d.Scope == nil || d.IsSuperAdmin {
		return true
	}
	ac := ResolveExplicitOrDefaultCluster(alertCluster)
	if d.EffCluster != "" {
		eff := ResolveExplicitOrDefaultCluster(d.EffCluster)
		if ac == "" && d.isClusterRestricted() {
			return false
		}
		if ac != "" && eff != "" && ac != eff {
			return false
		}
	}
	if !d.CanClusterPerm("alert.read") {
		return false
	}
	ns := strings.TrimSpace(alertNS)
	if ns == "" || d.isSystem() {
		return true
	}
	allNS, allowed := d.FilterNamespacesByPerm("")
	if allNS || len(allowed) == 0 {
		// alert.read 为集群级权限；仅当用户显式被限制到特定命名空间白名单时按命名空间过滤。
		return allNS || (d.Principal != nil && PrincipalHasClusterPerm(d.Principal, d.EffCluster, "alert.read") && len(PrincipalAllowedNamespaces(d.Principal, d.EffCluster, "")) == 0)
	}
	return stringSliceContains(allowed, ns)
}

func scopeAllowsMCPTool(scope *AgentExecutionScope, toolName string) bool {
	if scope == nil {
		return false
	}
	prefixed := mcpToolPrefix + toolName
	for _, allowed := range scope.AllowedMCPTools {
		a := strings.TrimSpace(allowed)
		if a == prefixed || a == toolName {
			return true
		}
	}
	return false
}

func stringSliceContains(items []string, target string) bool {
	for _, it := range items {
		if strings.TrimSpace(it) == target {
			return true
		}
	}
	return false
}

func scopeAllowsExplicitCluster(scope *AgentExecutionScope, liveP *store.Principal, cluster string, isSuper bool) bool {
	if isSuper {
		return true
	}
	if len(scope.AllowedClusters) > 0 {
		matched := stringSliceContains(scope.AllowedClusters, "*") || stringSliceContains(scope.AllowedClusters, cluster)
		if !matched {
			return false
		}
	} else if scope.TargetCluster != "" && cluster != scope.TargetCluster {
		return false
	} else if liveP == nil && scope.SystemKind == "" {
		return false
	}
	if liveP != nil && scope.SystemKind == "" {
		return principalHasAgentChatInCluster(liveP, cluster)
	}
	return true
}

func resolveAndCheckMCPCluster(scope *AgentExecutionScope, liveP *store.Principal, reqCluster string, isSuper bool) (string, error) {
	if isSuper && scope != nil && !scope.IsSuperAdmin && liveP == nil {
		cp := *scope
		cp.IsSuperAdmin = true
		scope = &cp
	}
	return ResolveAuthoritativeTurnCluster(scope, liveP, reqCluster, "")
}

// authorizeMCPTool 对单次 MCP 工具调用执行实时主体解析、作用域与集群/命名空间/平台权限校验。
func authorizeMCPTool(ctx context.Context, toolName, reqCluster, reqNamespace string) (*mcpAuthzDecision, error) {
	scope := agentExecutionScopeFromContext(ctx)
	if scope == nil {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			return nil, errors.New("权限不足: 缺少已签名的 MCP 执行作用域令牌")
		}
		if !IsNonHAReadonlyDiagnosticMCPTool(toolName) {
			return nil, errors.New("权限不足: 缺少已签名的 MCP 执行作用域令牌")
		}
		return &mcpAuthzDecision{
			EffCluster:   strings.TrimSpace(reqCluster),
			IsSuperAdmin: false,
		}, nil
	}

	systemKind := strings.TrimSpace(scope.SystemKind)
	var liveP *store.Principal
	if systemKind == "" && strings.TrimSpace(scope.UserID) != "" {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			p, err := ResolvePrincipalCached(ctx, scope.UserID)
			if err != nil || p == nil {
				return nil, errors.New("权限不足: 无法验证用户实时权限，请重新发起对话")
			}
			if st := strings.TrimSpace(p.User.Status); st != "" && st != "active" {
				return nil, errors.New("权限不足: 当前账号已被禁用或锁定")
			}
			if p.User.MustChangePassword {
				return nil, errors.New("权限不足: 当前账号需先完成密码重置")
			}
			liveP = p
		}
	}

	isSuper := false
	if systemKind == "" {
		if liveP != nil {
			isSuper = liveP.IsSuperAdmin || liveP.Breakglass
		} else {
			isSuper = scope.IsSuperAdmin
		}
	}

	var effCluster string
	if !isMemoryMCPTool(toolName) {
		var err error
		effCluster, err = resolveAndCheckMCPCluster(scope, liveP, reqCluster, isSuper)
		if err != nil {
			return nil, err
		}
	}

	actor := strings.TrimSpace(scope.Actor)
	userID := strings.TrimSpace(scope.UserID)
	if liveP != nil {
		actor = firstNonEmptyTrimmed(liveP.User.Username, liveP.User.DisplayName, actor, liveP.User.ID)
		userID = strings.TrimSpace(liveP.User.ID)
	}

	dec := &mcpAuthzDecision{
		Scope:        scope,
		Principal:    liveP,
		SystemKind:   systemKind,
		IsSuperAdmin: isSuper,
		EffCluster:   effCluster,
		Actor:        actor,
		UserID:       userID,
	}

	if err := verifyInteractiveWriteTurnLease(ctx, scope, toolName); err != nil {
		return nil, err
	}
	if err := checkMCPToolPolicy(ctx, dec, toolName, strings.TrimSpace(reqNamespace)); err != nil {
		return nil, err
	}
	return dec, nil
}

func checkMCPToolPolicy(ctx context.Context, dec *mcpAuthzDecision, toolName, reqNS string) error {
	if err := checkPlanModeMemoryWrite(dec.Scope, toolName); err != nil {
		return err
	}
	if !memoryToolAllowed(dec.Scope, toolName) {
		return errors.New("当前会话禁止使用此记忆工具")
	}
	if isMemoryMCPTool(stripMCPToolPrefix(toolName)) && !memoryToolPolicyCurrent(ctx, dec.Scope) {
		return errors.New("会话记忆设置已变化，请重新发起对话")
	}
	// 无论是否为超级管理员，作用域白名单与只读上限均在 isSuper 短路前强制执行。
	if dec.Scope != nil {
		if dec.Scope.ReadOnlyCeiling && isMutatingMCPToolForCeiling(dec.Scope, toolName) {
			return formatUnauthorizedScopeCeilingErr(toolName)
		}
		if !dec.isSystem() && !scopeAllowsMCPTool(dec.Scope, toolName) {
			return fmt.Errorf("权限不足: 当前对话作用域未授权工具 %s", toolName)
		}
	}
	if (toolName == "export_logs" || toolName == "host_exec") && (dec.isSystem() || isUnattendedExecutionScope(dec.Scope)) {
		return fmt.Errorf("权限不足: 无人值守模式禁止调用交互式工具 %s", toolName)
	}

	if dec.IsSuperAdmin {
		if strings.HasPrefix(toolName, "remediate_") {
			return errors.New("权限不足: 受控自愈工具仅允许告警分诊系统会话携带运行令牌调用")
		}
		return nil
	}

	if dec.isSystem() {
		if isMemoryWriteMCPTool(toolName) {
			return fmt.Errorf("权限不足: 无人值守系统会话(%s)禁止调用记忆/经验写工具 %s", dec.SystemKind, toolName)
		}
		if isInteractiveK8sWriteMCPTool(toolName) {
			return fmt.Errorf("权限不足: 系统会话(%s)禁止调用交互式 K8s 写工具 %s", dec.SystemKind, toolName)
		}
		if !dec.allowSystemTool(toolName) {
			return fmt.Errorf("权限不足: 系统会话(%s)禁止调用工具 %s", dec.SystemKind, toolName)
		}
		if strings.HasPrefix(toolName, "remediate_") {
			if dec.SystemKind != AgentSessionKindInvestigate || remediationRunTokenFromContext(ctx) == "" {
				return errors.New("权限不足: 受控自愈工具要求 investigate 系统会话与有效运行令牌")
			}
		}
		if toolName == "send_wecom_notification" {
			if dec.SystemKind != AgentSessionKindSchedule || scheduleNotifyRunTokenFromContext(ctx) == "" {
				return errors.New("权限不足: 企微推送工具要求 schedule 系统会话与有效运行令牌")
			}
		}
		if toolName == "list_wecom_targets" && scheduleNotifyRunTokenFromContext(ctx) == "" {
			return errors.New("权限不足: 系统会话缺少有效的定时通知运行令牌")
		}
		return nil
	}

	// 交互式非超管用户：强校验签发作用域允许列表
	if !scopeAllowsMCPTool(dec.Scope, toolName) {
		return fmt.Errorf("权限不足: 当前对话作用域未授权工具 %s", toolName)
	}

	// 当无实时 IAM Principal（单测模拟纯作用域令牌）时，继续校验非平台级隔离与命名空间边界
	if dec.Principal == nil {
		return checkMCPToolScopeOnly(ctx, dec, toolName, reqNS)
	}

	p := dec.Principal
	c := dec.EffCluster

	switch toolName {
	case "list_hosts":
		return requirePlatformMCPPerm(p, "host.read", toolName)
	case "probe_host":
		return requirePlatformMCPPerm(p, "host.read", toolName)
	case "host_exec":
		if p.HasHostExecReadonly() || p.HasHostExecOperate() || p.HasPlatformPerm("host.ssh.exec") {
			return nil
		}
		return fmt.Errorf("权限不足: 工具 %s 需要 host.exec.readonly、host.exec.operate 或 host.ssh.exec 权限", toolName)
	case "host_file_read":
		return requirePlatformMCPPerm(p, "host.sftp.read", toolName)
	case "list_wecom_targets":
		if p.HasPlatformPerm("platform.notifier.read") {
			return nil
		}
		return fmt.Errorf("权限不足: 工具 %s 需要 platform.notifier.read 权限", toolName)
	case "send_wecom_notification":
		return requirePlatformMCPPerm(p, "platform.notifier.write", toolName)
	case "remediate_delete_pod", "remediate_rollout_restart", "remediate_scale_deployment", "remediate_rollback_deployment":
		return errors.New("权限不足: 交互式人工对话禁止直接调用受控自愈工具")
	case "query_metrics":
		if !PrincipalHasClusterPerm(p, c, "monitor.observability.read") {
			return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 的 monitor.observability.read 权限", toolName, c)
		}
		return nil
	case "get_inspection_snapshot":
		if !HasAnyInspectionDomainReadPermInCluster(p, c) {
			return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 的至少一项可观测性/告警/负载/节点/事件读权限", toolName, c)
		}
		return nil
	case "export_logs":
		if reqNS != "" {
			if !dec.CanNamespacePerm(reqNS, "log.read") && !dec.CanNamespacePerm(reqNS, "pod.log.read") {
				return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 命名空间 %s 的 log.read 或 pod.log.read 权限", toolName, c, reqNS)
			}
			return nil
		}
		allLog, allowLog := dec.FilterNamespacesByPerm("log.read")
		allPodLog, allowPodLog := dec.FilterNamespacesByPerm("pod.log.read")
		if !allLog && len(allowLog) == 0 && !allPodLog && len(allowPodLog) == 0 {
			return fmt.Errorf("权限不足: 工具 %s 缺少集群 %s 的 log.read 或 pod.log.read 权限", toolName, c)
		}
		return nil
	case "get_node_metrics":
		if !PrincipalHasClusterPerm(p, c, "cluster.node.read") {
			return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 的 cluster.node.read 权限", toolName, c)
		}
		return nil
	case "get_slo_status":
		if !PrincipalHasClusterPerm(p, c, "monitor.sla.read") {
			return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 的 monitor.sla.read 权限", toolName, c)
		}
		def := NormalizeClusterForRBAC("")
		if def != "" && c != "" && c != def {
			return fmt.Errorf("权限不足: SLA 监控仅允许在默认集群(%s)或由超级管理员查询", def)
		}
		return nil
	case "list_active_alerts", "get_alert_context":
		if !PrincipalHasClusterPerm(p, c, "alert.read") {
			return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 的 alert.read 权限", toolName, c)
		}
		return nil
	case "list_crds", "get_custom_resource":
		hasClusterCRD := PrincipalHasClusterPerm(p, c, "cluster.crd.read")
		if !hasClusterCRD && !principalHasClusterOrNSPerm(p, c, "apply.yaml") && !principalHasClusterOrNSPerm(p, c, "cluster.crd.read") {
			return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 的 cluster.crd.read 或 apply.yaml 权限", toolName, c)
		}
		if reqNS != "" && !hasClusterCRD && !dec.CanNamespacePerm(reqNS, "apply.yaml") && !dec.CanNamespacePerm(reqNS, "cluster.crd.read") {
			return fmt.Errorf("权限不足: 无权访问命名空间 %s 的 CRD/自定义资源", reqNS)
		}
		return nil
	case "get_events":
		return requireNamespaceOrAnyMCPPerm(dec, reqNS, "event.read", toolName)
	case "query_logs":
		return requireNamespaceOrAnyMCPPerm(dec, reqNS, "log.read", toolName)
	case "get_pod_metrics":
		return requireNamespaceOrAnyMCPPerm(dec, reqNS, "pod.read", toolName)
	case "get_pod_detail":
		targetNS := reqNS
		if targetNS == "" {
			targetNS = "default"
		}
		if !dec.CanNamespacePerm(targetNS, "pod.read") {
			return fmt.Errorf("权限不足: 缺少集群 %s 命名空间 %s 的 pod.read 权限", c, targetNS)
		}
		return nil
	case "get_workload_topology":
		targetNS := reqNS
		if targetNS == "" {
			targetNS = "default"
		}
		if !dec.CanNamespacePerm(targetNS, "workload.read") && !dec.CanNamespacePerm(targetNS, "helm.read") {
			return fmt.Errorf("权限不足: 缺少集群 %s 命名空间 %s 的 workload.read 或 helm.read 权限", c, targetNS)
		}
		return nil
	case "list_oom_dumps":
		return requireNamespaceOrAnyMCPPerm(dec, reqNS, "oom.read", toolName)
	case "get_sla_error_details", "get_pod_logs_k8s", "get_k8s_resource", "http_probe_readonly":
		return checkDeepTriageToolPolicy(ctx, dec, toolName, reqNS)
	case "get_secret_metadata":
		targetNS := reqNS
		if targetNS == "" {
			targetNS = "default"
		}
		if !dec.CanNamespacePerm(targetNS, "secret.read") {
			return fmt.Errorf("权限不足: 缺少集群 %s 命名空间 %s 的 secret.read 权限", c, targetNS)
		}
		return nil
	case "k8s_rollout_restart", "k8s_scale_workload", "k8s_rollback_workload",
		"k8s_delete_pod", "k8s_patch_configmap", "k8s_apply_yaml", "k8s_prepare_secret_update":
		return checkK8sWriteMCPToolPolicy(ctx, dec, toolName, reqNS)
	case "personal_memory_list", "personal_memory_read", "search_troubleshooting_experience",
		"personal_memory_write", "personal_memory_delete", "propose_troubleshooting_experience":
		return nil
	default:
		if handled, err := checkPhase4MCPToolPolicy(ctx, dec, toolName, reqNS); handled {
			return err
		}
		return fmt.Errorf("权限不足: 未识别的 MCP 工具 %s", toolName)
	}
}

func checkMCPToolScopeOnly(ctx context.Context, dec *mcpAuthzDecision, toolName, reqNS string) error {
	if strings.HasPrefix(toolName, "remediate_") {
		return errors.New("权限不足: 交互式人工对话禁止直接调用受控自愈工具")
	}
	if handled, err := checkPhase4MCPToolScopeOnly(dec, toolName, reqNS); handled {
		return err
	}
	if toolName == "get_slo_status" {
		def := NormalizeClusterForRBAC("")
		if def != "" && dec.EffCluster != "" && dec.EffCluster != def {
			return fmt.Errorf("权限不足: SLA 监控仅允许在默认集群(%s)或由超级管理员查询", def)
		}
	}
	switch toolName {
	case "get_pod_detail", "get_workload_topology", "get_secret_metadata":
		targetNS := reqNS
		if targetNS == "" {
			targetNS = "default"
		}
		if !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, targetNS) {
			return fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", targetNS)
		}
	case "k8s_rollout_restart", "k8s_scale_workload", "k8s_rollback_workload",
		"k8s_delete_pod", "k8s_patch_configmap", "k8s_apply_yaml", "k8s_prepare_secret_update":
		return checkK8sWriteMCPToolScopeOnly(dec, toolName, reqNS)
	case "get_events", "query_logs", "export_logs", "get_pod_metrics", "list_oom_dumps", "list_crds", "get_custom_resource":
		if reqNS != "" && !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, reqNS) {
			return fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", reqNS)
		}
	case "get_sla_error_details", "get_pod_logs_k8s", "get_k8s_resource", "http_probe_readonly":
		return checkDeepTriageToolScopeOnly(dec, toolName, reqNS)
	}
	return nil
}

func requirePlatformMCPPerm(p *store.Principal, perm, toolName string) error {
	if p.HasPlatformPerm(perm) {
		return nil
	}
	return fmt.Errorf("权限不足: 工具 %s 需要平台权限 %s", toolName, perm)
}

func requireNamespaceOrAnyMCPPerm(dec *mcpAuthzDecision, reqNS, perm, toolName string) error {
	if reqNS != "" {
		if !dec.CanNamespacePerm(reqNS, perm) {
			return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 命名空间 %s 的 %s 权限", toolName, dec.EffCluster, reqNS, perm)
		}
		return nil
	}
	if allAllowed, allowed := dec.FilterNamespacesByPerm(perm); !allAllowed && len(allowed) == 0 {
		return fmt.Errorf("权限不足: 工具 %s 缺少集群 %s 的 %s 权限", toolName, dec.EffCluster, perm)
	}
	return nil
}

func withMCPAuthzDecision(ctx context.Context, dec *mcpAuthzDecision) context.Context {
	if dec == nil {
		return ctx
	}
	return context.WithValue(ctx, mcpAuthzDecisionCtxKey{}, dec)
}

func mcpAuthzDecisionFromContext(ctx context.Context) *mcpAuthzDecision {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(mcpAuthzDecisionCtxKey{}).(*mcpAuthzDecision)
	return v
}

func (d *mcpAuthzDecision) queryCluster() string {
	if d == nil || d.Scope == nil {
		return ""
	}
	return d.EffCluster
}

func (d *mcpAuthzDecision) k8sClient() (*kubernetes.Clientset, error) {
	return K8s.GetClient(d.queryCluster())
}

// HasExplicitClusterAgentChatPerm 校验主体是否对显式集群标识具备 agent.chat 权限（禁止单集群归一将未授权集群静默映射为默认集群）。
func HasExplicitClusterAgentChatPerm(p *store.Principal, cluster string) bool {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	trimmed := strings.TrimSpace(cluster)
	if trimmed == "" {
		return p.HasPlatformPerm("agent.chat") || p.HasClusterPerm("", "agent.chat") || len(authorizedAgentChatClusters(p)) > 0 || p.AllClustersAllowed()
	}
	if p.HasClusterPerm(trimmed, "agent.chat") || principalHasClusterOrNSPerm(p, trimmed, "agent.chat") {
		return true
	}
	if trimmed == K8s.Normalize(trimmed) {
		return principalHasAgentChatInCluster(p, trimmed)
	}
	return false
}
