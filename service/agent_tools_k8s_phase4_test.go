package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/dynamic"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
)

type stubTargetedConfirmRunner struct {
	confirmCalls atomic.Int32
	failNext     atomic.Bool
}

func (r *stubTargetedConfirmRunner) Name() string { return "stub-targeted" }
func (r *stubTargetedConfirmRunner) RunChatStream(context.Context, any, func(AgentSSEEvent) error) error {
	return nil
}
func (r *stubTargetedConfirmRunner) AbortTurn(context.Context, string, string) error { return nil }
func (r *stubTargetedConfirmRunner) ConfirmToolAt(context.Context, string, string, []byte) (int, error) {
	r.confirmCalls.Add(1)
	if r.failNext.Load() {
		return http.StatusBadGateway, errors.New("sidecar confirm failed")
	}
	return http.StatusOK, nil
}
func (r *stubTargetedConfirmRunner) AbortTurnAt(context.Context, string, string, string) (int, error) {
	return http.StatusOK, nil
}
func (r *stubTargetedConfirmRunner) SteerTurnAt(context.Context, string, string, string, string) (int, error) {
	return http.StatusOK, nil
}

func TestAgentChat_ConfirmToolLocal_SingleMintAndRollbackOnFailure(t *testing.T) {
	savedTurns := Turns
	savedHosts := Hosts
	savedApprovals := HostExecApprovals
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Turns = savedTurns
		Hosts = savedHosts
		HostExecApprovals = savedApprovals
		SetHARuntime(savedRT)
	})
	SetHARuntime(nil)

	hs, worker, _ := newTestHostStoreForExec(t)
	Hosts = hs
	HostExecApprovals = NewHostExecApprovalStore(nil)

	sessStore, err := NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessStore.sessions["sess-c1"] = &AgentSession{ID: "sess-c1", OwnerUserID: "u-op"}

	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}}
	Turns = broker
	turn := &LiveTurn{
		sessionID:   "sess-c1",
		turnID:      "turn-c1",
		ownerUserID: "u-op",
		actorUserID: "u-op",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
	}
	broker.turns["sess-c1"] = turn
	turn.publish("tool_confirm_request", json.RawMessage(
		`{"tool_use_id":"tu-c1","name":"mcp__kubea__host_exec","input":{"host":"`+worker.ID+`","command":"systemctl restart nginx"}}`,
	))

	stubRunner := &stubTargetedConfirmRunner{}
	svc := &AgentService{
		cfg:      &config.AgentConfig{SidecarURL: "http://127.0.0.1:19192"},
		Sessions: sessStore,
		Runner:   stubRunner,
	}

	ctx := WithTargetTurnID(WithTargetActorUserID(context.Background(), "u-op"), "turn-c1")
	expected := HostExecApprovalTicket{
		UserID:        "u-op",
		SessionID:     "sess-c1",
		TurnID:        "turn-c1",
		ToolUseID:     "tu-c1",
		HostID:        worker.ID,
		CommandSHA256: ComputeHostExecCommandHash(worker.ID, "systemctl restart nginx"),
	}

	// 1. ConfirmToolAt failure MUST rollback minted ticket immediately
	stubRunner.failNext.Store(true)
	if err := svc.confirmToolLocal(ctx, "sess-c1", "tu-c1", "allow", "", nil); err == nil {
		t.Fatal("expected confirmToolLocal error when ConfirmToolAt fails")
	}
	if err := HostExecApprovals.ClaimApprovalTicket(context.Background(), expected); err == nil {
		t.Fatal("ticket must be rolled back (deleted) when ConfirmToolAt fails")
	}

	// 2. ConfirmToolAt success mints ticket ONCE and leaves it claimable
	stubRunner.failNext.Store(false)
	if err := svc.confirmToolLocal(ctx, "sess-c1", "tu-c1", "allow", "", nil); err != nil {
		t.Fatalf("confirmToolLocal failed on happy path: %v", err)
	}
	if err := HostExecApprovals.ClaimApprovalTicket(context.Background(), expected); err != nil {
		t.Fatalf("expected minted ticket to be claimable once, got: %v", err)
	}
	if err := HostExecApprovals.ClaimApprovalTicket(context.Background(), expected); err == nil {
		t.Fatal("expected second claim on single-use ticket to fail")
	}
}

