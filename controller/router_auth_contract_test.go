package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// TestMain 给管理员账号设定固定口令：默认值为空，仅在 ApplyAuthConfig 时随机生成，登录类用例需要确定值。
func TestMain(m *testing.M) {
	config.AdminPwd = "123456"
	os.Exit(m.Run())
}

// TestAllRegisteredRoutesCoveredByAuthBoundary 确保 InitApiRouter 注册的每一条路由都落在
// middle.IsAPIPath 鉴权边界之内（或为显式登记的免鉴权探活端点），且 100% 路由均已登记于
// middle.PublicAPIPaths 或 middle.RoutePolicies（零裸奔路由）。
func TestAllRegisteredRoutesCoveredByAuthBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	t.Cleanup(func() { service.Agent = savedAgent })
	service.InitAgentService(&config.AgentConfig{
		Enabled:    true,
		SidecarURL: "http://127.0.0.1:19192",
	})

	r := gin.New()
	Router.InitApiRouter(r)

	allowedNonAPI := map[string]bool{
		"/testapi": true, // Docker HEALTHCHECK 探活端点
		"/healthz": true, // K8s liveness 探活
		"/readyz":  true, // K8s readiness 探活
	}
	mainOnlyPaths := map[string]bool{
		"/ws":     true, // Pod 终端 WebSocket（注册在 main.go）
		"/ws/ssh": true, // 主机 SSH 终端 WebSocket（注册在 main.go）
	}

	publicSet := make(map[string]bool)
	for _, p := range middle.PublicAPIPaths() {
		publicSet[p] = true
	}

	routes := r.Routes()
	if len(routes) == 0 {
		t.Fatal("InitApiRouter 未注册任何路由")
	}
	registeredPaths := make(map[string]bool, len(routes))
	registeredMethodPaths := make(map[string]bool, len(routes)+2)
	hasAgentMCP := false
	hasAgentChat := false
	for _, rt := range routes {
		registeredPaths[rt.Path] = true
		registeredMethodPaths[rt.Method+" "+rt.Path] = true
		if rt.Path == "/api/agent/mcp" {
			hasAgentMCP = true
		}
		if rt.Path == "/api/agent/chat" {
			hasAgentChat = true
		}
		if !middle.IsAPIPath(rt.Path) && !allowedNonAPI[rt.Path] {
			t.Errorf("路由 %s %s 未挂在 /api/ 或 /ws 下，将被 middle.TokenAuth 当作公开静态资源放行！", rt.Method, rt.Path)
		}
		if !publicSet[rt.Path] {
			if _, ok := middle.LookupRoutePolicy(rt.Method, rt.Path); !ok {
				t.Errorf("路由 %s %s 既不在 PublicAPIPaths 中也未登记到 middle.RoutePolicies！", rt.Method, rt.Path)
			}
		}
	}
	for mp := range mainOnlyPaths {
		registeredMethodPaths["GET "+mp] = true
		if _, ok := middle.LookupRoutePolicy(http.MethodGet, mp); !ok {
			t.Errorf("main.go WebSocket 路由 GET %s 未登记到 middle.RoutePolicies！", mp)
		}
	}

	if !hasAgentMCP || !hasAgentChat {
		t.Fatalf("InitApiRouter 未覆盖全部 /api/agent/* 路由 (mcp=%v chat=%v)", hasAgentMCP, hasAgentChat)
	}

	for _, p := range middle.PublicAPIPaths() {
		if !registeredPaths[p] {
			t.Errorf("middle.publicPaths 登记了未在 InitApiRouter 注册的路径 %q", p)
		}
	}
	for _, p := range middle.ReadonlyDeniedGETPaths() {
		if !registeredPaths[p] && !mainOnlyPaths[p] {
			t.Errorf("middle.readonlyDeniedGET 登记了未匹配任何真实路由的路径模板 %q", p)
		}
	}
	for _, rp := range middle.RoutePolicies() {
		if !registeredMethodPaths[rp.Method+" "+rp.Path] {
			t.Errorf("middle.RoutePolicies 登记了未匹配任何真实路由的策略 %s %s", rp.Method, rp.Path)
		}
	}
}

func TestReadonlyDeniedParameterizedSFTPRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldToken := config.AdminToken
	config.AdminToken = "test-admin-token"
	t.Cleanup(func() { config.AdminToken = oldToken })
	oldRT := service.GetHARuntime()
	service.SetHARuntime(nil)
	t.Cleanup(func() { service.SetHARuntime(oldRT) })

	savedAgent := service.Agent
	t.Cleanup(func() { service.Agent = savedAgent })
	service.InitAgentService(&config.AgentConfig{
		Enabled:    true,
		SidecarURL: "http://127.0.0.1:19192",
	})

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	roAuth := "Bearer " + config.ReadonlyToken()
	for _, target := range []string{
		"/api/k8s/hosts/h-test-1/sftp/list?path=/etc",
		"/api/k8s/hosts/h-test-1/sftp/read?path=/etc/hosts",
		"/api/k8s/hosts/h-test-1/sftp/download?path=/etc/hosts",
		"/api/agent/schedules/runs/sr-test-1/report",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", roAuth)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("只读账号访问 %s 应返回 403，实际 %d (body=%s)", target, w.Code, w.Body.String())
		}
	}
}

func TestHealthzAndReadyzEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldRT := service.GetHARuntime()
	oldMap := service.K8s.ClientMap
	t.Cleanup(func() {
		service.SetHARuntime(oldRT)
		service.K8s.ClientMap = oldMap
		service.K8s.SetDefaultClusterForTest("")
	})

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	// /healthz always 200
	wHealth := httptest.NewRecorder()
	r.ServeHTTP(wHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if wHealth.Code != http.StatusOK || !strings.Contains(wHealth.Body.String(), `"ok"`) {
		t.Fatalf("/healthz unexpected: code=%d body=%s", wHealth.Code, wHealth.Body.String())
	}

	// /readyz -> 503 when K8s client missing
	service.SetHARuntime(nil)
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{}
	service.K8s.SetDefaultClusterForTest("")
	wNotReady := httptest.NewRecorder()
	r.ServeHTTP(wNotReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if wNotReady.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz without K8s should return 503, got %d (%s)", wNotReady.Code, wNotReady.Body.String())
	}

	// /readyz -> 200 when K8s client + Redis ready
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	service.SetHARuntime(&service.HARuntime{Redis: rs})
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": {}}
	service.K8s.SetDefaultClusterForTest("TST-1")
	wReady := httptest.NewRecorder()
	r.ServeHTTP(wReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if wReady.Code != http.StatusOK || !strings.Contains(wReady.Body.String(), `"ready"`) {
		t.Fatalf("/readyz with K8s+Redis should return 200, got %d (%s)", wReady.Code, wReady.Body.String())
	}
}

type ctrlMemIAMRepo struct {
	mu       sync.Mutex
	seq      int
	users    map[string]*store.UserRecord
	roles    map[string]*store.Role
	bindings map[string][]store.UserRoleBinding
	sessions map[string]*store.SessionRecord
	tokens   map[string]*store.APITokenRecord
}

func newCtrlMemIAMRepo() *ctrlMemIAMRepo {
	r := &ctrlMemIAMRepo{
		users:    make(map[string]*store.UserRecord),
		roles:    make(map[string]*store.Role),
		bindings: make(map[string][]store.UserRoleBinding),
		sessions: make(map[string]*store.SessionRecord),
		tokens:   make(map[string]*store.APITokenRecord),
	}
	_ = r.EnsureBuiltinCatalog(context.Background())
	return r
}

func (r *ctrlMemIAMRepo) nextID(prefix string) string {
	r.seq++
	return fmt.Sprintf("%s-%d", prefix, r.seq)
}
func (r *ctrlMemIAMRepo) EnsureBuiltinCatalog(_ context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	for _, s := range store.BuiltinRoleCatalog() {
		perms := make([]string, len(s.Permissions))
		copy(perms, s.Permissions)
		r.roles[s.ID] = &store.Role{ID: s.ID, Code: s.Code, Name: s.Name, Description: s.Description, ScopeLevel: s.ScopeLevel, Builtin: true, Permissions: perms, CreatedAt: now, UpdatedAt: now}
	}
	return nil
}
func (r *ctrlMemIAMRepo) EnsureInitialAdmin(_ context.Context, username, passwordHash string) (*store.UserRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.users) > 0 {
		for _, u := range r.users {
			if u.Username == username {
				cp := *u
				return &cp, false, nil
			}
		}
		return nil, false, nil
	}
	now := time.Now().UTC()
	u := &store.UserRecord{
		UserSummary:  store.UserSummary{ID: r.nextID("u"), Username: username, DisplayName: "System Admin", Status: store.UserStatusActive, IsSuperAdmin: true, MustChangePassword: true, TokenVersion: 1, CreatedAt: now, UpdatedAt: now},
		PasswordHash: passwordHash,
	}
	r.users[u.ID] = u
	r.bindings[u.ID] = []store.UserRoleBinding{{ID: r.nextID("urb"), UserID: u.ID, RoleID: "role-super-admin", RoleCode: "super-admin", RoleName: "超级管理员", ScopeType: store.ScopePlatform, AllNamespaces: true, Namespaces: []string{}, CreatedAt: now}}
	cp := *u
	return &cp, true, nil
}
func (r *ctrlMemIAMRepo) ListUsers(_ context.Context, filter store.UserFilter) ([]store.UserSummary, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := make([]store.UserSummary, 0, len(r.users))
	for _, u := range r.users {
		if filter.Status != "" && u.Status != filter.Status {
			continue
		}
		all = append(all, u.UserSummary)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	return all, len(all), nil
}
func (r *ctrlMemIAMRepo) GetUserByID(_ context.Context, id string) (*store.UserRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if u, ok := r.users[id]; ok {
		cp := *u
		return &cp, nil
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemIAMRepo) GetUserByUsername(_ context.Context, username string) (*store.UserRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, u := range r.users {
		if u.Username == username {
			cp := *u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemIAMRepo) CreateUser(_ context.Context, user *store.UserRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, u := range r.users {
		if u.Username == user.Username {
			return store.ErrConflict
		}
	}
	if user.ID == "" {
		user.ID = r.nextID("u")
	}
	now := time.Now().UTC()
	user.CreatedAt = now
	user.UpdatedAt = now
	cp := *user
	r.users[user.ID] = &cp
	return nil
}
func (r *ctrlMemIAMRepo) UpdateUser(_ context.Context, id, dname, email, status string, isSuper, mustChange bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return store.ErrNotFound
	}
	u.DisplayName, u.Email, u.Status, u.IsSuperAdmin, u.MustChangePassword = dname, email, status, isSuper, mustChange
	u.UpdatedAt = time.Now().UTC()
	return nil
}
func (r *ctrlMemIAMRepo) UpdateUserStatus(_ context.Context, id, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return store.ErrNotFound
	}
	u.Status = status
	if status == store.UserStatusActive {
		u.FailedLoginCount = 0
		u.LockedUntil = nil
	}
	return nil
}
func (r *ctrlMemIAMRepo) UpdateUserPassword(_ context.Context, id, hash string, mustChange, bump bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return store.ErrNotFound
	}
	u.PasswordHash = hash
	u.MustChangePassword = mustChange
	if bump {
		u.TokenVersion++
	}
	return nil
}
func (r *ctrlMemIAMRepo) RecordLoginSuccess(_ context.Context, id, ip string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if u, ok := r.users[id]; ok {
		u.FailedLoginCount = 0
		u.LockedUntil = nil
		u.LastLoginIP = ip
		t := at.UTC()
		u.LastLoginAt = &t
	}
	return nil
}
func (r *ctrlMemIAMRepo) RecordLoginFailure(_ context.Context, id string, max int, dur time.Duration, at time.Time) (int, *time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return 0, nil, store.ErrNotFound
	}
	u.FailedLoginCount++
	if max > 0 && u.FailedLoginCount >= max && dur > 0 {
		t := at.UTC().Add(dur)
		u.LockedUntil = &t
		u.Status = store.UserStatusLocked
		return u.FailedLoginCount, &t, nil
	}
	return u.FailedLoginCount, nil, nil
}
func (r *ctrlMemIAMRepo) BumpTokenVersion(_ context.Context, id string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return 0, store.ErrNotFound
	}
	u.TokenVersion++
	return u.TokenVersion, nil
}
func (r *ctrlMemIAMRepo) DeleteUser(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.users[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.users, id)
	delete(r.bindings, id)
	return nil
}
func (r *ctrlMemIAMRepo) ListRoles(_ context.Context) ([]store.Role, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.Role, 0, len(r.roles))
	for _, rl := range r.roles {
		out = append(out, *rl)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, nil
}
func (r *ctrlMemIAMRepo) GetRoleByID(_ context.Context, id string) (*store.Role, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rl, ok := r.roles[id]; ok {
		cp := *rl
		return &cp, nil
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemIAMRepo) GetRoleByCode(_ context.Context, code string) (*store.Role, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rl := range r.roles {
		if rl.Code == code {
			cp := *rl
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemIAMRepo) CreateRole(_ context.Context, role *store.Role) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if role.ID == "" {
		role.ID = r.nextID("role")
	}
	cp := *role
	r.roles[role.ID] = &cp
	return nil
}
func (r *ctrlMemIAMRepo) UpdateRole(_ context.Context, id, name, desc, scope string, perms []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rl, ok := r.roles[id]
	if !ok {
		return store.ErrNotFound
	}
	if rl.Builtin {
		return store.ErrBuiltinImmutable
	}
	rl.Name, rl.Description, rl.ScopeLevel, rl.Permissions = name, desc, scope, perms
	return nil
}
func (r *ctrlMemIAMRepo) DeleteRole(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rl, ok := r.roles[id]
	if !ok {
		return store.ErrNotFound
	}
	if rl.Builtin {
		return store.ErrBuiltinImmutable
	}
	delete(r.roles, id)
	return nil
}
func (r *ctrlMemIAMRepo) ListUserBindings(_ context.Context, uid string) ([]store.UserRoleBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.UserRoleBinding, len(r.bindings[uid]))
	copy(out, r.bindings[uid])
	return out, nil
}
func (r *ctrlMemIAMRepo) ReplaceUserBindings(_ context.Context, uid string, bindings []store.UserRoleBinding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[uid]
	if !ok {
		return store.ErrNotFound
	}
	now := time.Now().UTC()
	out := make([]store.UserRoleBinding, 0, len(bindings))
	for _, b := range bindings {
		if b.ID == "" {
			b.ID = r.nextID("urb")
		}
		b.UserID = uid
		b.CreatedAt = now
		if rl, ok := r.roles[b.RoleID]; ok {
			b.RoleCode = rl.Code
			b.RoleName = rl.Name
		}
		out = append(out, b)
	}
	r.bindings[uid] = out
	u.TokenVersion++
	return nil
}
func (r *ctrlMemIAMRepo) ResolvePrincipal(_ context.Context, uid string) (*store.Principal, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[uid]
	if !ok {
		return nil, store.ErrNotFound
	}
	rm := make(map[string][]string, len(r.roles))
	for id, rl := range r.roles {
		rm[id] = rl.Permissions
	}
	return store.BuildPrincipalFromBindings(u.UserSummary, r.bindings[uid], rm), nil
}
func (r *ctrlMemIAMRepo) CreateSession(_ context.Context, s *store.SessionRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.ID == "" {
		s.ID = r.nextID("sess")
	}
	cp := *s
	r.sessions[s.ID] = &cp
	return nil
}
func (r *ctrlMemIAMRepo) GetSessionByID(_ context.Context, id string) (*store.SessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[id]; ok {
		cp := *s
		return &cp, nil
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemIAMRepo) GetSessionByTokenHash(_ context.Context, h string) (*store.SessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.sessions {
		if s.TokenHash == h {
			cp := *s
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemIAMRepo) ListUserSessions(_ context.Context, uid, cur string) ([]store.SessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	out := make([]store.SessionRecord, 0)
	for _, s := range r.sessions {
		if s.UserID == uid && s.RevokedAt == nil && s.ExpiresAt.After(now) {
			cp := *s
			cp.Current = cur != "" && s.ID == cur
			out = append(out, cp)
		}
	}
	return out, nil
}
func (r *ctrlMemIAMRepo) TouchSession(_ context.Context, _ string, _ time.Time) error { return nil }
func (r *ctrlMemIAMRepo) RevokeSession(_ context.Context, sid, uid string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[sid]
	if !ok || (uid != "" && s.UserID != uid) || s.RevokedAt != nil {
		return store.ErrNotFound
	}
	now := time.Now().UTC()
	s.RevokedAt = &now
	return nil
}
func (r *ctrlMemIAMRepo) RevokeUserSessions(_ context.Context, uid string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	for _, s := range r.sessions {
		if s.UserID == uid && s.RevokedAt == nil {
			t := now
			s.RevokedAt = &t
		}
	}
	return nil
}
func (r *ctrlMemIAMRepo) CreateAPIToken(_ context.Context, tok *store.APITokenRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tok.ID == "" {
		tok.ID = r.nextID("pat")
	}
	cp := *tok
	r.tokens[tok.ID] = &cp
	return nil
}
func (r *ctrlMemIAMRepo) GetAPITokenByID(_ context.Context, id string) (*store.APITokenRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tok, ok := r.tokens[id]; ok {
		cp := *tok
		return &cp, nil
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemIAMRepo) GetAPITokenByHash(_ context.Context, h string) (*store.APITokenRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, tok := range r.tokens {
		if tok.TokenHash == h {
			cp := *tok
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemIAMRepo) ListAPITokens(_ context.Context, uid string) ([]store.APITokenRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.APITokenRecord, 0)
	for _, tok := range r.tokens {
		if tok.UserID == uid && tok.RevokedAt == nil {
			out = append(out, *tok)
		}
	}
	return out, nil
}
func (r *ctrlMemIAMRepo) TouchAPIToken(_ context.Context, _ string, _ time.Time) error { return nil }
func (r *ctrlMemIAMRepo) RevokeAPIToken(_ context.Context, id, uid string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tok, ok := r.tokens[id]
	if !ok || (uid != "" && tok.UserID != uid) || tok.RevokedAt != nil {
		return store.ErrNotFound
	}
	now := time.Now().UTC()
	tok.RevokedAt = &now
	return nil
}
func (r *ctrlMemIAMRepo) DeleteExpiredSessions(_ context.Context, now, revokedBefore time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for id, s := range r.sessions {
		if s.ExpiresAt.Before(now) || (s.RevokedAt != nil && s.RevokedAt.Before(revokedBefore)) {
			delete(r.sessions, id)
			n++
		}
	}
	return n, nil
}
func (r *ctrlMemIAMRepo) DeleteExpiredAPITokens(_ context.Context, now, revokedBefore time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for id, tok := range r.tokens {
		if (tok.ExpiresAt != nil && tok.ExpiresAt.Before(now)) || (tok.RevokedAt != nil && tok.RevokedAt.Before(revokedBefore)) {
			delete(r.tokens, id)
			n++
		}
	}
	return n, nil
}

func doJSONReq(r *gin.Engine, method, path, bearer, body string) *httptest.ResponseRecorder {
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	} else {
		bodyReader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, bodyReader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestAuthAndIAMEndpointsEndToEnd(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	repo := newCtrlMemIAMRepo()
	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: repo})
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})
	t.Cleanup(func() {
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
	})

	if _, err := service.EnsureBootstrapAdmin(context.Background(), nil); err != nil {
		t.Fatalf("EnsureBootstrapAdmin failed: %v", err)
	}

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	// 1. Admin login -> token + expires_at + is_builtin + is_super_admin
	wLogin := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, config.AdminUser, config.AdminPwd))
	if wLogin.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", wLogin.Code, wLogin.Body.String())
	}
	var loginResp struct {
		Data struct {
			Token              string `json:"token"`
			ExpiresAt          string `json:"expires_at"`
			Role               string `json:"role"`
			MustChangePassword bool   `json:"must_change_password"`
			User               struct {
				ID           string `json:"id"`
				IsBuiltin    bool   `json:"is_builtin"`
				IsSuperAdmin bool   `json:"is_super_admin"`
			} `json:"user"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wLogin.Body.Bytes(), &loginResp)
	adminTok := loginResp.Data.Token
	if adminTok == "" || loginResp.Data.ExpiresAt == "" || !loginResp.Data.User.IsBuiltin || !loginResp.Data.User.IsSuperAdmin || !loginResp.Data.MustChangePassword {
		t.Fatalf("unexpected login response: %s", wLogin.Body.String())
	}

	// 1b. MustChangePassword blocks all non-self-service endpoints with 403 MUST_CHANGE_PASSWORD until password is changed
	if wMeInit := doJSONReq(r, http.MethodGet, "/api/auth/me", adminTok, ""); wMeInit.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/me must stay 200 before password change, got %d (%s)", wMeInit.Code, wMeInit.Body.String())
	}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/k8s/clusters", ""},
		{http.MethodGet, "/api/iam/roles", ""},
		{http.MethodPost, "/api/auth/tokens", `{"name":"early-pat","expires_in_days":7}`},
		{http.MethodPost, "/api/auth/ticket", `{"path":"/ws/log"}`},
	} {
		wBlocked := doJSONReq(r, tc.method, tc.path, adminTok, tc.body)
		if wBlocked.Code != http.StatusForbidden || !strings.Contains(wBlocked.Body.String(), `"MUST_CHANGE_PASSWORD"`) {
			t.Fatalf("expected 403 MUST_CHANGE_PASSWORD on %s %s before password change, got %d (%s)", tc.method, tc.path, wBlocked.Code, wBlocked.Body.String())
		}
	}
	wChgPwd := doJSONReq(r, http.MethodPut, "/api/auth/password", adminTok, fmt.Sprintf(`{"old_password":%q,"new_password":"NewAdminPass123!"}`, config.AdminPwd))
	if wChgPwd.Code != http.StatusOK {
		t.Fatalf("PUT /api/auth/password failed: %d %s", wChgPwd.Code, wChgPwd.Body.String())
	}

	// 2. GET /api/iam/permissions & /api/iam/roles (is_builtin serialized)
	wRoles := doJSONReq(r, http.MethodGet, "/api/iam/roles", adminTok, "")
	if wRoles.Code != http.StatusOK || !strings.Contains(wRoles.Body.String(), `"is_builtin":true`) {
		t.Fatalf("GET /api/iam/roles unexpected: %d %s", wRoles.Code, wRoles.Body.String())
	}
	// Builtin role cannot be deleted
	if wDelBuiltin := doJSONReq(r, http.MethodDelete, "/api/iam/roles/role-cluster-viewer", adminTok, ""); wDelBuiltin.Code != http.StatusForbidden {
		t.Fatalf("deleting builtin role should return 403, got %d", wDelBuiltin.Code)
	}

	// 3. Create operator user & bind namespace role via singular namespace field
	wCreateUser := doJSONReq(r, http.MethodPost, "/api/iam/users", adminTok, `{"username":"ops1","display_name":"Ops One","password":"OpsPassword1!","must_change_password":false}`)
	if wCreateUser.Code != http.StatusOK {
		t.Fatalf("POST /api/iam/users failed: %d %s", wCreateUser.Code, wCreateUser.Body.String())
	}
	var userCreated struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wCreateUser.Body.Bytes(), &userCreated)
	opsID := userCreated.Data.ID

	wPutBind := doJSONReq(r, http.MethodPut, "/api/iam/users/"+opsID+"/bindings", adminTok, `{"bindings":[{"role_id":"role-namespace-viewer","scope_type":"namespace","cluster":"TST-1","namespace":"payments"}]}`)
	if wPutBind.Code != http.StatusOK || !strings.Contains(wPutBind.Body.String(), `"namespace":"payments"`) {
		t.Fatalf("PUT bindings failed: %d %s", wPutBind.Code, wPutBind.Body.String())
	}

	// 4. Ops1 logs in -> checks /api/auth/me, cannot access /api/iam/users (403)
	wOpsLogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"ops1","password":"OpsPassword1!"}`)
	if wOpsLogin.Code != http.StatusOK {
		t.Fatalf("ops1 login failed: %d %s", wOpsLogin.Code, wOpsLogin.Body.String())
	}
	var opsLoginResp struct {
		Data struct {
			Token string `json:"token"`
			Role  string `json:"role"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wOpsLogin.Body.Bytes(), &opsLoginResp)
	opsTok := opsLoginResp.Data.Token
	if opsLoginResp.Data.Role != "readonly" {
		t.Fatalf("namespace-viewer should have compat role=readonly, got %q", opsLoginResp.Data.Role)
	}
	if wForbiddenIAM := doJSONReq(r, http.MethodGet, "/api/iam/users", opsTok, ""); wForbiddenIAM.Code != http.StatusForbidden {
		t.Fatalf("ops1 accessing /api/iam/users should return 403, got %d", wForbiddenIAM.Code)
	}

	wMe := doJSONReq(r, http.MethodGet, "/api/auth/me", opsTok, "")
	if wMe.Code != http.StatusOK || !strings.Contains(wMe.Body.String(), `"namespace":"payments"`) {
		t.Fatalf("GET /api/auth/me failed: %d %s", wMe.Code, wMe.Body.String())
	}

	// 5. Ops1 issues WS ticket, creates PAT, lists sessions, logs out
	wTicket := doJSONReq(r, http.MethodPost, "/api/auth/ticket", opsTok, `{"path":"/ws/log"}`)
	if wTicket.Code != http.StatusOK || !strings.Contains(wTicket.Body.String(), `"expires_in":30`) {
		t.Fatalf("POST /api/auth/ticket failed: %d %s", wTicket.Code, wTicket.Body.String())
	}
	wPAT := doJSONReq(r, http.MethodPost, "/api/auth/tokens", opsTok, `{"name":"cli","expires_in_days":7}`)
	if wPAT.Code != http.StatusOK || !strings.Contains(wPAT.Body.String(), `"kubea_pat_`) {
		t.Fatalf("POST /api/auth/tokens failed: %d %s", wPAT.Code, wPAT.Body.String())
	}
	var patResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wPAT.Body.Bytes(), &patResp)
	if wPATMe := doJSONReq(r, http.MethodGet, "/api/auth/me", patResp.Data.Token, ""); wPATMe.Code != http.StatusOK {
		t.Fatalf("PAT /api/auth/me failed: %d %s", wPATMe.Code, wPATMe.Body.String())
	}

	// 6. Admin kicks ops1 -> ops1 session immediately 401
	wKick := doJSONReq(r, http.MethodPost, "/api/iam/users/"+opsID+"/kick", adminTok, "")
	if wKick.Code != http.StatusOK {
		t.Fatalf("POST kick failed: %d %s", wKick.Code, wKick.Body.String())
	}
	if wAfterKick := doJSONReq(r, http.MethodGet, "/api/auth/me", opsTok, ""); wAfterKick.Code != http.StatusUnauthorized {
		t.Fatalf("kicked session should return 401, got %d", wAfterKick.Code)
	}

	// 7. Admin logs out -> adminTok immediately 401
	if wLogout := doJSONReq(r, http.MethodPost, "/api/auth/logout", adminTok, ""); wLogout.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/logout failed: %d", wLogout.Code)
	}
	if wAfterLogout := doJSONReq(r, http.MethodGet, "/api/auth/me", adminTok, ""); wAfterLogout.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out session should return 401, got %d", wAfterLogout.Code)
	}
}

