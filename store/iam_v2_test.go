package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestIAMV2_IsWritePermAndBuiltinRolesSecurityInvariants(t *testing.T) {
	// P0: agent.chat and host.exec.readonly MUST return isWritePerm == false
	if isWritePerm("agent.chat") {
		t.Fatal("P0 regression: isWritePerm(\"agent.chat\") must be false")
	}
	if isWritePerm("host.exec.readonly") {
		t.Fatal("P0 regression: isWritePerm(\"host.exec.readonly\") must be false")
	}
	if !isWritePerm("host.exec.operate") {
		t.Fatal("isWritePerm(\"host.exec.operate\") must be true")
	}
	if !isWritePerm("agent.shell.exec") {
		t.Fatal("isWritePerm(\"agent.shell.exec\") must be true")
	}

	// Verify agent.chat AllowedScopes metadata
	chatMeta, ok := LookupPermissionMeta("agent.chat")
	if !ok {
		t.Fatal("missing agent.chat metadata")
	}
	if !chatMeta.AllowsScope(ScopePlatform) || !chatMeta.AllowsScope(ScopeCluster) || !chatMeta.AllowsScope(ScopeNamespace) {
		t.Fatalf("agent.chat must allow platform/cluster/namespace scopes, got %+v", chatMeta.AllowedScopes)
	}

	roles := BuiltinRoleCatalog()
	roleByCode := make(map[string]BuiltinRoleSpec, len(roles))
	rolePerms := make(map[string][]string, len(roles))
	for _, r := range roles {
		roleByCode[r.Code] = r
		rolePerms[r.ID] = r.Permissions
	}

	// P0: ONLY super-admin has agent.shell.exec; platform-admin MUST NOT have it
	for _, r := range roles {
		hasShell := slices.Contains(r.Permissions, "agent.shell.exec")
		if r.Code == "super-admin" && !hasShell {
			t.Fatal("super-admin must include agent.shell.exec")
		}
		if r.Code != "super-admin" && hasShell {
			t.Fatalf("P0 privilege leak: builtin role %q must NOT include agent.shell.exec", r.Code)
		}
	}

	// 7 of 8 builtin roles (all except audit-viewer) include agent.chat
	for _, r := range roles {
		hasChat := slices.Contains(r.Permissions, "agent.chat")
		if r.Code == "audit-viewer" && hasChat {
			t.Fatal("audit-viewer must NOT include agent.chat by default")
		}
		if r.Code != "audit-viewer" && !hasChat {
			t.Fatalf("builtin role %q must include agent.chat by default", r.Code)
		}
	}

	// platform-admin includes host.exec.readonly and host.exec.operate
	platAdmin := roleByCode["platform-admin"]
	if !slices.Contains(platAdmin.Permissions, "host.exec.readonly") || !slices.Contains(platAdmin.Permissions, "host.exec.operate") {
		t.Fatalf("platform-admin missing host.exec.* perms: %v", platAdmin.Permissions)
	}

	// Every pure viewer built-in role MUST keep CompatRole() == "readonly"
	viewerBindings := []struct {
		name     string
		binding  UserRoleBinding
		wantChat bool
	}{
		{"platform-viewer", UserRoleBinding{ID: "b1", RoleID: "role-platform-viewer", RoleCode: "platform-viewer", ScopeType: ScopePlatform}, true},
		{"audit-viewer", UserRoleBinding{ID: "b2", RoleID: "role-audit-viewer", RoleCode: "audit-viewer", ScopeType: ScopePlatform}, false},
		{"cluster-viewer", UserRoleBinding{ID: "b3", RoleID: "role-cluster-viewer", RoleCode: "cluster-viewer", ScopeType: ScopeCluster, Cluster: "TST-1", AllNamespaces: true}, true},
		{"namespace-viewer", UserRoleBinding{ID: "b4", RoleID: "role-namespace-viewer", RoleCode: "namespace-viewer", ScopeType: ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"app"}}, true},
	}
	for _, tc := range viewerBindings {
		p := BuildPrincipalFromBindings(UserSummary{ID: "u-" + tc.name, Username: tc.name, Status: UserStatusActive}, []UserRoleBinding{tc.binding}, rolePerms)
		if got := p.CompatRole(); got != CompatRoleReadonly {
			t.Errorf("%s CompatRole() = %q, want %q", tc.name, got, CompatRoleReadonly)
		}
		if got := p.HasAnyAgentChatPerm(); got != tc.wantChat {
			t.Errorf("%s HasAnyAgentChatPerm() = %v, want %v", tc.name, got, tc.wantChat)
		}
	}
}

