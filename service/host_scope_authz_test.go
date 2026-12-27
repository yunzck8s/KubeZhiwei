package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestBuildLegacyReadonlyPrincipalStaysReadonly(t *testing.T) {
	p := BuildLegacyReadonlyPrincipal()
	if p == nil {
		t.Fatal("BuildLegacyReadonlyPrincipal returned nil")
	}
	if got := p.CompatRole(); got != store.CompatRoleReadonly {
		t.Fatalf("P0 regression: BuildLegacyReadonlyPrincipal().CompatRole() = %q, want %q", got, store.CompatRoleReadonly)
	}
	if !p.HasAnyAgentChatPerm() {
		t.Fatal("cluster-viewer legacy readonly principal should include agent.chat")
	}
}

func TestHostExecPolicyAndPrincipalCanAccessHost(t *testing.T) {
	workerTST := &HostAsset{
		ID: "h-tst-w1", Name: "tst-worker-1", IP: "10.0.1.11",
		Group: "app-nodes", ClusterName: "TST-1", Sensitivity: HostSensitivityStandard,
		Tags: []string{"worker", "app"},
	}
	masterTST := &HostAsset{
		ID: "h-tst-m1", Name: "tst-master-1", IP: "10.0.1.1",
		Group: "k8s-nodes", ClusterName: "TST-1", Sensitivity: HostSensitivityControlPlane,
		Tags: []string{"control-plane"},
	}
	legacyMaster := &HostAsset{
		ID: "h-legacy-m1", Name: "legacy-master", IP: "10.0.1.2",
		Group: "k8s-nodes", ClusterName: "TST-1", Sensitivity: "",
		Tags: []string{"master"},
	}
	workerPROD := &HostAsset{
		ID: "h-prod-w1", Name: "prod-worker-1", IP: "10.0.2.11",
		Group: "prod-nodes", ClusterName: "PROD", Sensitivity: HostSensitivityStandard,
		Tags: []string{"worker"},
	}

	// Nil checks fail closed
	if PrincipalCanAccessHost(nil, workerTST, "host.read") || PrincipalCanAccessHost(&store.Principal{IsSuperAdmin: true}, nil, "host.read") {
		t.Fatal("nil principal or host must fail closed")
	}
	if HostExecPolicyForPrincipal(nil) != HostExecPolicyNone {
		t.Fatalf("nil HostExecPolicy = %q, want none", HostExecPolicyForPrincipal(nil))
	}

	rolePerms := make(map[string][]string)
	for _, r := range store.BuiltinRoleCatalog() {
		rolePerms[r.ID] = r.Permissions
	}
	rolePerms["role-host-ro"] = []string{"host.read", "host.exec.readonly"}
	rolePerms["role-host-op"] = []string{"host.exec.operate"}

	// 1. Super-admin accesses everything including control-plane
	superP := &store.Principal{IsSuperAdmin: true}
	if HostExecPolicyForPrincipal(superP) != HostExecPolicyOperate ||
		!PrincipalCanAccessHost(superP, masterTST, "host.exec.operate") ||
		!PrincipalCanAccessHost(superP, workerPROD, "host.exec.readonly") {
		t.Fatal("super-admin should have operate policy and access all hosts")
	}

	// 2. Builtin platform-admin (legacy empty host_scope) keeps full compatibility and operate policy
	platAdmin := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-pa", Username: "pa", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b1", RoleID: "role-platform-admin", RoleCode: "platform-admin", ScopeType: store.ScopePlatform}},
		rolePerms,
	)
	if HostExecPolicyForPrincipal(platAdmin) != HostExecPolicyOperate {
		t.Fatalf("platform-admin HostExecPolicy = %q, want operate", HostExecPolicyForPrincipal(platAdmin))
	}
	if !PrincipalCanAccessHost(platAdmin, workerTST, "host.exec.operate") || !PrincipalCanAccessHost(platAdmin, masterTST, "host.exec.readonly") {
		t.Fatal("legacy platform-admin without host_scope should retain host access")
	}

	// 3. Normal user with host.exec.readonly and EMPTY host_scope MUST Fail-Closed
	unscopedRO := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-unscoped", Username: "unscoped", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b2", RoleID: "role-host-ro", RoleCode: "host-ro", ScopeType: store.ScopePlatform}},
		rolePerms,
	)
	if HostExecPolicyForPrincipal(unscopedRO) != HostExecPolicyReadonly {
		t.Fatalf("unscopedRO HostExecPolicy = %q, want readonly", HostExecPolicyForPrincipal(unscopedRO))
	}
	if PrincipalCanAccessHost(unscopedRO, workerTST, "host.exec.readonly") || PrincipalCanAccessHost(unscopedRO, workerTST, "host.read") {
		t.Fatal("new host.exec.readonly binding with empty HostScope must fail closed")
	}

	// 4. Scoped user bound to cluster TST-1 (allow_control_plane=false)
	scopedRO := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-scoped", Username: "scoped", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{
			ID: "b3", RoleID: "role-host-ro", RoleCode: "host-ro", ScopeType: store.ScopePlatform,
			HostScope: &store.HostScope{Clusters: []string{"TST-1"}, AllowControlPlane: false},
		}},
		rolePerms,
	)
	if !PrincipalCanAccessHost(scopedRO, workerTST, "host.exec.readonly") {
		t.Fatal("scopedRO should access TST-1 worker with host.exec.readonly")
	}
	if PrincipalCanAccessHost(scopedRO, workerTST, "host.exec.operate") {
		t.Fatal("scopedRO without host.exec.operate must be denied host.exec.operate")
	}
	if PrincipalCanAccessHost(scopedRO, masterTST, "host.exec.readonly") || PrincipalCanAccessHost(scopedRO, legacyMaster, "host.exec.readonly") {
		t.Fatal("control_plane / legacy master node must be excluded unless allow_control_plane=true")
	}
	if PrincipalCanAccessHost(scopedRO, workerPROD, "host.exec.readonly") {
		t.Fatal("scopedRO must be denied PROD worker")
	}

	// 5. Cross-binding isolation: Binding A (host.read + host.exec.readonly on TST-1) + Binding B (host.exec.operate on h-prod-w1)
	// MUST NOT allow host.exec.operate on workerTST!
	multiBound := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-multi", Username: "multi", Status: store.UserStatusActive},
		[]store.UserRoleBinding{
			{
				ID: "ba", RoleID: "role-host-ro", RoleCode: "host-ro", ScopeType: store.ScopePlatform,
				HostScope: &store.HostScope{Clusters: []string{"TST-1"}},
			},
			{
				ID: "bb", RoleID: "role-host-op", RoleCode: "host-op", ScopeType: store.ScopePlatform,
				HostScope: &store.HostScope{HostIDs: []string{"h-prod-w1"}},
			},
		},
		rolePerms,
	)
	if !PrincipalCanAccessHost(multiBound, workerTST, "host.exec.readonly") {
		t.Fatal("multiBound should have readonly on workerTST")
	}
	if PrincipalCanAccessHost(multiBound, workerTST, "host.exec.operate") {
		t.Fatal("cross-binding escalation: multiBound must NOT have host.exec.operate on workerTST")
	}
	if !PrincipalCanAccessHost(multiBound, workerPROD, "host.exec.operate") || !PrincipalCanAccessHost(multiBound, workerPROD, "host.exec.readonly") {
		t.Fatal("multiBound should have operate & implied readonly on workerPROD")
	}

	// 6. ValidateHostScope rejects wildcard "*"
	if _, err := ValidateHostScope(&store.HostScope{Clusters: []string{"*"}}); err == nil {
		t.Fatal("ValidateHostScope must reject wildcard * in clusters")
	}
	if _, err := ValidateHostScope(&store.HostScope{HostIDs: []string{"*"}}); err == nil {
		t.Fatal("ValidateHostScope must reject wildcard * in host_ids")
	}
	normHS, err := ValidateHostScope(&store.HostScope{Clusters: []string{" TST-1 ", "PROD", "TST-1"}, Tags: []string{"worker"}})
	if err != nil || normHS == nil || !slices.Equal(normHS.Clusters, []string{"PROD", "TST-1"}) {
		t.Fatalf("ValidateHostScope valid input = (%+v, %v)", normHS, err)
	}
}

