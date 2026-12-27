package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newTestHostStoreForExec(t *testing.T) (*HostStore, HostAsset, HostAsset) {
	t.Helper()
	hs, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatalf("NewHostStore failed: %v", err)
	}
	rootCred, err := hs.CreateCredential(HostCredential{
		Name:     "root-cred",
		Username: "root",
		AuthType: "password",
		Password: "secret-root-password",
	})
	if err != nil {
		t.Fatalf("create root cred failed: %v", err)
	}
	roCred, err := hs.CreateCredential(HostCredential{
		Name:     "ro-cred",
		Username: "kubea-ro",
		AuthType: "password",
		Password: "secret-ro-password",
	})
	if err != nil {
		t.Fatalf("create ro cred failed: %v", err)
	}
	worker, err := hs.CreateHost(HostAsset{
		Name:                 "tst-worker-1",
		IP:                   "10.10.1.11",
		Port:                 22,
		Group:                "app-nodes",
		ClusterName:          "TST-1",
		Sensitivity:          HostSensitivityStandard,
		AuthMode:             "credential",
		CredentialID:         rootCred.ID,
		ReadonlyCredentialID: roCred.ID,
		Tags:                 []string{"worker"},
	})
	if err != nil {
		t.Fatalf("create worker host failed: %v", err)
	}
	master, err := hs.CreateHost(HostAsset{
		Name:         "tst-master-1",
		IP:           "10.10.1.1",
		Port:         22,
		Group:        "k8s-nodes",
		ClusterName:  "TST-1",
		Sensitivity:  HostSensitivityControlPlane,
		AuthMode:     "credential",
		CredentialID: rootCred.ID,
		Tags:         []string{"control-plane"},
	})
	if err != nil {
		t.Fatalf("create master host failed: %v", err)
	}
	return hs, *worker, *master
}

