package controller

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func makeControllerStackBundleBytes(t *testing.T, withClusterRole bool) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	extraRes := ""
	if withClusterRole {
		extraRes = "\n---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: stack-escalate\n"
	}
	files := map[string]string{
		"stackpkg/bundle.yaml": `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: demo-ctrl-stack
  display_name: "Demo Controller Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: demo-ns
parameters:
  - name: api_token
    label: "API Token"
    type: secret
    default: ""
steps:
  - id: base-cfg
    type: kustomize
    path: kustomize/base
    namespace: "${release.namespace}"
  - id: extra-manifest
    type: manifest
    depends_on: ["base-cfg"]
    path: manifests
    namespace: "${release.namespace}"
`,
		"stackpkg/kustomize/base/kustomization.yaml": "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - cm.yaml\n",
		"stackpkg/kustomize/base/cm.yaml":            "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ctrl-stack-cm\ndata:\n  ok: \"true\"\n",
		"stackpkg/manifests/sec.yaml":                "apiVersion: v1\nkind: Secret\nmetadata:\n  name: ctrl-stack-sec\nstringData:\n  token: hardcoded-secret\n" + extraRes,
	}
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestMarketController_AsyncChunkUploadSessionAndStackEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	iamRepo := newCtrlMemIAMRepo()
	mktRepo := newCtrlMemMarketRepo()
	s3Svc := service.NewMarketS3ServiceWithClient(newCtrlMemS3Client(), config.DefaultMarketS3Bucket)
	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: iamRepo, Market: mktRepo})
	restoreSvc := service.SetMarketServiceForTest(service.NewMarketServiceWithDeps(mktRepo, s3Svc, nil, nil))
	if service.K8s.ClientMap == nil {
		service.K8s.ClientMap = map[string]*kubernetes.Clientset{}
	}
	prevDef, hadDef := service.K8s.ClientMap["default"]
	prevC2, hadC2 := service.K8s.ClientMap["c2"]
	service.K8s.ClientMap["default"] = nil
	service.K8s.ClientMap["c2"] = nil
	service.K8s.SetDefaultClusterForTest("default")
	t.Cleanup(func() {
		restoreSvc()
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
		if hadDef {
			service.K8s.ClientMap["default"] = prevDef
		} else {
			delete(service.K8s.ClientMap, "default")
		}
		if hadC2 {
			service.K8s.ClientMap["c2"] = prevC2
		} else {
			delete(service.K8s.ClientMap, "c2")
		}
		service.K8s.SetDefaultClusterForTest("")
	})

	if _, err := service.EnsureBootstrapAdmin(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.Use(middle.TokenAuth())
	r.Use(middle.PlatformAuditMiddleware())
	Router.InitApiRouter(r)

	wSA := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, config.AdminUser, config.AdminPwd))
	var tokResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wSA.Body.Bytes(), &tokResp)
	saTok := tokResp.Data.Token
	_ = doJSONReq(r, http.MethodPut, "/api/auth/password", saTok, fmt.Sprintf(`{"old_password":%q,"new_password":"SuperAdminPass1!"}`, config.AdminPwd))

	// 1. Chunked upload + GET /uploads/:uploadId + POST /complete?async=true (202 Accepted) + GET /packages/:bundleId
	stackBytes, stackSHA := makeControllerStackBundleBytes(t, true)
	wInit := doJSONReq(r, http.MethodPost, "/api/market/packages/uploads/init", saTok,
		fmt.Sprintf(`{"file_name":"demo-stack-1.0.0.tar.gz","file_size":%d,"part_size":%d,"sha256":%q}`, len(stackBytes), len(stackBytes)+1024, stackSHA))
	if wInit.Code != http.StatusOK {
		t.Fatalf("init chunk upload failed: %d %s", wInit.Code, wInit.Body.String())
	}
	var initOut struct {
		Data struct {
			UploadID string `json:"upload_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wInit.Body.Bytes(), &initOut)

	partReq := httptest.NewRequest(http.MethodPut, "/api/market/packages/uploads/"+initOut.Data.UploadID+"/parts/1", bytes.NewReader(stackBytes))
	partReq.Header.Set("Content-Type", "application/octet-stream")
	partReq.Header.Set("Authorization", "Bearer "+saTok)
	wPart := httptest.NewRecorder()
	r.ServeHTTP(wPart, partReq)
	if wPart.Code != http.StatusOK {
		t.Fatalf("upload part failed: %d %s", wPart.Code, wPart.Body.String())
	}

	wSess := doJSONReq(r, http.MethodGet, "/api/market/packages/uploads/"+initOut.Data.UploadID, saTok, "")
	if wSess.Code != http.StatusOK || !strings.Contains(wSess.Body.String(), `"uploaded_parts"`) {
		t.Fatalf("GET upload session failed: %d %s", wSess.Code, wSess.Body.String())
	}

	wComp := doJSONReq(r, http.MethodPost, "/api/market/packages/uploads/"+initOut.Data.UploadID+"/complete", saTok,
		fmt.Sprintf(`{"sha256":%q,"async":true}`, stackSHA))
	if wComp.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted on async complete, got %d %s", wComp.Code, wComp.Body.String())
	}
	var compOut struct {
		Data service.MarketUploadResult `json:"data"`
	}
	_ = json.Unmarshal(wComp.Body.Bytes(), &compOut)
	if compOut.Data.Status != "parsing" || compOut.Data.BundleID == "" {
		t.Fatalf("expected parsing status with bundle_id, got %+v", compOut.Data)
	}

	// Poll GET /api/market/packages/:bundleId until ready
	var readyBundle service.MarketUploadResult
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		wBnd := doJSONReq(r, http.MethodGet, "/api/market/packages/"+compOut.Data.BundleID, saTok, "")
		if wBnd.Code == http.StatusOK {
			var bOut struct {
				Data service.MarketUploadResult `json:"data"`
			}
			_ = json.Unmarshal(wBnd.Body.Bytes(), &bOut)
			if bOut.Data.Status == "ready" {
				readyBundle = bOut.Data
				break
			}
			if bOut.Data.Status == "failed" {
				t.Fatalf("async bundle parse failed: %+v", bOut.Data)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if readyBundle.Status != "ready" || readyBundle.AppID == "" {
		t.Fatalf("timed out waiting for async bundle ready: %+v", readyBundle)
	}

	// 2. PreviewStack (super-admin)
	secretVal := "CtrlSecretValue!123"
	wPrev := doJSONReq(r, http.MethodPost, "/api/market/stacks/preview", saTok,
		fmt.Sprintf(`{"cluster":"default","namespace":"demo-ns","instance_name":"demo-inst","app_id":%q,"params":{"api_token":%q}}`, readyBundle.AppID, secretVal))
	if wPrev.Code != http.StatusOK {
		t.Fatalf("PreviewStack failed: %d %s", wPrev.Code, wPrev.Body.String())
	}
	if strings.Contains(wPrev.Body.String(), "hardcoded-secret") || strings.Contains(wPrev.Body.String(), secretVal) {
		t.Fatalf("PreviewStack leaked Secret data: %s", wPrev.Body.String())
	}

	// 3. RBAC 校验：podUser 全部 403；nsUser 仅拥有 default/demo-ns helm.read/helm.write，
	//    访问 c2/secret-ns 实例或预览带 ClusterRole 的 Stack 必须返回 403
	wPodRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"pod_only_stk","name":"Pod Only","scope_level":"namespace","permissions":["pod.read"]}`)
	var podRoleRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wPodRole.Body.Bytes(), &podRoleRes)
	wPodU := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok, `{"username":"poduser2","display_name":"PodUser2","password":"PodUserPass1!","must_change_password":false}`)
	var podURes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wPodU.Body.Bytes(), &podURes)
	_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+podURes.Data.ID+"/bindings", saTok,
		fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"namespace","cluster":"default","namespaces":["demo-ns"]}]}`, podRoleRes.Data.ID))
	wPodLogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"poduser2","password":"PodUserPass1!"}`)
	_ = json.Unmarshal(wPodLogin.Body.Bytes(), &tokResp)
	podTok := tokResp.Data.Token

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/market/packages/uploads/" + initOut.Data.UploadID, ""},
		{http.MethodGet, "/api/market/stacks?cluster=default", ""},
		{http.MethodGet, "/api/market/stacks/msi_1", ""},
		{http.MethodPost, "/api/market/stacks/preview", `{"cluster":"default","namespace":"demo-ns","instance_name":"i","app_id":"a"}`},
		{http.MethodPost, "/api/market/stacks/install", `{"cluster":"default","namespace":"demo-ns","instance_name":"i","app_id":"a"}`},
		{http.MethodPost, "/api/market/stacks/msi_1/upgrade", `{"cluster":"default","namespace":"demo-ns","instance_name":"i","app_id":"a"}`},
		{http.MethodPost, "/api/market/stacks/msi_1/retry", `{}`},
		{http.MethodDelete, "/api/market/stacks/msi_1", ""},
	} {
		if w := doJSONReq(r, tc.method, tc.path, podTok, tc.body); w.Code != http.StatusForbidden {
			t.Fatalf("RBAC bypass: poduser on %s %s expected 403, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// Seed two stack instances in repo to verify ListStacks / GetStack scoping
	_ = mktRepo.UpsertStackInstance(context.Background(), &store.MarketStackInstance{
		ID: "msi_def", Cluster: "default", Namespace: "demo-ns", InstanceName: "ok-inst",
		AppID: readyBundle.AppID, ChartVersion: "1.0.0", Status: "failed",
		Params: json.RawMessage(fmt.Sprintf(`{"api_token":%q}`, secretVal)),
	})
	_ = mktRepo.UpsertStackInstance(context.Background(), &store.MarketStackInstance{
		ID: "msi_c2", Cluster: "c2", Namespace: "secret-ns", InstanceName: "sec-inst",
		AppID: readyBundle.AppID, ChartVersion: "1.0.0", Status: "deployed",
		Params: json.RawMessage(`{"api_token":"c2-secret"}`),
	})

	wHelmRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"ns_helm_stk","name":"NS Helm","scope_level":"namespace","permissions":["helm.read","helm.write"]}`)
	var helmRoleRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wHelmRole.Body.Bytes(), &helmRoleRes)
	wNSUser := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok, `{"username":"nsuser2","display_name":"NSUser2","password":"NsUserPass1!","must_change_password":false}`)
	var nsURes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wNSUser.Body.Bytes(), &nsURes)
	_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+nsURes.Data.ID+"/bindings", saTok,
		fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"namespace","cluster":"default","namespaces":["demo-ns"]}]}`, helmRoleRes.Data.ID))
	wNSLogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"nsuser2","password":"NsUserPass1!"}`)
	_ = json.Unmarshal(wNSLogin.Body.Bytes(), &tokResp)
	nsTok := tokResp.Data.Token

	// ListStacks must NOT return msi_c2 and MUST redact secretVal
	wList := doJSONReq(r, http.MethodGet, "/api/market/stacks", nsTok, "")
	if wList.Code != http.StatusOK || strings.Contains(wList.Body.String(), "msi_c2") || !strings.Contains(wList.Body.String(), "msi_def") || strings.Contains(wList.Body.String(), secretVal) {
		t.Fatalf("ListStacks scoping/redaction failed: %d %s", wList.Code, wList.Body.String())
	}
	// GetStack on msi_c2 must return 403
	if wDeny := doJSONReq(r, http.MethodGet, "/api/market/stacks/msi_c2", nsTok, ""); wDeny.Code != http.StatusForbidden {
		t.Fatalf("GetStack cross-cluster expected 403, got %d %s", wDeny.Code, wDeny.Body.String())
	}
	// PreviewStack with ClusterRole by non-super-admin must return 403
	wPrevDeny := doJSONReq(r, http.MethodPost, "/api/market/stacks/preview", nsTok,
		fmt.Sprintf(`{"cluster":"default","namespace":"demo-ns","instance_name":"demo-inst","app_id":%q}`, readyBundle.AppID))
	if wPrevDeny.Code != http.StatusForbidden {
		t.Fatalf("PreviewStack ClusterRole expected 403 for non-super-admin, got %d %s", wPrevDeny.Code, wPrevDeny.Body.String())
	}

	// InstallStack / Retry / Upgrade / Uninstall HTTP wiring (super-admin)
	wInst := doJSONReq(r, http.MethodPost, "/api/market/stacks/install", saTok,
		fmt.Sprintf(`{"cluster":"default","namespace":"demo-ns","instance_name":"http-inst","app_id":%q,"params":{"api_token":%q}}`, readyBundle.AppID, secretVal))
	if wInst.Code != http.StatusOK {
		t.Fatalf("InstallStack failed: %d %s", wInst.Code, wInst.Body.String())
	}
	var instOut struct {
		Data service.MarketStackInstanceView `json:"data"`
	}
	_ = json.Unmarshal(wInst.Body.Bytes(), &instOut)
	if instOut.Data.ID == "" || strings.Contains(wInst.Body.String(), secretVal) {
		t.Fatalf("InstallStack invalid response or secret leak: %s", wInst.Body.String())
	}

	// Wait until async task settles (will fail cleanly in controller test because no K8s RestConfig)
	for i := 0; i < 50; i++ {
		wGet := doJSONReq(r, http.MethodGet, "/api/market/stacks/"+instOut.Data.ID, saTok, "")
		if wGet.Code == http.StatusOK && !strings.Contains(wGet.Body.String(), `"status":"installing"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if wRetry := doJSONReq(r, http.MethodPost, "/api/market/stacks/"+instOut.Data.ID+"/retry", saTok, `{}`); wRetry.Code != http.StatusOK {
		t.Fatalf("RetryStack failed: %d %s", wRetry.Code, wRetry.Body.String())
	}
	for i := 0; i < 50; i++ {
		wGet := doJSONReq(r, http.MethodGet, "/api/market/stacks/"+instOut.Data.ID, saTok, "")
		if wGet.Code == http.StatusOK && !strings.Contains(wGet.Body.String(), `"status":"installing"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if wUpg := doJSONReq(r, http.MethodPost, "/api/market/stacks/"+instOut.Data.ID+"/upgrade", saTok,
		fmt.Sprintf(`{"cluster":"default","namespace":"demo-ns","instance_name":"http-inst","app_id":%q}`, readyBundle.AppID)); wUpg.Code != http.StatusOK {
		t.Fatalf("UpgradeStack failed: %d %s", wUpg.Code, wUpg.Body.String())
	}
	for i := 0; i < 50; i++ {
		wGet := doJSONReq(r, http.MethodGet, "/api/market/stacks/"+instOut.Data.ID, saTok, "")
		if wGet.Code == http.StatusOK && !strings.Contains(wGet.Body.String(), `"status":"upgrading"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if wDel := doJSONReq(r, http.MethodDelete, "/api/market/stacks/"+instOut.Data.ID, saTok, ""); wDel.Code != http.StatusOK {
		t.Fatalf("UninstallStack failed: %d %s", wDel.Code, wDel.Body.String())
	}
}

func TestMarketController_CleanupStackConflictsRBACAndExecution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	iamRepo := newCtrlMemIAMRepo()
	mktRepo := newCtrlMemMarketRepo()
	s3Svc := service.NewMarketS3ServiceWithClient(newCtrlMemS3Client(), config.DefaultMarketS3Bucket)
	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: iamRepo, Market: mktRepo})
	restoreSvc := service.SetMarketServiceForTest(service.NewMarketServiceWithDeps(mktRepo, s3Svc, nil, nil))
	if service.K8s.ClientMap == nil {
		service.K8s.ClientMap = map[string]*kubernetes.Clientset{}
	}
	prevDef, hadDef := service.K8s.ClientMap["default"]
	prevC2, hadC2 := service.K8s.ClientMap["c2"]
	service.K8s.ClientMap["default"] = nil
	service.K8s.ClientMap["c2"] = nil
	service.K8s.SetDefaultClusterForTest("default")
	t.Cleanup(func() {
		restoreSvc()
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
		if hadDef {
			service.K8s.ClientMap["default"] = prevDef
		} else {
			delete(service.K8s.ClientMap, "default")
		}
		if hadC2 {
			service.K8s.ClientMap["c2"] = prevC2
		} else {
			delete(service.K8s.ClientMap, "c2")
		}
		service.K8s.SetDefaultClusterForTest("")
	})

	_, _ = service.EnsureBootstrapAdmin(context.Background(), nil)
	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	var tokResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	wSA := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, config.AdminUser, config.AdminPwd))
	_ = json.Unmarshal(wSA.Body.Bytes(), &tokResp)
	saTok := tokResp.Data.Token
	_ = doJSONReq(r, http.MethodPut, "/api/auth/password", saTok, fmt.Sprintf(`{"old_password":%q,"new_password":"SuperAdminPass1!"}`, config.AdminPwd))

	// Seed a stack app + chart version with preflight.conflicts (allow_guided_cleanup=true)
	specJSON, err := json.Marshal(service.MarketStackSpec{
		SchemaVersion: "2.0",
		Kind:          "stack",
		RuntimeType:   "k8s",
		Metadata: service.MarketStackMetadata{
			AppSlug:          "conflict-ctrl-stack",
			DisplayName:      "Conflict Ctrl Stack",
			Version:          "1.0.0",
			AppVersion:       "1.0.0",
			DefaultNamespace: "demo-ns",
		},
		Preflight: &service.MarketStackPreflight{
			Conflicts: []service.MarketStackConflictSpec{
				{
					Type:               "helm_release",
					Namespace:          "demo-ns",
					ReleaseNames:       []string{"legacy-vm", "legacy-prom"},
					Action:             "block",
					AllowGuidedCleanup: true,
					Message:            "legacy monitoring",
				},
			},
		},
		Steps: []service.MarketStackStepSpec{{ID: "base", Type: "manifest", Path: "manifests"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_ = mktRepo.UpsertApp(ctx, &store.MarketApp{
		ID: "app_stk_c", Slug: "conflict-ctrl-stack", DisplayName: "Conflict Ctrl Stack", LatestVersion: "1.0.0",
	})
	_ = mktRepo.UpsertChartVersion(ctx, &store.MarketChartVersion{
		ID: "cv_stk_c", AppID: "app_stk_c", Version: "1.0.0", Variant: "default", PackageKind: "stack",
		Status: "active", StackSpec: specJSON,
	})

	// Create poduser (pod.read in default/demo-ns) and nsuser (helm.write in default/demo-ns)
	makeNSUser := func(code, username, perm string) string {
		wRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok,
			fmt.Sprintf(`{"code":%q,"name":%q,"scope_level":"namespace","permissions":[%q]}`, code, code, perm))
		var rRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
		_ = json.Unmarshal(wRole.Body.Bytes(), &rRes)
		wU := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok,
			fmt.Sprintf(`{"username":%q,"display_name":%q,"password":"NsUserPass1!","must_change_password":false}`, username, username))
		var uRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
		_ = json.Unmarshal(wU.Body.Bytes(), &uRes)
		_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+uRes.Data.ID+"/bindings", saTok,
			fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"namespace","cluster":"default","namespaces":["demo-ns"]}]}`, rRes.Data.ID))
		wL := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":"NsUserPass1!"}`, username))
		var lr struct{ Data struct{ Token string `json:"token"` } `json:"data"` }
		_ = json.Unmarshal(wL.Body.Bytes(), &lr)
		return lr.Data.Token
	}
	podTok := makeNSUser("pod_c_stk", "podcstk", "pod.read")
	nsTok := makeNSUser("helm_c_stk", "helmcstk", "helm.write")

	// 1. RBAC: poduser -> 403; nsuser on wrong namespace or wrong cluster -> 403
	if w := doJSONReq(r, http.MethodPost, "/api/market/stacks/conflicts/cleanup", podTok,
		`{"app_id":"app_stk_c","chart_version_id":"cv_stk_c","cluster":"default","namespace":"demo-ns","release_names":["legacy-vm"],"confirm":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("pod.read cleanup expected 403, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodPost, "/api/market/stacks/conflicts/cleanup", nsTok,
		`{"app_id":"app_stk_c","chart_version_id":"cv_stk_c","cluster":"default","namespace":"other-ns","release_names":["legacy-vm"],"confirm":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("wrong namespace cleanup expected 403, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodPost, "/api/market/stacks/conflicts/cleanup", nsTok,
		`{"app_id":"app_stk_c","chart_version_id":"cv_stk_c","cluster":"c2","namespace":"demo-ns","release_names":["legacy-vm"],"confirm":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("wrong cluster cleanup expected 403, got %d %s", w.Code, w.Body.String())
	}

	// 2. Validation: confirm=false -> 400; undeclared release -> 400
	if w := doJSONReq(r, http.MethodPost, "/api/market/stacks/conflicts/cleanup", nsTok,
		`{"app_id":"app_stk_c","chart_version_id":"cv_stk_c","cluster":"default","namespace":"demo-ns","release_names":["legacy-vm"],"confirm":false}`); w.Code != http.StatusBadRequest {
		t.Fatalf("confirm=false expected 400, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodPost, "/api/market/stacks/conflicts/cleanup", nsTok,
		`{"app_id":"app_stk_c","chart_version_id":"cv_stk_c","cluster":"default","namespace":"demo-ns","release_names":["rogue-rel"],"confirm":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("undeclared release expected 400, got %d %s", w.Code, w.Body.String())
	}

	// 3. Valid authorized execution -> 200 {"msg", "data"} with skipped=["legacy-vm"]
	wOK := doJSONReq(r, http.MethodPost, "/api/market/stacks/conflicts/cleanup", nsTok,
		`{"app_id":"app_stk_c","chart_version_id":"cv_stk_c","cluster":"default","namespace":"demo-ns","release_names":["legacy-vm"],"confirm":true}`)
	if wOK.Code != http.StatusOK {
		t.Fatalf("authorized conflict cleanup expected 200, got %d %s", wOK.Code, wOK.Body.String())
	}
	var out struct {
		Msg  string                                   `json:"msg"`
		Data service.MarketStackConflictCleanupResult `json:"data"`
	}
	if err := json.Unmarshal(wOK.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode cleanup response: %v", err)
	}
	if out.Msg == "" || len(out.Data.Skipped) != 1 || out.Data.Skipped[0] != "legacy-vm" {
		t.Fatalf("unexpected cleanup response: %+v", out)
	}
}