func TestResolveHostAuthForTierDualCredentialsAndNonRootPolicy(t *testing.T) {
	hs, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	rootCred, err := hs.CreateCredential(HostCredential{Name: "root-cred", Username: "root", AuthType: "password", Password: "root-password"})
	if err != nil {
		t.Fatal(err)
	}
	roCred, err := hs.CreateCredential(HostCredential{Name: "ro-cred", Username: "kubea-ro", AuthType: "password", Password: "ro-password"})
	if err != nil {
		t.Fatal(err)
	}
	hostWithRO, err := hs.CreateHost(HostAsset{
		Name: "node-dual", IP: "10.10.0.1", AuthMode: "credential",
		CredentialID: rootCred.ID, ReadonlyCredentialID: roCred.ID,
		ClusterName: "TST-1", Sensitivity: HostSensitivityStandard,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostRootOnly, err := hs.CreateHost(HostAsset{
		Name: "node-root", IP: "10.10.0.2", AuthMode: "credential",
		CredentialID: rootCred.ID, ClusterName: "TST-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Cannot delete roCred while referenced by ReadonlyCredentialID
	if err := hs.DeleteCredential(roCred.ID); err == nil {
		t.Fatal("expected DeleteCredential to block deleting credential referenced by ReadonlyCredentialID")
	}

	normalOp := &store.Principal{PlatformPermissions: []string{"host.exec.operate"}}
	superP := &store.Principal{IsSuperAdmin: true}

	// Tier 0 prefers ReadonlyCredentialID
	authT0, err := hs.ResolveHostAuthForTier(hostWithRO.ID, 0, normalOp, true)
	if err != nil || authT0.Username != "kubea-ro" || authT0.Password != "ro-password" {
		t.Fatalf("Tier 0 should dial with readonly credential, got (%+v, %v)", authT0, err)
	}
	// Tier 1 with operate uses primary credential when requireNonRoot=false
	authT1, err := hs.ResolveHostAuthForTier(hostWithRO.ID, 1, normalOp, false)
	if err != nil || authT1.Username != "root" {
		t.Fatalf("Tier 1 operate should use primary credential, got (%+v, %v)", authT1, err)
	}
	// Strict requireNonRootForNormalUsers blocks normal user on root-only host, allows super-admin
	if _, err := hs.ResolveHostAuthForTier(hostRootOnly.ID, 0, normalOp, true); err == nil {
		t.Fatal("requireNonRootForNormalUsers=true must reject root credential for normal user")
	}
	if authSuper, err := hs.ResolveHostAuthForTier(hostRootOnly.ID, 0, superP, true); err != nil || authSuper.Username != "root" {
		t.Fatalf("super-admin should still dial root host: (%+v, %v)", authSuper, err)
	}
}

func TestImportFromK8sNodesPopulatesClusterAndControlPlaneSensitivity(t *testing.T) {
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/nodes" {
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"NodeList","items":[
				{"metadata":{"name":"k8s-master-1","labels":{"node-role.kubernetes.io/control-plane":""}},"status":{"addresses":[{"type":"InternalIP","address":"10.20.0.1"}],"nodeInfo":{"osImage":"Ubuntu 22.04"}}},
				{"metadata":{"name":"k8s-worker-1","labels":{"node-role.kubernetes.io/worker":""}},"status":{"addresses":[{"type":"InternalIP","address":"10.20.0.2"}],"nodeInfo":{"osImage":"Ubuntu 22.04"}}}
			]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer k8sSrv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}

	origClients, origHosts := K8s.ClientMap, Hosts
	t.Cleanup(func() {
		K8s.ClientMap = origClients
		Hosts = origHosts
	})
	K8s.ClientMap = map[string]*kubernetes.Clientset{"PROD-A": cs}
	hs, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	Hosts = hs
	cred, err := hs.CreateCredential(HostCredential{Name: "k8s-ssh", Username: "root", AuthType: "password", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}

	imported, err := HostSSH.ImportFromK8sNodes(context.Background(), "PROD-A", cred.ID, "K8s", 22, nil, false)
	if err != nil || len(imported) != 2 {
		t.Fatalf("ImportFromK8sNodes = (%d, %v)", len(imported), err)
	}
	byName := make(map[string]HostAsset, len(imported))
	for _, h := range imported {
		byName[h.Name] = h
	}
	if byName["k8s-master-1"].ClusterName != "PROD-A" || byName["k8s-master-1"].Sensitivity != HostSensitivityControlPlane {
		t.Fatalf("master node metadata mismatch: %+v", byName["k8s-master-1"])
	}
	if byName["k8s-worker-1"].ClusterName != "PROD-A" || byName["k8s-worker-1"].Sensitivity != HostSensitivityStandard {
		t.Fatalf("worker node metadata mismatch: %+v", byName["k8s-worker-1"])
	}
}

func TestIAMV2_AgentShellExecGuardMultiScopeChatAndEpochBump(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	iam := newMemIAMRepo()
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs, IAM: iam})
	t.Cleanup(func() { SetHARuntime(prevRT) })
	ctx := context.Background()

	// 1. Non-super-admin CANNOT create a role with agent.shell.exec
	if _, err := CreateIAMRoleWithActor(ctx, "rogue_shell", "Rogue Shell", store.ScopePlatform, "", []string{"agent.shell.exec"}, false); !errors.Is(err, ErrIAMForbidden) {
		t.Fatalf("expected ErrIAMForbidden creating agent.shell.exec role as non-super-admin, got %v", err)
	}

	// 2. Super-admin CAN create a role with agent.shell.exec, and non-super-admin CANNOT update/delete/bind it
	shellRole, err := CreateIAMRoleWithActor(ctx, "sa_shell", "SA Shell", store.ScopePlatform, "", []string{"agent.shell.exec", "agent.chat"}, true)
	if err != nil {
		t.Fatalf("super-admin CreateIAMRoleWithActor failed: %v", err)
	}
	if _, err := UpdateIAMRoleWithActor(ctx, shellRole.ID, "Tampered", store.ScopePlatform, "", []string{"agent.chat"}, false); !errors.Is(err, ErrIAMForbidden) {
		t.Fatalf("non-super-admin must not update role containing agent.shell.exec, got %v", err)
	}
	if err := DeleteIAMRoleWithActor(ctx, shellRole.ID, false); !errors.Is(err, ErrIAMForbidden) {
		t.Fatalf("non-super-admin must not delete role containing agent.shell.exec, got %v", err)
	}

	// 3. Multi-scope agent.chat allowed in platform, cluster, AND namespace custom roles
	for _, sc := range []string{store.ScopePlatform, store.ScopeCluster, store.ScopeNamespace} {
		role, rerr := CreateIAMRoleWithActor(ctx, "chat_"+sc, "Chat "+sc, sc, "", []string{"agent.chat"}, false)
		if rerr != nil || role == nil || !slices.Contains(role.Permissions, "agent.chat") {
			t.Fatalf("multi-scope agent.chat role creation failed for %s: (%+v, %v)", sc, role, rerr)
		}
	}

	// 4. Create user and test binding guards + HostScope validation
	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{Username: "dev-host", Password: "DevPassword1!"}, false)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, u.ID, []UserBindingInput{{RoleID: shellRole.ID, ScopeType: store.ScopePlatform}}, false); !errors.Is(err, ErrIAMForbidden) {
		t.Fatalf("non-super-admin must not bind role containing agent.shell.exec, got %v", err)
	}
	// Reject host_scope on non-platform binding
	if _, err := PutIAMUserBindingsWithActor(ctx, u.ID, []UserBindingInput{{
		RoleID: "role-cluster-viewer", ScopeType: store.ScopeCluster, Cluster: "TST-1",
		HostScope: &store.HostScope{Clusters: []string{"TST-1"}},
	}}, false); AuthErrorStatus(err) != http.StatusBadRequest {
		t.Fatalf("expected 400 for host_scope on cluster binding, got %v", err)
	}
	// Accept valid host_scope on platform binding
	hostRole, err := CreateIAMRoleWithActor(ctx, "host_diag", "Host Diag", store.ScopePlatform, "", []string{"host.read", "host.exec.readonly", "agent.chat"}, false)
	if err != nil {
		t.Fatalf("CreateIAMRoleWithActor(host_diag) failed: %v", err)
	}
	saved, err := PutIAMUserBindingsWithActor(ctx, u.ID, []UserBindingInput{{
		RoleID:    hostRole.ID,
		ScopeType: store.ScopePlatform,
		HostScope: &store.HostScope{Clusters: []string{"TST-1"}, Tags: []string{"worker"}},
	}}, false)
	if err != nil || len(saved) != 1 || saved[0].HostScope == nil || !slices.Equal(saved[0].HostScope.Clusters, []string{"TST-1"}) {
		t.Fatalf("PutIAMUserBindingsWithActor with HostScope = (%+v, %v)", saved, err)
	}

	// 5. EnsureBuiltinCatalogAndSyncRBAC bumps RBAC epoch in Valkey
	beforeEpoch, _ := rdb.Get(ctx, store.RedisKeyAuthRBAC("epoch")).Result()
	if err := EnsureBuiltinCatalogAndSyncRBAC(ctx); err != nil {
		t.Fatalf("EnsureBuiltinCatalogAndSyncRBAC failed: %v", err)
	}
	afterEpoch, err := rdb.Get(ctx, store.RedisKeyAuthRBAC("epoch")).Result()
	if err != nil || afterEpoch == "" || afterEpoch == beforeEpoch {
		t.Fatalf("expected RBAC epoch bump after EnsureBuiltinCatalogAndSyncRBAC: before=%q after=%q err=%v", beforeEpoch, afterEpoch, err)
	}
	if !strings.Contains(afterEpoch, "1") && beforeEpoch == "" {
		t.Fatalf("unexpected epoch value: %q", afterEpoch)
	}
}
