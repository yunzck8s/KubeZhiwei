package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func makeFakeHelmReleaseSecret(t *testing.T, ns, name string, rev int, status, chartVer string) corev1.Secret {
	t.Helper()
	payload := encodeReleasePayload(t, map[string]any{
		"name": name, "namespace": ns, "version": rev,
		"info": map[string]any{"status": status, "description": "test release", "last_deployed": "2026-12-25T10:00:00Z"},
		"chart": map[string]any{
			"metadata": map[string]any{"name": "demo", "version": chartVer, "appVersion": "1.0.0"},
			"values":   map[string]any{},
		},
		"config":   map[string]any{},
		"manifest": fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: demo\ndata:\n  version: %q\n", chartVer),
	})
	return corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "sh.helm.release.v1." + name + ".v" + strconv.Itoa(rev), Namespace: ns,
			Labels: map[string]string{"owner": "helm", "name": name, "status": status, "version": strconv.Itoa(rev)},
		},
		Type: "helm.sh/release.v1",
		Data: map[string][]byte{"release": []byte(payload)},
	}
}

// Exercise the Helm SDK against a Kubernetes API that serves two release revisions
// and the live ConfigMap. A status-only Secret update cannot pass this test.
type rollbackTestAPI struct {
	secrets              []corev1.Secret
	writes               atomic.Int32
	restored, deployedV3 atomic.Bool
}

func newRollbackTestAPI(t *testing.T) *rollbackTestAPI {
	return &rollbackTestAPI{secrets: []corev1.Secret{
		makeFakeHelmReleaseSecret(t, "app-a", "demo-rel", 1, "superseded", "1.0.0"),
		makeFakeHelmReleaseSecret(t, "app-a", "demo-rel", 2, "deployed", "1.1.0"),
	}}
}

func (a *rollbackTestAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		a.writes.Add(1)
	}
	const prefix = "/api/v1/namespaces/app-a/"
	enc := json.NewEncoder(w)
	switch r.Method + " " + r.URL.Path {
	case "GET /version":
		_, _ = w.Write([]byte(`{"major":"1","minor":"31","gitVersion":"v1.31.0"}`))
	case "GET /api":
		_ = enc.Encode(metav1.APIVersions{Versions: []string{"v1"}})
	case "GET /apis":
		_ = enc.Encode(metav1.APIGroupList{})
	case "GET /api/v1":
		_ = enc.Encode(metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "configmaps", Namespaced: true, Kind: "ConfigMap"}}})
	case "GET " + prefix + "secrets":
		items := a.secrets
		if strings.Contains(r.URL.Query().Get("labelSelector"), "status=deployed") {
			items = items[1:2]
		}
		_ = enc.Encode(corev1.SecretList{Items: items})
	case "GET " + prefix + "secrets/" + a.secrets[0].Name:
		_ = enc.Encode(a.secrets[0])
	case "GET " + prefix + "configmaps/demo", "PATCH " + prefix + "configmaps/demo":
		obj := corev1.ConfigMap{TypeMeta: metav1.TypeMeta{Kind: "ConfigMap", APIVersion: "v1"}, ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "app-a"}, Data: map[string]string{"version": "1.1.0"}}
		if r.Method == http.MethodPatch {
			_ = json.NewDecoder(r.Body).Decode(&obj)
			a.restored.Store(obj.Data["version"] == "1.0.0")
		}
		_ = enc.Encode(obj)
	case "POST " + prefix + "secrets", "PUT " + prefix + "secrets/" + a.secrets[1].Name, "PUT " + prefix + "secrets/sh.helm.release.v1.demo-rel.v3":
		var obj corev1.Secret
		_ = json.NewDecoder(r.Body).Decode(&obj)
		if obj.Labels["version"] == "3" && obj.Labels["status"] == "deployed" {
			a.deployedV3.Store(true)
			a.secrets = append(a.secrets, obj)
		}
		_ = enc.Encode(obj)
	case "PATCH " + prefix + "secrets/sh.helm.release.v1.demo-rel.v3":
		_ = enc.Encode(a.secrets[len(a.secrets)-1])
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func testRollbackInitFailures(t *testing.T, svc *AgentService, ctx context.Context, in agentK8sHelmRollbackInput, api *rollbackTestAPI) {
	original := helmRollbackClientsFactory
	defer func() { helmRollbackClientsFactory = original }()
	dyn, mapper, err := original(in.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		dyn    dynamic.Interface
		mapper meta.RESTMapper
		err    error
	}{
		{"initialization failed without clients", nil, nil, errors.New("simulated initialization failure")},
		{"initialization error", dyn, mapper, errors.New("simulated initialization failure")},
		{"missing dynamic client", nil, mapper, nil},
		{"missing mapper", dyn, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helmRollbackClientsFactory = func(string) (dynamic.Interface, meta.RESTMapper, error) { return tc.dyn, tc.mapper, tc.err }
			res, _, _ := svc.toolK8sHelmRollback(ctx, nil, in)
			if !res.IsError || api.writes.Load() != 0 {
				t.Fatalf("rollback must fail without writes: result=%s writes=%d", mcpResultText(t, res), api.writes.Load())
			}
		})
	}
}

