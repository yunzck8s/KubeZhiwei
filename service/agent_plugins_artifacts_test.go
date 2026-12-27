package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestPluginSettingsCASAndToolSearchSingleSourceOfTruth(t *testing.T) {
	dir := t.TempDir()
	scStore, err := NewAgentSidecarSettingsStore(filepath.Join(dir, "sidecar.json"))
	if err != nil {
		t.Fatal(err)
	}
	pluginSvc := NewAgentPluginSettingsService(nil, scStore, filepath.Join(dir, "plugins.json"))
	ctx := context.Background()

	// 1. Default catalog and chat snapshots agree on enabled plugins
	list, err := pluginSvc.ListPlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Plugins) != 13 || list.SidecarCompat.Protocol != AgentPluginSidecarProtocol {
		t.Fatalf("unexpected plugin catalog: %+v", list)
	}

	defaults := pluginSvc.BuildPluginSnapshot(ctx, scStore.Get())
	for _, p := range list.Plugins {
		if !p.DefaultEnabled || !p.Enabled || !defaults[p.PluginID].Enabled || p.Revision != 0 {
			t.Fatalf("plugin %s should be active without a stored override", p.PluginID)
		}
	}

	// 2. Locked security plugin cannot be disabled
	f := false
	if _, err := pluginSvc.UpdatePlugin(ctx, AgentPluginIDBashASTGuard, AgentPluginUpdateRequest{Enabled: &f}, "admin"); !errors.Is(err, ErrPluginLocked) {
		t.Fatalf("expected ErrPluginLocked for bash-ast-guard, got %v", err)
	}

	// 3. Secret-bearing config keys rejected
	tr := true
	if _, err := pluginSvc.UpdatePlugin(ctx, AgentPluginIDTelemetryOTel, AgentPluginUpdateRequest{
		Enabled: &tr,
		Config:  map[string]any{"authorization": "Bearer secret"},
	}, "admin"); !errors.Is(err, ErrPluginValidation) {
		t.Fatalf("expected ErrPluginValidation for secret key, got %v", err)
	}

	// 4. Enable tool-search via Plugin API -> syncs SidecarSettings.EnableToolSearch
	rev0 := int64(0)
	upd, err := pluginSvc.UpdatePlugin(ctx, AgentPluginIDToolSearch, AgentPluginUpdateRequest{
		Enabled: &tr, ExpectedRevision: &rev0, Config: map[string]any{"core_tool_limit": 18},
	}, "admin")
	if err != nil || !upd.Enabled || upd.Revision != 1 {
		t.Fatalf("UpdatePlugin tool-search failed: (%+v, %v)", upd, err)
	}
	if sc := scStore.Get(); sc.EnableToolSearch == nil || !*sc.EnableToolSearch {
		t.Fatalf("SidecarSettings.EnableToolSearch not synced to true: %+v", sc)
	}

	// 5. Stale expected_revision returns ErrPluginRevisionConflict
	if _, err := pluginSvc.UpdatePlugin(ctx, AgentPluginIDToolSearch, AgentPluginUpdateRequest{
		Enabled: &f, ExpectedRevision: &rev0,
	}, "admin"); !errors.Is(err, ErrPluginRevisionConflict) {
		t.Fatalf("expected ErrPluginRevisionConflict on stale revision, got %v", err)
	}

	// 6. Reverse sync: updating SidecarSettings.EnableToolSearch=false updates tool-search plugin view & snapshot
	curSC := scStore.Get()
	curSC.EnableToolSearch = &f
	if err := scStore.Set(curSC); err != nil {
		t.Fatal(err)
	}
	snap := pluginSvc.BuildPluginSnapshot(ctx, scStore.Get())
	if snap[AgentPluginIDToolSearch].Enabled {
		t.Fatalf("expected plugin_snapshot tool-search synced to false: %+v", snap)
	}
	curSC.EnableToolSearch = nil
	if err := scStore.Set(curSC); err != nil {
		t.Fatal(err)
	}
	reset := pluginSvc.BuildPluginSnapshot(ctx, scStore.Get())[AgentPluginIDToolSearch]
	if !reset.Enabled || reset.Config["core_tool_limit"] != float64(18) {
		t.Fatalf("reset should restore enabled default and retain tool-search config: %+v", reset)
	}
}