func TestIAMV2_MultiScopeAgentChatAndHostExecImplications(t *testing.T) {
	rolePerms := make(map[string][]string)
	for _, r := range BuiltinRoleCatalog() {
		rolePerms[r.ID] = r.Permissions
	}

	// 1. Platform agent.chat (platform-viewer)
	platViewer := BuildPrincipalFromBindings(
		UserSummary{ID: "u-pv", Username: "pv", Status: UserStatusActive},
		[]UserRoleBinding{{ID: "b1", RoleID: "role-platform-viewer", RoleCode: "platform-viewer", ScopeType: ScopePlatform}},
		rolePerms,
	)
	if !platViewer.HasPlatformPerm("agent.chat") || !platViewer.HasAnyAgentChatPerm() || !platViewer.HasAgentChatInCluster("TST-1") {
		t.Fatalf("platform-viewer should have platform agent.chat: %+v", platViewer)
	}

	// 2. Cluster agent.chat with AllNamespaces=false still preserves cluster-level agent.chat
	clusNoNS := BuildPrincipalFromBindings(
		UserSummary{ID: "u-cn", Username: "cn", Status: UserStatusActive},
		[]UserRoleBinding{{ID: "b2", RoleID: "role-cluster-viewer", RoleCode: "cluster-viewer", ScopeType: ScopeCluster, Cluster: "TST-1", AllNamespaces: false}},
		rolePerms,
	)
	if !clusNoNS.HasClusterPerm("TST-1", "agent.chat") || !clusNoNS.HasAnyAgentChatPerm() || !clusNoNS.HasAgentChatInCluster("TST-1") || clusNoNS.HasAgentChatInCluster("PROD") {
		t.Fatalf("cluster-viewer(AllNamespaces=false) agent.chat scope mismatch: %+v", clusNoNS.ClusterGrants["TST-1"])
	}

	// 3. Namespace agent.chat (namespace-operator on TST-1/payments)
	nsOp := BuildPrincipalFromBindings(
		UserSummary{ID: "u-no", Username: "no", Status: UserStatusActive},
		[]UserRoleBinding{{ID: "b3", RoleID: "role-namespace-operator", RoleCode: "namespace-operator", ScopeType: ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"payments"}}},
		rolePerms,
	)
	if !nsOp.HasNamespacePerm("TST-1", "payments", "agent.chat") || nsOp.HasNamespacePerm("TST-1", "other", "agent.chat") {
		t.Fatalf("namespace-operator agent.chat namespace check failed: %+v", nsOp.ClusterGrants["TST-1"])
	}
	if !nsOp.HasAnyAgentChatPerm() || !nsOp.HasAgentChatInCluster("TST-1") || nsOp.HasAgentChatInCluster("PROD") {
		t.Fatalf("namespace-operator cluster agent.chat check failed")
	}

	// 4. Host exec permission implications
	roHost := &Principal{PlatformPermissions: []string{"host.exec.readonly"}}
	if !roHost.HasHostExecReadonly() || roHost.HasHostExecOperate() || roHost.CompatRole() != CompatRoleReadonly {
		t.Fatalf("host.exec.readonly implications wrong: ro=%v op=%v compat=%s", roHost.HasHostExecReadonly(), roHost.HasHostExecOperate(), roHost.CompatRole())
	}
	opHost := &Principal{PlatformPermissions: []string{"host.exec.operate"}}
	if !opHost.HasHostExecReadonly() || !opHost.HasHostExecOperate() || opHost.CompatRole() != CompatRoleAdmin {
		t.Fatalf("host.exec.operate implications wrong: ro=%v op=%v compat=%s", opHost.HasHostExecReadonly(), opHost.HasHostExecOperate(), opHost.CompatRole())
	}
	sshHost := &Principal{PlatformPermissions: []string{"host.ssh.exec"}}
	if !sshHost.HasHostExecReadonly() || !sshHost.HasHostExecOperate() {
		t.Fatal("host.ssh.exec must implicitly satisfy both host.exec.readonly and host.exec.operate")
	}
}

