package middle

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"
)

// 按 main.go 的方式搭建引擎：Cors + TokenAuth + 代表性路由
func setupEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	oldToken := config.AdminToken
	config.AdminToken = "test-static-token"
	t.Cleanup(func() { config.AdminToken = oldToken })
	oldRT := service.GetHARuntime()
	service.SetHARuntime(nil)
	t.Cleanup(func() { service.SetHARuntime(oldRT) })

	r := gin.New()
	r.Use(Cors())
	r.Use(TokenAuth())
	r.GET("/api/k8s/clusters", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.GET("/testapi", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	r.GET("/readyz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ready"}) })
	r.POST("/api/login", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.POST("/api/agent/internal/audit", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.Any("/api/agent/mcp", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.POST("/api/v1/traces", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.POST("/api/v1/profiles", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.GET("/ws", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ws"}) })
	r.GET("/ws/log", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "wslog"}) })
	// SPA 兜底：非接口路径全部落到这里（与 controller.RegisterUIRoutes 同构）
	r.NoRoute(func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "spa"}) })
	return r
}

func doRequest(r *gin.Engine, method, path, authHeader string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestTokenAuthProtectedRoutes(t *testing.T) {
	r := setupEngine(t)

	if w := doRequest(r, "GET", "/api/k8s/clusters", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("无 token 应 401, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/api/k8s/clusters", "Bearer wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("错误 token 应 401, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/api/k8s/clusters", "Bearer test-static-token"); w.Code != http.StatusOK {
		t.Fatalf("正确 token 应 200, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/ws?token=test-static-token", ""); w.Code != http.StatusOK {
		t.Fatalf("query token 应 200, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/ws", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("/ws 无 token 应 401, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/ws/log", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("/ws/log 无 token 应 401, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/api/k8s/nonexistent", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("不存在的 /api 路径无 token 应 401, 实际 %d", w.Code)
	}
}

func TestTokenAuthWhitelist(t *testing.T) {
	r := setupEngine(t)

	cases := []struct{ method, path string }{
		{"POST", "/api/login"},
		{"GET", "/testapi"},
		{"GET", "/healthz"},
		{"GET", "/readyz"},
		{"POST", "/api/agent/internal/audit"},
		{"POST", "/api/agent/mcp"},
		{"POST", "/api/v1/traces"},
		{"POST", "/api/v1/profiles"},
		{"GET", "/"},
		{"GET", "/login"},
		{"GET", "/overview"},
		{"GET", "/nodes/node-1"},
		{"GET", "/assets/index.js"},
		{"GET", "/favicon.svg"},
	}
	for _, c := range cases {
		if w := doRequest(r, c.method, c.path, ""); w.Code != http.StatusOK {
			t.Fatalf("白名单 %s %s 应放行, 实际 %d", c.method, c.path, w.Code)
		}
	}
}

func TestTokenAuthEmptyAdminToken(t *testing.T) {
	r := setupEngine(t)
	config.AdminToken = ""
	if w := doRequest(r, "GET", "/api/k8s/clusters", "Bearer whatever"); w.Code != http.StatusUnauthorized {
		t.Fatalf("AdminToken 为空时应拒绝所有请求, 实际 %d", w.Code)
	}
}

func TestTokenAuthReadonly(t *testing.T) {
	r := setupEngine(t)
	r.POST("/api/k8s/deployment/scale", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.DELETE("/api/k8s/secret/del", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.GET("/api/k8s/secret/value", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.GET("/api/k8s/pod/arthas/upload", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.GET("/ws/ssh", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "wsssh"}) })
	r.GET("/api/k8s/hosts/:id/sftp/list", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "sftplist"}) })
	r.GET("/api/k8s/hosts/:id/sftp/read", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "sftpread"}) })
	r.GET("/api/k8s/hosts/:id/sftp/download", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "sftpdl"}) })
	r.GET("/api/k8s/dump/download", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.GET("/api/k8s/dump/url", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "ok"}) })
	r.GET("/api/k8s/dump/list", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"readonly": IsReadonly(c)}) })
	r.GET("/api/agent/files/list", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "list"}) })
	r.GET("/api/agent/files/read", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "read"}) })
	r.GET("/api/agent/files/download", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "dl"}) })
	r.GET("/api/agent/files/raw", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "raw"}) })
	ro := "Bearer " + config.ReadonlyToken()

	if w := doRequest(r, "GET", "/api/k8s/clusters", ro); w.Code != http.StatusOK {
		t.Fatalf("只读账号 GET 应 200, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/api/agent/files/list", ro); w.Code != http.StatusOK {
		t.Fatalf("只读账号 AI 工作区目录列表应 200, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/ws/log?token="+config.ReadonlyToken(), ""); w.Code != http.StatusOK {
		t.Fatalf("只读账号日志流应 200, 实际 %d", w.Code)
	}
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/k8s/deployment/scale"},
		{"DELETE", "/api/k8s/secret/del"},
		{"GET", "/api/k8s/secret/value"},
		{"GET", "/api/k8s/pod/arthas/upload"},
		{"GET", "/api/k8s/dump/download"},
		{"GET", "/api/k8s/dump/download?token=" + config.ReadonlyToken()},
		{"GET", "/api/k8s/dump/url"},
		{"GET", "/ws"},
		{"GET", "/ws/ssh"},
		{"GET", "/api/k8s/hosts/h-123/sftp/list"},
		{"GET", "/api/k8s/hosts/h-123/sftp/read"},
		{"GET", "/api/k8s/hosts/h-123/sftp/download"},
		{"GET", "/api/agent/files/read"},
		{"GET", "/api/agent/files/download"},
		{"GET", "/api/agent/files/raw"},
	} {
		if w := doRequest(r, c.method, c.path, ro); w.Code != http.StatusForbidden {
			t.Fatalf("只读账号 %s %s 应 403, 实际 %d", c.method, c.path, w.Code)
		}
	}
	if w := doRequest(r, "POST", "/api/k8s/deployment/scale", "Bearer test-static-token"); w.Code != http.StatusOK {
		t.Fatalf("管理员写操作应 200, 实际 %d", w.Code)
	}
	if w := doRequest(r, "GET", "/api/k8s/dump/download", "Bearer test-static-token"); w.Code != http.StatusOK {
		t.Fatalf("管理员下载 dump 应 200, 实际 %d", w.Code)
	}
	for auth, want := range map[string]string{ro: `"readonly":true`, "Bearer test-static-token": `"readonly":false`} {
		if w := doRequest(r, "GET", "/api/k8s/dump/list", auth); !strings.Contains(w.Body.String(), want) {
			t.Fatalf("IsReadonly: auth=%q body=%s, want %s", auth[:12], w.Body.String(), want)
		}
	}
}

func TestPlatformAuditMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldToken := config.AdminToken
	config.AdminToken = "test-static-token"
	t.Cleanup(func() { config.AdminToken = oldToken })
	oldRT := service.GetHARuntime()
	service.SetHARuntime(nil)
	t.Cleanup(func() { service.SetHARuntime(oldRT) })

	auditFile := filepath.Join(t.TempDir(), "audit.jsonl")
	service.InitPlatformAudit(auditFile)

	r := gin.New()
	r.Use(TokenAuth())
	r.Use(PlatformAuditMiddleware())
	r.POST("/api/k8s/workload/scale", func(c *gin.Context) {
		var payload map[string]interface{}
		if err := c.ShouldBindJSON(&payload); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"msg": "ok", "data": payload["name"]})
	})

	req := httptest.NewRequest("POST", "/api/k8s/workload/scale", strings.NewReader(`{"kind":"statefulset","name":"redis","namespace":"prod","replicas":2}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-static-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}

	total, items := service.PlatformAudit.List("redis", "POST", "StatefulSet", 1, 10)
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected 1 audit entry, got total=%d items=%+v", total, items)
	}
	if items[0].Action != "扩缩容工作负载" || items[0].Namespace != "prod" || items[0].Name != "redis" || items[0].Status != 200 {
		t.Errorf("unexpected audit entry: %+v", items[0])
	}
}

func TestPlatformAuditMiddleware_LoginActorAndClusterSnapshot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldToken := config.AdminToken
	config.AdminToken = "test-static-token"
	t.Cleanup(func() { config.AdminToken = oldToken })
	oldRT := service.GetHARuntime()
	service.SetHARuntime(nil)
	t.Cleanup(func() { service.SetHARuntime(oldRT) })

	auditFile := filepath.Join(t.TempDir(), "audit.jsonl")
	service.InitPlatformAudit(auditFile)

	r := gin.New()
	r.Use(TokenAuth())
	r.Use(PlatformAuditMiddleware())
	r.POST("/api/login", func(c *gin.Context) {
		var body map[string]string
		_ = c.ShouldBindJSON(&body)
		c.JSON(http.StatusUnauthorized, gin.H{"msg": "bad", "user": body["username"]})
	})
	r.POST("/api/k8s/deployment/UpdateDeploymentHostAlias", func(c *gin.Context) {
		var body map[string]any
		_ = c.ShouldBindJSON(&body)
		c.JSON(http.StatusOK, gin.H{"cluster": body["Cluster"]})
	})

	reqLogin := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"zhangsan","password":"bad"}`))
	reqLogin.Header.Set("Content-Type", "application/json")
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, reqLogin)

	reqAlias := httptest.NewRequest("POST", "/api/k8s/deployment/UpdateDeploymentHostAlias", strings.NewReader(`{"Cluster":"qatest","namespace":"app","deployment_name":"web"}`))
	reqAlias.Header.Set("Content-Type", "application/json")
	reqAlias.Header.Set("Authorization", "Bearer test-static-token")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, reqAlias)
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w2.Code)
	}

	_, items := service.PlatformAudit.List("", "", "", 1, 10)
	if len(items) != 2 {
		t.Fatalf("expected 2 audit entries, got %d", len(items))
	}
	if items[0].Cluster != "qatest" || items[0].Actor != "admin" || items[0].UserID != "legacy-admin" {
		t.Fatalf("unexpected write audit entry: %+v", items[0])
	}
	if items[1].Path != "/api/login" || items[1].Actor != "zhangsan" {
		t.Fatalf("login audit must capture attempted username instead of hardcoding admin: %+v", items[1])
	}
}