func TestIAMHardening_SuperAdminGuards_P22_P25_P26(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/namespaces" {
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"NamespaceList","items":[
				{"metadata":{"name":"kube-system"}},
				{"metadata":{"name":"default"}},
				{"metadata":{"name":"payments"}}
			]}`))
			return
		}
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"ok"}}`))
	}))
	defer k8sSrv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatalf("NewForConfig failed: %v", err)
	}

	origClients, origConfs := service.K8s.ClientMap, service.K8s.KubeConfMap
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": cs, "PROD": cs, "STAGE": cs}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "a", "PROD": "b", "STAGE": "c"}
	service.K8s.SetDefaultClusterForTest("TST-1")
	t.Cleanup(func() {
		service.K8s.ClientMap = origClients
		service.K8s.KubeConfMap = origConfs
		service.K8s.SetDefaultClusterForTest("")
	})

	repo := newCtrlMemIAMRepo()
	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: repo})
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})
	t.Cleanup(func() {
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
	})

	sa, err := service.EnsureBootstrapAdmin(context.Background(), nil)
	if err != nil {
		t.Fatalf("EnsureBootstrapAdmin failed: %v", err)
	}

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	// Log in as super-admin and clear must_change_password
	wSALogin := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, config.AdminUser, config.AdminPwd))
	var saResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wSALogin.Body.Bytes(), &saResp)
	saTok := saResp.Data.Token
	if w := doJSONReq(r, http.MethodPut, "/api/auth/password", saTok, fmt.Sprintf(`{"old_password":%q,"new_password":"SuperAdminPass1!"}`, config.AdminPwd)); w.Code != http.StatusOK {
		t.Fatalf("super-admin password change failed: %d %s", w.Code, w.Body.String())
	}

	// Create platform-admin (has iam.write, !IsSuperAdmin), bound-super-admin (role-super-admin binding only), and regular user
	createUserHTTP := func(body string) string {
		w := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok, body)
		if w.Code != http.StatusOK {
			t.Fatalf("create user failed: %d %s", w.Code, w.Body.String())
		}
		var out struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Data.ID
	}
	platID := createUserHTTP(`{"username":"plat-admin","display_name":"Plat Admin","password":"PlatAdminPass1!","must_change_password":false}`)
	boundSAID := createUserHTTP(`{"username":"bound-sa","display_name":"Bound SA","password":"BoundSAPass1!","must_change_password":false}`)
	normID := createUserHTTP(`{"username":"norm-user","display_name":"Normal","password":"NormalUserPass1!","must_change_password":false}`)

	if w := doJSONReq(r, http.MethodPut, "/api/iam/users/"+platID+"/bindings", saTok, `{"bindings":[{"role_id":"role-platform-admin","scope_type":"platform"}]}`); w.Code != http.StatusOK {
		t.Fatalf("bind platform-admin failed: %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodPut, "/api/iam/users/"+boundSAID+"/bindings", saTok, `{"bindings":[{"role_id":"role-super-admin","scope_type":"platform"}]}`); w.Code != http.StatusOK {
		t.Fatalf("bind role-super-admin failed: %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodPut, "/api/iam/users/"+normID+"/bindings", saTok, `{"bindings":[{"role_id":"role-cluster-admin","scope_type":"cluster","cluster":"TST-1","all_namespaces":true}]}`); w.Code != http.StatusOK {
		t.Fatalf("bind cluster-admin failed: %d %s", w.Code, w.Body.String())
	}

	// Log in as platform-admin and cluster-admin
	wPlatLogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"plat-admin","password":"PlatAdminPass1!"}`)
	var platResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wPlatLogin.Body.Bytes(), &platResp)
	platTok := platResp.Data.Token

	wNormLogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"norm-user","password":"NormalUserPass1!"}`)
	var normResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wNormLogin.Body.Bytes(), &normResp)
	normTok := normResp.Data.Token

	// 1. 全部 5 类超管提权路径对平台管理员返回 403 拒绝
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"create is_super_admin", http.MethodPost, "/api/iam/users", `{"username":"rogue","password":"RoguePass1!","is_super_admin":true}`},
		{"update builtin super-admin", http.MethodPut, "/api/iam/users/" + sa.ID, `{"display_name":"Hacked"}`},
		{"update bound super-admin", http.MethodPut, "/api/iam/users/" + boundSAID, `{"display_name":"Hacked"}`},
		{"promote normal user to super-admin", http.MethodPut, "/api/iam/users/" + normID, `{"is_super_admin":true}`},
		{"disable bound super-admin", http.MethodPost, "/api/iam/users/" + boundSAID + "/status", `{"status":"disabled"}`},
		{"reset super-admin password", http.MethodPost, "/api/iam/users/" + boundSAID + "/reset-password", `{"password":"NewPass123!","must_change_password":false}`},
		{"kick super-admin sessions", http.MethodPost, "/api/iam/users/" + sa.ID + "/kick", ""},
		{"delete bound super-admin", http.MethodDelete, "/api/iam/users/" + boundSAID, ""},
		{"grant role-super-admin binding", http.MethodPut, "/api/iam/users/" + normID + "/bindings", `{"bindings":[{"role_id":"role-super-admin","scope_type":"platform"}]}`},
		{"replace bound super-admin bindings", http.MethodPut, "/api/iam/users/" + boundSAID + "/bindings", `{"bindings":[{"role_id":"role-platform-viewer","scope_type":"platform"}]}`},
	} {
		w := doJSONReq(r, tc.method, tc.path, platTok, tc.body)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: expected 403, got %d (%s)", tc.name, w.Code, w.Body.String())
		}
	}

	// 2. 平台管理员无 K8s 集群授权时 /api/k8s/clusters 返回空且 /api/k8s/namespaces 返回 403，
	// 而 /api/iam/clusters 返回全部 3 个集群且 /api/iam/namespaces?cluster=PROD 返回全部命名空间
	wK8sCl := doJSONReq(r, http.MethodGet, "/api/k8s/clusters", platTok, "")
	if wK8sCl.Code != http.StatusOK || !strings.Contains(wK8sCl.Body.String(), `"data":[]`) {
		t.Fatalf("expected empty /api/k8s/clusters for platform-admin, got %d (%s)", wK8sCl.Code, wK8sCl.Body.String())
	}
	wK8sNS := doJSONReq(r, http.MethodGet, "/api/k8s/namespaces?cluster=PROD", platTok, "")
	if wK8sNS.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on /api/k8s/namespaces for platform-admin, got %d", wK8sNS.Code)
	}
	wIAMCl := doJSONReq(r, http.MethodGet, "/api/iam/clusters", platTok, "")
	if wIAMCl.Code != http.StatusOK {
		t.Fatalf("GET /api/iam/clusters failed: %d %s", wIAMCl.Code, wIAMCl.Body.String())
	}
	var iamClOut struct {
		Data struct {
			Items []string `json:"items"`
			Total int      `json:"total"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wIAMCl.Body.Bytes(), &iamClOut)
	if strings.Join(iamClOut.Data.Items, ",") != "PROD,STAGE,TST-1" || iamClOut.Data.Total != 3 {
		t.Fatalf("unexpected /api/iam/clusters items: %+v", iamClOut.Data)
	}
	wIAMNS := doJSONReq(r, http.MethodGet, "/api/iam/namespaces?cluster=PROD", platTok, "")
	if wIAMNS.Code != http.StatusOK {
		t.Fatalf("GET /api/iam/namespaces failed: %d %s", wIAMNS.Code, wIAMNS.Body.String())
	}
	var iamNSOut struct {
		Data struct {
			Items []string `json:"items"`
			Total int      `json:"total"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wIAMNS.Body.Bytes(), &iamNSOut)
	if strings.Join(iamNSOut.Data.Items, ",") != "default,kube-system,payments" || iamNSOut.Data.Total != 3 {
		t.Fatalf("unexpected /api/iam/namespaces items: %+v", iamNSOut.Data)
	}
	if wNoIAM := doJSONReq(r, http.MethodGet, "/api/iam/clusters", normTok, ""); wNoIAM.Code != http.StatusForbidden {
		t.Fatalf("cluster-admin without iam.read must get 403 on /api/iam/clusters, got %d", wNoIAM.Code)
	}

	// 3. UpdateRole 禁止修改自定义角色 scope_level 并返回 400
	wRoleCreate := doJSONReq(r, http.MethodPost, "/api/iam/roles", platTok, `{"code":"custom_ns_view","name":"NS View","scope_level":"namespace","permissions":["pod.read","agent.chat"]}`)
	if wRoleCreate.Code != http.StatusOK {
		t.Fatalf("POST /api/iam/roles failed: %d %s", wRoleCreate.Code, wRoleCreate.Body.String())
	}
	var roleOut struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wRoleCreate.Body.Bytes(), &roleOut)
	wRoleScopeMut := doJSONReq(r, http.MethodPut, "/api/iam/roles/"+roleOut.Data.ID, platTok, `{"name":"NS View","scope_level":"cluster","permissions":["cluster.read"]}`)
	if wRoleScopeMut.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting role scope_level mutation, got %d (%s)", wRoleScopeMut.Code, wRoleScopeMut.Body.String())
	}

	// 3b. 非超管 iam.write 禁止创建包含 agent.shell.exec 的角色；超管可创建且非超管禁止绑定该角色；支持 platform 绑定 host_scope
	if wShellDeny := doJSONReq(r, http.MethodPost, "/api/iam/roles", platTok, `{"code":"plat_shell","name":"Plat Shell","scope_level":"platform","permissions":["agent.shell.exec"]}`); wShellDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 blocking non-super-admin creating agent.shell.exec role, got %d (%s)", wShellDeny.Code, wShellDeny.Body.String())
	}
	wShellOK := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"sa_shell_role","name":"SA Shell","scope_level":"platform","permissions":["agent.shell.exec","agent.chat"]}`)
	if wShellOK.Code != http.StatusOK {
		t.Fatalf("super-admin creating agent.shell.exec role failed: %d %s", wShellOK.Code, wShellOK.Body.String())
	}
	var shellRoleOut struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wShellOK.Body.Bytes(), &shellRoleOut)
	if wBindShellDeny := doJSONReq(r, http.MethodPut, "/api/iam/users/"+normID+"/bindings", platTok, fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"platform"}]}`, shellRoleOut.Data.ID)); wBindShellDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 blocking non-super-admin binding agent.shell.exec role, got %d (%s)", wBindShellDeny.Code, wBindShellDeny.Body.String())
	}
	wPerms := doJSONReq(r, http.MethodGet, "/api/iam/permissions", platTok, "")
	if wPerms.Code != http.StatusOK || !strings.Contains(wPerms.Body.String(), `"total":61`) {
		t.Fatalf("expected 61 permissions from /api/iam/permissions, got %d %s", wPerms.Code, wPerms.Body.String())
	}

	// 4. 短时票据绑定会话与 PAT 状态，注销、踢出或吊销后立即失效
	issueTicket := func(tok string) string {
		w := doJSONReq(r, http.MethodPost, "/api/auth/ticket", tok, `{"path":"/api/k8s/clusters"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /api/auth/ticket failed: %d %s", w.Code, w.Body.String())
		}
		var out struct {
			Data struct {
				Ticket string `json:"ticket"`
			} `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Data.Ticket
	}
	tkLogout := issueTicket(normTok)
	if w := doJSONReq(r, http.MethodPost, "/api/auth/logout", normTok, ""); w.Code != http.StatusOK {
		t.Fatalf("logout failed: %d", w.Code)
	}
	if w := doJSONReq(r, http.MethodGet, "/api/k8s/clusters?ticket="+tkLogout, "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("ticket after logout must return 401, got %d", w.Code)
	}

	// Re-login norm-user -> issue ticket -> kick -> ticket rejected
	wNormLogin2 := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"norm-user","password":"NormalUserPass1!"}`)
	_ = json.Unmarshal(wNormLogin2.Body.Bytes(), &normResp)
	normTok2 := normResp.Data.Token
	tkKick := issueTicket(normTok2)
	if w := doJSONReq(r, http.MethodPost, "/api/iam/users/"+normID+"/kick", platTok, ""); w.Code != http.StatusOK {
		t.Fatalf("kick failed: %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodGet, "/api/k8s/clusters?ticket="+tkKick, "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("ticket after kick must return 401, got %d", w.Code)
	}

	// Re-login -> create PAT -> issue ticket via PAT -> revoke PAT -> ticket rejected
	wNormLogin3 := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"norm-user","password":"NormalUserPass1!"}`)
	_ = json.Unmarshal(wNormLogin3.Body.Bytes(), &normResp)
	normTok3 := normResp.Data.Token
	wCreatePAT := doJSONReq(r, http.MethodPost, "/api/auth/tokens", normTok3, `{"name":"tkt-pat","expires_in_days":7}`)
	var patOut struct {
		Data struct {
			Token string `json:"token"`
			Item  struct {
				ID string `json:"id"`
			} `json:"item"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wCreatePAT.Body.Bytes(), &patOut)
	tkPAT := issueTicket(patOut.Data.Token)
	if w := doJSONReq(r, http.MethodDelete, "/api/auth/tokens/"+patOut.Data.Item.ID, normTok3, ""); w.Code != http.StatusOK {
		t.Fatalf("revoke PAT failed: %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodGet, "/api/k8s/clusters?ticket="+tkPAT, "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("ticket after PAT revoke must return 401, got %d", w.Code)
	}

	// Create second PAT -> reset norm-user with must_change_password=true -> PAT blocked with 403 MUST_CHANGE_PASSWORD
	wCreatePAT2 := doJSONReq(r, http.MethodPost, "/api/auth/tokens", normTok3, `{"name":"mcp-pat","expires_in_days":7}`)
	_ = json.Unmarshal(wCreatePAT2.Body.Bytes(), &patOut)
	if w := doJSONReq(r, http.MethodPost, "/api/iam/users/"+normID+"/reset-password", platTok, `{"password":"ResetNormPass2!","must_change_password":true}`); w.Code != http.StatusOK {
		t.Fatalf("reset password failed: %d %s", w.Code, w.Body.String())
	}
	wPATBlocked := doJSONReq(r, http.MethodGet, "/api/auth/me", patOut.Data.Token, "")
	if wPATBlocked.Code != http.StatusForbidden || !strings.Contains(wPATBlocked.Body.String(), `"MUST_CHANGE_PASSWORD"`) {
		t.Fatalf("expected 403 MUST_CHANGE_PASSWORD for PAT after must_change reset, got %d (%s)", wPATBlocked.Code, wPATBlocked.Body.String())
	}
}

func TestRouter_Wave3MarketRoutesRBACPoliciesAndAudit(t *testing.T) {
	cases := []struct {
		method string
		path   string
		scope  middle.PolicyScope
		perm   string
		audit  bool
		kind   string
	}{
		{http.MethodGet, "/api/market/settings/storage", middle.PolicyScopePlatform, "market.read", false, ""},
		{http.MethodPut, "/api/market/settings/storage", middle.PolicyScopePlatform, "market.write", true, "MarketStorage"},
		{http.MethodPost, "/api/market/settings/storage/cleanup", middle.PolicyScopePlatform, "market.write", true, "MarketStorage"},
		{http.MethodPut, "/api/market/images/:imageId/pin", middle.PolicyScopePlatform, "market.write", true, "MarketImage"},
		{http.MethodDelete, "/api/market/apps/:appId/charts/:version", middle.PolicyScopePlatform, "market.write", true, "MarketChart"},
		{http.MethodPost, "/api/market/stacks/conflicts/cleanup", middle.PolicyScopeNamespace, "helm.write", true, "MarketStack"},
	}
	for _, tc := range cases {
		rp, ok := middle.LookupRoutePolicy(tc.method, tc.path)
		if !ok {
			t.Fatalf("missing RoutePolicy for %s %s", tc.method, tc.path)
		}
		if rp.Scope != tc.scope || rp.Perm != tc.perm {
			t.Fatalf("RoutePolicy %s %s got scope=%s perm=%s, want scope=%s perm=%s", tc.method, tc.path, rp.Scope, rp.Perm, tc.scope, tc.perm)
		}
		if tc.scope == middle.PolicyScopeNamespace && (rp.AllowAnyCluster || rp.AllowAnyNS) {
			t.Fatalf("RoutePolicy %s %s must enforce strict cluster+namespace (AllowAnyCluster=%v AllowAnyNS=%v)", tc.method, tc.path, rp.AllowAnyCluster, rp.AllowAnyNS)
		}
		act, kind, _, _, shouldAudit := service.ClassifyAuditRequestWithRoute(tc.method, tc.path, tc.path, nil, nil)
		if shouldAudit != tc.audit {
			t.Fatalf("ClassifyAuditRequestWithRoute(%s %s) shouldAudit=%v, want %v", tc.method, tc.path, shouldAudit, tc.audit)
		}
		if tc.audit && (act == "" || kind != tc.kind) {
			t.Fatalf("ClassifyAuditRequestWithRoute(%s %s) got act=%q kind=%q, want kind=%q", tc.method, tc.path, act, kind, tc.kind)
		}
	}
}

// TestPublicAPIPathsCoveredByAuditExclusionOrVerifiedHandler 确保 middle.PublicAPIPaths() 中的每一条
// /api/* 路径都明确归属 service.AuditExcludedPaths() 或极小的经核验中间件自处理白名单（/api/login），
// 且命中全部内部 Sidecar 回调与未排除的 /api/agent/internal/* 路由时永不落库 actor=="anonymous"。
func TestPublicAPIPathsCoveredByAuditExclusionOrVerifiedHandler(t *testing.T) {
	excluded := make(map[string]bool)
	for _, p := range service.AuditExcludedPaths() {
		excluded[p] = true
	}
	nonAPIProbes := map[string]bool{
		"/testapi": true,
		"/healthz": true,
		"/readyz":  true,
	}
	verifiedMiddlewareAuditedPublicPaths := map[string]bool{
		"/api/login": true,
	}

	for _, p := range middle.PublicAPIPaths() {
		if nonAPIProbes[p] {
			continue
		}
		if !excluded[p] && !verifiedMiddlewareAuditedPublicPaths[p] {
			t.Errorf("middle.PublicAPIPaths() 路径 %q 既未加入 service.AuditExcludedPaths() 也未在已核验公共路径白名单内，将触发平台审计落库 anonymous！", p)
		}
	}

	// 运行时验证：挂载 TokenAuth + PlatformAuditMiddleware + Router，击打各类内部回调后，零 anonymous 记录
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	savedAudit := service.PlatformAudit
	savedRT := service.GetHARuntime()
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.PlatformAudit = savedAudit
		service.SetHARuntime(savedRT)
	})
	service.SetHARuntime(nil)
	dir := t.TempDir()
	service.InitPlatformAudit(dir + "/platform_audit.jsonl")
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarURL:          "http://127.0.0.1:19192",
		SidecarToken:        "contract-sidecar-secret",
		SessionsFile:        dir + "/sessions.json",
		ProvidersFile:       dir + "/providers.json",
		SidecarSettingsFile: dir + "/sidecar_settings.json",
		SkillsStateFile:     dir + "/skills_state.json",
		AuditFile:           dir + "/agent_audit.jsonl",
	})

	r := gin.New()
	r.Use(middle.TokenAuth(), middle.PlatformAuditMiddleware())
	Router.InitApiRouter(r)
	// 模拟一个绕过 TokenAuth（类似 publicPaths）但未列入 excluded 的未来内部回调，验证 middle/platform_audit.go 纵深防线绝不写 anonymous
	rDefense := gin.New()
	rDefense.Use(middle.PlatformAuditMiddleware())
	rDefense.POST("/api/agent/internal/unlisted-probe", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"msg": "ok"})
	})

	scopeTok, err := service.SignAgentMCPScopeToken("contract-sidecar-secret", &service.AgentExecutionScope{
		UserID:        "u-alice",
		Actor:         "alice",
		SessionID:     "sess-contract-1",
		TurnID:        "turn-contract-1",
		TargetCluster: "c1",
		ScopeVersion:  service.AgentScopeVersionV2,
		AuthMode:      service.AgentAuthModeInteractive,
	})
	if err != nil {
		t.Fatal(err)
	}

	internalCalls := []struct {
		method    string
		path      string
		body      string
		withScope bool
		defense   bool
	}{
		{http.MethodPost, "/api/agent/internal/audit", `{"session_id":"sess-contract-1","tool_name":"Read"}`, true, false},
		{http.MethodPost, "/api/agent/internal/sessions/pi:contract-1/entries", `{"user_id":"u-alice","entries":[]}`, true, false},
		{http.MethodPost, "/api/agent/internal/artifacts", `{"session_id":"sess-contract-1","source_tool":"query_logs","content":"ok"}`, true, false},
		{http.MethodPost, "/api/agent/internal/artifacts/recall", `{"session_id":"sess-contract-1","ref_id":"missing"}`, true, false},
		{http.MethodPost, "/api/agent/internal/subagent-tasks", `{"session_id":"sess-contract-1"}`, false, false},
		{http.MethodPost, "/api/agent/internal/evidence-reviews", `{"session_id":"sess-contract-1"}`, false, false},
		{http.MethodPost, "/api/agent/internal/turns/step-commit", `{"session_id":"sess-contract-1"}`, false, false},
		{http.MethodPost, "/api/agent/internal/turns/takeover", `{"session_id":"sess-contract-1"}`, false, false},
		{http.MethodPost, "/api/agent/internal/actions/prepare", `{"session_id":"sess-contract-1"}`, false, false},
		{http.MethodPost, "/api/agent/internal/actions/act-1/transition", `{"next_status":"succeeded"}`, false, false},
		{http.MethodPost, "/api/agent/internal/checkpoints", `{"session_id":"sess-contract-1","total_bytes":1}`, true, false},
		{http.MethodPost, "/api/agent/internal/external-mcp/invoke", `{"server_id":"x","tool_name":"t"}`, true, false},
		{http.MethodPost, "/api/agent/internal/web-access/fetch", `{"url":"https://docs.example.com"}`, true, false},
		// 纵深防线：未排除的内部路由不带 scope -> service:unattributed；带 scope -> alice (human_via_ai)
		{http.MethodPost, "/api/agent/internal/unlisted-probe", `{}`, false, true},
		{http.MethodPost, "/api/agent/internal/unlisted-probe", `{}`, true, true},
	}

	for _, tc := range internalCalls {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer contract-sidecar-secret")
		if tc.withScope {
			req.Header.Set("X-Kubea-MCP-Scope", scopeTok)
			req.Header.Set("X-Kubea-Tool-Use-Id", "tu-contract-1")
		}
		w := httptest.NewRecorder()
		if tc.defense {
			rDefense.ServeHTTP(w, req)
		} else {
			r.ServeHTTP(w, req)
		}
	}

	_, entries := service.PlatformAudit.List("", "", "", 1, 200)
	var sawServiceUnattributed, sawScopedUnlisted, sawWebAccessAttributed bool
	for _, e := range entries {
		if strings.EqualFold(strings.TrimSpace(e.Actor), "anonymous") {
			t.Fatalf("内部回调产生了禁止的 actor=anonymous 平台审计记录: %+v", e)
		}
		if e.Path == "/api/agent/internal/unlisted-probe" && e.Actor == "service:unattributed" && e.ActorType == service.AuditActorTypeService {
			sawServiceUnattributed = true
		}
		if e.Path == "/api/agent/internal/unlisted-probe" && e.Actor == "alice" && e.ActorType == service.AuditActorTypeHumanViaAI && e.ViaAgent && e.SessionID == "sess-contract-1" {
			sawScopedUnlisted = true
		}
		if e.Path == "/api/agent/internal/web-access/fetch" && e.Actor == "alice" && e.ActorType == service.AuditActorTypeHumanViaAI && e.ViaAgent && e.TurnID == "turn-contract-1" {
			sawWebAccessAttributed = true
		}
	}
	if !sawServiceUnattributed || !sawScopedUnlisted || !sawWebAccessAttributed {
		t.Fatalf("纵深审计归因未全部命中: serviceUnattributed=%v scopedUnlisted=%v webAccess=%v entries=%+v",
			sawServiceUnattributed, sawScopedUnlisted, sawWebAccessAttributed, entries)
	}
}
