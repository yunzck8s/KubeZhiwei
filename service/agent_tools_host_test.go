package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mcpResultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); ok {
		return tc.Text
	}
	b, _ := json.Marshal(res.Content[0])
	return string(b)
}

func newTestAgentServiceForHostTools(t *testing.T) *AgentService {
	t.Helper()
	return &AgentService{
		ActionLedger: NewAgentActionLedgerService(nil),
	}
}

func TestAgentToolsHost_UnattendedHardBan(t *testing.T) {
	savedHosts := Hosts
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Hosts = savedHosts
		SetHARuntime(savedRT)
	})
	SetHARuntime(nil)
	hs, worker, _ := newTestHostStoreForExec(t)
	Hosts = hs
	svc := newTestAgentServiceForHostTools(t)

	unattendedScopes := []*AgentExecutionScope{
		{UserID: "system:investigate", SystemKind: AgentSessionKindInvestigate, AuthMode: AgentAuthModeInvestigate, AllowedMCPTools: []string{"mcp__kubea__host_exec"}, ScopeVersion: AgentScopeVersionV2},
		{UserID: "system:schedule", SystemKind: AgentSessionKindSchedule, AuthMode: AgentAuthModeSchedule, AllowedMCPTools: []string{"mcp__kubea__host_exec"}, ScopeVersion: AgentScopeVersionV2},
		{UserID: "u-1", IsSuperAdmin: true, AuthMode: AgentAuthModeWatch, AllowedMCPTools: []string{"mcp__kubea__host_exec"}, ScopeVersion: AgentScopeVersionV2},
		{UserID: "u-1", IsSuperAdmin: true, AuthMode: AgentAuthModeInteractive, PermissionMode: "dontAsk", AllowedMCPTools: []string{"mcp__kubea__host_exec"}, ScopeVersion: AgentScopeVersionV2},
	}
	for i, sc := range unattendedScopes {
		ctx := withAgentExecutionScope(context.Background(), sc)
		res, _, err := svc.toolHostExec(ctx, nil, agentHostExecInput{Host: worker.ID, Command: "df -h"})
		if err != nil {
			t.Fatalf("case %d returned unexpected go err: %v", i, err)
		}
		txt := mcpResultText(t, res)
		if !res.IsError && !strings.Contains(txt, "禁止") && !strings.Contains(txt, "权限不足") {
			t.Fatalf("case %d unattended mode must be rejected, got: %s", i, txt)
		}
	}
}