func TestRBAC_RoutePolicyEnforcement(t *testing.T) {
	gin.SetMode(gin.TestMode)

	roleMap := make(map[string][]string)
	for _, s := range store.BuiltinRoleCatalog() {
		roleMap[s.ID] = s.Permissions
	}

	platformViewer := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-pv", Username: "pv", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b1", RoleID: "role-platform-viewer", ScopeType: store.ScopePlatform}},
		roleMap,
	)
	auditViewer := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-av", Username: "av", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b1b", RoleID: "role-audit-viewer", ScopeType: store.ScopePlatform}},
		roleMap,
	)
	clusterViewerTST1 := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-cv", Username: "cv", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b2", RoleID: "role-cluster-viewer", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true}},
		roleMap,
	)
	nsViewerDev := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-nv", Username: "nv", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b3", RoleID: "role-namespace-viewer", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"dev"}}},
		roleMap,
	)
	clusterAdminTST1 := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-ca", Username: "ca", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b4", RoleID: "role-cluster-admin", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true}},
		roleMap,
	)

	var currentPrincipal *store.Principal
	r := gin.New()
	r.Use(func(c *gin.Context) {
		SetPrincipal(c, currentPrincipal)
		if !AuthorizeRoute(c, currentPrincipal) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	})
	okHandler := func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) }
	r.GET("/api/iam/users", okHandler)
	r.POST("/api/iam/users", okHandler)
	r.GET("/api/k8s/hosts", okHandler)
	r.GET("/api/k8s/node/all", okHandler)
	r.POST("/api/k8s/node/cordon", okHandler)
	r.GET("/api/k8s/namespaces", okHandler)
	r.GET("/api/k8s/pods", okHandler)
	r.POST("/api/k8s/pod/del", okHandler)
	r.GET("/api/k8s/secret/value", okHandler)
	r.GET("/api/k8s/vm/node_range", okHandler)
	r.GET("/api/k8s/vm/workload_range", okHandler)
	r.GET("/api/k8s/apm/application", okHandler)
	r.GET("/api/alerts/active", okHandler)
	r.POST("/api/agent/chat", okHandler)
	r.GET("/api/agent/providers", okHandler)

	cases := []struct {
		name      string
		principal *store.Principal
		method    string
		path      string
		body      string
		wantCode  int
	}{
		{"platform-viewer reads iam users", platformViewer, "GET", "/api/iam/users", "", 200},
		{"platform-viewer cannot create iam user", platformViewer, "POST", "/api/iam/users", `{}`, 403},
		{"platform-viewer blocked from pods", platformViewer, "GET", "/api/k8s/pods?cluster=TST-1", "", 403},
		{"platform-viewer blocked from nodes", platformViewer, "GET", "/api/k8s/node/all?cluster=TST-1", "", 403},
		{"platform-viewer blocked from alerts", platformViewer, "GET", "/api/alerts/active", "", 403},
		{"platform-viewer allowed agent chat by default", platformViewer, "POST", "/api/agent/chat", `{}`, 200},
		{"audit-viewer blocked from agent chat", auditViewer, "POST", "/api/agent/chat", `{}`, 403},

		{"cluster-viewer reads TST-1 pods", clusterViewerTST1, "GET", "/api/k8s/pods?cluster=TST-1", "", 200},
		{"cluster-viewer blocked from qatest pods", clusterViewerTST1, "GET", "/api/k8s/pods?cluster=qatest", "", 403},
		{"cluster-viewer reads TST-1 nodes", clusterViewerTST1, "GET", "/api/k8s/node/all?cluster=TST-1", "", 200},
		{"cluster-viewer cannot cordon node", clusterViewerTST1, "POST", "/api/k8s/node/cordon", `{"cluster":"TST-1"}`, 403},
		{"cluster-viewer cannot read secret value", clusterViewerTST1, "GET", "/api/k8s/secret/value?cluster=TST-1&namespace=default", "", 403},
		{"cluster-viewer blocked from hosts", clusterViewerTST1, "GET", "/api/k8s/hosts", "", 403},
		{"cluster-viewer allowed agent chat on TST-1", clusterViewerTST1, "POST", "/api/agent/chat", `{"cluster":"TST-1"}`, 200},
		{"cluster-viewer blocked from agent chat on qatest", clusterViewerTST1, "POST", "/api/agent/chat", `{"cluster":"qatest"}`, 403},
		{"cluster-viewer reads alerts", clusterViewerTST1, "GET", "/api/alerts/active", "", 200},

		{"ns-viewer reads dev pods", nsViewerDev, "GET", "/api/k8s/pods?cluster=TST-1&namespace=dev", "", 200},
		{"ns-viewer blocked from kube-system pods", nsViewerDev, "GET", "/api/k8s/pods?cluster=TST-1&namespace=kube-system", "", 403},
		{"ns-viewer lists namespaces on TST-1", nsViewerDev, "GET", "/api/k8s/namespaces?cluster=TST-1", "", 200},
		{"ns-viewer reads dev workload_range", nsViewerDev, "GET", "/api/k8s/vm/workload_range?cluster=TST-1&namespace=dev", "", 200},
		{"ns-viewer blocked from node_range", nsViewerDev, "GET", "/api/k8s/vm/node_range?cluster=TST-1", "", 403},
		{"ns-viewer reads dev apm application", nsViewerDev, "GET", "/api/k8s/apm/application?app_id=TST-1:dev:Deployment:web", "", 200},
		{"ns-viewer blocked from prod apm application", nsViewerDev, "GET", "/api/k8s/apm/application?app_id=TST-1:prod:Deployment:web", "", 403},
		{"ns-viewer cannot delete pod", nsViewerDev, "POST", "/api/k8s/pod/del", `{"cluster":"TST-1","namespace":"dev"}`, 403},

		{"cluster-admin chats with agent", clusterAdminTST1, "POST", "/api/agent/chat", `{"message":"hi"}`, 200},
		{"cluster-admin lists providers for chat", clusterAdminTST1, "GET", "/api/agent/providers", "", 200},
	}

	for _, tc := range cases {
		currentPrincipal = tc.principal
		var req *http.Request
		if tc.body != "" {
			req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
		} else {
			req = httptest.NewRequest(tc.method, tc.path, nil)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.wantCode {
			t.Errorf("%s (%s %s): got %d, want %d", tc.name, tc.method, tc.path, w.Code, tc.wantCode)
		}
	}
}

