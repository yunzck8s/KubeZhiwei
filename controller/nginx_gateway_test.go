package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func setupNginxGatewayTestK8s(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/api" || p == "/apis" || strings.HasPrefix(p, "/openapi"):
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case strings.HasSuffix(p, "/secrets") || strings.HasSuffix(p, "/daemonsets"):
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","items":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	t.Cleanup(srv.Close)

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("NewForConfig failed: %v", err)
	}
	oldMap := service.K8s.ClientMap
	oldConf := service.K8s.KubeConfMap
	oldRest := service.K8s.RestConfigMap
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": cs}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "mock"}
	service.K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: srv.URL}}
	service.K8s.SetDefaultClusterForTest("TST-1")
	t.Cleanup(func() {
		service.K8s.ClientMap = oldMap
		service.K8s.KubeConfMap = oldConf
		service.K8s.RestConfigMap = oldRest
		service.K8s.SetDefaultClusterForTest("")
	})
}

func setupNginxGatewayIAMRouter(t *testing.T) (*gin.Engine, string, *ctrlMemIAMRepo) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	t.Cleanup(func() { _ = rs.Close() })

	repo := newCtrlMemIAMRepo()
	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: repo})
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})
	t.Cleanup(func() {
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
	})

	if _, err := service.EnsureBootstrapAdmin(t.Context(), nil); err != nil {
		t.Fatalf("EnsureBootstrapAdmin failed: %v", err)
	}
	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	wLogin := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, config.AdminUser, config.AdminPwd))
	var loginOut struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wLogin.Body.Bytes(), &loginOut)
	if loginOut.Data.Token == "" {
		t.Fatalf("admin login failed: %d %s", wLogin.Code, wLogin.Body.String())
	}
	wChgPwd := doJSONReq(r, http.MethodPut, "/api/auth/password", loginOut.Data.Token,
		fmt.Sprintf(`{"old_password":%q,"new_password":"NewAdminPass123!"}`, config.AdminPwd))
	if wChgPwd.Code != http.StatusOK {
		t.Fatalf("PUT /api/auth/password failed: %d %s", wChgPwd.Code, wChgPwd.Body.String())
	}
	return r, loginOut.Data.Token, repo
}

func createTestNSUser(t *testing.T, r *gin.Engine, adminTok, username, ns string, perms []string) string {
	t.Helper()
	permsJSON, _ := json.Marshal(perms)
	wRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", adminTok,
		fmt.Sprintf(`{"code":"role_%s","name":"Role %s","scope_level":"namespace","permissions":%s}`, username, username, string(permsJSON)))
	if wRole.Code != http.StatusOK {
		t.Fatalf("create role failed: %d %s", wRole.Code, wRole.Body.String())
	}
	var roleOut struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wRole.Body.Bytes(), &roleOut)

	wUser := doJSONReq(r, http.MethodPost, "/api/iam/users", adminTok,
		fmt.Sprintf(`{"username":%q,"display_name":%q,"password":"UserPass123!","must_change_password":false}`, username, username))
	if wUser.Code != http.StatusOK {
		t.Fatalf("create user failed: %d %s", wUser.Code, wUser.Body.String())
	}
	var userOut struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wUser.Body.Bytes(), &userOut)

	wBind := doJSONReq(r, http.MethodPut, "/api/iam/users/"+userOut.Data.ID+"/bindings", adminTok,
		fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"namespace","cluster":"TST-1","namespaces":[%q]}]}`, roleOut.Data.ID, ns))
	if wBind.Code != http.StatusOK {
		t.Fatalf("bind user failed: %d %s", wBind.Code, wBind.Body.String())
	}

	wLogin := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":"UserPass123!"}`, username))
	var loginOut struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wLogin.Body.Bytes(), &loginOut)
	if loginOut.Data.Token == "" {
		t.Fatalf("user login failed: %d %s", wLogin.Code, wLogin.Body.String())
	}
	return loginOut.Data.Token
}

