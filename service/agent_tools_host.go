package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ===== 主机管理与免密 SSH 诊断 MCP 工具集（零明文泄露）=====
// 所有 SSH 凭据（密码/私钥）仅在 Go 后端内部解密拨号，绝不返回给大模型或落入对话历史。

const (
	hostExecDefaultTimeoutSec    = 30
	hostExecNormalUserMaxTimeout = 60
	hostExecSuperAdminMaxTimeout = 180
)

// 测试及运行时设置钩子（默认直调 HostSSH / HostSFTP，普通用户非 root 限制默认关闭，按运行设置开启）。
var (
	hostExecRequireNonRootFn func() bool
	hostExecCommandRunner    func(ctx context.Context, hostID, cmd string, meta HostExecAuditMeta, timeout time.Duration) (*HostExecResult, error)
	hostProbeRunner          func(ctx context.Context, hostID string) (*HostAsset, error)
	hostFileReadRunner       func(ctx context.Context, hostID, filePath string, maxBytes int64, tailLines int) (*SFTPReadResponse, error)
)

func hostExecRequireNonRootForNormalUsers() bool {
	if hostExecRequireNonRootFn != nil {
		return hostExecRequireNonRootFn()
	}
	return EffectiveAgentHostExecRequireNonRootForNormalUsers()
}

func (s *AgentService) registerHostTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "list_hosts",
		Description: "实时列出平台已纳管的全部物理机/虚拟机/K8s 节点主机资产（含主机 ID、名称、IP、端口、分组、标签、" +
			"关联 K8s 节点名、连通状态、CPU/内存/磁盘水位、OS/内核版本与 SSH 用户名）。" +
			"排查宿主机、kubelet/containerd 或二进制中间件问题时，先调用本工具定位目标主机，无需向用户索要账号密码；" +
			"注意主机资产可能在对话期间动态增删，请勿直接沿用前几轮缓存的旧主机列表。",
	}, s.toolListHosts)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "probe_host",
		Description: "对指定纳管主机（传 host_id、IP 或名称）实时发起 SSH 连通性测试并采集最新硬件与系统水位" +
			"（OS 发行版、内核、CPU 使用率、内存使用率、根分区磁盘使用率、Uptime）。",
	}, s.toolProbeHost)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "host_exec",
		Description: "使用平台托管的加密凭据在指定主机（传 host_id、IP 或名称）上通过 SSH 执行 Shell 命令，" +
			"返回 stdout、stderr、exit_code 与耗时（无需密码/私钥，全程审计）。" +
			"支持 systemctl/journalctl/crictl/ss/df/free/dmesg/ps/top 等宿主机级深度排查。",
	}, s.toolHostExec)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "host_file_read",
		Description: "使用平台托管凭据通过 SSH/SFTP 只读读取指定主机上的配置文件或日志文件（支持 tail_lines 读取末尾行）。" +
			"适用于查看 /var/log/messages、/var/log/syslog、中间件配置与宿主机非敏感日志。",
	}, s.toolHostFileRead)
}

type agentListHostsInput struct {
	Group   string `json:"group,omitempty" jsonschema:"按分组名称过滤（可选）"`
	Keyword string `json:"keyword,omitempty" jsonschema:"按主机名、IP、K8s 节点名或标签关键字过滤（可选）"`
}

type agentProbeHostInput struct {
	Host string `json:"host" jsonschema:"目标主机 ID、IP 地址或主机名称，必填"`
}

type agentHostExecInput struct {
	Host           string `json:"host" jsonschema:"目标主机 ID、IP 地址或主机名称，必填"`
	Command        string `json:"command" jsonschema:"要在目标主机执行的 Shell 命令，必填"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"命令超时时间（秒），默认 30，普通用户上限 60，超管上限 180"`
}

type agentHostFileReadInput struct {
	Host      string `json:"host" jsonschema:"目标主机 ID、IP 地址或主机名称，必填"`
	Path      string `json:"path" jsonschema:"远端文件绝对路径（如 /var/log/messages），必填"`
	TailLines int    `json:"tail_lines,omitempty" jsonschema:"仅读取文件末尾 N 行（适合日志文件，最大 500）；0 表示从头读取"`
	MaxBytes  int64  `json:"max_bytes,omitempty" jsonschema:"最大读取字节数，默认 32768"`
}