type middleStubIAMRepo struct {
	mu       sync.Mutex
	users    map[string]*store.UserRecord
	sessions map[string]*store.SessionRecord
	tokens   map[string]*store.APITokenRecord
	roles    map[string][]string
	bindings map[string][]store.UserRoleBinding
}

func (m *middleStubIAMRepo) EnsureBuiltinCatalog(_ context.Context) error { return nil }
func (m *middleStubIAMRepo) EnsureInitialAdmin(_ context.Context, _, _ string) (*store.UserRecord, bool, error) {
	return nil, false, nil
}
func (m *middleStubIAMRepo) ListUsers(_ context.Context, _ store.UserFilter) ([]store.UserSummary, int, error) {
	return nil, 0, nil
}
func (m *middleStubIAMRepo) GetUserByID(_ context.Context, id string) (*store.UserRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u, ok := m.users[id]; ok {
		cp := *u
		return &cp, nil
	}
	return nil, store.ErrNotFound
}
func (m *middleStubIAMRepo) GetUserByUsername(_ context.Context, _ string) (*store.UserRecord, error) {
	return nil, store.ErrNotFound
}
func (m *middleStubIAMRepo) CreateUser(_ context.Context, _ *store.UserRecord) error { return nil }
func (m *middleStubIAMRepo) UpdateUser(_ context.Context, _, _, _, _ string, _, _ bool) error {
	return nil
}
func (m *middleStubIAMRepo) UpdateUserStatus(_ context.Context, _, _ string) error { return nil }
func (m *middleStubIAMRepo) UpdateUserPassword(_ context.Context, _, _ string, _, _ bool) error {
	return nil
}
func (m *middleStubIAMRepo) RecordLoginSuccess(_ context.Context, _, _ string, _ time.Time) error {
	return nil
}
func (m *middleStubIAMRepo) RecordLoginFailure(_ context.Context, _ string, _ int, _ time.Duration, _ time.Time) (int, *time.Time, error) {
	return 0, nil, nil
}
func (m *middleStubIAMRepo) BumpTokenVersion(_ context.Context, _ string) (int64, error) {
	return 1, nil
}
func (m *middleStubIAMRepo) DeleteUser(_ context.Context, _ string) error        { return nil }
func (m *middleStubIAMRepo) ListRoles(_ context.Context) ([]store.Role, error)  { return nil, nil }
func (m *middleStubIAMRepo) GetRoleByID(_ context.Context, _ string) (*store.Role, error) {
	return nil, store.ErrNotFound
}
func (m *middleStubIAMRepo) GetRoleByCode(_ context.Context, _ string) (*store.Role, error) {
	return nil, store.ErrNotFound
}
func (m *middleStubIAMRepo) CreateRole(_ context.Context, _ *store.Role) error { return nil }
func (m *middleStubIAMRepo) UpdateRole(_ context.Context, _, _, _, _ string, _ []string) error {
	return nil
}
func (m *middleStubIAMRepo) DeleteRole(_ context.Context, _ string) error { return nil }
func (m *middleStubIAMRepo) ListUserBindings(_ context.Context, uid string) ([]store.UserRoleBinding, error) {
	return m.bindings[uid], nil
}
func (m *middleStubIAMRepo) ReplaceUserBindings(_ context.Context, _ string, _ []store.UserRoleBinding) error {
	return nil
}
func (m *middleStubIAMRepo) ResolvePrincipal(_ context.Context, uid string) (*store.Principal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[uid]
	if !ok {
		return nil, store.ErrNotFound
	}
	return store.BuildPrincipalFromBindings(u.UserSummary, m.bindings[uid], m.roles), nil
}
func (m *middleStubIAMRepo) CreateSession(_ context.Context, s *store.SessionRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.ID == "" {
		s.ID = fmt.Sprintf("sess-%d", len(m.sessions)+1)
	}
	cp := *s
	m.sessions[s.ID] = &cp
	return nil
}
func (m *middleStubIAMRepo) GetSessionByID(_ context.Context, id string) (*store.SessionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		cp := *s
		return &cp, nil
	}
	return nil, store.ErrNotFound
}
func (m *middleStubIAMRepo) GetSessionByTokenHash(_ context.Context, h string) (*store.SessionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.TokenHash == h {
			cp := *s
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
func (m *middleStubIAMRepo) ListUserSessions(_ context.Context, _, _ string) ([]store.SessionRecord, error) {
	return nil, nil
}
func (m *middleStubIAMRepo) TouchSession(_ context.Context, _ string, _ time.Time) error { return nil }
func (m *middleStubIAMRepo) RevokeSession(_ context.Context, sid, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[sid]; ok {
		now := time.Now().UTC()
		s.RevokedAt = &now
		return nil
	}
	return store.ErrNotFound
}
func (m *middleStubIAMRepo) RevokeUserSessions(_ context.Context, uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, s := range m.sessions {
		if s.UserID == uid {
			s.RevokedAt = &now
		}
	}
	return nil
}
func (m *middleStubIAMRepo) CreateAPIToken(_ context.Context, tok *store.APITokenRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tok.ID == "" {
		tok.ID = fmt.Sprintf("pat-%d", len(m.tokens)+1)
	}
	cp := *tok
	m.tokens[tok.TokenHash] = &cp
	return nil
}
func (m *middleStubIAMRepo) GetAPITokenByID(_ context.Context, id string) (*store.APITokenRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, tok := range m.tokens {
		if tok.ID == id {
			cp := *tok
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
func (m *middleStubIAMRepo) GetAPITokenByHash(_ context.Context, h string) (*store.APITokenRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tok, ok := m.tokens[h]; ok {
		cp := *tok
		return &cp, nil
	}
	return nil, store.ErrNotFound
}
func (m *middleStubIAMRepo) ListAPITokens(_ context.Context, _ string) ([]store.APITokenRecord, error) {
	return nil, nil
}
func (m *middleStubIAMRepo) TouchAPIToken(_ context.Context, _ string, _ time.Time) error { return nil }
func (m *middleStubIAMRepo) RevokeAPIToken(_ context.Context, id, uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, tok := range m.tokens {
		if tok.ID == id && (uid == "" || tok.UserID == uid) {
			now := time.Now().UTC()
			tok.RevokedAt = &now
			return nil
		}
	}
	return store.ErrNotFound
}
func (m *middleStubIAMRepo) DeleteExpiredSessions(_ context.Context, _, _ time.Time) (int64, error) {
	return 0, nil
}
func (m *middleStubIAMRepo) DeleteExpiredAPITokens(_ context.Context, _, _ time.Time) (int64, error) {
	return 0, nil
}

func TestTokenAuth_HARedisTicketAndBreakglass(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	roleMap := map[string][]string{}
	for _, s := range store.BuiltinRoleCatalog() {
		roleMap[s.ID] = s.Permissions
	}
	stub := &middleStubIAMRepo{
		users: map[string]*store.UserRecord{
			"u-1": {UserSummary: store.UserSummary{ID: "u-1", Username: "dev", Status: store.UserStatusActive, TokenVersion: 1}},
		},
		sessions: make(map[string]*store.SessionRecord),
		tokens:   make(map[string]*store.APITokenRecord),
		roles:    roleMap,
		bindings: map[string][]store.UserRoleBinding{
			"u-1": {{ID: "b1", UserID: "u-1", RoleID: "role-cluster-viewer", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true}},
		},
	}

	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: stub})
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{BreakglassToken: "emergency-tok"}})
	t.Cleanup(func() {
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
	})

	rawSess, _, err := service.CreateSessionForUser(context.Background(), stub.users["u-1"], "127.0.0.1", "ua")
	if err != nil {
		t.Fatalf("CreateSessionForUser failed: %v", err)
	}
	p, err := service.AuthenticateToken(context.Background(), rawSess)
	if err != nil || p == nil {
		t.Fatalf("AuthenticateToken failed: %v", err)
	}
	tk, _, err := service.IssueAuthTicket(context.Background(), p, "/ws/log")
	if err != nil {
		t.Fatalf("IssueAuthTicket failed: %v", err)
	}

	r := gin.New()
	r.Use(TokenAuth())
	r.GET("/api/k8s/pods", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"user": GetPrincipal(c).User.Username}) })
	r.GET("/ws/log", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	r.GET("/ws/ssh", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })

	// 1. Bearer session on authorized route -> 200
	if w := doRequest(r, "GET", "/api/k8s/pods?cluster=TST-1", "Bearer "+rawSess); w.Code != http.StatusOK {
		t.Fatalf("expected 200 with session bearer, got %d", w.Code)
	}
	// 2. ?token=<session> in HA mode rejected -> 401
	if w := doRequest(r, "GET", "/ws/log?cluster=TST-1&token="+rawSess, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for raw session in query under HA mode, got %d", w.Code)
	}
	// 3. ?token=<breakglass> accepted -> 200
	if w := doRequest(r, "GET", "/ws/ssh?token=emergency-tok", ""); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for breakglass query token, got %d", w.Code)
	}
	// 4. Ticket single-use & path match
	if w := doRequest(r, "GET", "/ws/ssh?ticket="+tk, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("mismatched ticket path must return 401, got %d", w.Code)
	}
	tk2, _, _ := service.IssueAuthTicket(context.Background(), p, "/ws/log")
	if w := doRequest(r, "GET", "/ws/log?cluster=TST-1&ticket="+tk2, ""); w.Code != http.StatusOK {
		t.Fatalf("valid ticket on /ws/log should return 200, got %d", w.Code)
	}
	if w := doRequest(r, "GET", "/ws/log?cluster=TST-1&ticket="+tk2, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("reused GETDEL ticket must return 401, got %d", w.Code)
	}
}