func TestAgentToolsHost_SidecarSettingsAndPlatformAudit031Glue(t *testing.T) {
	savedTurns := Turns
	savedHosts := Hosts
	savedApprovals := HostExecApprovals
	savedHostAudit := HostAudit
	savedPlatformAudit := PlatformAudit
	savedRunner := hostExecCommandRunner
	savedNonRootFn := hostExecRequireNonRootFn
	savedAgent := Agent
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Turns = savedTurns
		Hosts = savedHosts
		HostExecApprovals = savedApprovals
		HostAudit = savedHostAudit
		PlatformAudit = savedPlatformAudit
		hostExecCommandRunner = savedRunner
		hostExecRequireNonRootFn = savedNonRootFn
		Agent = savedAgent
		SetHARuntime(savedRT)
	})
	Turns = nil
	SetHARuntime(nil)
	hostExecRequireNonRootFn = nil

	dir := t.TempDir()
	scStore, err := NewAgentSidecarSettingsStore(filepath.Join(dir, "sidecar_settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	reqNonRoot := true
	if err := scStore.Set(SidecarSettings{
		HostExecTier0Policy:                  HostExecTier0PolicyAlwaysAsk,
		HostExecRequireNonRootForNormalUsers: &reqNonRoot,
	}); err != nil {
		t.Fatal(err)
	}
	hs, worker, _ := newTestHostStoreForExec(t)
	Hosts = hs
	HostExecApprovals = NewHostExecApprovalStore(nil)
	HostAudit = NewHostAuditLog(filepath.Join(dir, "host_audit.jsonl"))
	PlatformAudit = NewPlatformAuditLog(filepath.Join(dir, "platform_audit.jsonl"))

	svc := &AgentService{
		SidecarSettings: scStore,
		ActionLedger:    NewAgentActionLedgerService(nil),
	}
	Agent = svc

	var gotNonRoot bool
	hostExecCommandRunner = func(_ context.Context, hostID, cmd string, meta HostExecAuditMeta, _ time.Duration) (*HostExecResult, error) {
		gotNonRoot = meta.RequireNonRootForNormalUsers
		return &HostExecResult{HostID: hostID, HostName: worker.Name, HostIP: worker.IP, Command: cmd, Stdout: "ok"}, nil
	}

	// Empty Scope.HostExecTier0Policy falls back to EffectiveAgentHostExecTier0Policy() ("always_ask"),
	// so Tier 0 in auto mode without a ticket MUST require approval!
	scope := &AgentExecutionScope{
		UserID:          "u-op",
		Actor:           "bob",
		SessionID:       "sess-glue-1",
		TurnID:          "turn-glue-1",
		ClientIP:        "10.8.8.8",
		ScopeVersion:    AgentScopeVersionV2,
		AuthMode:        AgentAuthModeInteractive,
		PermissionMode:  "auto",
		HostExecPolicy:  HostExecPolicyOperate,
		AllowedMCPTools: []string{"mcp__kubea__host_exec"},
	}
	ctx := WithMCPToolUseID(withAgentExecutionScope(context.Background(), scope), "tu-glue-0")
	resNoTicket, _, _ := svc.toolHostExec(ctx, nil, agentHostExecInput{Host: worker.ID, Command: "df -h"})
	if !strings.Contains(mcpResultText(t, resNoTicket), "审批校验失败") {
		t.Fatalf("expected fallback tier0 policy always_ask to require ticket, got: %s", mcpResultText(t, resNoTicket))
	}

	// With ticket for Tier 1, RequireNonRootForNormalUsers must reflect SidecarSettings=true and PlatformAudit gets full 031 fields
	ctxT1 := WithMCPToolUseID(withAgentExecutionScope(context.Background(), scope), "tu-glue-1")
	_ = HostExecApprovals.MintApprovalTicket(context.Background(), HostExecApprovalTicket{
		UserID: "u-op", SessionID: "sess-glue-1", TurnID: "turn-glue-1", ToolUseID: "tu-glue-1",
		HostID: worker.ID, CommandSHA256: ComputeHostExecCommandHash(worker.ID, "systemctl restart nginx"),
	})
	resT1, _, _ := svc.toolHostExec(ctxT1, nil, agentHostExecInput{Host: worker.ID, Command: "systemctl restart nginx"})
	if resT1.IsError || !gotNonRoot {
		t.Fatalf("expected Tier 1 exec ok with RequireNonRootForNormalUsers=true, res=%s gotNonRoot=%v", mcpResultText(t, resT1), gotNonRoot)
	}

	// Tier 3 block also emits 031 PlatformAudit
	ctxT3 := WithMCPToolUseID(withAgentExecutionScope(context.Background(), scope), "tu-glue-3")
	resT3, _, _ := svc.toolHostExec(ctxT3, nil, agentHostExecInput{Host: worker.ID, Command: "cat /etc/shadow"})
	if !resT3.IsError {
		t.Fatalf("expected Tier 3 block")
	}

	totalPA, itemsPA := PlatformAudit.ListWithFilter(store.AuditPlatformFilter{SessionID: "sess-glue-1", Page: 1, PageSize: 10})
	if totalPA != 2 {
		t.Fatalf("expected 2 PlatformAudit rows (Tier 1 exec + Tier 3 block), got %d: %+v", totalPA, itemsPA)
	}
	for _, e := range itemsPA {
		if e.ActorType != AuditActorTypeHumanViaAI || !e.ViaAgent || e.SessionID != "sess-glue-1" ||
			e.TurnID != "turn-glue-1" || e.ToolName != "mcp__kubea__host_exec" || e.ToolUseID == "" {
			t.Fatalf("missing 031 PlatformAudit attribution on host_exec row: %+v", e)
		}
	}
}

func TestPhase4_GetK8sResourceExtensionsAndRedaction(t *testing.T) {
	ctx := context.Background()
	minAvail := intstr.FromInt(1)
	reclaim := corev1.PersistentVolumeReclaimRetain
	bindMode := storagev1.VolumeBindingWaitForFirstConsumer
	allowExp := true

	client := k8sfake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "app-a",
				Annotations: map[string]string{"kubea.io/token": "super-secret-ns-token", "team": "alpha"},
			},
			Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pv-1", Annotations: map[string]string{"secret_key": "pv-secret-val"}},
			Spec:       corev1.PersistentVolumeSpec{StorageClassName: "fast-ssd", PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimRetain},
			Status:     corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
		},
		&storagev1.StorageClass{
			ObjectMeta:           metav1.ObjectMeta{Name: "fast-ssd", Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"}},
			Provisioner:          "csi.example.io",
			ReclaimPolicy:        &reclaim,
			VolumeBindingMode:    &bindMode,
			AllowVolumeExpansion: &allowExp,
			Parameters:           map[string]string{"type": "gp3", "api_key": "should-be-redacted-sc-key"},
		},
		&policyv1.PodDisruptionBudget{
			ObjectMeta: metav1.ObjectMeta{Name: "web-pdb", Namespace: "app-a", Annotations: map[string]string{"password": "pdb-secret"}},
			Spec:       policyv1.PodDisruptionBudgetSpec{MinAvailable: &minAvail},
			Status:     policyv1.PodDisruptionBudgetStatus{CurrentHealthy: 2, DesiredHealthy: 1, DisruptionsAllowed: 1, ExpectedPods: 2},
		},
		&networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "allow-web", Namespace: "app-a"},
			Spec:       networkingv1.NetworkPolicySpec{PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}},
		},
	)

	// Verify normalizeAgentK8sKind perm mapping
	for kind, wantPerm := range map[string]string{
		"namespace": "cluster.read", "pv": "cluster.storage.read", "storageclass": "cluster.storage.read",
		"pdb": "workload.read", "networkpolicy": "service.read",
	} {
		_, perm, _, err := normalizeAgentK8sKind(kind)
		if err != nil || perm != wantPerm {
			t.Fatalf("normalizeAgentK8sKind(%s) = (%s, %v), want perm %s", kind, perm, err, wantPerm)
		}
	}

	// List & Detail for all 5 kinds with redaction checks
	for _, tc := range []struct {
		kind, ns, name string
		forbidden      string
	}{
		{"namespace", "", "app-a", "super-secret-ns-token"},
		{"pv", "", "pv-1", "pv-secret-val"},
		{"storageclass", "", "fast-ssd", "should-be-redacted-sc-key"},
		{"pdb", "app-a", "web-pdb", "pdb-secret"},
		{"networkpolicy", "app-a", "allow-web", ""},
	} {
		_, perm, namespaced, _ := normalizeAgentK8sKind(tc.kind)
		items, err := listK8sResourceSummaries(ctx, client, nil, tc.kind, perm, namespaced, tc.ns, "")
		if err != nil || len(items) != 1 {
			t.Fatalf("list %s failed: len=%d err=%v", tc.kind, len(items), err)
		}
		detail, err := getK8sResourceDetail(ctx, client, nil, tc.kind, tc.ns, tc.name)
		if err != nil {
			t.Fatalf("detail %s failed: %v", tc.kind, err)
		}
		raw, _ := json.Marshal(detail)
		if tc.forbidden != "" && strings.Contains(string(raw), tc.forbidden) {
			t.Fatalf("detail %s leaked secret %q: %s", tc.kind, tc.forbidden, string(raw))
		}
	}
}