func TestAgentToolsHost_ExecTierApprovalSanitizeAndBounds(t *testing.T) {
	savedTurns := Turns
	savedHosts := Hosts
	savedApprovals := HostExecApprovals
	savedHostAudit := HostAudit
	savedPlatformAudit := PlatformAudit
	savedRunner := hostExecCommandRunner
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Turns = savedTurns
		Hosts = savedHosts
		HostExecApprovals = savedApprovals
		HostAudit = savedHostAudit
		PlatformAudit = savedPlatformAudit
		hostExecCommandRunner = savedRunner
		SetHARuntime(savedRT)
	})
	Turns = nil
	SetHARuntime(nil)

	hs, worker, _ := newTestHostStoreForExec(t)
	Hosts = hs
	HostExecApprovals = NewHostExecApprovalStore(nil)
	HostAudit = NewHostAuditLog(filepath.Join(t.TempDir(), "host_audit.jsonl"))
	PlatformAudit = NewPlatformAuditLog(filepath.Join(t.TempDir(), "platform_audit.jsonl"))
	svc := newTestAgentServiceForHostTools(t)

	var lastMeta HostExecAuditMeta
	var lastTimeout time.Duration
	hostExecCommandRunner = func(_ context.Context, hostID, cmd string, meta HostExecAuditMeta, timeout time.Duration) (*HostExecResult, error) {
		lastMeta = meta
		lastTimeout = timeout
		return &HostExecResult{
			HostID:   hostID,
			HostName: worker.Name,
			HostIP:   worker.IP,
			SSHUser:  "kubea-ro",
			Command:  cmd,
			Stdout:   "client-key-data: SUPERSECRETKEYBASE64\nroot:$6$saltsalt$ABCDEF1234567890abcdef:19000:0:99999:7:::",
			Stderr:   "token: secret-bearer-token-999",
			ExitCode: 0,
		}, nil
	}

	// 1. Tier 0 auto_approve in auto mode for readonly scope -> allowed + timeout clamped to 60s + stdout/stderr sanitized
	roScope := &AgentExecutionScope{
		UserID:              "u-ro",
		Actor:               "alice",
		SessionID:           "sess-1",
		TurnID:              "turn-1",
		ScopeVersion:        AgentScopeVersionV2,
		AuthMode:            AgentAuthModeInteractive,
		PermissionMode:      "auto",
		HostExecPolicy:      HostExecPolicyReadonly,
		HostExecTier0Policy: "auto_approve",
		ClientIP:            "10.0.0.99",
		AllowedMCPTools:     []string{"mcp__kubea__host_exec"},
	}
	ctxRO := WithMCPToolUseID(withAgentExecutionScope(context.Background(), roScope), "tu-auto-t0")
	res, _, err := svc.toolHostExec(ctxRO, nil, agentHostExecInput{Host: worker.IP, Command: "df -h", TimeoutSeconds: 180})
	if err != nil {
		t.Fatalf("Tier 0 auto_approve err: %v", err)
	}
	txt := mcpResultText(t, res)
	if res.IsError || strings.Contains(txt, "SUPERSECRETKEYBASE64") || strings.Contains(txt, "ABCDEF1234567890abcdef") || strings.Contains(txt, "secret-bearer-token-999") {
		t.Fatalf("expected sanitized Tier 0 output without error, got: %s", txt)
	}
	if !strings.Contains(txt, auditRedactedPlaceholder) {
		t.Fatalf("expected redacted placeholder in output, got: %s", txt)
	}
	if lastTimeout != 60*time.Second {
		t.Fatalf("normal user timeout must clamp to 60s, got %s", lastTimeout)
	}
	if !lastMeta.ViaAgent || lastMeta.ActorType != "human_via_ai" || lastMeta.SessionID != "sess-1" ||
		lastMeta.TurnID != "turn-1" || lastMeta.ToolUseID != "tu-auto-t0" || lastMeta.ClientIP != "10.0.0.99" ||
		lastMeta.RiskTier != "tier0" || lastMeta.ApprovalMode != "tier0_auto_approve" {
		t.Fatalf("unexpected HostExecAuditMeta: %+v", lastMeta)
	}

	// 2. Readonly scope attempting Tier 1 -> denied
	resT1Denied, _, _ := svc.toolHostExec(ctxRO, nil, agentHostExecInput{Host: worker.ID, Command: "systemctl restart nginx"})
	if !strings.Contains(mcpResultText(t, resT1Denied), "权限不足") {
		t.Fatalf("readonly scope must reject Tier 1, got: %s", mcpResultText(t, resT1Denied))
	}

	// 3. Operate scope v2 Tier 1 without ticket -> rejected; with 6-tuple ticket -> succeeds ONCE + emits PlatformAudit; replay -> rejected
	opScope := &AgentExecutionScope{
		UserID:              "u-op",
		Actor:               "bob",
		SessionID:           "sess-2",
		TurnID:              "turn-2",
		ScopeVersion:        AgentScopeVersionV2,
		AuthMode:            AgentAuthModeInteractive,
		PermissionMode:      "auto",
		HostExecPolicy:      HostExecPolicyOperate,
		HostExecTier0Policy: "always_ask",
		ClientIP:            "10.0.0.88",
		AllowedMCPTools:     []string{"mcp__kubea__host_exec"},
	}
	ctxOpNoTicket := WithMCPToolUseID(withAgentExecutionScope(context.Background(), opScope), "tu-op-1")
	resNoTicket, _, _ := svc.toolHostExec(ctxOpNoTicket, nil, agentHostExecInput{Host: worker.ID, Command: "systemctl restart nginx"})
	if !strings.Contains(mcpResultText(t, resNoTicket), "审批校验失败") {
		t.Fatalf("v2 Tier 1 without ticket must fail, got: %s", mcpResultText(t, resNoTicket))
	}

	if err := HostExecApprovals.MintApprovalTicket(context.Background(), HostExecApprovalTicket{
		UserID:        "u-op",
		SessionID:     "sess-2",
		TurnID:        "turn-2",
		ToolUseID:     "tu-op-1",
		HostID:        worker.ID,
		CommandSHA256: ComputeHostExecCommandHash(worker.ID, "systemctl restart nginx"),
	}); err != nil {
		t.Fatalf("mint ticket failed: %v", err)
	}
	resOpOK, _, _ := svc.toolHostExec(ctxOpNoTicket, nil, agentHostExecInput{Host: worker.ID, Command: "systemctl restart nginx"})
	if resOpOK.IsError || strings.Contains(mcpResultText(t, resOpOK), "ERROR:") {
		t.Fatalf("v2 Tier 1 with valid ticket failed: %s", mcpResultText(t, resOpOK))
	}
	if lastMeta.ApprovalMode != "single_ticket" || lastMeta.RiskTier != "tier1" {
		t.Fatalf("unexpected Tier 1 meta: %+v", lastMeta)
	}
	// Replay fails because ticket was atomically consumed
	resOpReplay, _, _ := svc.toolHostExec(ctxOpNoTicket, nil, agentHostExecInput{Host: worker.ID, Command: "systemctl restart nginx"})
	if !strings.Contains(mcpResultText(t, resOpReplay), "审批校验失败") {
		t.Fatalf("ticket replay must fail, got: %s", mcpResultText(t, resOpReplay))
	}

	// 4. Tier 3 hard-blocked emits HostAudit + PlatformAudit
	resT3, _, _ := svc.toolHostExec(ctxOpNoTicket, nil, agentHostExecInput{Host: worker.ID, Command: "r'm' -rf /"})
	if !strings.Contains(mcpResultText(t, resT3), "安全策略拦截") {
		t.Fatalf("Tier 3 quote-evasion rm -rf / must be blocked, got: %s", mcpResultText(t, resT3))
	}
	totalHA, haItems := HostAudit.List("", worker.ID, "", "", 1, 10)
	if totalHA < 1 || haItems[0].RiskTier != "tier3" || !haItems[0].ViaAgent || haItems[0].SessionID != "sess-2" {
		t.Fatalf("expected Tier 3 block HostAudit with correlation, got total=%d items=%+v", totalHA, haItems)
	}
	totalPA, paItems := PlatformAudit.List("", "MCP", "Host", 1, 10)
	if totalPA < 2 {
		t.Fatalf("expected PlatformAudit records for Tier 1 exec and Tier 3 block, got total=%d items=%+v", totalPA, paItems)
	}

	// 5. Super-admin bypassPermissions allowed for Tier 2 and keeps 180s timeout
	superScope := &AgentExecutionScope{
		UserID:          "u-super",
		Actor:           "admin",
		SessionID:       "sess-super",
		TurnID:          "turn-super",
		IsSuperAdmin:    true,
		ScopeVersion:    AgentScopeVersionV2,
		AuthMode:        AgentAuthModeInteractive,
		PermissionMode:  "bypassPermissions",
		AllowedMCPTools: []string{"mcp__kubea__host_exec"},
	}
	ctxSuper := WithMCPToolUseID(withAgentExecutionScope(context.Background(), superScope), "tu-super-1")
	resSuper, _, _ := svc.toolHostExec(ctxSuper, nil, agentHostExecInput{Host: worker.ID, Command: "rm /tmp/foo", TimeoutSeconds: 180})
	if resSuper.IsError || strings.Contains(mcpResultText(t, resSuper), "ERROR:") {
		t.Fatalf("super-admin bypassPermissions Tier 2 failed: %s", mcpResultText(t, resSuper))
	}
	if lastMeta.ApprovalMode != "bypass_permissions" || lastTimeout != 180*time.Second {
		t.Fatalf("expected bypass_permissions & 180s for super-admin, got mode=%q timeout=%s", lastMeta.ApprovalMode, lastTimeout)
	}

	// 6. R0 rolling-upgrade compat: ScopeVersion == 0 executes without ticket
	v1Scope := &AgentExecutionScope{
		UserID:          "u-v1",
		Actor:           "legacy-ops",
		SessionID:       "sess-v1",
		TurnID:          "turn-v1",
		ScopeVersion:    AgentScopeVersionV1,
		AllowedMCPTools: []string{"mcp__kubea__host_exec"},
	}
	ctxV1 := withAgentExecutionScope(context.Background(), v1Scope)
	resV1, _, _ := svc.toolHostExec(ctxV1, nil, agentHostExecInput{Host: worker.ID, Command: "systemctl restart nginx"})
	if resV1.IsError || strings.Contains(mcpResultText(t, resV1), "ERROR:") || lastMeta.ApprovalMode != "legacy_v1_compat" {
		t.Fatalf("expected R0 v1 compat pass, got mode=%q out=%s", lastMeta.ApprovalMode, mcpResultText(t, resV1))
	}
}

