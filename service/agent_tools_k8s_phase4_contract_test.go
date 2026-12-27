package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestPhase4ResourceDetailsUseJSONArrays(t *testing.T) {
	sc := &storagev1.StorageClass{}
	np := &networkingv1.NetworkPolicy{}
	for key, detail := range map[string]map[string]any{"mount_options": summarizeStorageClass(sc, true), "ingress": summarizeNetworkPolicy(np, true), "egress": summarizeNetworkPolicy(np, true)} {
		raw, err := json.Marshal(detail[key])
		if err != nil || string(raw) != "[]" {
			t.Errorf("%s=%s, want [] (err=%v)", key, raw, err)
		}
	}
	sc.MountOptions = []string{"async"}
	np.Spec.Ingress = []networkingv1.NetworkPolicyIngressRule{{}}
	np.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
	policy := summarizeNetworkPolicy(np, true)
	if summarizeStorageClass(sc, true)["mount_options"].([]string)[0] != "async" || len(policy["ingress"].([]networkingv1.NetworkPolicyIngressRule)) != 1 || len(policy["egress"].([]networkingv1.NetworkPolicyEgressRule)) != 1 {
		t.Fatal("configured options or rules lost")
	}
}

func TestPhase4BuiltinAliasesHonorAPIGroup(t *testing.T) {
	for _, tc := range []struct{ aliases, kind, perm, version string }{
		{"service services svc", "Service", "service.write", "v1"},
		{"ingress ingresses ing", "Ingress", "service.write", "networking.k8s.io/v1"},
		{"configmap configmaps cm", "ConfigMap", "configmap.write", "v1"},
		{"job jobs", "Job", "workload.write", "batch/v1"},
		{"cronjob cronjobs cj", "CronJob", "workload.write", "batch/v1"},
		{"pvc persistentvolumeclaim persistentvolumeclaims", "PersistentVolumeClaim", "pvc.write", "v1"},
	} {
		for _, alias := range strings.Fields(tc.aliases) {
			for _, version := range []string{"", tc.version} {
				got, err := resolvePhase4DeleteSpec(alias, version)
				want := phase4DeleteTargetSpec{Kind: tc.kind, Perm: tc.perm, Namespaced: true, APIVersion: version}
				if err != nil || got != want {
					t.Errorf("%s %s: got %+v, want %+v, error %v", alias, version, got, want, err)
				}
			}
			if _, err := resolvePhase4DeleteSpec(alias, "apps/v1"); err == nil {
				t.Errorf("%s accepted mismatched group", alias)
			}
		}
	}
}

func TestPhase4HelmAttributionBindsCreatedVersionAndReportsFailure(t *testing.T) {
	oldK, oldPA, oldHA, oldTurns := K8s, PlatformAudit, GetHARuntime(), Turns
	t.Cleanup(func() {
		K8s, PlatformAudit, Turns = oldK, oldPA, oldTurns
		SetHARuntime(oldHA)
		handleRBACInvalidateTopic("rbac:all")
	})
	Turns = nil
	SetHARuntime(nil)
	for _, deny := range []bool{false, true} {
		name := "success"
		if deny {
			name = "patch error"
		}
		t.Run(name, func(t *testing.T) {
			api := newRollbackTestAPI(t)
			var stamped atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/secrets") && api.deployedV3.Load() {
					t.Error("queried latest after writing revision 3")
					w.WriteHeader(http.StatusConflict)
					return
				}
				if r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/secrets/") {
					var patch struct {
						Metadata struct{ Annotations map[string]string }
					}
					if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
						t.Error(err)
					}
					if !strings.HasSuffix(r.URL.Path, "/sh.helm.release.v1.demo-rel.v3") || patch.Metadata.Annotations["kubea.io/turn-id"] != "t-helm" {
						t.Error("wrong attribution target or missing turn")
					}
					stamped.Store(true)
					if deny {
						w.WriteHeader(http.StatusForbidden)
						return
					}
				}
				api.ServeHTTP(w, r)
			}))
			defer srv.Close()
			conf := &rest.Config{Host: srv.URL, Timeout: 5 * time.Second}
			cs, err := kubernetes.NewForConfig(conf)
			if err != nil {
				t.Fatal(err)
			}
			K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"TST-1": cs}, RestConfigMap: map[string]*rest.Config{"TST-1": conf}, KubeConfMap: map[string]string{"TST-1": "/fake/tst"}}
			K8s.SetDefaultClusterForTest("TST-1")
			PlatformAudit = NewPlatformAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
			svc := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 8192}, ActionLedger: NewAgentActionLedgerService(nil)}
			scope := &AgentExecutionScope{UserID: "ops", Actor: "ops", SessionID: "s-helm", TurnID: "t-helm", IsSuperAdmin: true, TargetCluster: "TST-1", AllowedClusters: []string{"TST-1"}, AllNamespaces: true, ScopeVersion: AgentScopeVersionV2, AuthMode: AgentAuthModeInteractive, PermissionMode: "auto", AllowedMCPTools: []string{"mcp__kubea__k8s_helm_rollback"}}
			ctx := WithMCPToolUseID(withAgentExecutionScope(t.Context(), scope), "tu-helm")
			result, _, _ := svc.toolK8sHelmRollback(ctx, nil, agentK8sHelmRollbackInput{Cluster: "TST-1", Namespace: "app-a", ReleaseName: "demo-rel", Revision: 1})
			if !api.deployedV3.Load() || !stamped.Load() || result.IsError != deny {
				t.Fatalf("unexpected rollback: %s", mcpResultText(t, result))
			}
			if deny && !strings.Contains(mcpResultText(t, result), "勿重复回滚") {
				t.Fatal("partial success not reported")
			}
			count, logs := PlatformAudit.ListWithFilter(store.AuditPlatformFilter{SessionID: "s-helm", Page: 1, PageSize: 10})
			if count != 1 || (logs[0].Status == 500) != deny {
				t.Fatalf("unexpected rollback audit: %+v", logs)
			}
		})
	}
}