func TestPhase4_NamespaceAndPVPreferSyncedListers(t *testing.T) {
	savedMgr, savedK8s := InformerMgr, K8s
	t.Cleanup(func() { InformerMgr, K8s = savedMgr, savedK8s })
	InformerMgr = newTestInformerManager()
	K8s = k8s{}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-cache", Labels: map[string]string{"team": "a"}}}
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-cache", Labels: map[string]string{"team": "a"}}}
	listers := &ClusterListers{
		Namespaces:  corelisters.NewNamespaceLister(newTestIndexer(ns, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-hidden"}})),
		PVs:         corelisters.NewPersistentVolumeLister(newTestIndexer(pv, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-hidden"}})),
		syncedFuncs: map[InformerResource]func() bool{},
	}
	InformerMgr.listers["test"] = listers
	client := k8sfake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-api", Labels: map[string]string{"team": "a"}}},
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-api", Labels: map[string]string{"team": "a"}}},
	)
	dec := &mcpAuthzDecision{EffCluster: "test", Scope: &AgentExecutionScope{}}
	for _, tc := range []struct {
		kind, prefix string
		res          InformerResource
	}{
		{"namespace", "ns", InformerNamespaces}, {"pv", "pv", InformerPVs},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			client.ClearActions()
			listers.syncedFuncs[tc.res] = func() bool { return true }
			list := func(sel string) ([]map[string]any, error) {
				return listK8sResourceSummaries(t.Context(), client, dec, tc.kind, "", false, "", sel)
			}
			cachedName, liveName := tc.prefix+"-cache", tc.prefix+"-api"
			items, err := list("team=a")
			if err != nil || len(items) != 1 || items[0]["name"] != cachedName {
				t.Fatalf("filtered cache list=%v err=%v", items, err)
			}
			cached, err := getK8sResourceDetail(t.Context(), client, dec, tc.kind, "", cachedName)
			if err != nil || cached["name"] != cachedName || len(client.Actions()) != 0 {
				t.Fatalf("cache get=%v err=%v actions=%v", cached, err, client.Actions())
			}
			if _, err := list("team in ("); err == nil || len(client.Actions()) != 0 {
				t.Fatal("invalid selector must fail before reaching the API")
			}
			live, err := getK8sResourceDetail(t.Context(), client, dec, tc.kind, "", liveName)
			if err != nil || live["name"] != liveName || len(client.Actions()) != 1 {
				t.Fatalf("cache miss=%v err=%v actions=%v", live, err, client.Actions())
			}
			listers.syncedFuncs[tc.res] = func() bool { return false }
			items, err = list("team=a")
			if err != nil || len(items) != 1 || items[0]["name"] != liveName || len(client.Actions()) != 2 {
				t.Fatalf("unsynced list=%v err=%v actions=%v", items, err, client.Actions())
			}
		})
	}
}

func TestPhase4_ReadonlyTools_NSIsolationPromQLSafetyHelmAndVelero(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	savedInstant := nsMetricsInstantQueryFn
	savedVelero := veleroDynClientFactory
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		nsMetricsInstantQueryFn = savedInstant
		veleroDynClientFactory = savedVelero
		handleRBACInvalidateTopic("rbac:all")
	})

	// Mock K8s API server for Namespaces & Helm Secrets
	secA := makeFakeHelmReleaseSecret(t, "ns-a", "rel-a", 1, "deployed", "1.0.0")
	secB := makeFakeHelmReleaseSecret(t, "ns-b", "rel-b", 1, "deployed", "1.0.0")
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces":
			_ = json.NewEncoder(w).Encode(corev1.NamespaceList{
				Items: []corev1.Namespace{
					{ObjectMeta: metav1.ObjectMeta{Name: "ns-a"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
					{ObjectMeta: metav1.ObjectMeta{Name: "ns-b"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
					{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
				},
			})
		case "/api/v1/secrets":
			_ = json.NewEncoder(w).Encode(corev1.SecretList{Items: []corev1.Secret{secA, secB}})
		case "/api/v1/namespaces/ns-a/secrets":
			_ = json.NewEncoder(w).Encode(corev1.SecretList{Items: []corev1.Secret{secA}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer k8sSrv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:     map[string]*kubernetes.Clientset{"TST-1": cs},
		RestConfigMap: map[string]*rest.Config{"TST-1": {Host: k8sSrv.URL}},
		KubeConfMap:   map[string]string{"TST-1": "/fake/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	// Setup IAM with NS-scoped user (ns-a only; NO cluster.read, NO monitor.observability.read)
	repo := newMemIAMRepo()
	repo.users["u-nsa"] = &store.UserRecord{UserSummary: store.UserSummary{ID: "u-nsa", Username: "alice-nsa", Status: store.UserStatusActive}}
	repo.roles["r-nsa"] = &store.Role{
		ID: "r-nsa", Code: "ns-custom", Name: "NS Custom", ScopeLevel: store.ScopeNamespace,
		Permissions: []string{"agent.chat", "workload.read", "helm.read", "velero.read"},
	}
	repo.bindings["u-nsa"] = []store.UserRoleBinding{{
		ID: "b1", UserID: "u-nsa", RoleID: "r-nsa", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"ns-a"},
	}}
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})

	pNSA, err := ResolvePrincipalCached(context.Background(), "u-nsa")
	if err != nil {
		t.Fatal(err)
	}
	scopeNSA := BuildAgentExecutionScope(pNSA, "TST-1")
	ctxNSA := withAgentExecutionScope(context.Background(), scopeNSA)
	svc := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 8192}}

	// 1. list_namespaces filters strictly to ns-a
	resNS, _, _ := svc.toolListNamespaces(ctxNSA, nil, agentListNamespacesInput{Cluster: "TST-1"})
	txtNS := mcpResultText(t, resNS)
	if resNS.IsError || !strings.Contains(txtNS, `"ns-a"`) || strings.Contains(txtNS, `"ns-b"`) || strings.Contains(txtNS, `"kube-system"`) {
		t.Fatalf("list_namespaces leaked unauthorized namespaces: %s", txtNS)
	}
	t.Run("cached namespace list respects selector and scope", func(t *testing.T) {
		savedMgr := InformerMgr
		t.Cleanup(func() { InformerMgr = savedMgr })
		InformerMgr = newTestInformerManager()
		InformerMgr.listers["TST-1"] = &ClusterListers{
			HasSynced: func() bool { return true },
			Namespaces: corelisters.NewNamespaceLister(newTestIndexer(
				&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"source": "cache"}}},
				&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-b", Labels: map[string]string{"source": "cache"}}},
			)),
		}
		for _, selector := range []string{"source=cache", "source=other"} {
			res, _, _ := svc.toolListNamespaces(ctxNSA, nil, agentListNamespacesInput{Cluster: "TST-1", LabelSelector: selector})
			txt := mcpResultText(t, res)
			if res.IsError || strings.Contains(txt, "ns-b") || strings.Contains(txt, "ns-a") != (selector == "source=cache") {
				t.Fatalf("list_namespaces selector=%q response=%s", selector, txt)
			}
		}
	})

	// 2. query_namespace_metrics works for ns-a without monitor.observability.read, blocks ns-b & injection
	var lastPromQL string
	nsMetricsInstantQueryFn = func(_ string, promQL string) ([]agentInstantMetricPoint, error) {
		lastPromQL = promQL
		return []agentInstantMetricPoint{{Metric: map[string]string{"pod": "web-1"}, Value: []interface{}{1700000000, "0.25"}}}, nil
	}
	resMet, _, _ := svc.toolQueryNamespaceMetrics(ctxNSA, nil, agentQueryNamespaceMetricsInput{
		Cluster: "TST-1", Namespace: "ns-a", Metric: "cpu", Workload: "web",
	})
	if resMet.IsError || !strings.Contains(lastPromQL, `namespace="ns-a"`) || !strings.Contains(lastPromQL, `pod=~"web-.*"`) {
		t.Fatalf("query_namespace_metrics failed: res=%s promql=%s", mcpResultText(t, resMet), lastPromQL)
	}
	resMetDenied, _, _ := svc.toolQueryNamespaceMetrics(ctxNSA, nil, agentQueryNamespaceMetricsInput{
		Cluster: "TST-1", Namespace: "ns-b", Metric: "cpu",
	})
	if !resMetDenied.IsError {
		t.Fatalf("query_namespace_metrics must reject unauthorized namespace ns-b")
	}
	resMetInject, _, _ := svc.toolQueryNamespaceMetrics(ctxNSA, nil, agentQueryNamespaceMetricsInput{
		Cluster: "TST-1", Namespace: "ns-a", Metric: "cpu", Pod: `a"} or up{namespace="kube-system`,
	})
	if !resMetInject.IsError {
		t.Fatalf("query_namespace_metrics must reject PromQL injection characters in pod")
	}

	// 3. k8s_helm_list filters strictly to ns-a
	resHelm, _, _ := svc.toolK8sHelmList(ctxNSA, nil, agentK8sHelmListInput{Cluster: "TST-1"})
	txtHelm := mcpResultText(t, resHelm)
	if resHelm.IsError || !strings.Contains(txtHelm, `"rel-a"`) || strings.Contains(txtHelm, `"rel-b"`) {
		t.Fatalf("k8s_helm_list leaked ns-b release: %s", txtHelm)
	}

	// 4. k8s_velero_list filters strictly to backups whose included_namespaces subset of [ns-a]
	scheme := runtime.NewScheme()
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		veleroBackupGVR:   "BackupList",
		veleroScheduleGVR: "ScheduleList",
		veleroBSLGVR:      "BackupStorageLocationList",
	},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "velero.io/v1", "kind": "Backup",
			"metadata": map[string]any{"name": "bk-nsa", "namespace": config.VeleroNamespace},
			"spec":     map[string]any{"includedNamespaces": []any{"ns-a"}},
			"status":   map[string]any{"phase": "Completed"},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "velero.io/v1", "kind": "Backup",
			"metadata": map[string]any{"name": "bk-all", "namespace": config.VeleroNamespace},
			"spec":     map[string]any{"includedNamespaces": []any{"*"}},
			"status":   map[string]any{"phase": "Completed"},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "velero.io/v1", "kind": "Backup",
			"metadata": map[string]any{"name": "bk-nsb", "namespace": config.VeleroNamespace},
			"spec":     map[string]any{"includedNamespaces": []any{"ns-b"}},
			"status":   map[string]any{"phase": "Completed"},
		}},
	)
	veleroDynClientFactory = func(string) (dynamic.Interface, error) { return dyn, nil }

	resVel, _, _ := svc.toolK8sVeleroList(ctxNSA, nil, agentK8sVeleroListInput{Cluster: "TST-1", Resource: "backups"})
	txtVel := mcpResultText(t, resVel)
	if resVel.IsError || !strings.Contains(txtVel, `"bk-nsa"`) || strings.Contains(txtVel, `"bk-all"`) || strings.Contains(txtVel, `"bk-nsb"`) {
		t.Fatalf("k8s_velero_list leaked unauthorized backups: %s", txtVel)
	}
}

