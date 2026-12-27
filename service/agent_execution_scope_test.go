package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSignAndVerifyAgentMCPScopeToken(t *testing.T) {
	secret := "unit-test-mcp-scope-secret-key"
	scope := &AgentExecutionScope{
		UserID:             "u-42",
		Actor:              "ops-alice",
		IsSuperAdmin:       false,
		SystemKind:         "alert-triage",
		TargetCluster:      "TST-1",
		AllowedClusters:    []string{"TST-1", "PROD-2"},
		AllNamespaces:      false,
		AllowedNamespaces:  []string{"default", "monitoring"},
		AllowPlatformShell: false,
		AllowMemoryWrite:   true,
		AllowedMCPTools:    []string{"k8s_get_pods", "k8s_get_logs"},
	}

	tok, err := SignAgentMCPScopeToken(secret, scope)
	if err != nil {
		t.Fatalf("SignAgentMCPScopeToken failed: %v", err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		t.Fatalf("unexpected token format: %q", tok)
	}

	got, err := VerifyAgentMCPScopeToken(secret, tok)
	if err != nil {
		t.Fatalf("VerifyAgentMCPScopeToken failed: %v", err)
	}
	if got.UserID != "u-42" || got.Actor != "ops-alice" || got.TargetCluster != "TST-1" || got.AllNamespaces {
		t.Fatalf("decoded scope mismatch: %+v", got)
	}
	if len(got.AllowedNamespaces) != 2 || got.AllowedNamespaces[0] != "default" {
		t.Fatalf("AllowedNamespaces mismatch: %+v", got.AllowedNamespaces)
	}
	if got.IssuedAt == 0 || got.ExpiresAt != got.IssuedAt+defaultAgentScopeTokenTTLSeconds {
		t.Fatalf("unexpected timestamps: issued=%d expires=%d", got.IssuedAt, got.ExpiresAt)
	}

	// Wrong secret / empty secret fail closed
	if _, err := VerifyAgentMCPScopeToken("wrong-secret", tok); err == nil {
		t.Fatal("expected error for wrong secret")
	}
	if _, err := VerifyAgentMCPScopeToken("   ", tok); err == nil {
		t.Fatal("expected error for blank secret")
	}
	if _, err := SignAgentMCPScopeToken("", scope); err == nil {
		t.Fatal("expected error signing with empty secret")
	}
	if _, err := SignAgentMCPScopeToken(secret, nil); err == nil {
		t.Fatal("expected error signing nil scope")
	}

	// Tampered payload or signature fails
	tamperedPayload := parts[0] + "A." + parts[1]
	if _, err := VerifyAgentMCPScopeToken(secret, tamperedPayload); err == nil {
		t.Fatal("expected error for tampered payload")
	}
	sigFirst := parts[1][0]
	altFirst := "A"
	if sigFirst == 'A' {
		altFirst = "B"
	}
	tamperedSig := parts[0] + "." + altFirst + parts[1][1:]
	if _, err := VerifyAgentMCPScopeToken(secret, tamperedSig); err == nil {
		t.Fatal("expected error for tampered signature")
	}
	sigLast := parts[1][len(parts[1])-1]
	altLast := "A"
	if sigLast == 'A' {
		altLast = "B"
	}
	nonCanonicalSig := parts[0] + "." + parts[1][:len(parts[1])-1] + altLast
	if _, err := VerifyAgentMCPScopeToken(secret, nonCanonicalSig); err == nil {
		t.Fatal("expected error for non-canonical trailing signature bits")
	}
	if _, err := VerifyAgentMCPScopeToken(secret, "malformed-without-dot"); err == nil {
		t.Fatal("expected error for malformed token")
	}

	// Expired token fails closed
	expiredScope := &AgentExecutionScope{
		UserID:    "u-42",
		IssuedAt:  time.Now().UTC().Unix() - 120,
		ExpiresAt: time.Now().UTC().Unix() - 10,
	}
	expiredTok, err := SignAgentMCPScopeToken(secret, expiredScope)
	if err != nil {
		t.Fatalf("SignAgentMCPScopeToken(expired) failed: %v", err)
	}
	if _, err := VerifyAgentMCPScopeToken(secret, expiredTok); err == nil {
		t.Fatal("expected error for expired token")
	}
}

func TestIsSystemSessionAndChatRequestInternalFieldsOmittedFromJSON(t *testing.T) {
	if IsSystemSession(nil) {
		t.Fatal("nil session should not be system session")
	}
	if IsSystemSession(&AgentSession{Kind: ""}) || IsSystemSession(&AgentSession{Kind: "   "}) {
		t.Fatal("interactive blank kind should not be system session")
	}
	if !IsSystemSession(&AgentSession{Kind: "alert-triage"}) || !IsSystemSession(&AgentSession{Kind: " schedule "}) {
		t.Fatal("non-empty kind should be treated as system session")
	}

	req := AgentChatRequest{
		SessionID:       "s-1",
		Message:         "check pod",
		ExecutionScope:  &AgentExecutionScope{UserID: "u-secret", IsSuperAdmin: true},
		SourceCluster:   "TST-1",
		SourceNamespace: "kube-system",
		SourceRef:       "alert-99",
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal(AgentChatRequest) failed: %v", err)
	}
	text := string(raw)
	if strings.Contains(text, "u-secret") || strings.Contains(text, "source_cluster") || strings.Contains(text, "execution_scope") {
		t.Fatalf("internal AgentChatRequest fields leaked into JSON: %s", text)
	}
}

func TestAgentExecutionScopeV2RoundTripRollingCompatAndSizeBudget(t *testing.T) {
	secret := "v2-scope-unit-test-secret"

	// 1. R0 -> R1 compatibility: v1 payload without v2 fields decodes cleanly with ScopeVersion == 0
	v1Scope := &AgentExecutionScope{
		UserID:          "u-r0",
		Actor:           "legacy-ops",
		SessionID:       "s-r0",
		TurnID:          "t-r0",
		TargetCluster:   "TST-1",
		AllowedClusters: []string{"TST-1"},
		AllowedMCPTools: []string{"mcp__kubea__get_events", "mcp__kubea__query_logs"},
	}
	v1Tok, err := SignAgentMCPScopeToken(secret, v1Scope)
	if err != nil {
		t.Fatalf("SignAgentMCPScopeToken(v1) failed: %v", err)
	}
	gotV1, err := VerifyAgentMCPScopeToken(secret, v1Tok)
	if err != nil {
		t.Fatalf("VerifyAgentMCPScopeToken(v1) failed: %v", err)
	}
	if gotV1.IsV2() || gotV1.ScopeVersion != 0 || gotV1.HostExecPolicy != "" || gotV1.AuthMode != "" {
		t.Fatalf("expected v1 scope to preserve ScopeVersion==0 and empty v2 fields, got %+v", gotV1)
	}

	// 2. Full v2 round-trip + R1 -> R0 compatibility (unknown fields ignored by R0 struct)
	v2Scope := &AgentExecutionScope{
		UserID:              "u-alice",
		Actor:               "Alice",
		SessionID:           "s-100",
		TurnID:              "t-200",
		IsSuperAdmin:        false,
		TargetCluster:       "TST-1",
		AllowedClusters:     []string{"TST-1", "PROD-2"},
		AllNamespaces:       false,
		AllowedNamespaces:   []string{"payments", "orders"},
		AllowPlatformShell:  false,
		AllowMemoryWrite:    true,
		AllowedMCPTools:     []string{"mcp__kubea__query_logs", "mcp__kubea__export_logs", "mcp__kubea__host_exec"},
		ScopeVersion:        AgentScopeVersionV2,
		AuthMode:            AgentAuthModeWatch,
		ReadOnlyCeiling:     true,
		HasAnyWriteTool:     false,
		PermissionMode:      "dontAsk",
		HostExecPolicy:      HostExecPolicyReadonly,
		HostExecTier0Policy: "auto_approve",
		ClientIP:            "10.20.30.40",
		WatchID:             "w-99",
		RBACVersion:         "e5:u3",
	}
	v2Tok, err := SignAgentMCPScopeToken(secret, v2Scope)
	if err != nil {
		t.Fatalf("SignAgentMCPScopeToken(v2) failed: %v", err)
	}
	gotV2, err := VerifyAgentMCPScopeToken(secret, v2Tok)
	if err != nil {
		t.Fatalf("VerifyAgentMCPScopeToken(v2) failed: %v", err)
	}
	if !gotV2.IsV2() || gotV2.ScopeVersion != AgentScopeVersionV2 ||
		gotV2.AuthMode != AgentAuthModeWatch || !gotV2.ReadOnlyCeiling || gotV2.HasAnyWriteTool ||
		gotV2.PermissionMode != "dontAsk" || gotV2.HostExecPolicy != HostExecPolicyReadonly ||
		gotV2.HostExecTier0Policy != "auto_approve" || gotV2.ClientIP != "10.20.30.40" ||
		gotV2.WatchID != "w-99" || gotV2.RBACVersion != "e5:u3" || gotV2.IsSuperAdmin {
		t.Fatalf("v2 round-trip field mismatch: %+v", gotV2)
	}

	// Simulate R0 decoder (v1-only struct) ignoring v2 fields without error
	type r0ScopeStruct struct {
		UserID          string   `json:"user_id,omitempty"`
		Actor           string   `json:"actor,omitempty"`
		IsSuperAdmin    bool     `json:"is_super_admin,omitempty"`
		SystemKind      string   `json:"system_kind,omitempty"`
		TargetCluster   string   `json:"target_cluster,omitempty"`
		AllowedMCPTools []string `json:"allowed_mcp_tools,omitempty"`
	}
	rawV2, _ := json.Marshal(v2Scope)
	var r0Decoded r0ScopeStruct
	if err := json.Unmarshal(rawV2, &r0Decoded); err != nil {
		t.Fatalf("R0 decoder failed on v2 payload: %v", err)
	}
	if r0Decoded.UserID != "u-alice" || r0Decoded.IsSuperAdmin || r0Decoded.SystemKind != "" {
		t.Fatalf("R0 decoded watch scope unexpectedly escalated: %+v", r0Decoded)
	}

	// 3. Size budget invariant: encoded X-Kubea-MCP-Scope header MUST stay < 6 KiB even with 44+ tools, many clusters & namespaces
	tools44 := make([]string, 0, 44)
	for _, name := range []string{
		"get_events", "query_logs", "get_pod_metrics", "get_node_metrics", "get_pod_detail",
		"get_workload_topology", "list_namespaces", "get_slo_status", "get_sla_error_details",
		"list_oom_dumps", "get_pod_logs_k8s", "http_probe_readonly", "get_secret_metadata",
		"list_active_alerts", "get_alert_context", "list_crds", "get_custom_resource",
		"query_metrics", "get_inspection_snapshot", "get_k8s_resource", "export_logs",
		"list_hosts", "probe_host", "host_file_read", "host_exec",
		"list_wecom_targets", "send_wecom_notification",
		"k8s_rollout_restart", "k8s_scale_workload", "k8s_rollback_workload", "k8s_delete_pod",
		"k8s_patch_configmap", "k8s_apply_yaml", "k8s_prepare_secret_update",
		"remediate_delete_pod", "remediate_rollout_restart", "remediate_scale_deployment", "remediate_rollback_deployment",
		"personal_memory_list", "personal_memory_read", "personal_memory_write", "personal_memory_delete",
		"search_troubleshooting_experience", "propose_troubleshooting_experience",
	} {
		tools44 = append(tools44, "mcp__kubea__"+name)
	}
	clusters := make([]string, 20)
	for i := range clusters {
		clusters[i] = "prod-cluster-" + string(rune('a'+i))
	}
	namespaces := make([]string, 50)
	for i := range namespaces {
		namespaces[i] = "biz-service-namespace-" + string(rune('a'+(i%26))) + string(rune('0'+(i/26)))
	}
	heavyScope := &AgentExecutionScope{
		UserID:              "u-heavy-12345678",
		Actor:               "heavy-operator",
		SessionID:           "sess-1234567890abcdef",
		TurnID:              "turn-1234567890abcdef",
		TargetCluster:       "prod-cluster-a",
		AllowedClusters:     clusters,
		AllowedNamespaces:   namespaces,
		AllowMemoryWrite:    true,
		AllowedMCPTools:     tools44,
		ScopeVersion:        AgentScopeVersionV2,
		AuthMode:            AgentAuthModeInteractive,
		HasAnyWriteTool:     true,
		PermissionMode:      "auto",
		HostExecPolicy:      HostExecPolicyOperate,
		HostExecTier0Policy: "auto_approve",
		ClientIP:            "192.168.100.200",
		RBACVersion:         "e123:u456",
	}
	heavyTok, err := SignAgentMCPScopeToken(secret, heavyScope)
	if err != nil {
		t.Fatalf("SignAgentMCPScopeToken(heavy) failed: %v", err)
	}
	if len(heavyTok) >= AgentScopeMaxHeaderBytes {
		t.Fatalf("encoded X-Kubea-MCP-Scope token length %d >= %d (6 KiB budget)", len(heavyTok), AgentScopeMaxHeaderBytes)
	}
	verifiedHeavy, err := VerifyAgentMCPScopeToken(secret, heavyTok)
	if err != nil {
		t.Fatalf("VerifyAgentMCPScopeToken(heavy) failed: %v", err)
	}
	// Verify every tool still satisfies scopeAllowsMCPTool (even if compacted)
	for _, want := range []string{"query_logs", "export_logs", "host_exec", "k8s_apply_yaml"} {
		if !scopeAllowsMCPTool(verifiedHeavy, want) {
			t.Fatalf("scopeAllowsMCPTool(%q) returned false after heavy token round-trip", want)
		}
	}
}