func hostToolCorrelation(ctx context.Context, dec *mcpAuthzDecision) (actor, actorType, sessionID, turnID, toolUseID, clientIP string) {
	actor = firstNonEmptyTrimmed(dec.Actor, dec.UserID, "ai-agent")
	actorType = "human_via_ai"
	if dec.isSystem() {
		actorType = "system"
	}
	if dec.Scope != nil {
		sessionID = strings.TrimSpace(dec.Scope.SessionID)
		turnID = strings.TrimSpace(dec.Scope.TurnID)
		clientIP = strings.TrimSpace(dec.Scope.ClientIP)
	}
	toolUseID = MCPToolUseIDFromContext(ctx)
	return
}

func isUnattendedHostExec(dec *mcpAuthzDecision) bool {
	if dec == nil {
		return true
	}
	if dec.isSystem() {
		return true
	}
	if dec.Scope == nil {
		return false
	}
	if strings.TrimSpace(dec.Scope.SystemKind) != "" {
		return true
	}
	switch strings.TrimSpace(dec.Scope.AuthMode) {
	case AgentAuthModeInvestigate, AgentAuthModeSchedule, AgentAuthModeWatch:
		return true
	}
	return strings.TrimSpace(dec.Scope.PermissionMode) == "dontAsk"
}

func resolveHostExecMaxTier(dec *mcpAuthzDecision) int {
	if dec == nil {
		return -1
	}
	maxTier := -1
	switch {
	case dec.IsSuperAdmin:
		maxTier = 2
	case dec.Principal != nil:
		maxTier = hostExecMaxTierForPrincipal(dec.Principal)
	case dec.Scope != nil:
		switch strings.TrimSpace(dec.Scope.HostExecPolicy) {
		case HostExecPolicyOperate:
			maxTier = 2
		case HostExecPolicyReadonly:
			maxTier = 0
		case HostExecPolicyNone:
			maxTier = -1
		default:
			if dec.Scope.IsV2() {
				maxTier = -1
			} else {
				maxTier = 2
			}
		}
	}
	if dec.Scope != nil {
		switch strings.TrimSpace(dec.Scope.HostExecPolicy) {
		case HostExecPolicyNone:
			return -1
		case HostExecPolicyReadonly:
			if maxTier > 0 {
				maxTier = 0
			}
		}
		if (dec.Scope.ReadOnlyCeiling || strings.TrimSpace(dec.Scope.PermissionMode) == "plan") && maxTier > 0 {
			maxTier = 0
		}
	}
	return maxTier
}

func verifyHostExecApproval(ctx context.Context, dec *mcpAuthzDecision, hostID, cmd string, tier int) (string, error) {
	scope := dec.Scope
	isSuperBypass := dec.IsSuperAdmin && scope != nil && strings.TrimSpace(scope.PermissionMode) == "bypassPermissions"
	if isSuperBypass {
		return "bypass_permissions", nil
	}

	isLegacyV1 := (scope == nil || !scope.IsV2()) &&
		(dec.IsSuperAdmin || dec.Principal == nil || dec.Principal.HasPlatformPerm("host.ssh.exec"))

	sid, tid := "", ""
	if scope != nil {
		sid = strings.TrimSpace(scope.SessionID)
		tid = strings.TrimSpace(scope.TurnID)
	}
	toolUseID := MCPToolUseIDFromContext(ctx)
	expected := HostExecApprovalTicket{
		UserID:        strings.TrimSpace(dec.UserID),
		SessionID:     sid,
		TurnID:        tid,
		ToolUseID:     toolUseID,
		HostID:        strings.TrimSpace(hostID),
		CommandSHA256: ComputeHostExecCommandHash(hostID, cmd),
	}

	if tier == 0 {
		tier0Policy := ""
		if scope != nil {
			tier0Policy = strings.TrimSpace(scope.HostExecTier0Policy)
		}
		if tier0Policy == "" {
			tier0Policy = EffectiveAgentHostExecTier0Policy()
		}
		if tier0Policy == HostExecTier0PolicyAutoApprove && scope != nil && !isUnattendedHostExec(dec) {
			permMode := strings.TrimSpace(scope.PermissionMode)
			if permMode == "auto" || permMode == "plan" ||
				(scope.ReadOnlyCeiling && strings.TrimSpace(scope.AuthMode) == AgentAuthModeInteractive) {
				return "tier0_auto_approve", nil
			}
		}
		if tier0Policy == HostExecTier0PolicySessionOnce && !isUnattendedHostExec(dec) &&
			HostExecApprovals.HasTier0SessionGrant(ctx, sid, dec.UserID) {
			return "tier0_session_grant", nil
		}
		if isLegacyV1 && toolUseID == "" {
			return "legacy_v1_compat", nil
		}
		if HostExecApprovals == nil {
			return "", fmt.Errorf("主机审批票据存储未初始化")
		}
		if err := HostExecApprovals.ClaimApprovalTicket(ctx, expected); err != nil {
			return "", err
		}
		return "single_ticket", nil
	}

	if isLegacyV1 {
		return "legacy_v1_compat", nil
	}
	if HostExecApprovals == nil {
		return "", fmt.Errorf("主机审批票据存储未初始化")
	}
	if err := HostExecApprovals.ClaimApprovalTicket(ctx, expected); err != nil {
		return "", err
	}
	return "single_ticket", nil
}