func TestPhase4_WriteTools_GuardsSelfProtectionUnattendedAnnotationsAuditAndPreview(t *testing.T) {
	savedTurns := Turns
	savedHA := GetHARuntime()
	savedK8s := K8s
	savedPA := PlatformAudit
	savedVelero := veleroDynClientFactory
	savedHelmClients := helmRollbackClientsFactory
	savedApply := k8sApplyClientFactory
	t.Cleanup(func() {
		Turns = savedTurns
		SetHARuntime(savedHA)
		K8s = savedK8s
		PlatformAudit = savedPA
		veleroDynClientFactory = savedVelero
		helmRollbackClientsFactory = savedHelmClients
		k8sApplyClientFactory = savedApply
		handleRBACInvalidateTopic("rbac:all")
	})
	Turns = nil

	dir := t.TempDir()
	PlatformAudit = NewPlatformAuditLog(filepath.Join(dir, "platform_audit.jsonl"))

	var mu sync.Mutex
	nodeObj := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-1", Labels: map[string]string{"env": "prod"}, Annotations: map[string]string{}},
		Spec:       corev1.NodeSpec{Unschedulable: false},
	}
	svcNormal := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "api-svc", Namespace: "app-a", UID: "uid-svc-1"},
	}
	svcKubea := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "kubea-svc", Namespace: "app-a", Labels: map[string]string{"app.kubernetes.io/name": "kubea"}},
	}
	jobQuarantined := &corev1.Service{ // checked via job route below
		ObjectMeta: metav1.ObjectMeta{Name: "oom-job", Namespace: "app-a", Labels: map[string]string{oomDumpQuarantineLabel: oomDumpQuarantineValue}},
	}
	helmAPI := newRollbackTestAPI(t)
	var deletedSvc, nodeUpdated bool

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		isDryRun := r.URL.Query().Get("dryRun") == "All"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/app-a/services/api-svc":
			_ = json.NewEncoder(w).Encode(svcNormal)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/app-a/services/api-svc":
			if !isDryRun {
				deletedSvc = true
			}
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Success"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/app-a/services/kubea-svc":
			_ = json.NewEncoder(w).Encode(svcKubea)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/app-a/jobs/oom-job":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "batch/v1", "kind": "Job",
				"metadata": map[string]any{"name": jobQuarantined.Name, "namespace": "app-a", "labels": jobQuarantined.Labels},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/worker-1":
			_ = json.NewEncoder(w).Encode(nodeObj)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/nodes/worker-1":
			var incoming corev1.Node
			_ = json.NewDecoder(r.Body).Decode(&incoming)
			if !isDryRun {
				nodeObj = &incoming
				nodeUpdated = true
			}
			_ = json.NewEncoder(w).Encode(&incoming)
		default:
			helmAPI.ServeHTTP(w, r)
		}
	}))
	defer k8sSrv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:   map[string]*kubernetes.Clientset{"TST-1": cs},
		KubeConfMap: map[string]string{"TST-1": "/fake/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")
	K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: k8sSrv.URL, Timeout: 5 * time.Second}}

	scheme := runtime.NewScheme()
	veleroDyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		veleroBackupGVR: "BackupList",
	})
	veleroDynClientFactory = func(string) (dynamic.Interface, error) { return veleroDyn, nil }

	SetHARuntime(nil)
	svc := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 8192}, ActionLedger: NewAgentActionLedgerService(nil)}

	allWriteTools := []string{
		"mcp__kubea__k8s_delete_resource",
		"mcp__kubea__k8s_node_operate",
		"mcp__kubea__k8s_helm_rollback",
		"mcp__kubea__k8s_velero_backup",
	}

	// 1. Unattended / ReadOnlyCeiling MUST hard-block ALL 4 Phase 4 write tools
	roCeilingScope := &AgentExecutionScope{
		UserID: "u-super", Actor: "root", SessionID: "s-ro", TurnID: "t-ro",
		IsSuperAdmin: true, TargetCluster: "TST-1", ScopeVersion: AgentScopeVersionV2,
		AuthMode: AgentAuthModeWatch, ReadOnlyCeiling: true, AllowedMCPTools: allWriteTools,
	}
	ctxRO := withAgentExecutionScope(context.Background(), roCeilingScope)
	if r, _, _ := svc.toolK8sDeleteResource(ctxRO, nil, agentK8sDeleteResourceInput{Cluster: "TST-1", Kind: "service", Namespace: "app-a", Name: "api-svc"}); !r.IsError {
		t.Fatal("ReadOnlyCeiling must block k8s_delete_resource")
	}
	if r, _, _ := svc.toolK8sNodeOperate(ctxRO, nil, agentK8sNodeOperateInput{Cluster: "TST-1", Node: "worker-1", Operation: "cordon"}); !r.IsError {
		t.Fatal("ReadOnlyCeiling must block k8s_node_operate")
	}
	if r, _, _ := svc.toolK8sHelmRollback(ctxRO, nil, agentK8sHelmRollbackInput{Cluster: "TST-1", Namespace: "app-a", ReleaseName: "demo-rel", Revision: 1}); !r.IsError {
		t.Fatal("ReadOnlyCeiling must block k8s_helm_rollback")
	}
	if r, _, _ := svc.toolK8sVeleroBackup(ctxRO, nil, agentK8sVeleroBackupInput{Cluster: "TST-1", IncludedNamespaces: []string{"app-a"}}); !r.IsError {
		t.Fatal("ReadOnlyCeiling must block k8s_velero_backup")
	}

	// Interactive super scope for positive & safety guard tests
	intScope := &AgentExecutionScope{
		UserID: "u-ops", Actor: "alice", SessionID: "s-p4", TurnID: "t-p4", ClientIP: "10.9.9.9",
		IsSuperAdmin: true, TargetCluster: "TST-1", AllowedClusters: []string{"TST-1"}, AllNamespaces: true,
		ScopeVersion: AgentScopeVersionV2, AuthMode: AgentAuthModeInteractive, PermissionMode: "auto",
		AllowedMCPTools: allWriteTools,
	}
	ctxInt := WithMCPToolUseID(withAgentExecutionScope(context.Background(), intScope), "tu-p4-1")

	// 2. k8s_delete_resource: hard blocks Secret, Node, forbidden RBAC group, kubea self-protected, oom-dump=quarantined; allows normal Service
	for _, bad := range []agentK8sDeleteResourceInput{
		{Cluster: "TST-1", Kind: "Secret", Namespace: "app-a", Name: "db-secret"},
		{Cluster: "TST-1", Kind: "Node", Name: "worker-1"},
		{Cluster: "TST-1", Kind: "ClusterRole", APIVersion: "rbac.authorization.k8s.io/v1", Name: "admin"},
		{Cluster: "TST-1", Kind: "service", Namespace: "app-a", Name: "kubea-svc"},
		{Cluster: "TST-1", Kind: "job", Namespace: "app-a", Name: "oom-job"},
	} {
		r, _, _ := svc.toolK8sDeleteResource(ctxInt, nil, bad)
		if !r.IsError {
			t.Fatalf("k8s_delete_resource must hard-block %+v", bad)
		}
	}
	// DryRun Preview on normal Service
	prevDel, err := BuildK8sToolPreview(context.Background(), nil, K8sToolPreviewRequest{
		ToolName: "k8s_delete_resource", Cluster: "TST-1",
		ToolInput: map[string]any{"kind": "service", "namespace": "app-a", "name": "api-svc"},
	})
	if err != nil || !prevDel.Supported || prevDel.Blocked || !prevDel.DryRunOK {
		t.Fatalf("preview k8s_delete_resource unexpected: %+v err=%v", prevDel, err)
	}
	// Execute delete Service
	if r, _, _ := svc.toolK8sDeleteResource(ctxInt, nil, agentK8sDeleteResourceInput{Cluster: "TST-1", Kind: "service", Namespace: "app-a", Name: "api-svc"}); r.IsError || !deletedSvc {
		t.Fatalf("k8s_delete_resource normal service failed: %s deleted=%v", mcpResultText(t, r), deletedSvc)
	}

	// 3. k8s_node_operate: hard blocks NoExecute taint & delete op; allows cordon + taint NoSchedule + stamps kubea.io/* annotations
	if r, _, _ := svc.toolK8sNodeOperate(ctxInt, nil, agentK8sNodeOperateInput{
		Cluster: "TST-1", Node: "worker-1", Operation: "taint", TaintKey: "maint", TaintValue: "true", TaintEffect: "NoExecute",
	}); !r.IsError {
		t.Fatal("k8s_node_operate must hard-block NoExecute taint")
	}
	if r, _, _ := svc.toolK8sNodeOperate(ctxInt, nil, agentK8sNodeOperateInput{
		Cluster: "TST-1", Node: "worker-1", Operation: "delete",
	}); !r.IsError {
		t.Fatal("k8s_node_operate must never delete a node")
	}
	prevNode, err := BuildK8sToolPreview(context.Background(), nil, K8sToolPreviewRequest{
		ToolName: "k8s_node_operate", Cluster: "TST-1",
		ToolInput: map[string]any{"node": "worker-1", "operation": "cordon"},
	})
	if err != nil || !prevNode.Supported || prevNode.Blocked || !strings.Contains(prevNode.Diff, "unschedulable: true") {
		t.Fatalf("preview k8s_node_operate unexpected: %+v err=%v", prevNode, err)
	}
	if r, _, _ := svc.toolK8sNodeOperate(ctxInt, nil, agentK8sNodeOperateInput{
		Cluster: "TST-1", Node: "worker-1", Operation: "cordon",
	}); r.IsError || !nodeUpdated || !nodeObj.Spec.Unschedulable || nodeObj.Annotations["kubea.io/actor"] != "alice" || nodeObj.Annotations["kubea.io/via-agent"] != "true" {
		t.Fatalf("k8s_node_operate cordon failed: res=%s node=%+v", mcpResultText(t, r), nodeObj)
	}

	// 4. k8s_helm_rollback: hard-blocks kubea-system and kubea release; allows demo-rel v2 -> v1
	if r, _, _ := svc.toolK8sHelmRollback(ctxInt, nil, agentK8sHelmRollbackInput{
		Cluster: "TST-1", Namespace: "kubea-system", ReleaseName: "kubea", Revision: 1,
	}); !r.IsError {
		t.Fatal("k8s_helm_rollback must hard-block kubea-system / kubea release")
	}
	prevHelm, err := BuildK8sToolPreview(context.Background(), nil, K8sToolPreviewRequest{
		ToolName: "k8s_helm_rollback", Cluster: "TST-1",
		ToolInput: map[string]any{"namespace": "app-a", "release_name": "demo-rel", "revision": 1},
	})
	if err != nil || !prevHelm.Supported || prevHelm.Blocked || !strings.Contains(prevHelm.Diff, "revision: 1") {
		t.Fatalf("preview k8s_helm_rollback unexpected: %+v err=%v", prevHelm, err)
	}
	if prevHelm.DryRunOK || prevHelm.DryRunError != "" {
		t.Errorf("history diff must be marked untested: %+v", prevHelm)
	}
	in := agentK8sHelmRollbackInput{Cluster: "TST-1", Namespace: "app-a", ReleaseName: "demo-rel", Revision: 1}
	testRollbackInitFailures(t, svc, ctxInt, in, helmAPI)
	if r, _, _ := svc.toolK8sHelmRollback(ctxInt, nil, in); r.IsError || !helmAPI.restored.Load() || !helmAPI.deployedV3.Load() {
		t.Fatalf("k8s_helm_rollback expected ConfigMap restoration and deployed v3: %s", mcpResultText(t, r))
	}

	// 5. k8s_velero_backup: respects namespace scope, creates Backup CR with kubea.io/* annotations
	if r, _, _ := svc.toolK8sVeleroBackup(ctxInt, nil, agentK8sVeleroBackupInput{
		Cluster: "TST-1", IncludedNamespaces: []string{"app-a"}, TTLHours: 24,
	}); r.IsError {
		t.Fatalf("k8s_velero_backup failed: %s", mcpResultText(t, r))
	}
	bkList, err := veleroDyn.Resource(veleroBackupGVR).Namespace(config.VeleroNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(bkList.Items) != 1 {
		t.Fatalf("expected 1 velero Backup created, got len=%d err=%v", len(bkList.Items), err)
	}
	bkAnn := bkList.Items[0].GetAnnotations()
	if bkAnn["kubea.io/actor"] != "alice" || bkAnn["kubea.io/via-agent"] != "true" || bkAnn["kubea.io/session-id"] != "s-p4" {
		t.Fatalf("velero backup missing kubea.io attribution annotations: %+v", bkAnn)
	}

	// NS-scoped user attempting Velero backup for "*" or unauthorized namespace MUST be blocked
	nsVeleroP := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-v", Username: "v-user", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r-v", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"app-a"}}},
		map[string][]string{"r-v": {"agent.chat", "velero.write"}},
	)
	if _, err := normalizeAndAuthorizeVeleroBackupNamespaces(nil, nsVeleroP, "TST-1", []string{"*"}); err == nil {
		t.Fatal("NS-scoped velero.write user must NOT be allowed to backup *")
	}
	if _, err := normalizeAndAuthorizeVeleroBackupNamespaces(nil, nsVeleroP, "TST-1", []string{"app-a", "app-b"}); err == nil {
		t.Fatal("NS-scoped velero.write user must NOT be allowed to backup unauthorized app-b")
	}

	// 6. All 4 Phase 4 write tools emitted 031 PlatformAudit entries
	totalPA, itemsPA := PlatformAudit.ListWithFilter(store.AuditPlatformFilter{SessionID: "s-p4", Page: 1, PageSize: 20})
	if totalPA != 4 {
		t.Fatalf("expected 4 PlatformAudit rows for the 4 Phase 4 write tools, got %d: %+v", totalPA, itemsPA)
	}
	for _, e := range itemsPA {
		if e.Actor != "alice" || e.ActorType != AuditActorTypeHumanViaAI || !e.ViaAgent || e.TurnID != "t-p4" || e.ToolUseID != "tu-p4-1" {
			t.Fatalf("unexpected PlatformAudit row for Phase 4 write tool: %+v", e)
		}
	}
}