func TestRBAC_ClusterAllNamespacesFalseAndRouteAlignments(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origClients := service.K8s.ClientMap
	origConfs := service.K8s.KubeConfMap
	t.Cleanup(func() {
		service.K8s.ClientMap = origClients
		service.K8s.KubeConfMap = origConfs
		service.K8s.SetDefaultClusterForTest("")
	})
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": {}, "PROD": {}}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "a", "PROD": "b"}
	service.K8s.SetDefaultClusterForTest("TST-1")

	roleMap := make(map[string][]string)
	for _, s := range store.BuiltinRoleCatalog() {
		roleMap[s.ID] = s.Permissions
	}

	// cluster-admin with AllNamespaces=false must NOT get namespace permissions
	clusterAdminNoNS := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-ca-nons", Username: "ca-nons", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b1", RoleID: "role-cluster-admin", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: false}},
		roleMap,
	)
	clusterAdminFull := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-ca-full", Username: "ca-full", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b2", RoleID: "role-cluster-admin", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true}},
		roleMap,
	)
	clusterViewerTST1 := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-cv-tst1", Username: "cv-tst1", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b3", RoleID: "role-cluster-viewer", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true}},
		roleMap,
	)
	prodObs := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-prod-obs", Username: "prod-obs", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b4", RoleID: "role-cluster-admin", ScopeType: store.ScopeCluster, Cluster: "PROD", AllNamespaces: true}},
		roleMap,
	)
	platAdmin := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-plat", Username: "plat", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b5", RoleID: "role-platform-admin", ScopeType: store.ScopePlatform}},
		roleMap,
	)

	var currentPrincipal *store.Principal
	r := gin.New()
	r.Use(func(c *gin.Context) {
		SetPrincipal(c, currentPrincipal)
		if !AuthorizeRoute(c, currentPrincipal) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	})
	okHandler := func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) }
	r.GET("/api/k8s/node/all", okHandler)
	r.GET("/api/k8s/pods", okHandler)
	r.POST("/api/k8s/pod/del", okHandler)
	r.GET("/api/k8s/dump/test", okHandler)
	r.GET("/api/k8s/grafana/status", okHandler)
	r.GET("/api/k8s/grafana/dashboards", okHandler)
	r.GET("/api/k8s/apm/settings", okHandler)
	r.PUT("/api/k8s/apm/settings", okHandler)
	r.DELETE("/api/k8s/apm/settings", okHandler)
	r.POST("/api/k8s/apm/settings/test", okHandler)
	r.PUT("/api/k8s/coroot/settings", okHandler)
	r.GET("/api/iam/clusters", okHandler)
	r.GET("/api/iam/namespaces", okHandler)
	r.POST("/api/agent/chat", okHandler)
	r.GET("/api/agent/sessions", okHandler)

	nsViewerTST1 := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-nv-tst1", Username: "nv-tst1", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b6", RoleID: "role-namespace-viewer", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"payments"}}},
		roleMap,
	)
	platViewer := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-pv", Username: "pv", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b7", RoleID: "role-platform-viewer", ScopeType: store.ScopePlatform}},
		roleMap,
	)
	auditViewer := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-av", Username: "av", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{ID: "b8", RoleID: "role-audit-viewer", ScopeType: store.ScopePlatform}},
		roleMap,
	)

	cases := []struct {
		name      string
		principal *store.Principal
		method    string
		path      string
		wantCode  int
	}{
		// cluster-admin（all_namespaces=false）仅允许集群级路由，禁止越权访问命名空间路由
		{"cluster-admin all_namespaces=false allows cluster nodes", clusterAdminNoNS, "GET", "/api/k8s/node/all?cluster=TST-1", 200},
		{"cluster-admin all_namespaces=false denies pods", clusterAdminNoNS, "GET", "/api/k8s/pods?cluster=TST-1&namespace=default", 403},
		{"cluster-admin all_namespaces=false denies pod delete", clusterAdminNoNS, "POST", "/api/k8s/pod/del?cluster=TST-1&namespace=default", 403},
		// /api/k8s/dump/test 要求命名空间级 oom.manage 权限
		{"cluster-viewer denied GET /api/k8s/dump/test", clusterViewerTST1, "GET", "/api/k8s/dump/test?cluster=TST-1", 403},
		{"cluster-admin with all_namespaces=true allowed GET /api/k8s/dump/test", clusterAdminFull, "GET", "/api/k8s/dump/test?cluster=TST-1", 200},
		// Grafana AllowAnyCluster=false 拦截仅授权 PROD 的用户在默认集群 TST-1 上的请求
		{"prod-only user denied grafana status", prodObs, "GET", "/api/k8s/grafana/status", 403},
		{"prod-only user denied grafana dashboards", prodObs, "GET", "/api/k8s/grafana/dashboards", 403},
		{"tst1 cluster-admin allowed grafana status", clusterAdminFull, "GET", "/api/k8s/grafana/status", 200},
		// APM/Coroot 设置接口通过 AltPlatformPerms 允许 agent.settings.manage 放行
		{"platform-admin allowed GET apm settings", platAdmin, "GET", "/api/k8s/apm/settings", 200},
		{"platform-admin allowed PUT apm settings", platAdmin, "PUT", "/api/k8s/apm/settings", 200},
		{"platform-admin allowed DELETE apm settings", platAdmin, "DELETE", "/api/k8s/apm/settings", 200},
		{"platform-admin allowed POST apm settings test", platAdmin, "POST", "/api/k8s/apm/settings/test", 200},
		{"platform-admin allowed PUT coroot settings", platAdmin, "PUT", "/api/k8s/coroot/settings", 200},
		{"cluster-viewer denied PUT apm settings", clusterViewerTST1, "PUT", "/api/k8s/apm/settings", 403},
		// /api/iam/{clusters,namespaces} 强制校验 platform 级 iam.read 权限
		{"platform-admin allowed GET /api/iam/clusters", platAdmin, "GET", "/api/iam/clusters", 200},
		{"platform-admin allowed GET /api/iam/namespaces", platAdmin, "GET", "/api/iam/namespaces?cluster=PROD", 200},
		{"cluster-admin denied GET /api/iam/clusters", clusterAdminFull, "GET", "/api/iam/clusters", 403},
		// 多作用域 agent.chat：platform-viewer / cluster-viewer / namespace-viewer 均可访问知微台；audit-viewer 拒绝；跨集群/跨命名空间拒绝
		{"platform-viewer allowed POST /api/agent/chat", platViewer, "POST", "/api/agent/chat", 200},
		{"cluster-viewer allowed POST /api/agent/chat on TST-1", clusterViewerTST1, "POST", "/api/agent/chat?cluster=TST-1", 200},
		{"cluster-viewer denied POST /api/agent/chat on PROD", clusterViewerTST1, "POST", "/api/agent/chat?cluster=PROD", 403},
		{"namespace-viewer allowed GET /api/agent/sessions", nsViewerTST1, "GET", "/api/agent/sessions", 200},
		{"namespace-viewer allowed POST /api/agent/chat on TST-1/payments", nsViewerTST1, "POST", "/api/agent/chat?cluster=TST-1&namespace=payments", 200},
		{"namespace-viewer denied POST /api/agent/chat on TST-1/kube-system", nsViewerTST1, "POST", "/api/agent/chat?cluster=TST-1&namespace=kube-system", 403},
		{"namespace-viewer denied POST /api/agent/chat on PROD", nsViewerTST1, "POST", "/api/agent/chat?cluster=PROD", 403},
		{"audit-viewer denied POST /api/agent/chat", auditViewer, "POST", "/api/agent/chat", 403},
	}

	for _, tc := range cases {
		currentPrincipal = tc.principal
		req := httptest.NewRequest(tc.method, tc.path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.wantCode {
			t.Errorf("%s (%s %s): got %d, want %d", tc.name, tc.method, tc.path, w.Code, tc.wantCode)
		}
	}
}