func TestNginxGateway_RBACAndReadonlyEnforcement(t *testing.T) {
	setupNginxGatewayTestK8s(t)
	r, adminTok, _ := setupNginxGatewayIAMRouter(t)

	workloadTok := createTestNSUser(t, r, adminTok, "ngw_workload", "frontend", []string{"workload.write"})
	helmTok := createTestNSUser(t, r, adminTok, "ngw_helm", "frontend", []string{"helm.read", "helm.write"})
	secretTok := createTestNSUser(t, r, adminTok, "ngw_secret", "frontend", []string{"helm.read", "secret.write"})
	otherNSTok := createTestNSUser(t, r, adminTok, "ngw_other_ns", "other-ns", []string{"helm.read", "helm.write", "secret.write", "workload.write"})

	reloadBody := `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy"}`
	autoReloadBody := `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy","enabled":true}`
	applyBody := `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy","mode":"raw_values","values_yaml":"healthPort: 8080\n"}`
	certBody := `{"cluster":"TST-1","namespace":"frontend","secret_name":"tls-web","mode":"self_signed","common_name":"example.com"}`
	renewBody := `{"cluster":"TST-1","namespace":"frontend","name":"cert-web"}`
	delCertBody := `{"cluster":"TST-1","namespace":"frontend","secret_name":"tls-web","delete_cr":false}`

	// 1. AltNamespacePerms: workload.write passes /reload and /auto-reload RBAC (returns 404 release missing, NOT 403), but is denied 403 on helm.write / secret.write routes.
	for _, tc := range []struct {
		method, path, body string
		wantNotForbidden   bool
	}{
		{http.MethodPost, "/api/k8s/nginx-gateway/reload", reloadBody, true},
		{http.MethodPut, "/api/k8s/nginx-gateway/auto-reload", autoReloadBody, true},
		{http.MethodPost, "/api/k8s/nginx-gateway/preview", applyBody, false},
		{http.MethodPost, "/api/k8s/nginx-gateway/apply", applyBody, false},
		{http.MethodPost, "/api/k8s/nginx-gateway/rollback", `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy","revision":1}`, false},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates", certBody, false},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates/renew", renewBody, false},
		{http.MethodDelete, "/api/k8s/nginx-gateway/certificates", delCertBody, false},
	} {
		w := doJSONReq(r, tc.method, tc.path, workloadTok, tc.body)
		if tc.wantNotForbidden && (w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized) {
			t.Fatalf("workload.write should pass RBAC on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
		if !tc.wantNotForbidden && w.Code != http.StatusForbidden {
			t.Fatalf("workload.write should be denied 403 on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 2. helm.write passes /reload, /auto-reload, /apply; denied 403 on secret.write routes.
	for _, tc := range []struct {
		method, path, body string
		wantCode           int
		checkNot403        bool
	}{
		{http.MethodPost, "/api/k8s/nginx-gateway/reload", reloadBody, 0, true},
		{http.MethodPut, "/api/k8s/nginx-gateway/auto-reload", autoReloadBody, 0, true},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates", certBody, http.StatusForbidden, false},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates/renew", renewBody, http.StatusForbidden, false},
		{http.MethodDelete, "/api/k8s/nginx-gateway/certificates", delCertBody, http.StatusForbidden, false},
	} {
		w := doJSONReq(r, tc.method, tc.path, helmTok, tc.body)
		if tc.checkNot403 {
			if w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
				t.Fatalf("helm.write should pass RBAC on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
			}
		} else if w.Code != tc.wantCode {
			t.Fatalf("helm.write on %s %s expected %d, got %d (%s)", tc.method, tc.path, tc.wantCode, w.Code, w.Body.String())
		}
	}

	// 3. secret.write passes /certificates*; denied 403 on helm.write routes & reload_after=true.
	for _, tc := range []struct {
		method, path, body string
		allow              bool
	}{
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates", certBody, true},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates", `{"cluster":"TST-1","namespace":"frontend","secret_name":"tls-web","mode":"self_signed","common_name":"example.com","reload_after":true}`, false},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates/renew", renewBody, true},
		{http.MethodDelete, "/api/k8s/nginx-gateway/certificates", delCertBody, true},
		{http.MethodDelete, "/api/k8s/nginx-gateway/certificates?cluster=TST-1&namespace=frontend&secret_name=tls-web", "", true},
		{http.MethodPost, "/api/k8s/nginx-gateway/apply", applyBody, false},
		{http.MethodPost, "/api/k8s/nginx-gateway/reload", reloadBody, false},
	} {
		w := doJSONReq(r, tc.method, tc.path, secretTok, tc.body)
		if tc.allow && (w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized) {
			t.Fatalf("secret.write should pass RBAC on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
		if !tc.allow && w.Code != http.StatusForbidden {
			t.Fatalf("secret.write should be denied 403 on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 4. Cross-namespace user (other-ns only) denied 403 on all frontend endpoints.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/k8s/nginx-gateway/detail?cluster=TST-1&namespace=frontend&release_name=nginx-proxy", ""},
		{http.MethodGet, "/api/k8s/nginx-gateway/history?cluster=TST-1&namespace=frontend&release_name=nginx-proxy", ""},
		{http.MethodGet, "/api/k8s/nginx-gateway/cert-issuers?cluster=TST-1&namespace=frontend", ""},
		{http.MethodPost, "/api/k8s/nginx-gateway/preview", applyBody},
		{http.MethodPost, "/api/k8s/nginx-gateway/apply", applyBody},
		{http.MethodPost, "/api/k8s/nginx-gateway/rollback", `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy","revision":1}`},
		{http.MethodPost, "/api/k8s/nginx-gateway/reload", reloadBody},
		{http.MethodPut, "/api/k8s/nginx-gateway/auto-reload", autoReloadBody},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates", certBody},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates/renew", renewBody},
		{http.MethodDelete, "/api/k8s/nginx-gateway/certificates", delCertBody},
	} {
		if w := doJSONReq(r, tc.method, tc.path, otherNSTok, tc.body); w.Code != http.StatusForbidden {
			t.Fatalf("cross-ns user expected 403 on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 5. Legacy readonly token: all 8 write routes return 403, all 5 GET routes allowed.
	prevRT := service.GetHARuntime()
	prevAdminTok := config.AdminToken
	service.SetHARuntime(nil)
	config.AdminToken = "ngw-test-admin"
	t.Cleanup(func() {
		service.SetHARuntime(prevRT)
		config.AdminToken = prevAdminTok
	})
	roTok := config.ReadonlyToken()
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/k8s/nginx-gateway/preview", applyBody},
		{http.MethodPost, "/api/k8s/nginx-gateway/apply", applyBody},
		{http.MethodPost, "/api/k8s/nginx-gateway/rollback", `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy","revision":1}`},
		{http.MethodPost, "/api/k8s/nginx-gateway/reload", reloadBody},
		{http.MethodPut, "/api/k8s/nginx-gateway/auto-reload", autoReloadBody},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates", certBody},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates/renew", renewBody},
		{http.MethodDelete, "/api/k8s/nginx-gateway/certificates", delCertBody},
	} {
		if w := doJSONReq(r, tc.method, tc.path, roTok, tc.body); w.Code != http.StatusForbidden {
			t.Fatalf("readonly expected 403 on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{
		"/api/k8s/nginx-gateway/instances?cluster=TST-1",
		"/api/k8s/nginx-gateway/detail?cluster=TST-1&namespace=frontend&release_name=nginx-proxy",
		"/api/k8s/nginx-gateway/history?cluster=TST-1&namespace=frontend&release_name=nginx-proxy",
		"/api/k8s/nginx-gateway/certificates?cluster=TST-1&namespace=frontend",
		"/api/k8s/nginx-gateway/cert-issuers?cluster=TST-1&namespace=frontend",
	} {
		if w := doJSONReq(r, http.MethodGet, path, roTok, ""); w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
			t.Fatalf("readonly GET %s should not return 401/403, got %d (%s)", path, w.Code, w.Body.String())
		}
	}
}

func TestNginxGateway_EnvelopeAndErrorMapping(t *testing.T) {
	setupNginxGatewayTestK8s(t)
	r, adminTok, _ := setupNginxGatewayIAMRouter(t)

	// 1. Success GET envelopes have {"msg": "...", "data": ...} and non-null slices.
	wInst := doJSONReq(r, http.MethodGet, "/api/k8s/nginx-gateway/instances?cluster=TST-1", adminTok, "")
	if wInst.Code != http.StatusOK || !strings.Contains(wInst.Body.String(), `"data":[]`) || !strings.Contains(wInst.Body.String(), `"msg":`) {
		t.Fatalf("instances envelope mismatch: %d %s", wInst.Code, wInst.Body.String())
	}
	wCerts := doJSONReq(r, http.MethodGet, "/api/k8s/nginx-gateway/certificates?cluster=TST-1&namespace=frontend", adminTok, "")
	if wCerts.Code != http.StatusOK || !strings.Contains(wCerts.Body.String(), `"items":[]`) || !strings.Contains(wCerts.Body.String(), `"msg":`) {
		t.Fatalf("certificates envelope mismatch: %d %s", wCerts.Code, wCerts.Body.String())
	}
	wIssuers := doJSONReq(r, http.MethodGet, "/api/k8s/nginx-gateway/cert-issuers?cluster=TST-1&namespace=frontend", adminTok, "")
	if wIssuers.Code != http.StatusOK || !strings.Contains(wIssuers.Body.String(), `"items":[]`) || !strings.Contains(wIssuers.Body.String(), `"msg":`) {
		t.Fatalf("cert-issuers envelope mismatch: %d %s", wIssuers.Code, wIssuers.Body.String())
	}

	// 2. Missing required params -> 400 envelope.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/k8s/nginx-gateway/detail?cluster=TST-1&namespace=frontend", ""},
		{http.MethodGet, "/api/k8s/nginx-gateway/cert-issuers?cluster=TST-1", ""},
		{http.MethodPost, "/api/k8s/nginx-gateway/rollback", `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy","revision":0}`},
		{http.MethodPut, "/api/k8s/nginx-gateway/auto-reload", `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy"}`},
	} {
		w := doJSONReq(r, tc.method, tc.path, adminTok, tc.body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"data":null`) {
			t.Fatalf("expected 400 envelope on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 3. Domain error -> HTTP status mapping (400, 403, 404, 409) with {"msg", "data": null}.
	for _, tc := range []struct {
		err      error
		wantCode int
	}{
		{fmt.Errorf("%w: bad field", service.ErrBadRequest), http.StatusBadRequest},
		{fmt.Errorf("%w: forbidden", service.ErrMarketForbidden), http.StatusForbidden},
		{fmt.Errorf("%w: missing", service.ErrMarketNotFound), http.StatusNotFound},
		{fmt.Errorf("%w: no release", service.ErrHelmReleaseNotFound), http.StatusNotFound},
		{fmt.Errorf("%w: bound cert", service.ErrMarketConflict), http.StatusConflict},
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		respondMarketError(c, tc.err)
		if rec.Code != tc.wantCode || !strings.Contains(rec.Body.String(), `"data":null`) {
			t.Fatalf("respondMarketError(%v) expected %d with data:null, got %d (%s)", tc.err, tc.wantCode, rec.Code, rec.Body.String())
		}
	}
	// 4. Missing DaemonSet on /reload & /auto-reload -> 404 (not 400).
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/k8s/nginx-gateway/reload", `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy"}`},
		{http.MethodPut, "/api/k8s/nginx-gateway/auto-reload", `{"cluster":"TST-1","namespace":"frontend","release_name":"nginx-proxy","enabled":false}`},
	} {
		w := doJSONReq(r, tc.method, tc.path, adminTok, tc.body)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"data":null`) {
			t.Fatalf("expected 404 envelope when DaemonSet missing on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestNginxGateway_PlatformAuditClassification(t *testing.T) {
	cases := []struct {
		method, path string
		body         []byte
		wantKind     string
		wantName     string
	}{
		{http.MethodPost, "/api/k8s/nginx-gateway/preview", []byte(`{"namespace":"frontend","release_name":"nginx-proxy"}`), "NginxGateway", "nginx-proxy"},
		{http.MethodPost, "/api/k8s/nginx-gateway/apply", []byte(`{"namespace":"frontend","release_name":"nginx-proxy"}`), "NginxGateway", "nginx-proxy"},
		{http.MethodPost, "/api/k8s/nginx-gateway/rollback", []byte(`{"namespace":"frontend","release_name":"nginx-proxy","revision":2}`), "NginxGateway", "nginx-proxy"},
		{http.MethodPost, "/api/k8s/nginx-gateway/reload", []byte(`{"namespace":"frontend","release_name":"nginx-proxy"}`), "NginxGateway", "nginx-proxy"},
		{http.MethodPut, "/api/k8s/nginx-gateway/auto-reload", []byte(`{"namespace":"frontend","release_name":"nginx-proxy","enabled":false}`), "NginxGateway", "nginx-proxy"},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates", []byte(`{"namespace":"frontend","secret_name":"tls-web","key_pem":"PRIVATE-SECRET"}`), "NginxCertificate", "tls-web"},
		{http.MethodPost, "/api/k8s/nginx-gateway/certificates/renew", []byte(`{"namespace":"frontend","cert_name":"cert-web"}`), "NginxCertificate", "cert-web"},
		{http.MethodDelete, "/api/k8s/nginx-gateway/certificates", []byte(`{"namespace":"frontend","secret_name":"tls-web"}`), "NginxCertificate", "tls-web"},
	}
	for _, tc := range cases {
		act, kind, ns, name, ok := service.ClassifyAuditRequestWithRoute(tc.method, tc.path, tc.path, url.Values{}, tc.body)
		if !ok || act == "" || kind != tc.wantKind || ns != "frontend" || name != tc.wantName {
			t.Fatalf("audit %s %s mismatch: ok=%v act=%q kind=%q ns=%q name=%q", tc.method, tc.path, ok, act, kind, ns, name)
		}
		if strings.Contains(act+kind+ns+name, "PRIVATE-SECRET") {
			t.Fatalf("audit leaked private key material!")
		}
	}
}