func TestPhase4_K8sDeleteResource_RejectsBuiltinGroupsAndChecksPodTemplateLabels(t *testing.T) {
	savedTurns := Turns
	savedHA := GetHARuntime()
	savedK8s := K8s
	savedApply := k8sApplyClientFactory
	t.Cleanup(func() {
		Turns = savedTurns
		SetHARuntime(savedHA)
		K8s = savedK8s
		k8sApplyClientFactory = savedApply
		handleRBACInvalidateTopic("rbac:all")
	})
	Turns = nil

	var deletedJob, deletedIngress bool
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/app-a/jobs/demo-job":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "batch/v1", "kind": "Job",
				"metadata": map[string]any{"name": "demo-job", "namespace": "app-a", "uid": "uid-job-1"},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/apis/batch/v1/namespaces/app-a/jobs/demo-job":
			deletedJob = true
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Success"})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/networking.k8s.io/v1/namespaces/app-a/ingresses/demo-ing":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "networking.k8s.io/v1", "kind": "Ingress",
				"metadata": map[string]any{"name": "demo-ing", "namespace": "app-a", "uid": "uid-ing-1"},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/apis/networking.k8s.io/v1/namespaces/app-a/ingresses/demo-ing":
			deletedIngress = true
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Success"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer k8sSrv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:   map[string]*kubernetes.Clientset{"TST-1": cs},
		KubeConfMap: map[string]string{"TST-1": "/fake/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	// Dynamic client stub that SHOULD NEVER be reached for built-in K8s API groups
	dynCalled := false
	scheme := runtime.NewScheme()
	crGVR := schema.GroupVersionResource{Group: "demo.example.io", Version: "v1", Resource: "widgets"}
	crObjProtectedTpl := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "demo.example.io/v1",
		"kind":       "Widget",
		"metadata":   map[string]any{"name": "kubea-tpl-widget", "namespace": "app-a"},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "kubea"}},
			},
		},
	}}
	dynClient := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		crGVR: "WidgetList",
	}, crObjProtectedTpl)
	restMapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "demo.example.io", Version: "v1"}})
	restMapper.Add(schema.GroupVersionKind{Group: "demo.example.io", Version: "v1", Kind: "Widget"}, meta.RESTScopeNamespace)
	k8sApplyClientFactory = func(string) (dynamic.Interface, meta.RESTMapper, error) {
		dynCalled = true
		return dynClient, restMapper, nil
	}

	// User holding apply.yaml + cluster.crd.write ONLY (NO workload.write, NO service.write, NO cluster.storage.write)
	repo := newMemIAMRepo()
	repo.users["u-crd"] = &store.UserRecord{UserSummary: store.UserSummary{ID: "u-crd", Username: "crd-user", Status: store.UserStatusActive}}
	repo.roles["r-crd"] = &store.Role{
		ID: "r-crd", Code: "crd-only", Name: "CRD Only", ScopeLevel: store.ScopeCluster,
		Permissions: []string{"agent.chat", "apply.yaml", "cluster.crd.write"},
	}
	repo.bindings["u-crd"] = []store.UserRoleBinding{{
		ID: "b-crd", UserID: "u-crd", RoleID: "r-crd", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true,
	}}
	repo.users["u-wl"] = &store.UserRecord{UserSummary: store.UserSummary{ID: "u-wl", Username: "wl-user", Status: store.UserStatusActive}}
	repo.roles["r-wl"] = &store.Role{
		ID: "r-wl", Code: "wl-ops", Name: "WL Ops", ScopeLevel: store.ScopeCluster,
		Permissions: []string{"agent.chat", "workload.write", "service.write"},
	}
	repo.bindings["u-wl"] = []store.UserRoleBinding{{
		ID: "b-wl", UserID: "u-wl", RoleID: "r-wl", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true,
	}}
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})

	pCRD, err := ResolvePrincipalCached(context.Background(), "u-crd")
	if err != nil {
		t.Fatal(err)
	}
	scopeCRD := BuildAgentExecutionScope(pCRD, "TST-1")
	ctxCRD := withAgentExecutionScope(context.Background(), scopeCRD)
	svc := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 8192}, ActionLedger: NewAgentActionLedgerService(nil)}

	// 1. Unsupported built-in K8s API groups MUST be rejected even with apply.yaml + cluster.crd.write
	for _, tc := range []agentK8sDeleteResourceInput{
		{Cluster: "TST-1", APIVersion: "apps/v1", Kind: "Deployment", Namespace: "app-a", Name: "web"},
		{Cluster: "TST-1", APIVersion: "apps/v1", Kind: "StatefulSet", Namespace: "app-a", Name: "db"},
		{Cluster: "TST-1", APIVersion: "apps/v1", Kind: "DaemonSet", Namespace: "app-a", Name: "agent"},
		{Cluster: "TST-1", APIVersion: "storage.k8s.io/v1", Kind: "StorageClass", Name: "fast-ssd"},
		{Cluster: "TST-1", APIVersion: "policy/v1", Kind: "PodDisruptionBudget", Namespace: "app-a", Name: "web-pdb"},
		{Cluster: "TST-1", APIVersion: "autoscaling/v2", Kind: "HorizontalPodAutoscaler", Namespace: "app-a", Name: "web-hpa"},
		{Cluster: "TST-1", APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy", Namespace: "app-a", Name: "deny-all"},
		{Cluster: "TST-1", APIVersion: "discovery.k8s.io/v1", Kind: "EndpointSlice", Namespace: "app-a", Name: "es-1"},
		{Cluster: "TST-1", APIVersion: "events.k8s.io/v1", Kind: "Event", Namespace: "app-a", Name: "ev-1"},
	} {
		res, _, _ := svc.toolK8sDeleteResource(ctxCRD, nil, tc)
		txt := mcpResultText(t, res)
		if !res.IsError || !strings.HasPrefix(txt, "ERROR:") {
			t.Fatalf("built-in %s/%s MUST be rejected with ERROR:, got %s", tc.APIVersion, tc.Kind, txt)
		}
	}
	if dynCalled {
		t.Fatal("dynamic CR client must never be invoked for built-in Kubernetes API groups")
	}

	// 2. Supported built-in kinds with explicit api_version route strictly to built-in RBAC (NOT apply.yaml!)
	resJobDenied, _, _ := svc.toolK8sDeleteResource(ctxCRD, nil, agentK8sDeleteResourceInput{
		Cluster: "TST-1", APIVersion: "batch/v1", Kind: "Job", Namespace: "app-a", Name: "demo-job",
	})
	if !resJobDenied.IsError || !strings.Contains(mcpResultText(t, resJobDenied), "workload.write") {
		t.Fatalf("batch/v1 Job must require workload.write, not apply.yaml; got: %s", mcpResultText(t, resJobDenied))
	}
	resIngDenied, _, _ := svc.toolK8sDeleteResource(ctxCRD, nil, agentK8sDeleteResourceInput{
		Cluster: "TST-1", APIVersion: "networking.k8s.io/v1", Kind: "Ingress", Namespace: "app-a", Name: "demo-ing",
	})
	if !resIngDenied.IsError || !strings.Contains(mcpResultText(t, resIngDenied), "service.write") {
		t.Fatalf("networking.k8s.io/v1 Ingress must require service.write, not apply.yaml; got: %s", mcpResultText(t, resIngDenied))
	}

	// 3. Authorized workload.write / service.write caller succeeds with explicit api_version
	pWL, err := ResolvePrincipalCached(context.Background(), "u-wl")
	if err != nil {
		t.Fatal(err)
	}
	ctxWL := withAgentExecutionScope(context.Background(), BuildAgentExecutionScope(pWL, "TST-1"))
	if res, _, _ := svc.toolK8sDeleteResource(ctxWL, nil, agentK8sDeleteResourceInput{
		Cluster: "TST-1", APIVersion: "batch/v1", Kind: "Job", Namespace: "app-a", Name: "demo-job",
	}); res.IsError || !deletedJob {
		t.Fatalf("batch/v1 Job delete with workload.write failed: %s", mcpResultText(t, res))
	}
	if res, _, _ := svc.toolK8sDeleteResource(ctxWL, nil, agentK8sDeleteResourceInput{
		Cluster: "TST-1", APIVersion: "networking.k8s.io/v1", Kind: "Ingress", Namespace: "app-a", Name: "demo-ing",
	}); res.IsError || !deletedIngress {
		t.Fatalf("networking.k8s.io/v1 Ingress delete with service.write failed: %s", mcpResultText(t, res))
	}

	// 4. Pod template kubea self-protection labels block both isSelfProtectedKubeaObject and CR delete
	if !isSelfProtectedKubeaObject(crObjProtectedTpl) {
		t.Fatal("isSelfProtectedKubeaObject must detect spec.template.metadata.labels kubea protection")
	}
	cronTplObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "demo.example.io/v1", "kind": "ScheduledWidget",
		"metadata": map[string]any{"name": "cron-w", "namespace": "app-a"},
		"spec": map[string]any{
			"jobTemplate": map[string]any{
				"spec": map[string]any{
					"template": map[string]any{
						"metadata": map[string]any{"labels": map[string]any{"app.kubernetes.io/part-of": "kubea"}},
					},
				},
			},
		},
	}}
	if !isSelfProtectedKubeaObject(cronTplObj) {
		t.Fatal("isSelfProtectedKubeaObject must detect spec.jobTemplate.spec.template.metadata.labels kubea protection")
	}
	resCRBlocked, _, _ := svc.toolK8sDeleteResource(ctxCRD, nil, agentK8sDeleteResourceInput{
		Cluster: "TST-1", APIVersion: "demo.example.io/v1", Kind: "Widget", Namespace: "app-a", Name: "kubea-tpl-widget",
	})
	if !resCRBlocked.IsError || !strings.Contains(mcpResultText(t, resCRBlocked), "自保护标签") {
		t.Fatalf("CR with kubea pod-template label must be blocked, got: %s", mcpResultText(t, resCRBlocked))
	}
}