func TestTokenAuth_MustChangePasswordEnforcement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	roleMap := map[string][]string{}
	for _, s := range store.BuiltinRoleCatalog() {
		roleMap[s.ID] = s.Permissions
	}
	stub := &middleStubIAMRepo{
		users: map[string]*store.UserRecord{
			"u-mcp": {UserSummary: store.UserSummary{
				ID:                 "u-mcp",
				Username:           "firstlogin",
				Status:             store.UserStatusActive,
				IsSuperAdmin:       true,
				MustChangePassword: true,
				TokenVersion:       1,
			}},
		},
		sessions: make(map[string]*store.SessionRecord),
		tokens:   make(map[string]*store.APITokenRecord),
		roles:    roleMap,
		bindings: map[string][]store.UserRoleBinding{},
	}

	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: stub})
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{BreakglassToken: "emergency-tok"}})
	t.Cleanup(func() {
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
	})

	rawSess, _, err := service.CreateSessionForUser(context.Background(), stub.users["u-mcp"], "127.0.0.1", "ua")
	if err != nil {
		t.Fatalf("CreateSessionForUser failed: %v", err)
	}
	rawPAT := service.PATTokenPrefix + "mustchangepat123456789012345678"
	_ = stub.CreateAPIToken(context.Background(), &store.APITokenRecord{
		ID:        "pat-mcp",
		UserID:    "u-mcp",
		Name:      "mcp-pat",
		TokenHash: store.HashToken(rawPAT),
	})

	r := gin.New()
	r.Use(TokenAuth())
	okHandler := func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) }
	r.GET("/api/auth/me", okHandler)
	r.PUT("/api/auth/password", okHandler)
	r.POST("/api/auth/logout", okHandler)
	r.POST("/api/auth/tokens", okHandler)
	r.POST("/api/auth/ticket", okHandler)
	r.GET("/api/k8s/clusters", okHandler)
	r.GET("/ws/log", okHandler)

	// Allowed self-service routes on session
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/auth/me"},
		{"PUT", "/api/auth/password"},
		{"POST", "/api/auth/logout"},
	} {
		if w := doRequest(r, tc.method, tc.path, "Bearer "+rawSess); w.Code != http.StatusOK {
			t.Fatalf("MustChangePassword session should allow %s %s (200), got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// Blocked routes on session -> 403 MUST_CHANGE_PASSWORD (never 401!)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/k8s/clusters"},
		{"POST", "/api/auth/tokens"},
		{"POST", "/api/auth/ticket"},
		{"GET", "/ws/log"},
	} {
		w := doRequest(r, tc.method, tc.path, "Bearer "+rawSess)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"MUST_CHANGE_PASSWORD"`) {
			t.Fatalf("MustChangePassword session must return 403 MUST_CHANGE_PASSWORD on %s %s, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// PAT must be rejected with 403 even on /api/auth/me
	if w := doRequest(r, "GET", "/api/auth/me", "Bearer "+rawPAT); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"MUST_CHANGE_PASSWORD"`) {
		t.Fatalf("PAT when MustChangePassword=true must return 403 MUST_CHANGE_PASSWORD, got %d (%s)", w.Code, w.Body.String())
	}

	// Break-glass bypasses MustChangePassword
	if w := doRequest(r, "GET", "/api/k8s/clusters", "Bearer emergency-tok"); w.Code != http.StatusOK {
		t.Fatalf("Break-glass must bypass MustChangePassword, got %d", w.Code)
	}
}
