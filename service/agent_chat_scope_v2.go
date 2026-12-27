package service

import (
	"bufio"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// ErrCodeShellForbidden 表示缺少 agent.shell.exec 权限时禁止调用 ! 直通平台终端命令。
const ErrCodeShellForbidden = "shell_forbidden"

var inspectionDomainReadPerms = []string{
	"monitor.observability.read",
	"monitor.sla.read",
	"alert.read",
	"pod.read",
	"workload.read",
	"event.read",
	"cluster.node.read",
	"cluster.read",
}

// HasAnyInspectionDomainReadPerm 判断主体在任意授权集群是否具备至少一项巡检域读权限。
func HasAnyInspectionDomainReadPerm(p *store.Principal, scopeClusters []string) bool {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	for _, perm := range inspectionDomainReadPerms {
		if principalHasClusterOrNSPermAcross(p, scopeClusters, perm) {
			return true
		}
	}
	return false
}

// HasAnyInspectionDomainReadPermInCluster 判断主体在目标集群是否具备至少一项巡检域读权限。
func HasAnyInspectionDomainReadPermInCluster(p *store.Principal, cluster string) bool {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	for _, perm := range inspectionDomainReadPerms {
		if principalHasClusterOrNSPerm(p, cluster, perm) {
			return true
		}
	}
	return false
}

func isUnattendedExecutionScope(scope *AgentExecutionScope) bool {
	if scope == nil {
		return false
	}
	if strings.TrimSpace(scope.SystemKind) != "" {
		return true
	}
	switch strings.TrimSpace(scope.AuthMode) {
	case AgentAuthModeInvestigate, AgentAuthModeSchedule, AgentAuthModeWatch:
		return true
	}
	return strings.TrimSpace(scope.PermissionMode) == agentUnattendedPermissionMode
}

// isMutatingMCPToolForCeiling 判断工具在只读上限（ReadOnlyCeiling）下是否属于变更类工具并须硬拦截。
// 对于拥有显式交互式 host.exec.readonly 策略的主体，host_exec 允许进入 toolHostExec 执行 Tier 0 只读校验；
// 对于已认证的交互式非 plan 对话主体，personal_memory_write/delete 允许管理本人私有记忆；
// 其他任何 ReadOnlyCeiling 场景（如 /watch、plan、无人值守或超管受限只读作用域）一律硬拒绝。
func isMutatingMCPToolForCeiling(scope *AgentExecutionScope, toolName string) bool {
	clean := stripMCPToolPrefix(toolName)
	if isInteractiveK8sWriteMCPTool(clean) || clean == "propose_troubleshooting_experience" || clean == "send_wecom_notification" || strings.HasPrefix(clean, "remediate_") {
		return true
	}
	if isPersonalMemoryWriteMCPTool(clean) {
		if scope != nil &&
			scope.AuthMode == AgentAuthModeInteractive &&
			strings.TrimSpace(scope.UserID) != "" &&
			!isUnattendedExecutionScope(scope) &&
			strings.TrimSpace(scope.PermissionMode) != "plan" {
			return false
		}
		return true
	}
	if clean == "host_exec" {
		if scope != nil &&
			scope.AuthMode == AgentAuthModeInteractive &&
			scope.HostExecPolicy == HostExecPolicyReadonly &&
			!isUnattendedExecutionScope(scope) {
			return false
		}
		return true
	}
	return false
}

func hasAnyWriteMCPTool(allowedTools []string, hostExecPolicy string, allowPlatformShell bool) bool {
	if allowPlatformShell || hostExecPolicy == HostExecPolicyOperate {
		return true
	}
	for _, tool := range allowedTools {
		clean := stripMCPToolPrefix(tool)
		if isInteractiveK8sWriteMCPTool(clean) || clean == "send_wecom_notification" {
			return true
		}
	}
	return false
}

func hasAnyWriteMCPToolMap(tools map[string]struct{}, hostExecPolicy string, allowPlatformShell bool) bool {
	if allowPlatformShell || hostExecPolicy == HostExecPolicyOperate {
		return true
	}
	for tool := range tools {
		clean := stripMCPToolPrefix(tool)
		if isInteractiveK8sWriteMCPTool(clean) || clean == "send_wecom_notification" {
			return true
		}
	}
	return false
}

// CurrentRBACVersionSnapshot 返回主体当前 RBAC 版本快照标识（供 AgentExecutionScope v2 记录）。
func CurrentRBACVersionSnapshot(p *store.Principal) string {
	if p == nil {
		return ""
	}
	return "tv:" + strconv.FormatInt(p.User.TokenVersion, 10)
}

// AllowedPermissionModesForScope 返回前端权限模式选择器允许呈现的模式列表（非 nil 切片）。
func AllowedPermissionModesForScope(scope *AgentExecutionScope) []string {
	if scope == nil {
		return []string{"plan", "default"}
	}
	if scope.AllowPlatformShell && !scope.ReadOnlyCeiling {
		return []string{"plan", "default", "auto", "bypassPermissions"}
	}
	if scope.HasAnyWriteTool && !scope.ReadOnlyCeiling {
		return []string{"plan", "default", "auto"}
	}
	return []string{"plan", "default"}
}

// EffectiveRoleSummaryForPrincipal 构造当前用户在前端能力徽章中展示的角色摘要。
func EffectiveRoleSummaryForPrincipal(p *store.Principal, targetCluster string) string {
	if p == nil {
		return "只读诊断"
	}
	if p.IsSuperAdmin || p.Breakglass {
		return "超级管理员"
	}
	seen := make(map[string]struct{})
	names := make([]string, 0, len(p.Roles))
	normTarget := NormalizeClusterForRBAC(targetCluster)
	for _, r := range p.Roles {
		if r.ScopeType != store.ScopePlatform && normTarget != "" && r.Cluster != "" && r.Cluster != "*" && !SameRBACCluster(r.Cluster, normTarget) {
			continue
		}
		label := firstNonEmptyTrimmed(r.RoleName, r.RoleCode)
		if label == "" {
			continue
		}
		if _, dup := seen[label]; !dup {
			seen[label] = struct{}{}
			names = append(names, label)
		}
	}
	if len(names) == 0 {
		for _, r := range p.Roles {
			label := firstNonEmptyTrimmed(r.RoleName, r.RoleCode)
			if label == "" {
				continue
			}
			if _, dup := seen[label]; !dup {
				seen[label] = struct{}{}
				names = append(names, label)
			}
		}
	}
	if len(names) == 0 {
		return "受限诊断"
	}
	sort.Strings(names)
	return strings.Join(names, " / ")
}

// EnforceChatScopeV2AndPermissionCeiling 为交互式对话补齐 v2 执行作用域字段、捕获客户端 IP、
// 强制校验权限模式天花板与 ! 直通终端命令门禁（在进入 broker/sidecar 前拦截）。
func EnforceChatScopeV2AndPermissionCeiling(p *store.Principal, req *AgentChatRequest, clientIP string) error {
	if req == nil {
		return nil
	}
	isBang := strings.HasPrefix(strings.TrimSpace(req.Message), "!")
	mode := strings.TrimSpace(req.PermissionMode)
	if mode == "ask" {
		mode = "default"
	}
	if mode == "" {
		mode = "auto"
	}

	if req.ExecutionScope != nil {
		scope := req.ExecutionScope
		if scope.ScopeVersion < AgentScopeVersionV2 {
			scope.ScopeVersion = AgentScopeVersionV2
		}
		if strings.TrimSpace(scope.AuthMode) == "" {
			if strings.TrimSpace(scope.SystemKind) != "" {
				scope.AuthMode = strings.TrimSpace(scope.SystemKind)
			} else {
				scope.AuthMode = AgentAuthModeInteractive
			}
		}
		if ip := strings.TrimSpace(clientIP); ip != "" {
			scope.ClientIP = ip
		}
		if scope.HostExecTier0Policy == "" {
			scope.HostExecTier0Policy = EffectiveAgentHostExecTier0Policy()
		}
		if p != nil && scope.RBACVersion == "" {
			scope.RBACVersion = CurrentRBACVersionSnapshot(p)
		}

		isSuper := scope.IsSuperAdmin || (p != nil && (p.IsSuperAdmin || p.Breakglass))
		if scope.AuthMode == AgentAuthModeInteractive {
			if mode == agentUnattendedPermissionMode {
				return &ChatAdmissionError{Code: "permission_mode_forbidden", Message: "禁止通过交互式对话接口使用 dontAsk 权限模式"}
			}
			if mode == "bypassPermissions" && (!isSuper || !scope.AllowPlatformShell) {
				return &ChatAdmissionError{Code: "permission_mode_forbidden", Message: "仅持有 agent.shell.exec 的超级管理员允许启用 bypassPermissions 模式"}
			}
			if !scope.HasAnyWriteTool && !scope.AllowPlatformShell && !isSuper {
				scope.ReadOnlyCeiling = true
				if mode == "bypassPermissions" || mode == "acceptEdits" {
					mode = "default"
				}
			}
			scope.PermissionMode = mode
			req.PermissionMode = mode
		}
		if isBang && !scope.AllowPlatformShell {
			return &ChatAdmissionError{
				Code:    ErrCodeShellForbidden,
				Message: "当前账号缺少 agent.shell.exec 权限，禁止使用 ! 平台终端直通命令",
			}
		}
		return nil
	}

	if isBang {
		allowShell := p == nil || p.HasPlatformPerm("agent.shell.exec")
		if !allowShell {
			return &ChatAdmissionError{
				Code:    ErrCodeShellForbidden,
				Message: "当前账号缺少 agent.shell.exec 权限，禁止使用 ! 平台终端直通命令",
			}
		}
	}
	return nil
}

// ValidateTurnBangShellAllowed 在准备回合执行作用域时做二次兜底：禁止无 agent.shell.exec 权限的主体发送 ! 直通终端命令。
func ValidateTurnBangShellAllowed(req *AgentChatRequest, execScope *AgentExecutionScope) error {
	if req == nil || !strings.HasPrefix(strings.TrimSpace(req.Message), "!") {
		return nil
	}
	if execScope == nil || !execScope.AllowPlatformShell || execScope.ReadOnlyCeiling || isUnattendedExecutionScope(execScope) {
		return &ChatAdmissionError{
			Code:    ErrCodeShellForbidden,
			Message: "当前账号缺少 agent.shell.exec 权限，禁止使用 ! 平台终端直通命令",
		}
	}
	return nil
}

func finalizeTurnExecutionScopeV2(req *AgentChatRequest, execScope *AgentExecutionScope) {
	if execScope == nil {
		return
	}
	if execScope.ScopeVersion < AgentScopeVersionV2 {
		execScope.ScopeVersion = AgentScopeVersionV2
	}
	if strings.TrimSpace(execScope.AuthMode) == "" {
		if sk := strings.TrimSpace(execScope.SystemKind); sk != "" {
			execScope.AuthMode = sk
		} else {
			execScope.AuthMode = AgentAuthModeInteractive
		}
	}
	if execScope.HostExecTier0Policy == "" {
		execScope.HostExecTier0Policy = EffectiveAgentHostExecTier0Policy()
	}
	if req != nil && strings.TrimSpace(execScope.PermissionMode) == "" {
		mode := strings.TrimSpace(req.PermissionMode)
		if mode == "ask" {
			mode = "default"
		}
		if mode == "" {
			if isUnattendedExecutionScope(execScope) {
				mode = agentUnattendedPermissionMode
			} else {
				mode = "auto"
			}
		}
		execScope.PermissionMode = mode
	}
	if execScope.ReadOnlyCeiling && execScope.PermissionMode == "bypassPermissions" {
		execScope.PermissionMode = "default"
	}
	if req != nil && execScope.AuthMode == AgentAuthModeInteractive && execScope.ReadOnlyCeiling {
		if req.PermissionMode == "bypassPermissions" || req.PermissionMode == "acceptEdits" {
			req.PermissionMode = "default"
		}
	}
	if !execScope.IsSuperAdmin && !execScope.AllowPlatformShell && execScope.PermissionMode == "bypassPermissions" {
		execScope.PermissionMode = "default"
		if req != nil {
			req.PermissionMode = "default"
		}
	}
}

func formatUnauthorizedScopeCeilingErr(toolName string) error {
	return fmt.Errorf("权限不足: 当前只读作用域禁止调用变更工具 %s", toolName)
}

// proxySSE 纯透传的 SSE 帧解析：逐帧回调，不做任何记账。
// Chat() 里那份循环织入了会话元数据维护，语义不同，故不复用。
func proxySSE(body io.Reader, emit func(event string, data []byte)) error {
	reader := bufio.NewReader(body)
	var evName, evData string
	flush := func() {
		if evName == "" {
			return
		}
		emit(evName, []byte(evData))
		evName, evData = "", ""
	}
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				flush()
			case strings.HasPrefix(line, "event: "):
				evName = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				evData = strings.TrimPrefix(line, "data: ")
			}
		}
		if err != nil {
			if err == io.EOF {
				flush()
				return nil
			}
			return err
		}
	}
}