func TestHostTools_Tier0AutoApprovePlanReadonlyAndCompletePlatformAudit(t *testing.T) {
	savedTurns := Turns
	savedHosts := Hosts
	savedApprovals := HostExecApprovals
	savedHostAudit := HostAudit
	savedPlatformAudit := PlatformAudit
	savedRunner := hostExecCommandRunner
	savedProbe := hostProbeRunner
	savedFileRead := hostFileReadRunner
	savedAgent := Agent
	savedRT := GetHARuntime()
	t.Cleanup(func() {
		Turns = savedTurns
		Hosts = savedHosts
		HostExecApprovals = savedApprovals
		HostAudit = savedHostAudit
		PlatformAudit = savedPlatformAudit
		hostExecCommandRunner = savedRunner
		hostProbeRunner = savedProbe
		hostFileReadRunner = savedFileRead
		Agent = savedAgent
		SetHARuntime(savedRT)
	})
	Turns = nil
	SetHARuntime(nil)

	dir := t.TempDir()
	hs, worker, _ := newTestHostStoreForExec(t)
	Hosts = hs
	HostExecApprovals = NewHostExecApprovalStore(nil)
	HostAudit = NewHostAuditLog(filepath.Join(dir, "host_audit.jsonl"))
	PlatformAudit = NewPlatformAuditLog(filepath.Join(dir, "platform_audit.jsonl"))

	svc := &AgentService{ActionLedger: NewAgentActionLedgerService(nil)}
	Agent = svc

	hostExecCommandRunner = func(_ context.Context, hostID, cmd string, _ HostExecAuditMeta, _ time.Duration) (*HostExecResult, error) {
		return &HostExecResult{HostID: hostID, HostName: worker.Name, HostIP: worker.IP, Command: cmd, Stdout: "ok"}, nil
	}
	hostProbeRunner = func(_ context.Context, _ string) (*HostAsset, error) {
		cp := worker
		return &cp, nil
	}
	hostFileReadRunner = func(_ context.Context, _, p string, _ int64, _ int) (*SFTPReadResponse, error) {
		return &SFTPReadResponse{Path: p, Content: "hello"}, nil
	}

	// 1. Tier 0 auto_approve works in plan mode without a Valkey ticket
	planScope := &AgentExecutionScope{
		UserID: "u-plan", Actor: "alice", SessionID: "sess-t0-audit", TurnID: "turn-t0-1", ClientIP: "10.2.3.4",
		ScopeVersion: AgentScopeVersionV2, AuthMode: AgentAuthModeInteractive, PermissionMode: "plan",
		HostExecPolicy: HostExecPolicyOperate, HostExecTier0Policy: HostExecTier0PolicyAutoApprove,
		AllowedMCPTools: []string{"mcp__kubea__host_exec", "mcp__kubea__probe_host", "mcp__kubea__host_file_read"},
	}
	ctxPlan := WithMCPToolUseID(withAgentExecutionScope(context.Background(), planScope), "tu-t0-plan")
	if res, _, _ := svc.toolHostExec(ctxPlan, nil, agentHostExecInput{Host: worker.ID, Command: "df -h"}); res.IsError {
		t.Fatalf("Tier 0 host_exec in plan mode with auto_approve must succeed, got: %s", mcpResultText(t, res))
	}

	// 2. Tier 0 auto_approve works for host.exec.readonly-only user (ReadOnlyCeiling=true, interactive, default mode)
	roScope := &AgentExecutionScope{
		UserID: "u-ro-only", Actor: "viewer", SessionID: "sess-t0-audit", TurnID: "turn-t0-2", ClientIP: "10.2.3.5",
		ScopeVersion: AgentScopeVersionV2, AuthMode: AgentAuthModeInteractive, PermissionMode: "default",
		ReadOnlyCeiling: true, HostExecPolicy: HostExecPolicyReadonly, HostExecTier0Policy: HostExecTier0PolicyAutoApprove,
		AllowedMCPTools: []string{"mcp__kubea__host_exec"},
	}
	ctxRO := WithMCPToolUseID(withAgentExecutionScope(context.Background(), roScope), "tu-t0-ro")
	if res, _, _ := svc.toolHostExec(ctxRO, nil, agentHostExecInput{Host: worker.ID, Command: "uptime"}); res.IsError {
		t.Fatalf("Tier 0 host_exec for interactive ReadOnlyCeiling user with auto_approve must succeed, got: %s", mcpResultText(t, res))
	}

	// 3. Unattended modes (investigate/schedule/watch/dontAsk) MUST NOT auto-approve Tier 0
	for _, tc := range []struct{ auth, perm string }{
		{AgentAuthModeInvestigate, "auto"},
		{AgentAuthModeSchedule, "plan"},
		{AgentAuthModeWatch, "plan"},
		{AgentAuthModeInteractive, "dontAsk"},
	} {
		dec := &mcpAuthzDecision{
			UserID: "u-unatt",
			Scope: &AgentExecutionScope{
				UserID: "u-unatt", SessionID: "s-u", TurnID: "t-u",
				ScopeVersion: AgentScopeVersionV2, AuthMode: tc.auth, PermissionMode: tc.perm,
				ReadOnlyCeiling: true, HostExecPolicy: HostExecPolicyReadonly, HostExecTier0Policy: HostExecTier0PolicyAutoApprove,
			},
		}
		if mode, err := verifyHostExecApproval(context.Background(), dec, worker.ID, "df -h", 0); err == nil {
			t.Fatalf("unattended (%s/%s) must NOT auto-approve Tier 0, got mode=%s", tc.auth, tc.perm, mode)
		}
	}

	// 4. probe_host and host_file_read also emit attributed PlatformAudit entries
	if res, _, _ := svc.toolProbeHost(WithMCPToolUseID(withAgentExecutionScope(context.Background(), planScope), "tu-probe-1"), nil, agentProbeHostInput{Host: worker.ID}); res.IsError {
		t.Fatalf("probe_host failed: %s", mcpResultText(t, res))
	}
	if res, _, _ := svc.toolHostFileRead(WithMCPToolUseID(withAgentExecutionScope(context.Background(), planScope), "tu-read-1"), nil, agentHostFileReadInput{Host: worker.ID, Path: "/var/log/messages"}); res.IsError {
		t.Fatalf("host_file_read failed: %s", mcpResultText(t, res))
	}

	totalPA, itemsPA := PlatformAudit.ListWithFilter(store.AuditPlatformFilter{SessionID: "sess-t0-audit", Page: 1, PageSize: 20})
	if totalPA != 4 {
		t.Fatalf("expected 4 PlatformAudit entries (2 Tier0 host_exec + probe_host + host_file_read), got %d: %+v", totalPA, itemsPA)
	}
	seenTools := map[string]int{}
	for _, e := range itemsPA {
		if !e.ViaAgent || e.ActorType != AuditActorTypeHumanViaAI || e.SessionID != "sess-t0-audit" || e.TurnID == "" || e.ToolUseID == "" {
			t.Fatalf("incomplete PlatformAudit attribution: %+v", e)
		}
		seenTools[e.ToolName]++
	}
	if seenTools["mcp__kubea__host_exec"] != 2 || seenTools["mcp__kubea__probe_host"] != 1 || seenTools["mcp__kubea__host_file_read"] != 1 {
		t.Fatalf("unexpected PlatformAudit tool counts: %+v", seenTools)
	}
}
