package controller

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1empty "github.com/google/go-containerregistry/pkg/v1/empty"
	v1tarball "github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func makeMultiVariantBundleBytes(t *testing.T, imgBytes []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	files := map[string][]byte{
		"pkg/single/Chart.yaml":            []byte("apiVersion: v2\nname: mv-app\nversion: 1.0.0\nappVersion: 1.0.0\n"),
		"pkg/single/values.yaml":           []byte("replicaCount: 1\n"),
		"pkg/single/templates/deploy.yaml": []byte("kind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-single\n"),
		"pkg/cluster/Chart.yaml":           []byte("apiVersion: v2\nname: mv-app\nversion: 1.0.0\nappVersion: 1.0.0\n"),
		"pkg/cluster/values.yaml":          []byte("replicaCount: 3\n"),
		"pkg/cluster/templates/sts.yaml":   []byte("kind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-cluster\n"),
		"pkg/images/app.tar":               imgBytes,
	}
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	return buf.Bytes()
}

func TestMarketController_Wave2_VariantsEnvHintsAndSyncAll(t *testing.T) {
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

	// Create limited user: market.read + default/demo-ns helm.read ONLY (no c2 access!)
	wPlat := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"mkt_r","name":"Market R","scope_level":"platform","permissions":["market.read"]}`)
	var platRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wPlat.Body.Bytes(), &platRes)
	wHelm := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"ns_hr","name":"NS HR","scope_level":"namespace","permissions":["helm.read"]}`)
	var helmRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wHelm.Body.Bytes(), &helmRes)
	wUser := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok, `{"username":"u_hints","display_name":"UHints","password":"HintsPass1!","must_change_password":false}`)
	var uRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wUser.Body.Bytes(), &uRes)
	_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+uRes.Data.ID+"/bindings", saTok,
		fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"platform"},{"role_id":%q,"scope_type":"namespace","cluster":"default","namespaces":["demo-ns"]}]}`, platRes.Data.ID, helmRes.Data.ID))
	wULogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"u_hints","password":"HintsPass1!"}`)
	_ = json.Unmarshal(wULogin.Body.Bytes(), &tokResp)
	uTok := tokResp.Data.Token

	// 1. Env hints RBAC visibility: allowed on default, 403 on c2, 403 on sync-all (no market.write)
	if w := doJSONReq(r, http.MethodGet, "/api/market/clusters/env-hints?cluster=default", uTok, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"storage_classes":[]`) {
		t.Fatalf("expected 200 env-hints on authorized cluster default, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodGet, "/api/market/clusters/env-hints?cluster=c2", uTok, ""); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 env-hints on unauthorized cluster c2, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodPost, "/api/market/apps/mv-app/images/sync-all", uTok, `{"cluster":"default"}`); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 sync-all without market.write, got %d %s", w.Code, w.Body.String())
	}

	// 2. Upload multi-variant bundle with image -> query ?variant=cluster & update status & sync-all
	imgPath := filepath.Join(t.TempDir(), "app.tar")
	tag, _ := name.NewTag("src.local/middle/mv:1.0.0", name.WeakValidation)
	if err := v1tarball.WriteToFile(imgPath, tag, v1empty.Image); err != nil {
		t.Fatal(err)
	}
	imgBytes, _ := os.ReadFile(imgPath)
	bundleBytes := makeMultiVariantBundleBytes(t, imgBytes)

	var mpBody bytes.Buffer
	mw := multipart.NewWriter(&mpBody)
	fw, _ := mw.CreateFormFile("file", "mv-1.0.0.tar.gz")
	_, _ = fw.Write(bundleBytes)
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "/api/market/packages/upload", &mpBody)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq.Header.Set("Authorization", "Bearer "+saTok)
	wUp := httptest.NewRecorder()
	r.ServeHTTP(wUp, upReq)
	if wUp.Code != http.StatusOK {
		t.Fatalf("multi-variant upload failed: %d %s", wUp.Code, wUp.Body.String())
	}
	var upOut struct {
		Data service.MarketUploadResult `json:"data"`
	}
	_ = json.Unmarshal(wUp.Body.Bytes(), &upOut)
	if len(upOut.Data.Variants) != 2 {
		t.Fatalf("expected 2 variants in upload response, got %+v", upOut.Data.Variants)
	}

	if wVar := doJSONReq(r, http.MethodGet, "/api/market/apps/"+upOut.Data.AppID+"/charts/1.0.0?variant=cluster", saTok, ""); wVar.Code != http.StatusOK || !strings.Contains(wVar.Body.String(), `"variant":"cluster"`) {
		t.Fatalf("GET chart with ?variant=cluster failed: %d %s", wVar.Code, wVar.Body.String())
	}
	if wSt := doJSONReq(r, http.MethodPut, "/api/market/apps/"+upOut.Data.AppID+"/charts/1.0.0/status", saTok, `{"status":"deprecated","variant":"cluster"}`); wSt.Code != http.StatusOK || !strings.Contains(wSt.Body.String(), `"variant":"cluster"`) {
		t.Fatalf("PUT chart status with variant=cluster failed: %d %s", wSt.Code, wSt.Body.String())
	}

	// 3. Configure local OCI registry and test POST /api/market/apps/:appId/images/sync-all
	ociSrv := httptest.NewServer(registry.New())
	defer ociSrv.Close()
	ou, _ := url.Parse(ociSrv.URL)
	_ = mktRepo.UpsertClusterRegistry(context.Background(), &store.ClusterRegistry{
		Cluster: "default", RegistryType: "zot", Endpoint: "127.0.0.1:" + ou.Port(),
		Name: "pull:127.0.0.1:" + ou.Port(), Project: "kubernetes", InsecureTLS: true, IsDefault: true,
	})
	// Note: allowLoopbackForTest is false on default MarketRegistryService, so sync-all returns record with failed SSRF check cleanly with 200 + failed=1, total=1
	wSync := doJSONReq(r, http.MethodPost, "/api/market/apps/"+upOut.Data.AppID+"/images/sync-all", saTok, `{"cluster":"default","variant":"cluster"}`)
	if wSync.Code != http.StatusOK || !strings.Contains(wSync.Body.String(), `"total":1`) {
		t.Fatalf("POST sync-all unexpected response: %d %s", wSync.Code, wSync.Body.String())
	}

	// 4. Upload standalone image tar with runtime_type=tool_image, variant=flyway-cli, app_type=image, app_id=tool-flyway (matches UI MarketUploadModal contract)
	toolPath := filepath.Join(t.TempDir(), "flyway.tar")
	toolTag, _ := name.NewTag("src.local/middle/flyway:18.0.0", name.WeakValidation)
	if err := v1tarball.WriteToFile(toolPath, toolTag, v1empty.Image); err != nil {
		t.Fatal(err)
	}
	toolBytes, _ := os.ReadFile(toolPath)
	var toolBody bytes.Buffer
	tmw := multipart.NewWriter(&toolBody)
	_ = tmw.WriteField("app_id", "tool-flyway")
	_ = tmw.WriteField("app_type", "image")
	_ = tmw.WriteField("runtime_type", "tool_image")
	_ = tmw.WriteField("variant", "flyway-cli")
	tfw, _ := tmw.CreateFormFile("file", "flyway.tar")
	_, _ = tfw.Write(toolBytes)
	_ = tmw.Close()
	tReq := httptest.NewRequest(http.MethodPost, "/api/market/packages/upload", &toolBody)
	tReq.Header.Set("Content-Type", tmw.FormDataContentType())
	tReq.Header.Set("Authorization", "Bearer "+saTok)
	wTool := httptest.NewRecorder()
	r.ServeHTTP(wTool, tReq)
	if wTool.Code != http.StatusOK || !strings.Contains(wTool.Body.String(), `"runtime_type":"tool_image"`) || !strings.Contains(wTool.Body.String(), `"variant":"flyway-cli"`) {
		t.Fatalf("tool_image multipart upload failed: %d %s", wTool.Code, wTool.Body.String())
	}
}