func TestPrincipal_HostScopeCloneFreezeAndRepoRoundTrip(t *testing.T) {
	orig := BuildPrincipalFromBindings(
		UserSummary{ID: "u-hs", Username: "hs", Status: UserStatusActive},
		[]UserRoleBinding{{
			ID:        "b-hs",
			RoleID:    "role-custom-host",
			RoleCode:  "custom-host",
			ScopeType: ScopePlatform,
			HostScope: &HostScope{
				Clusters:          []string{"PROD", "TST-1"},
				Groups:            []string{"app-nodes"},
				AllowControlPlane: false,
			},
		}},
		map[string][]string{"role-custom-host": {"host.read", "host.exec.readonly"}},
	)
	orig.Freeze()

	cp := orig.Clone()
	cp.HostScopes[0].Clusters[0] = "MUTATED"
	cp.HostScopeGrants[0].HostScope.Clusters[0] = "MUTATED"
	cp.Roles[0].HostScope.Clusters[0] = "MUTATED"

	if orig.HostScopes[0].Clusters[0] != "PROD" ||
		orig.HostScopeGrants[0].HostScope.Clusters[0] != "PROD" ||
		orig.Roles[0].HostScope.Clusters[0] != "PROD" {
		t.Fatalf("mutating cloned HostScope corrupted frozen original: %+v", orig)
	}

	// Verify PostgresIAMRepo persists & loads host_scope_json via sqlmock
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewPostgresIAMRepo(NewPostgresStoreFromDB(db, 5*time.Second))
	ctx := context.Background()
	now := time.Now().UTC()

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT 1 FROM users WHERE id = \\$1 FOR UPDATE").
		WithArgs("u-hs").
		WillReturnRows(sqlmock.NewRows([]string{"one"}).AddRow(1))
	mock.ExpectExec("DELETE FROM user_role_bindings WHERE user_id = \\$1").
		WithArgs("u-hs").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO user_role_bindings .* host_scope_json, created_at").
		WithArgs("b-hs", "u-hs", "role-custom-host", ScopePlatform, "", false, "[]", `{"clusters":["PROD","TST-1"]}`, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE users SET token_version = token_version \\+ 1").
		WithArgs(sqlmock.AnyArg(), "u-hs").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	if err := repo.ReplaceUserBindings(ctx, "u-hs", []UserRoleBinding{{
		ID:        "b-hs",
		RoleID:    "role-custom-host",
		ScopeType: ScopePlatform,
		HostScope: &HostScope{Clusters: []string{"TST-1", "PROD"}},
	}}); err != nil {
		t.Fatalf("ReplaceUserBindings failed: %v", err)
	}

	mock.ExpectQuery("SELECT b\\.id, b\\.user_id, b\\.role_id.*host_scope_json, b\\.created_at").
		WithArgs("u-hs").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "user_id", "role_id", "role_code", "role_name", "scope_type", "cluster", "all_namespaces", "namespaces_json", "host_scope_json", "created_at",
		}).AddRow("b-hs", "u-hs", "role-custom-host", "custom-host", "Custom Host", ScopePlatform, "", false, `[]`, `{"clusters":["PROD","TST-1"],"allow_control_plane":false}`, now))

	loaded, err := repo.ListUserBindings(ctx, "u-hs")
	if err != nil || len(loaded) != 1 || loaded[0].HostScope == nil || !slices.Equal(loaded[0].HostScope.Clusters, []string{"PROD", "TST-1"}) {
		t.Fatalf("ListUserBindings = (%+v, %v)", loaded, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}
