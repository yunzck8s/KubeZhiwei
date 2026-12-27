package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func init() {
	gin.SetMode(gin.TestMode)
}

func makeCtrlPrincipal(id, username string, superAdmin bool, grants map[string]*store.ClusterGrant) *store.Principal {
	p := &store.Principal{
		User: store.UserSummary{
			ID:           id,
			Username:     username,
			IsSuperAdmin: superAdmin,
		},
		IsSuperAdmin:  superAdmin,
		ClusterGrants: grants,
	}
	for _, cg := range p.ClusterGrants {
		cg.Normalize()
	}
	return p
}

func performRBACRequest(p *store.Principal, readonly bool, method, target, body string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if p != nil {
			middle.SetPrincipal(c, p)
		}
		if readonly {
			c.Set("kubea.readonly", true)
		}
		c.Next()
	})
	path := target
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		path = path[:idx]
	}
	r.Handle(method, path, handler)
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestRBACDomainGetClustersAndNamespaces(t *testing.T) {
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"NamespaceList","items":[
				{"metadata":{"name":"alpha"}},
				{"metadata":{"name":"beta"}},
				{"metadata":{"name":"gamma"}},
				{"metadata":{"name":"kube-system"}},
				{"metadata":{"name":"default"}}
			]}`))
		case "/api/v1/namespaces/restricted-new":
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"ok"}}`))
		}
	}))
	defer k8sSrv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatalf("NewForConfig failed: %v", err)
	}
	origClients := service.K8s.ClientMap
	origConfs := service.K8s.KubeConfMap
	defer func() {
		service.K8s.ClientMap = origClients
		service.K8s.KubeConfMap = origConfs
		service.K8s.SetDefaultClusterForTest("")
	}()
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": cs, "PROD": cs, "STAGE": cs}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "a", "PROD": "b", "STAGE": "c"}
	service.K8s.SetDefaultClusterForTest("TST-1")

	restricted := makeCtrlPrincipal("u1", "alice", false, map[string]*store.ClusterGrant{
		"": {
			NamespacePermissions: map[string][]string{
				"alpha": {"pod.read"},
				"beta":  {"pod.read"},
				"gamma": {"workload.read"},
			},
		},
		"PROD": {ClusterPermissions: []string{"cluster.read"}},
	})

	// 1. GET /api/k8s/clusters
	wCl := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/clusters", "", Cluster.GetClusters)
	if wCl.Code != http.StatusOK {
		t.Fatalf("GetClusters status = %d body=%s", wCl.Code, wCl.Body.String())
	}
	var clResp struct {
		Data []string `json:"data"`
	}
	_ = json.Unmarshal(wCl.Body.Bytes(), &clResp)
	if strings.Join(clResp.Data, ",") != "PROD,TST-1" {
		t.Fatalf("GetClusters data = %v, want [PROD TST-1]", clResp.Data)
	}

	// 2. GET /api/k8s/namespaces preserves filtered total & page
	wNS := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/namespaces?cluster=TST-1&page=2&limit=2", "", Namespace.GetNamespaces)
	if wNS.Code != http.StatusOK {
		t.Fatalf("GetNamespaces status = %d body=%s", wNS.Code, wNS.Body.String())
	}
	var nsResp struct {
		Data struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			} `json:"items"`
			Total int `json:"total"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wNS.Body.Bytes(), &nsResp)
	if nsResp.Data.Total != 3 || len(nsResp.Data.Items) != 1 || nsResp.Data.Items[0].Metadata.Name != "gamma" {
		t.Fatalf("GetNamespaces pagination = %+v", nsResp.Data)
	}

	// Zero grants in STAGE -> 403
	wZero := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/namespaces?cluster=STAGE", "", Namespace.GetNamespaces)
	if wZero.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for ungranted cluster STAGE, got %d", wZero.Code)
	}

	// 6. Create/Delete namespace requires cluster.namespace.write
	wNsCreateDeny := performRBACRequest(restricted, false, http.MethodPost, "/api/k8s/namespace/create", `{"cluster":"TST-1","name":"demo-ns"}`, Namespace.CreateNamespace)
	if wNsCreateDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on CreateNamespace without cluster.namespace.write, got %d", wNsCreateDeny.Code)
	}
	wNsDelDeny := performRBACRequest(restricted, false, http.MethodDelete, "/api/k8s/namespace/del", `{"cluster":"TST-1","name":"demo-ns"}`, Namespace.DeleteNamespace)
	if wNsDelDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on DeleteNamespace without cluster.namespace.write, got %d", wNsDelDeny.Code)
	}
}

func TestRBACDomainNamespacedWorkloadsAndParamQuirks(t *testing.T) {
	var apiserverHits atomic.Int32
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiserverHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/apis/apps/v1/deployments":
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DeploymentList","items":[
				{"metadata":{"name":"d1","namespace":"ns-a","creationTimestamp":"2026-01-01T00:00:03Z"}},
				{"metadata":{"name":"d2","namespace":"ns-b","creationTimestamp":"2026-01-01T00:00:02Z"}},
				{"metadata":{"name":"d3","namespace":"ns-secret","creationTimestamp":"2026-01-01T00:00:01Z"}}
			]}`))
		case r.URL.Path == "/api/v1/namespaces/ns-a/secrets/app-sec":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"app-sec","namespace":"ns-a"},"data":{"k":"dmFs"}}`))
		case r.URL.Path == "/apis/apps/v1/namespaces/ns-a/deployments/web":
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"ns-a"},"spec":{"template":{"spec":{"containers":[{"name":"web","image":"nginx:1.24"}]}}}}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[]}`))
		}
	}))
	defer k8sSrv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatalf("NewForConfig error: %v", err)
	}
	origClients := service.K8s.ClientMap
	origConfs := service.K8s.KubeConfMap
	defer func() {
		service.K8s.ClientMap = origClients
		service.K8s.KubeConfMap = origConfs
		service.K8s.SetDefaultClusterForTest("")
	}()
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": cs}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "a"}
	service.K8s.SetDefaultClusterForTest("TST-1")

	user := makeCtrlPrincipal("u1", "dev", false, map[string]*store.ClusterGrant{
		"TST-1": {
			NamespacePermissions: map[string][]string{
				"ns-a": {"workload.read", "workload.write", "secret.read"},
				"ns-b": {"workload.read"},
			},
		},
	})

	// List deployments across multiple allowed namespaces filters ns-secret and calculates Total=2
	wDep := performRBACRequest(user, false, http.MethodGet, "/api/k8s/deployments?cluster=TST-1&limit=10&page=1", "", Deployment.GetDeployments)
	if wDep.Code != http.StatusOK {
		t.Fatalf("GetDeployments status=%d body=%s", wDep.Code, wDep.Body.String())
	}
	var depResp struct {
		Data struct {
			Total int `json:"total"`
			Items []struct {
				Metadata struct {
					Namespace string `json:"namespace"`
				} `json:"metadata"`
			} `json:"items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wDep.Body.Bytes(), &depResp)
	if depResp.Data.Total != 2 || len(depResp.Data.Items) != 2 {
		t.Fatalf("expected Total=2 filtered deployments, got %+v", depResp.Data)
	}

	// Query unauthorized namespace -> 403
	wDepDeny := performRBACRequest(user, false, http.MethodGet, "/api/k8s/deployments?cluster=TST-1&namespace=ns-secret", "", Deployment.GetDeployments)
	if wDepDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for forbidden namespace query, got %d", wDepDeny.Code)
	}

	// Secret value requires secret.value.read even if user holds secret.read
	wSecDeny := performRBACRequest(user, false, http.MethodGet, "/api/k8s/secret/value?cluster=TST-1&namespace=ns-a&secret_name=app-sec", "", Secret.GetSecretValue)
	if wSecDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on secret/value without secret.value.read, got %d", wSecDeny.Code)
	}

	// Req 7 quirks: UpdateDeploymentHostAlias (capital Cluster field)
	wAliasDeny := performRBACRequest(user, false, http.MethodPost, "/api/k8s/deployment/hostalias", `{"Cluster":"TST-1","namespace":"ns-b","deployment_name":"web","HostAliasMap":[]}`, Deployment.UpdateDeploymentHostAlias)
	if wAliasDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for UpdateDeploymentHostAlias on read-only ns-b, got %d", wAliasDeny.Code)
	}

	// Req 7 quirks: UpdateDeployImage sent via query parameters without JSON body
	wImgDeny := performRBACRequest(user, false, http.MethodPost, "/api/k8s/deployment/updateimage?cluster=TST-1&namespace=ns-b&deploymentName=web&imageTag=nginx:1.25", "", Deployment.UpdateDeployImage)
	if wImgDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for UpdateDeployImage query params on ns-b, got %d", wImgDeny.Code)
	}
	wImgAllow := performRBACRequest(user, false, http.MethodPost, "/api/k8s/deployment/updateimage?cluster=TST-1&namespace=ns-a&deploymentName=web&imageTag=nginx:1.25", "", Deployment.UpdateDeployImage)
	if wImgAllow.Code != http.StatusOK {
		t.Fatalf("expected 200 for UpdateDeployImage query params on authorized ns-a, got %d body=%s", wImgAllow.Code, wImgAllow.Body.String())
	}

	// Req 7 quirks: OOMDump.TriggerDump checks Q:cluster before B:cluster
	wOOMDeny := performRBACRequest(user, false, http.MethodPost, "/api/k8s/dump/trigger?cluster=OTHER", `{"cluster":"TST-1","namespace":"ns-a","pod_name":"p1","container":"c1"}`, OOMDump.TriggerDump)
	if wOOMDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Q:cluster=OTHER overrides B:cluster=TST-1, got %d", wOOMDeny.Code)
	}
}

func TestRBACDomainApplyCRDRedactionAndLogWS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.demo.io":
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.demo.io"},"spec":{"group":"demo.io","names":{"kind":"Widget","listKind":"WidgetList","plural":"widgets","singular":"widget"},"scope":"Namespaced","versions":[{"name":"v1","served":true,"storage":true}]}}`))
		case r.URL.Path == "/apis/demo.io/v1/namespaces/ns-a/widgets/w1":
			_, _ = w.Write([]byte(`{"apiVersion":"demo.io/v1","kind":"Widget","metadata":{"name":"w1","namespace":"ns-a","annotations":{"secret-token":"top-secret-value-123"}},"spec":{"password":"super-secret-password"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origRest := service.K8s.RestConfigMap
	defer func() {
		service.K8s.RestConfigMap = origRest
		service.K8s.SetDefaultClusterForTest("")
	}()
	service.K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: srv.URL}}
	service.K8s.SetDefaultClusterForTest("TST-1")

	restricted := makeCtrlPrincipal("u1", "dev", false, map[string]*store.ClusterGrant{
		"TST-1": {
			NamespacePermissions: map[string][]string{
				"ns-a": {"apply.yaml", "log.read"},
			},
		},
	})

	// Req 4: POST /api/k8s/apply rejects mixed batch 403
	wApply := performRBACRequest(restricted, false, http.MethodPost, "/api/k8s/apply", `{"cluster":"TST-1","namespace":"ns-a","yaml":"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ok\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: bad\n  namespace: ns-forbidden\n"}`, Apply.ApplyYaml)
	if wApply.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on multi-doc ApplyYaml, got %d body=%s", wApply.Code, wApply.Body.String())
	}

	// Req 5: GetCRItemDetail redacts sensitive fields without secret.value.read
	wCRD := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/crd/item?cluster=TST-1&crd=widgets.demo.io&namespace=ns-a&name=w1", "", CRD.GetCRItemDetail)
	if wCRD.Code != http.StatusOK {
		t.Fatalf("GetCRItemDetail status=%d body=%s", wCRD.Code, wCRD.Body.String())
	}
	if strings.Contains(wCRD.Body.String(), "super-secret-password") {
		t.Fatalf("expected CR detail without secret.value.read to redact password, got: %s", wCRD.Body.String())
	}

	withSecretVal := makeCtrlPrincipal("u2", "sec", false, map[string]*store.ClusterGrant{
		"TST-1": {
			NamespacePermissions: map[string][]string{
				"ns-a": {"cluster.crd.read", "secret.value.read"},
			},
		},
	})
	wCRDClear := performRBACRequest(withSecretVal, false, http.MethodGet, "/api/k8s/crd/item?cluster=TST-1&crd=widgets.demo.io&namespace=ns-a&name=w1", "", CRD.GetCRItemDetail)
	if wCRDClear.Code != http.StatusOK || !strings.Contains(wCRDClear.Body.String(), "super-secret-password") {
		t.Fatalf("expected CR detail with secret.value.read to preserve secret field, status=%d body=%s", wCRDClear.Code, wCRDClear.Body.String())
	}

	// Req 8: Log Explorer & /ws/logs/tail pre-upgrade rejection (HTTP 403 before WS upgrade)
	wLogDeny := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/logs/unified/query?cluster=TST-1&q=ns:ns-forbidden", "", LogExplorer.QueryUnified)
	if wLogDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on QueryUnified ns:ns-forbidden, got %d", wLogDeny.Code)
	}
	wWSDeny := performRBACRequest(restricted, false, http.MethodGet, "/ws/logs/tail?cluster=TST-1&q=source:mw", "", LogExplorer.TailWS)
	if wWSDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 BEFORE WS upgrade on TailWS source:mw, got %d", wWSDeny.Code)
	}
	wPodLogWSDeny := performRBACRequest(restricted, false, http.MethodGet, "/ws?cluster=TST-1&namespace=ns-a&pod=p1", "", LogWs.Stream)
	if wPodLogWSDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 BEFORE WS upgrade on pod log WS without pod.log.read, got %d", wPodLogWSDeny.Code)
	}
}

func TestRBACDomainAPMVeleroAndOOM(t *testing.T) {
	restricted := makeCtrlPrincipal("u1", "dev", false, map[string]*store.ClusterGrant{
		"TST-1": {
			NamespacePermissions: map[string][]string{
				"ns-a": {"workload.read", "velero.write", "oom.read"},
				"ns-b": {"velero.write"},
			},
		},
	})

	// Req 9: APM app_id=<cluster>:<ns>:<kind>:<name> enforcement
	for _, fn := range []gin.HandlerFunc{
		Coroot.ApplicationDetail,
		Coroot.ApplicationProfiling,
		Coroot.ApplicationTracing,
		Coroot.ApplicationTraceDetail,
	} {
		wDeny := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/apm/application?cluster=TST-1&app_id=TST-1:ns-forbidden:Deployment:api&trace_id=1234", "", fn)
		if wDeny.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on APM endpoint for forbidden app_id namespace, got %d body=%s", wDeny.Code, wDeny.Body.String())
		}
	}
	wMapEmptyDeny := performRBACRequest(makeCtrlPrincipal("u0", "none", false, nil), false, http.MethodGet, "/api/k8s/apm/map?cluster=TST-1", "", Coroot.ServiceMap)
	if wMapEmptyDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on APM ServiceMap without grants, got %d", wMapEmptyDeny.Code)
	}

	// Req 10: Velero create checks cluster velero.write OR all included_namespaces + namespace_mapping values
	wVelDenyWildcard := performRBACRequest(restricted, false, http.MethodPost, "/api/k8s/velero/backups", `{"cluster":"TST-1","included_namespaces":[]}`, Velero.CreateBackup)
	if wVelDenyWildcard.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on Velero CreateBackup with empty included_namespaces for restricted user, got %d", wVelDenyWildcard.Code)
	}
	wVelDenySched := performRBACRequest(restricted, false, http.MethodPost, "/api/k8s/velero/schedules", `{"cluster":"TST-1","name":"s1","schedule":"0 * * * *","included_namespaces":["ns-a","ns-forbidden"]}`, Velero.CreateSchedule)
	if wVelDenySched.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on Velero CreateSchedule containing forbidden ns, got %d", wVelDenySched.Code)
	}
	wVelDenyRestore := performRBACRequest(restricted, false, http.MethodPost, "/api/k8s/velero/restores", `{"cluster":"TST-1","backup_name":"b1","included_namespaces":["ns-a"],"namespace_mapping":{"ns-a":"ns-forbidden"}}`, Velero.CreateRestore)
	if wVelDenyRestore.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on Velero CreateRestore mapping to forbidden ns, got %d", wVelDenyRestore.Code)
	}
	// Restore with all target namespaces authorized passes RBAC (gets 400 from missing K8s dyn client, proving RBAC passed)
	wVelAllowRestore := performRBACRequest(restricted, false, http.MethodPost, "/api/k8s/velero/restores", `{"cluster":"TST-1","backup_name":"b1","included_namespaces":["ns-a"],"namespace_mapping":{"ns-a":"ns-b"}}`, Velero.CreateRestore)
	if wVelAllowRestore.Code == http.StatusForbidden {
		t.Fatalf("expected Velero CreateRestore with authorized ns-a & ns-b to pass RBAC, got 403")
	}

	// Req 11: OOM Dump strips DownloadURL unless oom.download held & !IsReadonly
	origOOM := service.OOMDump
	defer func() { service.OOMDump = origOOM }()
	service.InitOOMDumpService()
	_ = service.OOMDump.HandleDumpCallback(context.Background(), &model.DumpCallbackRequest{
		Namespace:   "ns-a",
		PodName:     "pod-1",
		ServiceName: "svc",
		ObjectName:  "ns-a/svc/pod-1/dump.hprof",
		FileName:    "dump.hprof",
		Timestamp:   1700000000,
	})
	if recs := service.OOMDump.ListRecords("ns-a", ""); len(recs) == 1 {
		recs[0].Cluster = "TST-1"
		recs[0].DownloadURL = "https://minio.local/secret-presigned"
	}

	wDumpList := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/dump/records?cluster=TST-1", "", OOMDump.ListDumpRecords)
	if wDumpList.Code != http.StatusOK {
		t.Fatalf("ListDumpRecords status=%d body=%s", wDumpList.Code, wDumpList.Body.String())
	}
	if strings.Contains(wDumpList.Body.String(), "secret-presigned") {
		t.Fatalf("expected DownloadURL to be stripped without oom.download, got: %s", wDumpList.Body.String())
	}
	wDumpURLDeny := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/dump/url?cluster=TST-1&object_name=ns-a/svc/pod-1/dump.hprof", "", OOMDump.GetPresignedURL)
	if wDumpURLDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on GetPresignedURL without oom.download, got %d", wDumpURLDeny.Code)
	}
	downloader := makeCtrlPrincipal("u2", "dl", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"ns-a": {"oom.read", "oom.download"}}},
	})
	wDumpWithURL := performRBACRequest(downloader, false, http.MethodGet, "/api/k8s/dump/records?cluster=TST-1", "", OOMDump.ListDumpRecords)
	if wDumpWithURL.Code != http.StatusOK || !strings.Contains(wDumpWithURL.Body.String(), "secret-presigned") {
		t.Fatalf("expected DownloadURL present for user with oom.download, got status=%d body=%s", wDumpWithURL.Code, wDumpWithURL.Body.String())
	}

	rec := service.OOMDump.ListRecords("ns-a", "")[0]
	rec.Status = model.DumpStatusFailed
	rec.ErrorMessage = "执行jmap失败: command terminated with exit code 137, stderr: secret-command"
	list := performRBACRequest(downloader, false, http.MethodGet, "/api/k8s/dump/records?cluster=TST-1", "", OOMDump.ListDumpRecords)
	status := performRBACRequest(restricted, false, http.MethodGet, "/api/k8s/dump/status?cluster=TST-1&dump_id="+rec.ID, "", OOMDump.GetDumpStatus)
	for _, body := range []string{list.Body.String(), status.Body.String()} {
		if strings.Contains(body, "secret-") || !strings.Contains(body, `"failure_code":"killed_137"`) || !strings.Contains(body, `"failure_stage":"jmap"`) {
			t.Fatalf("unexpected failure response: %s", body)
		}
	}
}

func TestRBACDomainAgentChatOverviewAndAllVM(t *testing.T) {
	// Req 12: Agent chat & session ownership
	origAgent := service.Agent
	origTurns := service.Turns
	defer func() {
		service.Agent = origAgent
		service.Turns = origTurns
	}()
	dir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.log"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar.json"),
		SkillsStateFile:     filepath.Join(dir, "skills.json"),
		SkillsDir:           dir,
	})
	sessStore := service.Agent.Sessions
	if sessStore == nil {
		t.Fatalf("expected non-nil Agent.Sessions")
	}

	noChat := makeCtrlPrincipal("u0", "nochat", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"ns-a": {"pod.read"}}},
	})
	if w := performRBACRequest(noChat, false, http.MethodGet, "/api/agent/sessions", "", Agent.ListSessions); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without agent.chat, got %d", w.Code)
	}
	nsChat := makeCtrlPrincipal("u-nschat", "nschat", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"ns-a": {"agent.chat"}}},
	})
	if w := performRBACRequest(nsChat, false, http.MethodGet, "/api/agent/sessions", "", Agent.ListSessions); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for namespace-scoped agent.chat, got %d body=%s", w.Code, w.Body.String())
	}
	if w := performRBACRequest(nsChat, false, http.MethodGet, "/api/agent/sessions?cluster=PROD", "", Agent.ListSessions); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for namespace-scoped agent.chat on unauthorized cluster PROD, got %d", w.Code)
	}
	platChat := makeCtrlPrincipal("u-platchat", "platchat", false, map[string]*store.ClusterGrant{})
	platChat.PlatformPermissions = []string{"agent.chat"}
	platChat.Normalize()
	if w := performRBACRequest(platChat, false, http.MethodGet, "/api/agent/sessions", "", Agent.ListSessions); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for platform-scoped agent.chat, got %d body=%s", w.Code, w.Body.String())
	}

	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	bob := makeCtrlPrincipal("u-bob", "bob", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})

	sessAlice := sessStore.Create("alice-only", "", "", "", "", "")
	sessStore.SetOwnerUserIDIfEmpty(sessAlice.ID, "u-alice")

	// Bob tries to read/delete/rename Alice's session -> 403 (check fails before agent sidecar availability)
	wBobGet := performRBACRequest(bob, false, http.MethodDelete, "/api/agent/sessions?id="+sessAlice.ID, "", Agent.DeleteSession)
	if wBobGet.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Bob deletes Alice session, got %d body=%s", wBobGet.Code, wBobGet.Body.String())
	}
	wBobFile := performRBACRequest(bob, false, http.MethodGet, "/api/agent/files/list?session="+sessAlice.ID, "", Agent.ListFiles)
	if wBobFile.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Bob lists Alice workspace files, got %d", wBobFile.Code)
	}
	// Alice passes ownership check (returns 503 because Test AgentRuntime doesn't have Enabled()=true sidecar URL, NOT 403)
	wAliceDel := performRBACRequest(alice, false, http.MethodDelete, "/api/agent/sessions?id="+sessAlice.ID, "", Agent.DeleteSession)
	if wAliceDel.Code == http.StatusForbidden {
		t.Fatalf("expected owner Alice NOT to get 403, got %d", wAliceDel.Code)
	}

	// Req 13: Overview Summary & all VM endpoints enforce RBAC
	wOvDeny := performRBACRequest(noChat, false, http.MethodGet, "/api/k8s/overview/summary?cluster=PROD", "", OverviewSummary.GetOverviewSummary)
	if wOvDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for OverviewSummary on ungranted cluster PROD, got %d", wOvDeny.Code)
	}

	vmNoPerm := makeCtrlPrincipal("u-novm", "novm", false, map[string]*store.ClusterGrant{
		"PROD": {NamespacePermissions: map[string][]string{"app-a": {"workload.read"}}},
	})
	vmHandlers := []struct {
		name    string
		target  string
		handler gin.HandlerFunc
	}{
		{"GetMemoryUsage", "/api/k8s/vm/memory?cluster=PROD", Vm.GetMemoryUsage},
		{"GetCPUUsage", "/api/k8s/vm/cpu?cluster=PROD", Vm.GetCPUUsage},
		{"GetDiskUsage", "/api/k8s/vm/getdisk?cluster=PROD", Vm.GetDiskUsage},
		{"GetNodeRange", "/api/k8s/vm/node_range?cluster=PROD", Vm.GetNodeRange},
		{"GetNodeUsage", "/api/k8s/vm/node_usage?cluster=PROD", Vm.GetNodeUsage},
	}
	for _, tc := range vmHandlers {
		w := performRBACRequest(vmNoPerm, false, http.MethodGet, tc.target, "", tc.handler)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s expected 403 without monitor.observability.read, got %d", tc.name, w.Code)
		}
	}
	// GetWorkloadRange is namespace-scoped: it allows workload.read on (PROD, app-a), denies (PROD, app-b)
	wWlDeny := performRBACRequest(vmNoPerm, false, http.MethodGet, "/api/k8s/vm/workload_range?cluster=PROD&namespace=app-b&kind=Deployment&name=web", "", Vm.GetWorkloadRange)
	if wWlDeny.Code != http.StatusForbidden {
		t.Fatalf("GetWorkloadRange expected 403 on unauthorized namespace app-b, got %d", wWlDeny.Code)
	}
}

func TestReviewRemediations_ControllerRBAC(t *testing.T) {
	origClients, origConfs := service.K8s.ClientMap, service.K8s.KubeConfMap
	defer func() {
		service.K8s.ClientMap = origClients
		service.K8s.KubeConfMap = origConfs
	}()
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": {}}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "dummy"}

	// 1. Agent UploadFile query vs form session mismatch & cross-user IDOR
	origAgent := service.Agent
	origTurns := service.Turns
	defer func() {
		if service.Turns != nil && service.Turns != origTurns {
			service.Turns.Close()
		}
		service.Agent = origAgent
		service.Turns = origTurns
	}()
	dir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.log"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar.json"),
		SkillsStateFile:     filepath.Join(dir, "skills.json"),
		SkillsDir:           dir,
	})
	sessStore := service.Agent.Sessions
	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	sessAlice := sessStore.CreateWithOwner("u-alice", "Alice", "", "", "", "", "")
	sessBob := sessStore.CreateWithOwner("u-bob", "Bob", "", "", "", "", "")

	doUploadReq := func(p *store.Principal, target, formSession string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("session", formSession)
		fw, _ := mw.CreateFormFile("file", "note.txt")
		_, _ = fw.Write([]byte("hi"))
		_ = mw.Close()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		req := httptest.NewRequest(http.MethodPost, target, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		c.Request = req
		if p != nil {
			middle.SetPrincipal(c, p)
		}
		Agent.UploadFile(c)
		return w
	}
	if w := doUploadReq(alice, "/api/agent/files/upload?session="+sessAlice.ID, sessBob.ID); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on query/form session mismatch, got %d (%s)", w.Code, w.Body.String())
	}
	if w := doUploadReq(alice, "/api/agent/files/upload", sessBob.ID); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Alice uploads into Bob's session, got %d (%s)", w.Code, w.Body.String())
	}

	// 2. OOM DumpCallback enforces namespace + object_name prefix matching
	oomOp := makeCtrlPrincipal("u-oom", "oom", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"ns-a": {"oom.manage"}}},
	})
	if w := performRBACRequest(oomOp, false, http.MethodPost, "/api/k8s/dump/callback?cluster=TST-1", `{"namespace":"","object_name":"file-only.hprof"}`, OOMDump.DumpCallback); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on DumpCallback without namespace, got %d", w.Code)
	}
	if w := performRBACRequest(oomOp, false, http.MethodPost, "/api/k8s/dump/callback?cluster=TST-1", `{"namespace":"ns-a","object_name":"ns-b/svc/pod/dump.hprof"}`, OOMDump.DumpCallback); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on DumpCallback namespace vs object_name mismatch, got %d", w.Code)
	}
	if w := performRBACRequest(oomOp, false, http.MethodPost, "/api/k8s/dump/callback?cluster=TST-1", `{"namespace":"ns-b","object_name":"ns-b/svc/pod/dump.hprof"}`, OOMDump.DumpCallback); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on DumpCallback for unauthorized ns-b, got %d", w.Code)
	}

	// 3. Velero authorizeVeleroBackupRead fails closed on missing/unauthorized backup without double-write
	scheme := runtime.NewScheme()
	dyn := fake.NewSimpleDynamicClient(scheme,
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "velero.io/v1", "kind": "Backup",
			"metadata": map[string]any{"name": "bk-allowed", "namespace": config.VeleroNamespace},
			"spec":     map[string]any{"includedNamespaces": []any{"ns-a"}},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "velero.io/v1", "kind": "Backup",
			"metadata": map[string]any{"name": "bk-secret", "namespace": config.VeleroNamespace},
			"spec":     map[string]any{"includedNamespaces": []any{"ns-b"}},
		}},
	)
	velReader := makeCtrlPrincipal("u-vel", "vel", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"ns-a": {"velero.read"}}},
	})
	checkVelBackup := func(backupName string) (bool, int) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/velero/backup/log?cluster=TST-1&name="+backupName, nil)
		middle.SetPrincipal(c, velReader)
		ok := authorizeVeleroBackupRead(c, dyn, "TST-1", backupName, "denied", true)
		return ok, w.Code
	}
	if ok, code := checkVelBackup("bk-missing"); ok || code != http.StatusForbidden {
		t.Fatalf("expected missing backup in restricted mode to fail closed 403, got ok=%v code=%d", ok, code)
	}
	if ok, code := checkVelBackup("bk-secret"); ok || code != http.StatusForbidden {
		t.Fatalf("expected unauthorized backup ns-b to fail 403, got ok=%v code=%d", ok, code)
	}
	if ok, _ := checkVelBackup("bk-allowed"); !ok {
		t.Fatal("expected authorized backup ns-a to pass")
	}

	// 4. APM ApplicationTraceDetail blocks missing namespace & FilterTraceDetailByNamespaces strips foreign spans
	apmUser := makeCtrlPrincipal("u-apm", "apm", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"ns-a": {"workload.read"}}},
	})
	if w := performRBACRequest(apmUser, false, http.MethodGet, "/api/k8s/apm/application/tracing/detail?cluster=TST-1&app_id=no-ns&trace_id=abc", "", Coroot.ApplicationTraceDetail); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on ApplicationTraceDetail without namespace app_id, got %d", w.Code)
	}
	allowA := map[string]struct{}{"ns-a": {}}
	foreignOnly := &service.CorootTraceDetailResponse{
		TraceID: "t-foreign",
		Spans: []service.CorootTraceSpan{
			{ID: "s1", Service: "svc-b", K8sNamespace: "ns-b", Attributes: map[string]string{"secret": "b"}},
		},
	}
	if _, ok := service.FilterTraceDetailByNamespaces(foreignOnly, allowA); ok {
		t.Fatal("expected FilterTraceDetailByNamespaces to reject trace belonging only to ns-b")
	}
	mixedTrace := &service.CorootTraceDetailResponse{
		TraceID: "t-mixed",
		Spans: []service.CorootTraceSpan{
			{ID: "s1", Service: "svc-b", K8sNamespace: "ns-b", Error: true, Attributes: map[string]string{"db.statement": "secret-b"}},
			{ID: "s2", ParentID: "s1", Service: "svc-a", K8sNamespace: "ns-a", Attributes: map[string]string{"http.method": "GET"}},
		},
	}
	filtered, ok := service.FilterTraceDetailByNamespaces(mixedTrace, allowA)
	if !ok || filtered == nil {
		t.Fatal("expected FilterTraceDetailByNamespaces to allow trace containing ns-a span")
	}
	if len(filtered.Spans) != 1 || filtered.Spans[0].ID != "s2" || filtered.Spans[0].ParentID != "" {
		t.Fatalf("expected only scrubbed ns-a root span, got %+v", filtered.Spans)
	}
	if len(filtered.Services) != 1 || filtered.Services[0].Name != "svc-a" || filtered.ErrorCount != 0 {
		t.Fatalf("expected foreign service and error count stripped, got services=%+v errCount=%d", filtered.Services, filtered.ErrorCount)
	}

	// 5. platform-admin (agent.settings.manage without agent.chat) can read providers & settings (200) but cannot access chat/sessions (403)
	platAdmin := makeCtrlPrincipal("u-plat-admin", "platform-admin", false, nil)
	platAdmin.PlatformPermissions = []string{"agent.settings.manage"}
	if w := performRBACRequest(platAdmin, false, http.MethodGet, "/api/agent/providers?cluster=TST-1", "", Agent.ListProviders); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for platform-admin GET /api/agent/providers?cluster=TST-1, got %d (%s)", w.Code, w.Body.String())
	}
	if w := performRBACRequest(platAdmin, false, http.MethodGet, "/api/agent/settings", "", Agent.GetSettings); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for platform-admin GET /api/agent/settings, got %d (%s)", w.Code, w.Body.String())
	}
	if w := performRBACRequest(platAdmin, false, http.MethodPost, "/api/agent/chat", `{"message":"hi"}`, Agent.Chat); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for platform-admin POST /api/agent/chat, got %d (%s)", w.Code, w.Body.String())
	}
	if w := performRBACRequest(platAdmin, false, http.MethodGet, "/api/agent/sessions", "", Agent.ListSessions); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for platform-admin GET /api/agent/sessions, got %d (%s)", w.Code, w.Body.String())
	}
}