func appendHostToolPlatformAudit(dec *mcpAuthzDecision, toolShortName, actor, actorType, sessionID, turnID, toolUseID, clientIP, action, hostName string, status int, durationMs int64) {
	cleanTool := stripMCPToolPrefix(toolShortName)
	entry := PlatformAuditEntry{
		UserID:     strings.TrimSpace(dec.UserID),
		Actor:      actor,
		ActorType:  actorType,
		ViaAgent:   true,
		SessionID:  sessionID,
		TurnID:     turnID,
		ToolUseID:  toolUseID,
		ToolName:   mcpToolPrefix + cleanTool,
		ClientIP:   clientIP,
		Method:     "MCP",
		Path:       "/api/agent/mcp/" + cleanTool,
		Action:     action,
		Cluster:    strings.TrimSpace(dec.EffCluster),
		Kind:       "Host",
		Name:       hostName,
		Status:     status,
		DurationMs: durationMs,
	}
	if PlatformAudit != nil {
		PlatformAudit.Append(entry)
		return
	}
	AppendPlatformAuditAsync(entry)
}

func appendHostExecPlatformAudit(dec *mcpAuthzDecision, actor, actorType, sessionID, turnID, toolUseID, clientIP, action, hostName string, status int, durationMs int64) {
	appendHostToolPlatformAudit(dec, "host_exec", actor, actorType, sessionID, turnID, toolUseID, clientIP, action, hostName, status, durationMs)
}