func TestAgentToolsHost_FileReadProbeAndPreviewHardening(t *testing.T) {
	savedHosts := Hosts
	savedHostAudit := HostAudit
	savedProbe := hostProbeRunner
	savedRead := hostFileReadRunner
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Hosts = savedHosts
		HostAudit = savedHostAudit
		hostProbeRunner = savedProbe
		hostFileReadRunner = savedRead
		SetHARuntime(savedRT)
	})
	SetHARuntime(nil)

	hs, worker, master := newTestHostStoreForExec(t)
	Hosts = hs
	HostAudit = NewHostAuditLog(filepath.Join(t.TempDir(), "host_audit.jsonl"))
	svc := newTestAgentServiceForHostTools(t)

	hostProbeRunner = func(_ context.Context, hostID string) (*HostAsset, error) {
		h, err := Hosts.GetHostMasked(hostID)
		return h, err
	}
	hostFileReadRunner = func(_ context.Context, _ string, filePath string, _ int64, _ int) (*SFTPReadResponse, error) {
		return &SFTPReadResponse{
			Path:    filePath,
			Content: "token: leak-me-123\nok=true",
		}, nil
	}

	sc := &AgentExecutionScope{
		UserID:          "u-1",
		Actor:           "alice",
		SessionID:       "sess-fr",
		TurnID:          "turn-fr",
		ScopeVersion:    AgentScopeVersionV2,
		AllNamespaces:   false,
		ClientIP:        "10.0.0.5",
		AllowedMCPTools: []string{"mcp__kubea__host_file_read", "mcp__kubea__probe_host"},
	}
	ctx := WithMCPToolUseID(withAgentExecutionScope(context.Background(), sc), "tu-fr-1")

	// Sensitive path /etc/shadow blocked
	r1, _, _ := svc.toolHostFileRead(ctx, nil, agentHostFileReadInput{Host: worker.ID, Path: "/etc/shadow"})
	if !strings.Contains(mcpResultText(t, r1), "安全策略拦截") {
		t.Fatalf("expected /etc/shadow blocked, got %s", mcpResultText(t, r1))
	}
	// Cross-NS pod log blocked when AllNamespaces=false
	r2, _, _ := svc.toolHostFileRead(ctx, nil, agentHostFileReadInput{Host: worker.ID, Path: "/var/log/pods/other-ns_p/0.log"})
	if !strings.Contains(mcpResultText(t, r2), "安全策略拦截") {
		t.Fatalf("expected /var/log/pods blocked when !AllNamespaces, got %s", mcpResultText(t, r2))
	}
	// Benign file succeeds, sanitizes output, and writes ai_sftp_read HostAudit
	r3, _, _ := svc.toolHostFileRead(ctx, nil, agentHostFileReadInput{Host: worker.ID, Path: "/var/log/nginx/error.log"})
	txt3 := mcpResultText(t, r3)
	if strings.Contains(txt3, "leak-me-123") || !strings.Contains(txt3, auditRedactedPlaceholder) {
		t.Fatalf("expected sanitized host_file_read content, got %s", txt3)
	}
	// Probe host succeeds and emits ai_probe HostAudit
	rp, _, _ := svc.toolProbeHost(ctx, nil, agentProbeHostInput{Host: worker.ID})
	if rp.IsError || strings.Contains(mcpResultText(t, rp), "ERROR:") {
		t.Fatalf("toolProbeHost failed: %s", mcpResultText(t, rp))
	}

	total, entries := HostAudit.List("", worker.ID, "", "", 1, 20)
	if total < 4 {
		t.Fatalf("expected >=4 HostAudit entries (2 blocked + 1 read + 1 probe), got %d", total)
	}
	foundProbe, foundRead := false, false
	for _, e := range entries {
		if e.Action == "ai_probe" && e.ViaAgent && e.SessionID == "sess-fr" && e.TurnID == "turn-fr" && e.ToolUseID == "tu-fr-1" {
			foundProbe = true
		}
		if e.Action == "ai_sftp_read" && e.ViaAgent && e.Command == "/var/log/nginx/error.log" {
			foundRead = true
		}
	}
	if !foundProbe || !foundRead {
		t.Fatalf("missing correlated ai_probe/ai_sftp_read HostAudit entries: %+v", entries)
	}

	// BuildK8sToolPreview host_exec branch
	rolePerms := map[string][]string{"role-op": {"host.exec.operate"}}
	scopedOp := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-op", Username: "bob", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{
			ID: "b1", RoleID: "role-op", RoleCode: "op", ScopeType: store.ScopePlatform,
			HostScope: &store.HostScope{Clusters: []string{"TST-1"}, AllowControlPlane: false},
		}},
		rolePerms,
	)

	prevT2, err := BuildK8sToolPreview(context.Background(), scopedOp, K8sToolPreviewRequest{
		ToolName:  "mcp__kubea__host_exec",
		ToolInput: map[string]any{"host": worker.IP, "command": "rm /tmp/foo"},
	})
	if err != nil || !prevT2.Supported || prevT2.Blocked || prevT2.RiskLevel != "high" ||
		prevT2.HostTarget == nil || prevT2.HostTarget.HostID != worker.ID || prevT2.HostTarget.SSHUser != "root" ||
		prevT2.ShellInspection == nil || prevT2.ShellInspection.Tier != 2 || !prevT2.ShellInspection.RequireHoldConfirm {
		t.Fatalf("unexpected Tier 2 preview: %+v err=%v", prevT2, err)
	}

	// Non-super-admin kubectl -> Tier 3 blocked with host_k8s_bypass=true
	prevBypass, err := BuildK8sToolPreview(context.Background(), scopedOp, K8sToolPreviewRequest{
		ToolName:  "mcp__kubea__host_exec",
		ToolInput: map[string]any{"host": worker.ID, "command": "kubectl delete pod p1"},
	})
	if err != nil || !prevBypass.Blocked || prevBypass.ShellInspection == nil ||
		prevBypass.ShellInspection.Tier != 3 || !prevBypass.ShellInspection.HardBlocked || !prevBypass.ShellInspection.HostK8sBypass {
		t.Fatalf("non-super-admin kubectl preview must be Tier 3 blocked: %+v err=%v", prevBypass, err)
	}

	// Control-plane host denied for scoped user without AllowControlPlane
	prevCP, err := BuildK8sToolPreview(context.Background(), scopedOp, K8sToolPreviewRequest{
		ToolName:  "mcp__kubea__host_exec",
		ToolInput: map[string]any{"host": master.ID, "command": "df -h"},
	})
	if err != nil || !prevCP.Blocked || prevCP.HostTarget != nil {
		t.Fatalf("out-of-scope control-plane host preview must block without leaking HostTarget: %+v err=%v", prevCP, err)
	}
}

