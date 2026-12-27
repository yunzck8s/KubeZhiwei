package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"
)

func TestExtMCPApproval_CanonicalHashCaptureRestoreConfirmAndAntiTOCTOU(t *testing.T) {
	// 1. Canonical JSON args hash ignores key order and normalizes nil / empty / {}
	h1 := ComputeExtMCPArgsHash(map[string]any{"b": 2, "a": 1, "nested": map[string]any{"z": true, "y": "ok"}})
	h2 := ComputeExtMCPArgsHash(json.RawMessage(`{"nested":{"y":"ok","z":true},"a":1,"b":2}`))
	if h1 != h2 {
		t.Fatalf("canonical args hash mismatch: %s vs %s", h1, h2)
	}
	if ComputeExtMCPArgsHash(nil) != ComputeExtMCPArgsHash(json.RawMessage(`{}`)) || ComputeExtMCPArgsHash("") != ComputeExtMCPArgsHash(map[string]any{}) {
		t.Fatal("nil / empty / {} must produce identical canonical args hash")
	}

	savedTurns := Turns
	savedAgent := Agent
	savedApprovals := ExtMCPApprovals
	savedLoopback := externalMCPAllowLoopbackInTest
	savedLookup := extMCPServerLookupFn
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Turns = savedTurns
		Agent = savedAgent
		ExtMCPApprovals = savedApprovals
		externalMCPAllowLoopbackInTest = savedLoopback
		extMCPServerLookupFn = savedLookup
		SetHARuntime(savedRT)
	})
	SetHARuntime(nil)
	externalMCPAllowLoopbackInTest = true
	ExtMCPApprovals = NewExtMCPApprovalStore(nil)

	plugins, ext, _, _ := newP4TestServices(t)
	ctx := context.Background()

	// Spin up loopback MCP server with unapproved write tool "v1.mutate"
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "ext-toctou", Version: "1"}, nil)
	type mutateIn struct {
		Key string `json:"key"`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "v1.mutate", Description: "write op"}, func(_ context.Context, _ *mcp.CallToolRequest, in mutateIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done:" + in.Key}}}, nil, nil
	})
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "other_write", Description: "other write"}, func(_ context.Context, _ *mcp.CallToolRequest, in mutateIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "other:" + in.Key}}}, nil, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	defer ts.Close()

	enabled := true
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDExternalMCP, AgentPluginUpdateRequest{Enabled: &enabled}, "admin"); err != nil {
		t.Fatal(err)
	}
	srvView, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name:                    "ops.ext",
		Transport:               ExternalMCPTransportStreamableHTTP,
		EndpointURL:             ts.URL,
		VisibleUsers:            []string{"u-mgr"},
		VisibleClusters:         []string{"c1"},
		RequiredWritePermission: "agent.settings.manage",
		Enabled:                 &enabled,
	}, "admin", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	sessStore, err := NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessStore.sessions["sess-emcp"] = &AgentSession{ID: "sess-emcp", OwnerUserID: "u-mgr"}

	stubRunner := &stubTargetedConfirmRunner{}
	svc := &AgentService{
		cfg:         &config.AgentConfig{SidecarURL: "http://127.0.0.1:19192"},
		Sessions:    sessStore,
		ExternalMCP: ext,
		Runner:      stubRunner,
	}
	Agent = svc

	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}}
	Turns = broker
	turn := &LiveTurn{
		sessionID:   "sess-emcp",
		turnID:      "turn-emcp",
		ownerUserID: "u-mgr",
		actorUserID: "u-mgr",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
	}
	broker.turns["sess-emcp"] = turn

	// 2. publishWithCursor resolves server_id from mcp__ext__ops_ext__v1_mutate and computes args SHA-256
	turn.publish("tool_confirm_request", json.RawMessage(
		`{"tool_use_id":"tu-ext-9","name":"mcp__ext__ops_ext__v1_mutate","input":{"key":"safe"}}`,
	))
	turn.mu.Lock()
	captured := turn.pendingMeta["tu-ext-9"]
	turn.mu.Unlock()
	wantHash := ComputeExtMCPArgsHash(map[string]any{"key": "safe"})
	if captured.ExtServerID != srvView.ID || captured.ExtToolName != "v1_mutate" || captured.ExtArgsSHA256 != wantHash {
		t.Fatalf("unexpected captured ext MCP meta: %+v (want serverID=%s hash=%s)", captured, srvView.ID, wantHash)
	}

	// 3. restorePendingToolMeta preserves all 3 ext MCP fields across HA replicas
	restored := restorePendingToolMeta(redisTurnMeta{
		PendingTools:     []string{"tu-ext-9"},
		PendingToolNames: map[string]string{"tu-ext-9": "mcp__ext__ops_ext__v1_mutate"},
		PendingToolMeta:  map[string]PendingConfirmMeta{"tu-ext-9": captured},
	})
	if got := restored["tu-ext-9"]; got.ExtServerID != srvView.ID || got.ExtToolName != "v1_mutate" || got.ExtArgsSHA256 != wantHash {
		t.Fatalf("restorePendingToolMeta lost ext MCP fields: %+v", got)
	}

	// 4. allow_always MUST be rejected with HTTP 400
	confirmCtx := WithTargetTurnID(WithTargetActorUserID(ctx, "u-mgr"), "turn-emcp")
	if err := svc.confirmToolLocal(confirmCtx, "sess-emcp", "tu-ext-9", "allow_always", "", nil); err == nil {
		t.Fatal("allow_always on unapproved ext MCP tool must be rejected")
	} else if st, _, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for ext MCP allow_always, got status=%d err=%v", st, err)
	}

	// 5. ConfirmToolAt failure rolls back minted ext MCP ticket
	stubRunner.failNext.Store(true)
	if err := svc.confirmToolLocal(confirmCtx, "sess-emcp", "tu-ext-9", "allow", "", nil); err == nil {
		t.Fatal("expected confirmToolLocal error on ConfirmToolAt failure")
	}
	stubRunner.failNext.Store(false)

	adminP := &store.Principal{
		User:                store.UserSummary{ID: "u-mgr", Username: "mgr"},
		PlatformPermissions: []string{"agent.settings.manage"},
	}
	adminP.Normalize()
	adminScope := &AgentExecutionScope{
		UserID: "u-mgr", Actor: "mgr", SessionID: "sess-emcp", TurnID: "turn-emcp",
		TargetCluster: "c1", ScopeVersion: AgentScopeVersionV2, AuthMode: AgentAuthModeInteractive,
	}
	cat, err := ext.GetCatalogForPrincipal(ctx, adminScope, adminP)
	if err != nil || len(cat.Servers) != 1 {
		t.Fatalf("catalog failed: %v %+v", err, cat)
	}
	sha := cat.Servers[0].ObservedCatalogSchemaSHA256

	// Ticket was rolled back -> InvokeForScope fails closed even with SingleApproved=true
	if _, err := ext.InvokeForScope(WithMCPToolUseID(ctx, "tu-ext-9"), adminScope, adminP, ExternalMCPInvokeRequest{
		ServerID: srvView.ID, ToolName: "v1.mutate", Arguments: json.RawMessage(`{"key":"safe"}`),
		Revision: srvView.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true, ToolUseID: "tu-ext-9",
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("rolled-back ext MCP ticket must fail closed, got %v", err)
	}

	// 6. Mint via confirmToolLocal happy path
	if err := svc.confirmToolLocal(confirmCtx, "sess-emcp", "tu-ext-9", "allow", "", nil); err != nil {
		t.Fatalf("confirmToolLocal allow failed: %v", err)
	}

	// 6a. Swapped arguments MUST fail closed (and MUST NOT consume valid ticket)
	if _, err := ext.InvokeForScope(WithMCPToolUseID(ctx, "tu-ext-9"), adminScope, adminP, ExternalMCPInvokeRequest{
		ServerID: srvView.ID, ToolName: "v1.mutate", Arguments: json.RawMessage(`{"key":"evil"}`),
		Revision: srvView.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true, ToolUseID: "tu-ext-9",
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("swapped arguments must fail closed, got %v", err)
	}

	// 6b. Swapped tool_name MUST fail closed
	if _, err := ext.InvokeForScope(WithMCPToolUseID(ctx, "tu-ext-9"), adminScope, adminP, ExternalMCPInvokeRequest{
		ServerID: srvView.ID, ToolName: "other_write", Arguments: json.RawMessage(`{"key":"safe"}`),
		Revision: srvView.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true, ToolUseID: "tu-ext-9",
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("swapped tool_name must fail closed, got %v", err)
	}

	// 6c. Exact match succeeds ONCE
	resp, err := ext.InvokeForScope(WithMCPToolUseID(ctx, "tu-ext-9"), adminScope, adminP, ExternalMCPInvokeRequest{
		ServerID: srvView.ID, ToolName: "v1.mutate", Arguments: json.RawMessage(`{"key":"safe"}`),
		Revision: srvView.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true, ToolUseID: "tu-ext-9",
	})
	if err != nil || resp == nil || resp.IsError || !strings.Contains(string(resp.Result), "done:safe") {
		t.Fatalf("valid ext MCP ticket invoke failed: resp=%+v err=%v", resp, err)
	}

	// 6d. Replay of consumed ticket MUST fail closed
	if _, err := ext.InvokeForScope(WithMCPToolUseID(ctx, "tu-ext-9"), adminScope, adminP, ExternalMCPInvokeRequest{
		ServerID: srvView.ID, ToolName: "v1.mutate", Arguments: json.RawMessage(`{"key":"safe"}`),
		Revision: srvView.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true, ToolUseID: "tu-ext-9",
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("replay of single-use ext MCP ticket must fail closed, got %v", err)
	}

	// 7. R0 rolling-upgrade fallback (ScopeVersion == 0) keeps SingleApproved compatibility
	r0Scope := &AgentExecutionScope{UserID: "u-mgr", Actor: "mgr", TargetCluster: "c1", ScopeVersion: 0}
	if _, err := ext.InvokeForScope(ctx, r0Scope, adminP, ExternalMCPInvokeRequest{
		ServerID: srvView.ID, ToolName: "v1.mutate", Arguments: json.RawMessage(`{"key":"r0"}`),
		Revision: srvView.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true,
	}); err != nil {
		t.Fatalf("R0 rolling-upgrade fallback should remain compatible, got %v", err)
	}

	// 8. Valkey Lua CAS store verification via miniredis
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	valkeyStore := NewExtMCPApprovalStore(rs)
	tkt := ExtMCPApprovalTicket{
		UserID: "u-mgr", SessionID: "s-vk", TurnID: "t-vk", ToolUseID: "tu-vk",
		ServerID: srvView.ID, ToolName: "v1.mutate", ArgsSHA256: wantHash,
	}
	if err := valkeyStore.MintApprovalTicket(ctx, tkt); err != nil {
		t.Fatalf("Valkey MintApprovalTicket failed: %v", err)
	}
	wrongArgs := tkt
	wrongArgs.ArgsSHA256 = ComputeExtMCPArgsHash(map[string]any{"key": "tampered"})
	if err := valkeyStore.ClaimApprovalTicket(ctx, wrongArgs); !errors.Is(err, ErrExtMCPApprovalMismatch) {
		t.Fatalf("Valkey CAS must reject mismatched args without consuming ticket, got %v", err)
	}
	if err := valkeyStore.ClaimApprovalTicket(ctx, tkt); err != nil {
		t.Fatalf("Valkey CAS valid claim failed: %v", err)
	}
	if err := valkeyStore.ClaimApprovalTicket(ctx, tkt); !errors.Is(err, ErrExtMCPApprovalMissing) {
		t.Fatalf("Valkey CAS replay must return ErrExtMCPApprovalMissing, got %v", err)
	}
}

func TestExternalMCPApproval_CanonicalNumberHashing(t *testing.T) {
	savedLookup := extMCPServerLookupFn
	savedApprovals := ExtMCPApprovals
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		extMCPServerLookupFn = savedLookup
		ExtMCPApprovals = savedApprovals
		SetHARuntime(savedRT)
	})
	SetHARuntime(nil)
	ExtMCPApprovals = NewExtMCPApprovalStore(nil)
	extMCPServerLookupFn = func(context.Context) ([]store.AgentExternalMCPServerRecord, error) {
		return []store.AgentExternalMCPServerRecord{{ID: "srv-num-1", Name: "ops.num"}}, nil
	}

	turn := &LiveTurn{
		sessionID:   "sess-num",
		turnID:      "turn-num",
		ownerUserID: "u-num",
		actorUserID: "u-num",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
	}

	// Large int (> 2^53), trailing-zero float, and scientific-notation float in different key order
	confirmInput := `{"z_float":1.00,"big_int":9007199254740993,"nested":{"sci":1e21,"id":9007199254740995}}`
	invokeArgs := json.RawMessage(`{"nested":{"id":9007199254740995,"sci":1e21},"big_int":9007199254740993,"z_float":1.00}`)
	corruptedFloat64Args := json.RawMessage(`{"nested":{"id":9007199254740996,"sci":1e21},"big_int":9007199254740992,"z_float":1}`)

	turn.publish("tool_confirm_request", json.RawMessage(
		`{"tool_use_id":"tu-num-1","name":"mcp__ext__ops_num__apply_quota","input":`+confirmInput+`}`,
	))

	turn.mu.Lock()
	captured := turn.pendingMeta["tu-num-1"]
	turn.mu.Unlock()

	wantHash := ComputeExtMCPArgsHash(invokeArgs)
	if captured.ExtServerID != "srv-num-1" || captured.ExtToolName != "apply_quota" {
		t.Fatalf("unexpected captured ext MCP identity: %+v", captured)
	}
	if captured.ExtArgsSHA256 != wantHash {
		t.Fatalf("captured ExtArgsSHA256 mismatch for large int/float args: got %s want %s", captured.ExtArgsSHA256, wantHash)
	}
	if captured.ExtArgsSHA256 == ComputeExtMCPArgsHash(corruptedFloat64Args) {
		t.Fatalf("canonical args hash must preserve exact json.Number tokens without float64 precision loss")
	}

	ctx := context.Background()
	ticket := ExtMCPApprovalTicket{
		UserID:     "u-num",
		SessionID:  "sess-num",
		TurnID:     "turn-num",
		ToolUseID:  "tu-num-1",
		ServerID:   captured.ExtServerID,
		ToolName:   captured.ExtToolName,
		ArgsSHA256: captured.ExtArgsSHA256,
	}
	if err := ExtMCPApprovals.MintApprovalTicket(ctx, ticket); err != nil {
		t.Fatalf("MintApprovalTicket failed: %v", err)
	}
	badClaim := ticket
	badClaim.ArgsSHA256 = ComputeExtMCPArgsHash(corruptedFloat64Args)
	if err := ExtMCPApprovals.ClaimApprovalTicket(ctx, badClaim); !errors.Is(err, ErrExtMCPApprovalMismatch) {
		t.Fatalf("float64-rounded args must fail CAS claim, got %v", err)
	}
	goodClaim := ticket
	goodClaim.ArgsSHA256 = ComputeExtMCPArgsHash(invokeArgs)
	if err := ExtMCPApprovals.ClaimApprovalTicket(ctx, goodClaim); err != nil {
		t.Fatalf("exact raw-number args claim failed: %v", err)
	}
}