func (s *AgentService) toolListHosts(ctx context.Context, _ *mcp.CallToolRequest, in agentListHostsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "list_hosts", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if Hosts == nil {
		return agentToolError("主机资产存储尚未初始化")
	}
	all := currentHostAssets(Hosts.ListHostsFresh(), time.Now())
	if dec.Principal != nil && !dec.IsSuperAdmin {
		scoped := make([]HostAsset, 0, len(all))
		for _, h := range all {
			hc := h
			if PrincipalCanAccessHost(dec.Principal, &hc, "host.read") || PrincipalCanAccessHost(dec.Principal, &hc, "host.exec.readonly") {
				scoped = append(scoped, h)
			}
		}
		all = scoped
	}
	grp := strings.ToLower(strings.TrimSpace(in.Group))
	kw := strings.ToLower(strings.TrimSpace(in.Keyword))
	if grp == "" && kw == "" {
		return s.toolResult(all)
	}
	filtered := make([]HostAsset, 0, len(all))
	for _, h := range all {
		if grp != "" && !strings.EqualFold(h.Group, grp) {
			continue
		}
		if kw != "" {
			matched := strings.Contains(strings.ToLower(h.Name), kw) ||
				strings.Contains(strings.ToLower(h.IP), kw) ||
				strings.Contains(strings.ToLower(h.K8sNodeName), kw) ||
				strings.Contains(strings.ToLower(h.Group), kw) ||
				strings.Contains(strings.ToLower(h.SystemInfo.OSName), kw)
			if !matched {
				for _, t := range h.Tags {
					if strings.Contains(strings.ToLower(t), kw) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}
		filtered = append(filtered, h)
	}
	return s.toolResult(filtered)
}

func (s *AgentService) toolProbeHost(ctx context.Context, _ *mcp.CallToolRequest, in agentProbeHostInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "probe_host", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if strings.TrimSpace(in.Host) == "" {
		return agentToolError("host 参数不能为空（请传入主机 ID、IP 或名称）")
	}
	if Hosts == nil {
		return agentToolError("主机资产存储尚未初始化")
	}
	host, err := Hosts.GetHostMasked(in.Host)
	if err != nil || host == nil || host.ID == "" {
		return agentToolError("主机不存在或无权访问")
	}
	if dec.Principal != nil && !dec.IsSuperAdmin &&
		!PrincipalCanAccessHost(dec.Principal, host, "host.read") &&
		!PrincipalCanAccessHost(dec.Principal, host, "host.write") {
		return agentToolError("主机不存在或无权访问")
	}

	started := time.Now()
	probeFn := HostSSH.ProbeHost
	if hostProbeRunner != nil {
		probeFn = hostProbeRunner
	}
	updated, err := probeFn(ctx, host.ID)
	durationMs := time.Since(started).Milliseconds()
	actor, actorType, sid, tid, toolUseID, clientIP := hostToolCorrelation(ctx, dec)
	exitCode := 0
	if err != nil {
		exitCode = 1
	}
	if HostAudit != nil {
		HostAudit.Append(HostAuditEntry{
			UserID:       dec.UserID,
			Actor:        actor,
			ActorType:    actorType,
			ViaAgent:     true,
			SessionID:    sid,
			TurnID:       tid,
			ToolUseID:    toolUseID,
			ClientIP:     clientIP,
			HostID:       host.ID,
			HostName:     host.Name,
			HostIP:       host.IP,
			SSHUser:      firstNonEmptyTrimmed(host.Username, "root"),
			Action:       "ai_probe",
			Command:      "probe_host",
			RiskLevel:    "normal",
			RiskTier:     "tier0",
			ApprovalMode: "readonly_probe",
			ExitCode:     exitCode,
			DurationMs:   durationMs,
		})
	}
	probeStatus := http.StatusOK
	if err != nil {
		probeStatus = http.StatusInternalServerError
	}
	appendHostToolPlatformAudit(dec, "probe_host", actor, actorType, sid, tid, toolUseID, clientIP, "AI 探测主机", host.Name, probeStatus, durationMs)
	if err != nil {
		return agentToolError("探测主机 %s 失败: %v", in.Host, err)
	}
	return s.toolResult(updated)
}

func (s *AgentService) toolHostExec(ctx context.Context, _ *mcp.CallToolRequest, in agentHostExecInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "host_exec", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if isUnattendedHostExec(dec) {
		return agentToolError("安全策略拦截: 无人值守模式（investigate/schedule/watch/dontAsk）禁止调用 host_exec")
	}
	if strings.TrimSpace(in.Host) == "" {
		return agentToolError("host 参数不能为空（请传入主机 ID、IP 或名称）")
	}
	cmd := strings.TrimSpace(in.Command)
	if cmd == "" {
		return agentToolError("command 参数不能为空")
	}
	if Hosts == nil {
		return agentToolError("主机资产存储尚未初始化")
	}
	host, err := Hosts.GetHostMasked(in.Host)
	if err != nil || host == nil || host.ID == "" {
		return agentToolError("主机不存在或无权访问")
	}
	if dec.Principal != nil && !dec.IsSuperAdmin && !PrincipalCanAccessHost(dec.Principal, host, "host.exec.readonly") {
		return agentToolError("主机不存在或无权访问")
	}

	actor, actorType, sid, tid, toolUseID, clientIP := hostToolCorrelation(ctx, dec)
	allowAllNS := dec.IsSuperAdmin || (dec.Scope != nil && dec.Scope.AllNamespaces)
	report := ClassifyShellCommand(cmd, ShellGuardOptions{
		Target:             ShellTargetHostExec,
		IsSuperAdmin:       dec.IsSuperAdmin,
		AllowAllNamespaces: allowAllNS,
	})
	if report.Tier == 3 || report.HardBlocked {
		if HostAudit != nil {
			HostAudit.Append(HostAuditEntry{
				UserID:       dec.UserID,
				Actor:        actor,
				ActorType:    actorType,
				ViaAgent:     true,
				SessionID:    sid,
				TurnID:       tid,
				ToolUseID:    toolUseID,
				ClientIP:     clientIP,
				HostID:       host.ID,
				HostName:     host.Name,
				HostIP:       host.IP,
				SSHUser:      firstNonEmptyTrimmed(host.Username, "root"),
				Action:       "ai_exec",
				Command:      cmd,
				RiskLevel:    "high_risk_blocked",
				RiskTier:     "tier3",
				ApprovalMode: "blocked",
			})
		}
		appendHostExecPlatformAudit(dec, actor, actorType, sid, tid, toolUseID, clientIP, "host_exec_tier3_blocked", host.Name, http.StatusForbidden, 0)
		return agentToolError("安全策略拦截：%s（命令: %s）", report.Reason, cmd)
	}

	maxTier := resolveHostExecMaxTier(dec)
	if maxTier < 0 || report.Tier > maxTier {
		return agentToolError("权限不足: 当前账号最高仅允许执行 Tier %d 主机命令，该命令判定为 Tier %d（%s）", maxTier, report.Tier, report.Reason)
	}
	if report.Tier > 0 && dec.Principal != nil && !dec.IsSuperAdmin && !PrincipalCanAccessHost(dec.Principal, host, "host.exec.operate") {
		return agentToolError("主机不存在或无权访问")
	}

	approvalMode, aerr := verifyHostExecApproval(ctx, dec, host.ID, cmd, report.Tier)
	if aerr != nil {
		return agentToolError("审批校验失败: %v", aerr)
	}

	timeoutSec := in.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = hostExecDefaultTimeoutSec
	}
	maxTimeout := hostExecSuperAdminMaxTimeout
	if !dec.IsSuperAdmin {
		maxTimeout = hostExecNormalUserMaxTimeout
	}
	if timeoutSec > maxTimeout {
		timeoutSec = maxTimeout
	}

	if !dec.IsSuperAdmin && HostExecApprovals != nil {
		rateUID := firstNonEmptyTrimmed(dec.UserID, actor)
		releaseSlot, cerr := HostExecApprovals.AcquireConcurrencySlot(ctx, rateUID)
		if cerr != nil {
			return agentToolError("%s", cerr.Error())
		}
		defer releaseSlot()
		if rerr := HostExecApprovals.CheckAndRecordRateLimit(ctx, rateUID); rerr != nil {
			return agentToolError("%s", rerr.Error())
		}
	}

	if err := verifyInteractiveWriteTurnLease(ctx, dec.Scope, "host_exec"); err != nil {
		return agentToolError("%s", err.Error())
	}

	execMeta := HostExecAuditMeta{
		UserID:                       dec.UserID,
		Actor:                        actor,
		ActorType:                    actorType,
		ViaAgent:                     true,
		Action:                       "ai_exec",
		SessionID:                    sid,
		TurnID:                       tid,
		ToolUseID:                    toolUseID,
		ClientIP:                     clientIP,
		RiskTier:                     fmt.Sprintf("tier%d", report.Tier),
		ApprovalMode:                 approvalMode,
		Tier:                         report.Tier,
		Principal:                    dec.Principal,
		RequireNonRootForNormalUsers: hostExecRequireNonRootForNormalUsers(),
	}
	execFn := HostSSH.ExecCommandWithAuditV2
	if hostExecCommandRunner != nil {
		execFn = hostExecCommandRunner
	}

	started := time.Now()
	var res *HostExecResult
	if report.Tier == 0 {
		res, err = execFn(ctx, host.ID, cmd, execMeta, time.Duration(timeoutSec)*time.Second)
	} else {
		err = s.runToolWrite(ctx, dec, ActionKindHostExec, "host_exec", []string{host.ID, cmd}, func() error {
			var execErr error
			res, execErr = execFn(ctx, host.ID, cmd, execMeta, time.Duration(timeoutSec)*time.Second)
			return execErr
		})
	}
	durationMs := time.Since(started).Milliseconds()
	execStatus := http.StatusOK
	if err != nil {
		execStatus = http.StatusInternalServerError
	}
	appendHostExecPlatformAudit(dec, actor, actorType, sid, tid, toolUseID, clientIP, fmt.Sprintf("host_exec_tier%d", report.Tier), host.Name, execStatus, durationMs)
	if err != nil {
		return agentToolError("主机 %s 命令执行失败: %v", in.Host, err)
	}
	if res != nil {
		res.Stdout = SanitizeAuditText(res.Stdout)
		res.Stderr = SanitizeAuditText(res.Stderr)
	}
	return s.toolResult(res)
}

func (s *AgentService) toolHostFileRead(ctx context.Context, _ *mcp.CallToolRequest, in agentHostFileReadInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "host_file_read", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if strings.TrimSpace(in.Host) == "" {
		return agentToolError("host 参数不能为空")
	}
	if strings.TrimSpace(in.Path) == "" {
		return agentToolError("path 参数不能为空")
	}
	if Hosts == nil {
		return agentToolError("主机资产存储尚未初始化")
	}
	host, err := Hosts.GetHostMasked(in.Host)
	if err != nil || host == nil || host.ID == "" {
		return agentToolError("主机不存在或无权访问")
	}
	if dec.Principal != nil && !dec.IsSuperAdmin && !PrincipalCanAccessHost(dec.Principal, host, "host.sftp.read") {
		return agentToolError("主机不存在或无权访问")
	}

	actor, actorType, sid, tid, toolUseID, clientIP := hostToolCorrelation(ctx, dec)
	allowAllNS := dec.IsSuperAdmin || (dec.Scope != nil && dec.Scope.AllNamespaces)
	if blocked, reason := IsSensitiveHostFilePath(in.Path, allowAllNS); blocked {
		if HostAudit != nil {
			HostAudit.Append(HostAuditEntry{
				UserID:       dec.UserID,
				Actor:        actor,
				ActorType:    actorType,
				ViaAgent:     true,
				SessionID:    sid,
				TurnID:       tid,
				ToolUseID:    toolUseID,
				ClientIP:     clientIP,
				HostID:       host.ID,
				HostName:     host.Name,
				HostIP:       host.IP,
				SSHUser:      firstNonEmptyTrimmed(host.Username, "root"),
				Action:       "ai_sftp_read",
				Command:      in.Path,
				RiskLevel:    "high_risk_blocked",
				RiskTier:     "tier3",
				ApprovalMode: "blocked",
			})
		}
		appendHostToolPlatformAudit(dec, "host_file_read", actor, actorType, sid, tid, toolUseID, clientIP, "host_file_read_blocked", host.Name+":"+in.Path, http.StatusForbidden, 0)
		return agentToolError("安全策略拦截：%s", reason)
	}

	maxBytes := in.MaxBytes
	if maxBytes <= 0 || maxBytes > 65536 {
		maxBytes = 32768
	}
	tailLines := in.TailLines
	if tailLines > 500 {
		tailLines = 500
	}

	started := time.Now()
	readFn := HostSFTP.ReadFile
	if hostFileReadRunner != nil {
		readFn = hostFileReadRunner
	}
	res, err := readFn(ctx, host.ID, in.Path, maxBytes, tailLines)
	durationMs := time.Since(started).Milliseconds()
	exitCode := 0
	if err != nil {
		exitCode = 1
	}
	if HostAudit != nil {
		HostAudit.Append(HostAuditEntry{
			UserID:       dec.UserID,
			Actor:        actor,
			ActorType:    actorType,
			ViaAgent:     true,
			SessionID:    sid,
			TurnID:       tid,
			ToolUseID:    toolUseID,
			ClientIP:     clientIP,
			HostID:       host.ID,
			HostName:     host.Name,
			HostIP:       host.IP,
			SSHUser:      firstNonEmptyTrimmed(host.Username, "root"),
			Action:       "ai_sftp_read",
			Command:      in.Path,
			RiskLevel:    "normal",
			RiskTier:     "tier0",
			ApprovalMode: "readonly_file",
			ExitCode:     exitCode,
			DurationMs:   durationMs,
		})
	}
	readStatus := http.StatusOK
	if err != nil {
		readStatus = http.StatusInternalServerError
	}
	appendHostToolPlatformAudit(dec, "host_file_read", actor, actorType, sid, tid, toolUseID, clientIP, "AI 读取主机文件", host.Name+":"+in.Path, readStatus, durationMs)
	if err != nil {
		return agentToolError("读取主机 %s 文件 %s 失败: %v", in.Host, in.Path, err)
	}
	if res != nil {
		res.Content = SanitizeAuditText(res.Content)
	}
	return s.toolResult(res)
}

func buildHostExecToolPreview(p *store.Principal, toolInput map[string]any, resp *K8sToolPreviewResponse) *K8sToolPreviewResponse {
	hostRef := getInputString(toolInput, "host")
	cmd := getInputString(toolInput, "command")
	resp.Supported = true
	resp.Kind = "Host"
	resp.Name = hostRef
	resp.Summary = "在托管主机执行命令"

	isSuper := p == nil || p.IsSuperAdmin || p.Breakglass
	var resolvedHost *HostAsset
	if Hosts != nil && hostRef != "" {
		if h, err := Hosts.GetHostMasked(hostRef); err == nil && h != nil {
			resolvedHost = h
		}
	}
	allowAllNS := isSuper || principalAllowAllNamespacesForHost(p, resolvedHost)
	report := ClassifyShellCommand(cmd, ShellGuardOptions{
		Target:             ShellTargetHostExec,
		IsSuperAdmin:       isSuper,
		AllowAllNamespaces: allowAllNS,
	})
	resp.ShellInspection = &report
	resp.SingleApprovalOnly = report.Tier > 0

	if resolvedHost != nil {
		reqPerm := "host.exec.readonly"
		if report.Tier > 0 {
			reqPerm = "host.exec.operate"
		}
		if p != nil && !isSuper && !PrincipalCanAccessHost(p, resolvedHost, reqPerm) {
			resp.Blocked = true
			resp.BlockReason = "主机不存在或无权访问"
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, resp.BlockReason)
		} else {
			sshUser := strings.TrimSpace(resolvedHost.Username)
			if Hosts != nil {
				if auth, err := Hosts.ResolveHostAuthForTier(resolvedHost.ID, report.Tier, p, false); err == nil && auth != nil && strings.TrimSpace(auth.Username) != "" {
					sshUser = strings.TrimSpace(auth.Username)
				}
			}
			if sshUser == "" {
				sshUser = "root"
			}
			sens := strings.TrimSpace(resolvedHost.Sensitivity)
			if sens == "" {
				sens = HostSensitivityStandard
			}
			resp.Name = resolvedHost.Name
			resp.Cluster = resolvedHost.ClusterName
			resp.HostTarget = &HostExecPreviewTarget{
				HostID:      resolvedHost.ID,
				HostName:    resolvedHost.Name,
				IP:          resolvedHost.IP,
				SSHUser:     sshUser,
				Sensitivity: sens,
				ClusterName: resolvedHost.ClusterName,
			}
			if isControlPlaneHost(resolvedHost) {
				resp.Warnings = append(resp.Warnings, "目标主机为 K8s 控制面节点，请谨慎操作")
			}
			if strings.EqualFold(sshUser, "root") {
				resp.Warnings = append(resp.Warnings, "当前将以 root SSH 账号执行命令")
			}
		}
	}

	switch report.Tier {
	case 3:
		resp.Blocked = true
		if resp.BlockReason == "" {
			resp.BlockReason = report.Reason
		}
		resp.RiskLevel = "high"
		if report.Reason != "" {
			resp.RiskReasons = append(resp.RiskReasons, report.Reason)
		}
	case 2:
		resp.RiskLevel = "high"
		if report.Reason != "" {
			resp.RiskReasons = append(resp.RiskReasons, report.Reason)
		}
		if report.HostK8sBypass && report.HostK8sBypassReason != "" {
			resp.Warnings = append(resp.Warnings, report.HostK8sBypassReason)
		}
	case 1:
		if !resp.Blocked {
			resp.RiskLevel = "medium"
		}
		if report.Reason != "" {
			resp.RiskReasons = append(resp.RiskReasons, report.Reason)
		}
	default:
		if !resp.Blocked {
			resp.RiskLevel = "low"
		}
	}

	if !resp.Blocked && p != nil && !isSuper {
		maxTier := hostExecMaxTierForPrincipal(p)
		if maxTier < 0 || report.Tier > maxTier {
			resp.Blocked = true
			resp.BlockReason = fmt.Sprintf("权限不足: 当前账号最高仅允许执行 Tier %d 主机命令", maxTier)
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, resp.BlockReason)
		}
	}
	return resp
}