func TestManagedArtifactsIsolationQuotaTTLSanitizeAndRBAC(t *testing.T) {
	dir := t.TempDir()
	wsDir := filepath.Join(dir, "workspaces", "ws-1")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := &AgentSession{ID: "s-art-1", OwnerUserID: "u-alice", WorkspaceID: "ws-1", SourceCluster: "TST-1"}
	sessStore.sessions[sess.ID] = sess
	agent := &AgentService{Sessions: sessStore}
	artSvc := NewAgentArtifactService(agent, nil, nil, dir)
	artSvc.quota = 2000 // small quota for eviction test
	ctx := context.Background()

	// 1. Put sanitizes secrets & writes OUTSIDE user workspace
	origLen := int64(50000)
	putResp, err := artSvc.PutArtifact(ctx, ArtifactPutRequest{
		OwnerUserID: "u-alice", SessionID: "s-art-1", SourceTool: "query_logs",
		Content:         "line1 ok\nAuthorization: Bearer top_secret_token_999\n" + strings.Repeat("中文日志行error\n", 40),
		OriginalBytes:   &origLen,
		SourceTruncated: true,
		Scope:           map[string]any{"cluster": "TST-1", "namespace": "app"},
	})
	if err != nil {
		t.Fatalf("PutArtifact failed: %v", err)
	}
	if putResp.RefID == "" || len(putResp.SHA256) != 64 || !putResp.SourceTruncated {
		t.Fatalf("unexpected PutArtifact response: %+v", putResp)
	}
	// Ensure nothing landed inside session workspace
	entries, _ := os.ReadDir(wsDir)
	if len(entries) != 0 {
		t.Fatalf("artifact blob MUST NEVER be stored inside session workspace, found: %v", entries)
	}

	// 2. Recall returns sanitized bounded UTF-8 text and never exposes storage key/URL
	rolePerms := map[string][]string{
		"r-chat-log": {"agent.chat", "log.read"},
		"r-chat":     {"agent.chat"},
	}
	alice := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		[]store.UserRoleBinding{
			{RoleID: "r-chat-log", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true},
		},
		rolePerms,
	)
	bob := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-bob", Username: "bob", Status: store.UserStatusActive},
		[]store.UserRoleBinding{
			{RoleID: "r-chat", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true},
		},
		rolePerms,
	)
	aliceNoLog := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		[]store.UserRoleBinding{
			{RoleID: "r-chat", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true},
		},
		rolePerms,
	)

	recalled, err := artSvc.RecallArtifactForPrincipal(ctx, "s-art-1", alice, ArtifactRecallRequest{
		RefID: putResp.RefID, Limit: 120,
	})
	if err != nil {
		t.Fatalf("RecallArtifactForPrincipal failed: %v", err)
	}
	if strings.Contains(recalled.Content, "top_secret_token_999") {
		t.Fatalf("artifact leaked secret: %s", recalled.Content)
	}
	if recalled.ReturnedBytes > 120 || recalled.NextOffset == nil || !recalled.SourceTruncated {
		t.Fatalf("unexpected recall pagination: %+v", recalled)
	}
	rawJSON, _ := json.Marshal(recalled)
	if strings.Contains(string(rawJSON), "agent-artifacts") || strings.Contains(string(rawJSON), "storage_key") {
		t.Fatalf("recall response leaked internal storage path: %s", string(rawJSON))
	}

	// Keyword filter
	kwResp, err := artSvc.RecallArtifactForPrincipal(ctx, "s-art-1", alice, ArtifactRecallRequest{
		RefID: putResp.RefID, Keyword: "line1",
	})
	if err != nil || !strings.Contains(kwResp.Content, "[L1] line1 ok") {
		t.Fatalf("keyword recall mismatch: (%+v, %v)", kwResp, err)
	}

	// Cross-user rejected with 403
	if _, err := artSvc.RecallArtifactForPrincipal(ctx, "s-art-1", bob, ArtifactRecallRequest{RefID: putResp.RefID}); !errors.Is(err, ErrArtifactForbidden) {
		t.Fatalf("cross-user recall must return ErrArtifactForbidden, got %v", err)
	}

	// Live source_tool RBAC revoked -> 403
	if _, err := artSvc.RecallArtifactForPrincipal(ctx, "s-art-1", aliceNoLog, ArtifactRecallRequest{RefID: putResp.RefID}); !errors.Is(err, ErrArtifactForbidden) {
		t.Fatalf("owner without log.read must return ErrArtifactForbidden, got %v", err)
	}

	// Cross-session ref rejected with 404
	if _, err := artSvc.RecallArtifactForPrincipal(ctx, "s-other", alice, ArtifactRecallRequest{RefID: putResp.RefID}); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("cross-session recall must return ErrArtifactNotFound, got %v", err)
	}

	// 3. Quota eviction revokes oldest artifact
	art2, err := artSvc.PutArtifact(ctx, ArtifactPutRequest{
		OwnerUserID: "u-alice", SessionID: "s-art-1", SourceTool: "query_logs",
		Content: strings.Repeat("x", 1500),
	})
	if err != nil {
		t.Fatalf("second PutArtifact failed: %v", err)
	}
	if _, err := artSvc.RecallArtifactForPrincipal(ctx, "s-art-1", alice, ArtifactRecallRequest{RefID: putResp.RefID}); !errors.Is(err, ErrArtifactGone) {
		t.Fatalf("expected evicted oldest artifact to return ErrArtifactGone, got %v", err)
	}

	// 4. TTL expiry returns ErrArtifactGone
	future := time.Now().UTC().Add(8 * 24 * time.Hour)
	artSvc.nowFn = func() time.Time { return future }
	if _, err := artSvc.RecallArtifactForPrincipal(ctx, "s-art-1", alice, ArtifactRecallRequest{RefID: art2.RefID}); !errors.Is(err, ErrArtifactGone) {
		t.Fatalf("expected expired artifact to return ErrArtifactGone, got %v", err)
	}

	// 5. Session deletion returns ErrArtifactGone immediately even within TTL
	artSvc.nowFn = func() time.Time { return time.Now().UTC() }
	art3, err := artSvc.PutArtifact(ctx, ArtifactPutRequest{
		OwnerUserID: "u-alice", SessionID: "s-art-1", SourceTool: "query_logs", Content: "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	delete(sessStore.sessions, "s-art-1")
	if _, err := artSvc.RecallArtifactForPrincipal(ctx, "s-art-1", alice, ArtifactRecallRequest{RefID: art3.RefID}); !errors.Is(err, ErrArtifactGone) {
		t.Fatalf("deleted session artifact must return ErrArtifactGone, got %v", err)
	}
}

type failingDeleteBlobStore struct {
	ArtifactBlobStore
	delErr error
}

func (f *failingDeleteBlobStore) Delete(_ context.Context, _ string) error {
	return f.delErr
}

func TestArtifactVerifierBlockers_RBAC_Scope_OnDelete_GC(t *testing.T) {
	dir := t.TempDir()
	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := &AgentSession{ID: "s-sec-1", OwnerUserID: "u-alice", WorkspaceID: "ws-sec", SourceCluster: "TST-1"}
	sessStore.sessions[sess.ID] = sess
	agent := &AgentService{Sessions: sessStore}
	artSvc := NewAgentArtifactService(agent, nil, nil, dir)
	ctx := context.Background()

	// Wire session delete hook identically to InitAgentServiceWithHA
	sessStore.SetOnDelete(func(sessionID string) {
		_ = artSvc.RevokeSessionArtifacts(context.Background(), sessionID)
	})

	// 1. PutArtifact ignores spoofed req.OwnerUserID and binds authoritatively from sess.OwnerUserID
	bashArt, err := artSvc.PutArtifact(ctx, ArtifactPutRequest{
		OwnerUserID: "u-spoofed-bob", SessionID: "s-sec-1", SourceTool: "Bash", Content: "ls -la",
	})
	if err != nil {
		t.Fatal(err)
	}
	k8sArt, err := artSvc.PutArtifact(ctx, ArtifactPutRequest{
		OwnerUserID: "u-spoofed-bob", SessionID: "s-sec-1", SourceTool: "mcp__kubernetes__pods_list", Content: "pod-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	storedRef, err := artSvc.getRefRecord(ctx, bashArt.RefID)
	if err != nil || storedRef.OwnerUserID != "u-alice" {
		t.Fatalf("PutArtifact must bind owner_user_id from session (u-alice), got %+v err=%v", storedRef, err)
	}

	// 2. Non-super-admin MUST NOT recall Bash or mcp__kubernetes__* artifacts (even with agent.chat / pod.read)
	aliceNonSuper := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r1", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true}},
		map[string][]string{"r1": {"agent.chat", "pod.read", "cluster.read", "log.read"}},
	)
	for _, rid := range []string{bashArt.RefID, k8sArt.RefID} {
		if _, err := artSvc.RecallArtifactForPrincipal(ctx, "s-sec-1", aliceNonSuper, ArtifactRecallRequest{RefID: rid}); !errors.Is(err, ErrArtifactForbidden) {
			t.Fatalf("non-super-admin recalling %s must fail closed with ErrArtifactForbidden, got %v", rid, err)
		}
		if _, err := artSvc.RecallArtifactForScope(ctx, &AgentExecutionScope{
			UserID: "u-alice", SessionID: "s-sec-1", IsSuperAdmin: false, AllowPlatformShell: false,
		}, ArtifactRecallRequest{RefID: rid}); !errors.Is(err, ErrArtifactForbidden) {
			t.Fatalf("scope without AllowPlatformShell recalling %s must fail closed, got %v", rid, err)
		}
	}
	// Super-admin scope with AllowPlatformShell succeeds
	if resp, err := artSvc.RecallArtifactForScope(ctx, &AgentExecutionScope{
		UserID: "u-alice", SessionID: "s-sec-1", IsSuperAdmin: true, AllowPlatformShell: true,
	}, ArtifactRecallRequest{RefID: bashArt.RefID}); err != nil || resp.Content != "ls -la" {
		t.Fatalf("super-admin scope recall Bash failed: (%+v, %v)", resp, err)
	}

	// 3. RecallArtifactForScope with empty SessionID fails closed
	if _, err := artSvc.RecallArtifactForScope(ctx, &AgentExecutionScope{
		UserID: "u-alice", SessionID: "", IsSuperAdmin: true, AllowPlatformShell: true,
	}, ArtifactRecallRequest{RefID: bashArt.RefID}); !errors.Is(err, ErrArtifactForbidden) {
		t.Fatalf("empty scope.SessionID must return ErrArtifactForbidden, got %v", err)
	}

	// 4. GCExpiredAndRevoked joins and returns errors instead of swallowing them
	gcArt, err := artSvc.PutArtifact(ctx, ArtifactPutRequest{
		SessionID: "s-sec-1", SourceTool: "query_logs", Content: "expire-me",
	})
	if err != nil {
		t.Fatal(err)
	}
	artSvc.mu.Lock()
	r := artSvc.refs[gcArt.RefID]
	r.ExpiresAt = time.Now().UTC().Add(-time.Minute)
	artSvc.refs[gcArt.RefID] = r
	artSvc.mu.Unlock()
	origBS := artSvc.blobStore
	boom := errors.New("s3 delete boom")
	artSvc.blobStore = &failingDeleteBlobStore{ArtifactBlobStore: origBS, delErr: boom}
	cleaned, gcErr := artSvc.GCExpiredAndRevoked(ctx, 10)
	if cleaned != 0 || !errors.Is(gcErr, boom) {
		t.Fatalf("GCExpiredAndRevoked must surface delete error, got cleaned=%d err=%v", cleaned, gcErr)
	}
	artSvc.blobStore = origBS

	// 5. AgentSessionStore.Delete triggers RevokeSessionArtifacts (sets revoked_at and deletes blob)
	blobPath, err := origBS.(*localArtifactBlobStore).safePath(storedRef.StorageKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(blobPath); err != nil {
		t.Fatalf("expected artifact blob to exist before session delete: %v", err)
	}
	sessStore.Delete("s-sec-1")
	afterRef, err := artSvc.getRefRecord(ctx, bashArt.RefID)
	if err != nil || afterRef.RevokedAt == nil {
		t.Fatalf("expected revoked_at set after sessStore.Delete, got ref=%+v err=%v", afterRef, err)
	}
	// Wait briefly for async blob deletion goroutine
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(blobPath); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected artifact blob %s deleted asynchronously after sessStore.Delete", blobPath)
}