func runHostExecApprovalStoreSuite(t *testing.T, st *HostExecApprovalStore, advanceTime func(time.Duration)) {
	ctx := context.Background()
	hHash := ComputeHostExecCommandHash("host-1", "  systemctl restart nginx \n")
	if hHash != ComputeHostExecCommandHash("host-1", "systemctl restart nginx") {
		t.Fatal("ComputeHostExecCommandHash must normalize surrounding whitespace")
	}
	if hHash == ComputeHostExecCommandHash("host-2", "systemctl restart nginx") {
		t.Fatal("ComputeHostExecCommandHash must bind hostID")
	}

	ticket := HostExecApprovalTicket{
		UserID:        "u-alice",
		SessionID:     "sess-1",
		TurnID:        "turn-1",
		ToolUseID:     "tu-1",
		HostID:        "host-1",
		CommandSHA256: hHash,
	}
	if err := st.MintApprovalTicket(ctx, ticket); err != nil {
		t.Fatalf("MintApprovalTicket failed: %v", err)
	}

	// Tampered command hash must fail without consuming ticket
	tamperedCmd := ticket
	tamperedCmd.CommandSHA256 = ComputeHostExecCommandHash("host-1", "rm -rf /tmp/x")
	if err := st.ClaimApprovalTicket(ctx, tamperedCmd); !errors.Is(err, ErrHostExecApprovalMismatch) {
		t.Fatalf("expected ErrHostExecApprovalMismatch on tampered cmd, got %v", err)
	}

	// Tampered host must fail
	tamperedHost := ticket
	tamperedHost.HostID = "host-2"
	if err := st.ClaimApprovalTicket(ctx, tamperedHost); !errors.Is(err, ErrHostExecApprovalMismatch) {
		t.Fatalf("expected ErrHostExecApprovalMismatch on tampered host, got %v", err)
	}

	// Tampered user must fail
	tamperedUser := ticket
	tamperedUser.UserID = "u-bob"
	if err := st.ClaimApprovalTicket(ctx, tamperedUser); !errors.Is(err, ErrHostExecApprovalMismatch) {
		t.Fatalf("expected ErrHostExecApprovalMismatch on tampered user, got %v", err)
	}

	// Valid 6-tuple succeeds ONCE
	if err := st.ClaimApprovalTicket(ctx, ticket); err != nil {
		t.Fatalf("ClaimApprovalTicket valid failed: %v", err)
	}

	// Replay MUST fail
	if err := st.ClaimApprovalTicket(ctx, ticket); !errors.Is(err, ErrHostExecApprovalMissing) {
		t.Fatalf("expected ErrHostExecApprovalMissing on replay, got %v", err)
	}

	// DeleteApprovalTicket rollback
	ticket2 := ticket
	ticket2.ToolUseID = "tu-rollback"
	if err := st.MintApprovalTicket(ctx, ticket2); err != nil {
		t.Fatalf("MintApprovalTicket ticket2 failed: %v", err)
	}
	st.DeleteApprovalTicket(ctx, ticket2.SessionID, ticket2.TurnID, ticket2.ToolUseID)
	if err := st.ClaimApprovalTicket(ctx, ticket2); !errors.Is(err, ErrHostExecApprovalMissing) {
		t.Fatalf("expected ticket deleted by rollback, got %v", err)
	}

	// Expiry check
	ticket3 := ticket
	ticket3.ToolUseID = "tu-exp"
	if err := st.MintApprovalTicket(ctx, ticket3); err != nil {
		t.Fatalf("MintApprovalTicket ticket3 failed: %v", err)
	}
	advanceTime(HostExecApprovalTTL + time.Second)
	if err := st.ClaimApprovalTicket(ctx, ticket3); !errors.Is(err, ErrHostExecApprovalMissing) {
		t.Fatalf("expected expired ticket rejected, got %v", err)
	}

	// Tier 0 session grant
	if st.HasTier0SessionGrant(ctx, "sess-t0", "u-alice") {
		t.Fatal("unexpected tier0 session grant before GrantTier0Session")
	}
	if err := st.GrantTier0Session(ctx, "sess-t0", "u-alice"); err != nil {
		t.Fatalf("GrantTier0Session failed: %v", err)
	}
	if !st.HasTier0SessionGrant(ctx, "sess-t0", "u-alice") {
		t.Fatal("expected HasTier0SessionGrant=true after GrantTier0Session")
	}
	if st.HasTier0SessionGrant(ctx, "sess-t0", "u-bob") {
		t.Fatal("tier0 session grant must not leak across users")
	}

	// Per-user concurrency limit (max 2)
	rel1, err := st.AcquireConcurrencySlot(ctx, "u-conc")
	if err != nil {
		t.Fatalf("slot 1 failed: %v", err)
	}
	rel2, err := st.AcquireConcurrencySlot(ctx, "u-conc")
	if err != nil {
		t.Fatalf("slot 2 failed: %v", err)
	}
	if _, err := st.AcquireConcurrencySlot(ctx, "u-conc"); !errors.Is(err, ErrHostExecConcExceeded) {
		t.Fatalf("slot 3 expected ErrHostExecConcExceeded, got %v", err)
	}
	// Idempotent release frees exactly one slot
	rel1()
	rel1()
	rel3, err := st.AcquireConcurrencySlot(ctx, "u-conc")
	if err != nil {
		t.Fatalf("slot after release failed: %v", err)
	}
	rel2()
	rel3()

	// Per-user rate limit (20/min)
	for i := 0; i < HostExecRateLimitPerMin; i++ {
		if err := st.CheckAndRecordRateLimit(ctx, "u-rate"); err != nil {
			t.Fatalf("rate call %d failed: %v", i+1, err)
		}
	}
	if err := st.CheckAndRecordRateLimit(ctx, "u-rate"); !errors.Is(err, ErrHostExecRateLimited) {
		t.Fatalf("21st call expected ErrHostExecRateLimited, got %v", err)
	}
}

func TestHostExecApprovalStore_StandaloneAndValkey(t *testing.T) {
	t.Run("standalone_memory", func(t *testing.T) {
		savedRT := GetHARuntime()
		SetHARuntime(nil)
		t.Cleanup(func() { SetHARuntime(savedRT) })

		cur := time.Now()
		st := NewHostExecApprovalStore(nil)
		st.nowFn = func() time.Time { return cur }
		runHostExecApprovalStoreSuite(t, st, func(d time.Duration) {
			cur = cur.Add(d)
		})
	})

	t.Run("valkey_miniredis", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rc.Close() })
		rs := store.NewRedisStoreFromClient(rc, 2*time.Second)
		st := NewHostExecApprovalStore(rs)
		runHostExecApprovalStoreSuite(t, st, func(d time.Duration) {
			mr.FastForward(d)
		})
	})
}