func TestHelmRollbackStopsSDKRequestsOnCallerCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api := newRollbackTestAPI(t)
	requestCanceled := make(chan struct{})
	var first atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/secrets") && first.CompareAndSwap(false, true) {
			// Keep the response body pending after RoundTrip has returned.
			w.(http.Flusher).Flush()
			cancel()
			select {
			case <-r.Context().Done():
				close(requestCanceled)
				return
			case <-time.After(2 * time.Second):
				// Without propagation Helm finishes the read and starts writing.
			}
		}
		api.ServeHTTP(w, r)
	}))
	defer server.Close()
	conf := &rest.Config{Host: server.URL, Timeout: 5 * time.Second}
	dyn, err := dynamic.NewForConfig(conf)
	if err != nil {
		t.Fatal(err)
	}
	client := &clusterDynamicClient{Interface: dyn, restCfg: conf, cluster: "TST-1"}
	rollback := func(ctx context.Context) error {
		return Helm.RollbackRelease(ctx, fake.NewSimpleClientset(), client, meta.NewDefaultRESTMapper(nil), "TST-1", "app-a", "demo-rel", 1, "")
	}
	if err := rollback(ctx); !errors.Is(err, context.Canceled) || api.writes.Load() != 0 {
		t.Fatalf("canceled rollback err=%v writes=%d", err, api.writes.Load())
	}
	select {
	case <-requestCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Helm SDK HTTP request was not canceled")
	}
	if conf.WrapTransport != nil || conf.Timeout != 5*time.Second {
		t.Fatal("rollback mutated the shared REST configuration")
	}
	if err := rollback(t.Context()); err != nil || !api.restored.Load() || !api.deployedV3.Load() {
		t.Fatalf("a subsequent rollback with a fresh context should work: %v", err)
	}
}

func TestPhase4VeleroBackupDryRun(t *testing.T) {
	old := veleroDynClientFactory
	defer func() { veleroDynClientFactory = old }()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost || r.URL.Query().Get("dryRun") != "All" || !strings.HasSuffix(r.URL.Path, "/backups") {
			t.Errorf("unexpected backup request %s %s", r.Method, r.URL)
		}
		var req struct {
			Spec struct{ TTL string } `json:"spec"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Spec.TTL != "8760h0m0s" {
			t.Errorf("expected the same TTL cap as execution, ttl=%q err=%v", req.Spec.TTL, err)
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"kind":"Backup","apiVersion":"velero.io/v1"}`))
	}))
	defer server.Close()
	dyn, err := dynamic.NewForConfig(&rest.Config{Host: server.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	veleroDynClientFactory = func(string) (dynamic.Interface, error) { return dyn, nil }
	invalid, err := BuildK8sToolPreview(t.Context(), nil, K8sToolPreviewRequest{
		ToolName: "k8s_velero_backup", Cluster: "TST-1", ToolInput: map[string]any{"included_namespaces": []any{"app-a"}, "ttl_hours": -1},
	})
	if err != nil || !invalid.Blocked || invalid.DryRunOK || calls.Load() != 0 {
		t.Errorf("invalid TTL must be blocked before Dry-Run: %+v err=%v", invalid, err)
	}
	for _, tc := range []struct {
		name    string
		dyn     dynamic.Interface
		err     error
		success bool
		calls   int32
	}{
		{"initialization error", dyn, errors.New("init failed"), false, 0},
		{"missing client", nil, nil, false, 0},
		{"server denied", dyn, nil, false, 1},
		{"server accepted", dyn, nil, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			veleroDynClientFactory = func(string) (dynamic.Interface, error) { return tc.dyn, tc.err }
			got, err := BuildK8sToolPreview(t.Context(), nil, K8sToolPreviewRequest{
				ToolName: "k8s_velero_backup", Cluster: "TST-1", ToolInput: map[string]any{"included_namespaces": []any{"app-a"}, "ttl_hours": 9000},
			})
			if err != nil || got.Blocked || got.DryRunOK != tc.success || (got.DryRunError == "") != tc.success || calls.Load() != tc.calls {
				t.Fatalf("preview=%+v err=%v calls=%d", got, err, calls.Load())
			}
		})
	}
}