func TestAgentToolsHost_Tier0PoliciesRateAndConcurrencyBounds(t *testing.T) {
	savedTurns := Turns
	savedHosts := Hosts
	savedApprovals := HostExecApprovals
	savedRunner := hostExecCommandRunner
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Turns = savedTurns
		Hosts = savedHosts
		HostExecApprovals = savedApprovals
		hostExecCommandRunner = savedRunner
		SetHARuntime(savedRT)
	})
	Turns = nil
	SetHARuntime(nil)

	hs, worker, _ := newTestHostStoreForExec(t)
	Hosts = hs
	HostExecApprovals = NewHostExecApprovalStore(nil)
	svc := newTestAgentServiceForHostTools(t)

	hostExecCommandRunner = func(_ context.Context, hostID, cmd string, _ HostExecAuditMeta, _ time.Duration) (*HostExecResult, error) {
		return &HostExecResult{HostID: hostID, Command: cmd, Stdout: "ok", ExitCode: 0}, nil
	}

	// Tier 0 with always_ask policy rejects without ticket, succeeds with ticket
	askScope := &AgentExecutionScope{
		UserID:              "u-t0-ask",
		Actor:               "carol",
		SessionID:           "sess-t0-ask",
		TurnID:              "turn-t0-ask",
		ScopeVersion:        AgentScopeVersionV2,
		AuthMode:            AgentAuthModeInteractive,
		PermissionMode:      "auto",
		HostExecPolicy:      HostExecPolicyReadonly,
		HostExecTier0Policy: "always_ask",
		AllowedMCPTools:     []string{"mcp__kubea__host_exec"},
	}
	ctxAsk := WithMCPToolUseID(withAgentExecutionScope(context.Background(), askScope), "tu-t0-ask-1")
	rDenied, _, _ := svc.toolHostExec(ctxAsk, nil, agentHostExecInput{Host: worker.ID, Command: "df -h"})
	if !strings.Contains(mcpResultText(t, rDenied), "审批校验失败") {
		t.Fatalf("Tier 0 always_ask without ticket must fail, got %s", mcpResultText(t, rDenied))
	}

	// Grant session_once Tier 0 -> succeeds without ticket
	askScope.HostExecTier0Policy = HostExecTier0PolicySessionOnce
	if err := HostExecApprovals.GrantTier0Session(context.Background(), "sess-t0-ask", "u-t0-ask"); err != nil {
		t.Fatalf("GrantTier0Session failed: %v", err)
	}
	rGrant, _, _ := svc.toolHostExec(ctxAsk, nil, agentHostExecInput{Host: worker.ID, Command: "df -h"})
	if rGrant.IsError || strings.Contains(mcpResultText(t, rGrant), "ERROR:") {
		t.Fatalf("Tier 0 with session grant must succeed, got %s", mcpResultText(t, rGrant))
	}

	// Concurrency cap: pre-occupy 2 slots -> 3rd toolHostExec fails fast with concurrency limit
	rel1, err := HostExecApprovals.AcquireConcurrencySlot(context.Background(), "u-t0-ask")
	if err != nil {
		t.Fatalf("acquire slot 1: %v", err)
	}
	rel2, err := HostExecApprovals.AcquireConcurrencySlot(context.Background(), "u-t0-ask")
	if err != nil {
		t.Fatalf("acquire slot 2: %v", err)
	}
	rConc, _, _ := svc.toolHostExec(ctxAsk, nil, agentHostExecInput{Host: worker.ID, Command: "ps aux"})
	if !strings.Contains(mcpResultText(t, rConc), "并发") {
		t.Fatalf("3rd concurrent host_exec must hit concurrency cap, got %s", mcpResultText(t, rConc))
	}
	rel1()
	rel2()

	// Rate cap: after 20 calls in 1 min (1 already recorded above), 21st hits rate limit
	for i := 0; i < HostExecRateLimitPerMin-1; i++ {
		if err := HostExecApprovals.CheckAndRecordRateLimit(context.Background(), "u-t0-ask"); err != nil {
			t.Fatalf("rate fill %d failed: %v", i, err)
		}
	}
	rRate, _, _ := svc.toolHostExec(ctxAsk, nil, agentHostExecInput{Host: worker.ID, Command: "uptime"})
	if !strings.Contains(mcpResultText(t, rRate), "频率超限") {
		t.Fatalf("21st host_exec in 1m must hit rate limit, got %s", mcpResultText(t, rRate))
	}
}