func TestHostExecPendingMeta_CaptureRestoreValidateAndMint(t *testing.T) {
	savedHosts := Hosts
	savedApprovals := HostExecApprovals
	savedResolver := hostExecConfirmPrincipalResolver
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Hosts = savedHosts
		HostExecApprovals = savedApprovals
		hostExecConfirmPrincipalResolver = savedResolver
		SetHARuntime(savedRT)
	})
	SetHARuntime(nil)

	hs, worker, master := newTestHostStoreForExec(t)
	Hosts = hs
	HostExecApprovals = NewHostExecApprovalStore(nil)

	rolePerms := map[string][]string{
		"role-host-ro": {"host.read", "host.exec.readonly", "agent.chat"},
		"role-host-op": {"host.read", "host.exec.operate", "agent.chat"},
	}
	roUser := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-ro", Username: "alice-ro", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{
			ID: "b-ro", RoleID: "role-host-ro", RoleCode: "host-ro", ScopeType: store.ScopePlatform,
			HostScope: &store.HostScope{Clusters: []string{"TST-1"}, AllowControlPlane: false},
		}},
		rolePerms,
	)
	opUser := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-op", Username: "bob-op", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{
			ID: "b-op", RoleID: "role-host-op", RoleCode: "host-op", ScopeType: store.ScopePlatform,
			HostScope: &store.HostScope{Clusters: []string{"TST-1"}, AllowControlPlane: false},
		}},
		rolePerms,
	)

	// 1. CaptureHostExecPendingMeta resolves canonical host.ID, readonly SSH user for Tier 0, root for Tier 1
	metaT0 := CaptureHostExecPendingMeta(context.Background(), map[string]any{
		"host":    worker.IP,
		"command": "df -h",
	}, roUser)
	if metaT0 == nil || metaT0.HostID != worker.ID || metaT0.CommandTier != 0 || metaT0.SSHUser != "kubea-ro" ||
		metaT0.CommandSHA256 != ComputeHostExecCommandHash(worker.ID, "df -h") {
		t.Fatalf("unexpected Tier 0 captured meta: %+v", metaT0)
	}

	metaT1 := CaptureHostExecPendingMeta(context.Background(), map[string]any{
		"host":    worker.Name,
		"command": "systemctl restart nginx",
	}, opUser)
	if metaT1 == nil || metaT1.HostID != worker.ID || metaT1.CommandTier != 1 || metaT1.SSHUser != "root" ||
		metaT1.CommandSHA256 != ComputeHostExecCommandHash(worker.ID, "systemctl restart nginx") {
		t.Fatalf("unexpected Tier 1 captured meta: %+v", metaT1)
	}

	// 2. restorePendingToolMeta preserves all 4 new host_exec fields across HA replicas
	restored := restorePendingToolMeta(redisTurnMeta{
		PendingTools:     []string{"tu-1"},
		PendingToolNames: map[string]string{"tu-1": "mcp__kubea__host_exec"},
		PendingToolMeta: map[string]PendingConfirmMeta{
			"tu-1": {
				ToolName:      "mcp__kubea__host_exec",
				HostID:        worker.ID,
				CommandSHA256: metaT1.CommandSHA256,
				CommandTier:   1,
				SSHUser:       "root",
			},
		},
	})
	gotRestored := restored["tu-1"]
	if gotRestored.HostID != worker.ID || gotRestored.CommandSHA256 != metaT1.CommandSHA256 ||
		gotRestored.CommandTier != 1 || gotRestored.SSHUser != "root" {
		t.Fatalf("restorePendingToolMeta zeroed host_exec fields: %+v", gotRestored)
	}

	// 3. Broker publishWithCursor captures meta outside lock + ValidateConfirmForTurn stays pure + MintHostExecApprovalForConfirm mints & rolls back
	principals := map[string]*store.Principal{
		"u-ro": roUser,
		"u-op": opUser,
	}
	hostExecConfirmPrincipalResolver = func(_ context.Context, uid string) (*store.Principal, error) {
		return principals[uid], nil
	}

	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}}
	lt := &LiveTurn{
		sessionID:   "sess-h1",
		turnID:      "turn-h1",
		ownerUserID: "u-op",
		actorUserID: "u-op",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
	}
	broker.turns["sess-h1"] = lt

	publishReq := func(toolUseID, hostArg, cmd string) {
		payload, _ := json.Marshal(map[string]any{
			"tool_use_id": toolUseID,
			"name":        "mcp__kubea__host_exec",
			"input":       map[string]any{"host": hostArg, "command": cmd},
		})
		lt.publish("tool_confirm_request", payload)
	}

	publishReq("tu-t1", worker.IP, "systemctl restart nginx")
	publishReq("tu-t0", worker.IP, "df -h")
	publishReq("tu-t3", worker.IP, "cat /etc/shadow")
	publishReq("tu-cp", master.IP, "df -h")

	// Reject allow_always on Tier 1 with HTTP 400
	_, _, _, err := broker.ValidateConfirmForTurn(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-t1", "allow_always", "", nil)
	if st, _, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusBadRequest {
		t.Fatalf("allow_always on Tier 1 must return HTTP 400, got status=%d err=%v", st, err)
	}

	// Reject Tier 3 with HTTP 400
	_, _, _, err = broker.ValidateConfirmForTurn(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-t3", "allow", "", nil)
	if st, _, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusBadRequest {
		t.Fatalf("Tier 3 confirm must return HTTP 400, got status=%d err=%v", st, err)
	}

	// Reject out-of-scope control-plane host with HTTP 403
	_, _, _, err = broker.ValidateConfirmForTurn(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-cp", "allow", "", nil)
	if st, _, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusForbidden {
		t.Fatalf("control-plane host confirm must return HTTP 403, got status=%d err=%v", st, err)
	}

	// Reject host.exec.readonly user approving Tier 1 with HTTP 403
	lt.mu.Lock()
	lt.actorUserID = "u-ro"
	lt.ownerUserID = "u-ro"
	lt.mu.Unlock()
	_, _, _, err = broker.ValidateConfirmForTurn(context.Background(), "u-ro", "sess-h1", "turn-h1", "tu-t1", "allow", "", nil)
	if st, _, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusForbidden {
		t.Fatalf("readonly user approving Tier 1 must return HTTP 403, got status=%d err=%v", st, err)
	}

	// Switch back to u-op: ValidateConfirmForTurn succeeds AND stays pure (NO ticket minted!)
	lt.mu.Lock()
	lt.actorUserID = "u-op"
	lt.ownerUserID = "u-op"
	lt.mu.Unlock()
	if _, _, _, err := broker.ValidateConfirmForTurn(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-t1", "allow", "", nil); err != nil {
		t.Fatalf("ValidateConfirmForTurn valid Tier 1 failed: %v", err)
	}
	wantTicketT1 := HostExecApprovalTicket{
		UserID:        "u-op",
		SessionID:     "sess-h1",
		TurnID:        "turn-h1",
		ToolUseID:     "tu-t1",
		HostID:        worker.ID,
		CommandSHA256: ComputeHostExecCommandHash(worker.ID, "systemctl restart nginx"),
	}
	if err := HostExecApprovals.ClaimApprovalTicket(context.Background(), wantTicketT1); !errors.Is(err, ErrHostExecApprovalMissing) {
		t.Fatalf("ValidateConfirmForTurn must stay pure and NOT mint ticket, got %v", err)
	}

	// MintHostExecApprovalForConfirm mints ticket ONCE and rollback deletes it on error
	rollback, err := broker.MintHostExecApprovalForConfirm(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-t1", "allow")
	if err != nil {
		t.Fatalf("MintHostExecApprovalForConfirm failed: %v", err)
	}
	rollback()
	if err := HostExecApprovals.ClaimApprovalTicket(context.Background(), wantTicketT1); !errors.Is(err, ErrHostExecApprovalMissing) {
		t.Fatalf("rollback must delete approval ticket immediately, got %v", err)
	}

	// Re-mint and claim succeeds
	if _, err := broker.MintHostExecApprovalForConfirm(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-t1", "allow"); err != nil {
		t.Fatalf("MintHostExecApprovalForConfirm retry failed: %v", err)
	}
	if err := HostExecApprovals.ClaimApprovalTicket(context.Background(), wantTicketT1); err != nil {
		t.Fatalf("ClaimApprovalTicket after mint failed: %v", err)
	}

	// allow_always on Tier 0 rollback deletes newly created Tier 0 session grant
	rbNewTier0, err := broker.MintHostExecApprovalForConfirm(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-t0", "allow_always")
	if err != nil {
		t.Fatalf("MintHostExecApprovalForConfirm allow_always Tier 0 failed: %v", err)
	}
	if !HostExecApprovals.HasTier0SessionGrant(context.Background(), "sess-h1", "u-op") {
		t.Fatal("expected allow_always on Tier 0 to grant session Tier 0")
	}
	rbNewTier0()
	if HostExecApprovals.HasTier0SessionGrant(context.Background(), "sess-h1", "u-op") {
		t.Fatal("rollback must remove newly created Tier 0 session grant when ConfirmToolAt fails")
	}

	// allow_always on Tier 0 commits grant; subsequent rollback MUST preserve pre-existing Tier 0 session grant
	if _, err := broker.MintHostExecApprovalForConfirm(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-t0", "allow_always"); err != nil {
		t.Fatalf("MintHostExecApprovalForConfirm allow_always Tier 0 retry failed: %v", err)
	}
	rbExistingTier0, err := broker.MintHostExecApprovalForConfirm(context.Background(), "u-op", "sess-h1", "turn-h1", "tu-t0", "allow_always")
	if err != nil {
		t.Fatalf("MintHostExecApprovalForConfirm second allow_always Tier 0 failed: %v", err)
	}
	rbExistingTier0()
	if !HostExecApprovals.HasTier0SessionGrant(context.Background(), "sess-h1", "u-op") {
		t.Fatal("rollback must preserve pre-existing Tier 0 session grant")
	}

	if !strings.Contains(wantTicketT1.CommandSHA256, "") {
		t.Fatal("unreachable")
	}
}
