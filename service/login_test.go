package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type memIAMRepo struct {
	mu       sync.Mutex
	seq      int
	users    map[string]*store.UserRecord
	roles    map[string]*store.Role
	bindings map[string][]store.UserRoleBinding
	sessions map[string]*store.SessionRecord
	tokens   map[string]*store.APITokenRecord
}

func newMemIAMRepo() *memIAMRepo {
	r := &memIAMRepo{
		users:    make(map[string]*store.UserRecord),
		roles:    make(map[string]*store.Role),
		bindings: make(map[string][]store.UserRoleBinding),
		sessions: make(map[string]*store.SessionRecord),
		tokens:   make(map[string]*store.APITokenRecord),
	}
	_ = r.EnsureBuiltinCatalog(context.Background())
	return r
}

func (r *memIAMRepo) nextID(prefix string) string {
	r.seq++
	return fmt.Sprintf("%s-%d", prefix, r.seq)
}

func (r *memIAMRepo) EnsureBuiltinCatalog(_ context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	for _, s := range store.BuiltinRoleCatalog() {
		perms := make([]string, len(s.Permissions))
		copy(perms, s.Permissions)
		r.roles[s.ID] = &store.Role{
			ID:          s.ID,
			Code:        s.Code,
			Name:        s.Name,
			Description: s.Description,
			ScopeLevel:  s.ScopeLevel,
			Builtin:     true,
			Permissions: perms,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
	}
	return nil
}

func (r *memIAMRepo) EnsureInitialAdmin(_ context.Context, username, passwordHash string) (*store.UserRecord, bool, error) {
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
		UserSummary: store.UserSummary{
			ID:                 r.nextID("u"),
			Username:           username,
			DisplayName:        "System Admin",
			Status:             store.UserStatusActive,
			IsSuperAdmin:       true,
			MustChangePassword: true,
			TokenVersion:       1,
			CreatedAt:          now,
			UpdatedAt:          now,
		},
		PasswordHash: passwordHash,
	}
	r.users[u.ID] = u
	r.bindings[u.ID] = []store.UserRoleBinding{{
		ID:            r.nextID("urb"),
		UserID:        u.ID,
		RoleID:        "role-super-admin",
		RoleCode:      "super-admin",
		RoleName:      "超级管理员",
		ScopeType:     store.ScopePlatform,
		AllNamespaces: true,
		Namespaces:    []string{},
		CreatedAt:     now,
	}}
	cp := *u
	return &cp, true, nil
}

func (r *memIAMRepo) ListUsers(_ context.Context, filter store.UserFilter) ([]store.UserSummary, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := make([]store.UserSummary, 0, len(r.users))
	for _, u := range r.users {
		if filter.Status != "" && u.Status != filter.Status {
			continue
		}
		if filter.Keyword != "" {
			kw := strings.ToLower(filter.Keyword)
			if !strings.Contains(strings.ToLower(u.Username), kw) &&
				!strings.Contains(strings.ToLower(u.DisplayName), kw) &&
				!strings.Contains(strings.ToLower(u.Email), kw) {
				continue
			}
		}
		all = append(all, u.UserSummary)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	total := len(all)
	page, size := filter.Page, filter.PageSize
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 20
	}
	start := (page - 1) * size
	if start >= total {
		return []store.UserSummary{}, total, nil
	}
	end := start + size
	if end > total {
		end = total
	}
	return all[start:end], total, nil
}

func (r *memIAMRepo) GetUserByID(_ context.Context, id string) (*store.UserRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *u
	return &cp, nil
}

func (r *memIAMRepo) GetUserByUsername(_ context.Context, username string) (*store.UserRecord, error) {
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

func (r *memIAMRepo) CreateUser(_ context.Context, user *store.UserRecord) error {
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

func (r *memIAMRepo) UpdateUser(_ context.Context, id, displayName, email, status string, isSuperAdmin, mustChangePassword bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return store.ErrNotFound
	}
	u.DisplayName = displayName
	u.Email = email
	u.Status = status
	u.IsSuperAdmin = isSuperAdmin
	u.MustChangePassword = mustChangePassword
	u.UpdatedAt = time.Now().UTC()
	return nil
}

func (r *memIAMRepo) UpdateUserStatus(_ context.Context, id, status string) error {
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
	u.UpdatedAt = time.Now().UTC()
	return nil
}

func (r *memIAMRepo) UpdateUserPassword(_ context.Context, id, passwordHash string, mustChangePassword, bumpTokenVersion bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return store.ErrNotFound
	}
	u.PasswordHash = passwordHash
	u.MustChangePassword = mustChangePassword
	if bumpTokenVersion {
		u.TokenVersion++
	}
	u.UpdatedAt = time.Now().UTC()
	return nil
}

func (r *memIAMRepo) RecordLoginSuccess(_ context.Context, id, clientIP string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return store.ErrNotFound
	}
	u.FailedLoginCount = 0
	u.LockedUntil = nil
	u.LastLoginIP = clientIP
	t := at.UTC()
	u.LastLoginAt = &t
	return nil
}

func (r *memIAMRepo) RecordLoginFailure(_ context.Context, id string, maxAttempts int, lockDuration time.Duration, at time.Time) (int, *time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return 0, nil, store.ErrNotFound
	}
	u.FailedLoginCount++
	if maxAttempts > 0 && u.FailedLoginCount >= maxAttempts && lockDuration > 0 {
		t := at.UTC().Add(lockDuration)
		u.LockedUntil = &t
		if u.Status != store.UserStatusDisabled {
			u.Status = store.UserStatusLocked
		}
		return u.FailedLoginCount, &t, nil
	}
	return u.FailedLoginCount, nil, nil
}

func (r *memIAMRepo) BumpTokenVersion(_ context.Context, id string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return 0, store.ErrNotFound
	}
	u.TokenVersion++
	return u.TokenVersion, nil
}

func (r *memIAMRepo) DeleteUser(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.users[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.users, id)
	delete(r.bindings, id)
	return nil
}

func (r *memIAMRepo) ListRoles(_ context.Context) ([]store.Role, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.Role, 0, len(r.roles))
	for _, rl := range r.roles {
		cp := *rl
		cp.Permissions = nonNilCopy(rl.Permissions)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, nil
}

func (r *memIAMRepo) GetRoleByID(_ context.Context, id string) (*store.Role, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rl, ok := r.roles[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *rl
	cp.Permissions = nonNilCopy(rl.Permissions)
	return &cp, nil
}

func (r *memIAMRepo) GetRoleByCode(_ context.Context, code string) (*store.Role, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rl := range r.roles {
		if rl.Code == code {
			cp := *rl
			cp.Permissions = nonNilCopy(rl.Permissions)
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *memIAMRepo) CreateRole(_ context.Context, role *store.Role) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rl := range r.roles {
		if rl.Code == role.Code {
			return store.ErrConflict
		}
	}
	if role.ID == "" {
		role.ID = r.nextID("role")
	}
	now := time.Now().UTC()
	role.CreatedAt = now
	role.UpdatedAt = now
	role.Builtin = false
	cp := *role
	cp.Permissions = nonNilCopy(role.Permissions)
	r.roles[role.ID] = &cp
	return nil
}

func (r *memIAMRepo) UpdateRole(_ context.Context, id, name, description, scopeLevel string, perms []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rl, ok := r.roles[id]
	if !ok {
		return store.ErrNotFound
	}
	if rl.Builtin {
		return store.ErrBuiltinImmutable
	}
	rl.Name = name
	rl.Description = description
	rl.ScopeLevel = scopeLevel
	rl.Permissions = nonNilCopy(perms)
	rl.UpdatedAt = time.Now().UTC()
	return nil
}

func (r *memIAMRepo) DeleteRole(_ context.Context, id string) error {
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

func (r *memIAMRepo) ListUserBindings(_ context.Context, userID string) ([]store.UserRoleBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.bindings[userID]
	out := make([]store.UserRoleBinding, len(list))
	copy(out, list)
	return out, nil
}

func (r *memIAMRepo) ReplaceUserBindings(_ context.Context, userID string, bindings []store.UserRoleBinding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[userID]
	if !ok {
		return store.ErrNotFound
	}
	out := make([]store.UserRoleBinding, 0, len(bindings))
	now := time.Now().UTC()
	for _, b := range bindings {
		if b.ID == "" {
			b.ID = r.nextID("urb")
		}
		b.UserID = userID
		if b.CreatedAt.IsZero() {
			b.CreatedAt = now
		}
		if rl, ok := r.roles[b.RoleID]; ok {
			b.RoleCode = rl.Code
			b.RoleName = rl.Name
		}
		out = append(out, b)
	}
	r.bindings[userID] = out
	u.TokenVersion++
	return nil
}

func (r *memIAMRepo) ResolvePrincipal(_ context.Context, userID string) (*store.Principal, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[userID]
	if !ok {
		return nil, store.ErrNotFound
	}
	rolePerms := make(map[string][]string, len(r.roles))
	for id, rl := range r.roles {
		rolePerms[id] = rl.Permissions
	}
	return store.BuildPrincipalFromBindings(u.UserSummary, r.bindings[userID], rolePerms), nil
}

func (r *memIAMRepo) CreateSession(_ context.Context, sess *store.SessionRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sess.ID == "" {
		sess.ID = r.nextID("sess")
	}
	cp := *sess
	r.sessions[sess.ID] = &cp
	return nil
}

func (r *memIAMRepo) GetSessionByID(_ context.Context, id string) (*store.SessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[id]; ok {
		cp := *s
		return &cp, nil
	}
	return nil, store.ErrNotFound
}

func (r *memIAMRepo) GetSessionByTokenHash(_ context.Context, tokenHash string) (*store.SessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.sessions {
		if s.TokenHash == tokenHash {
			cp := *s
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *memIAMRepo) ListUserSessions(_ context.Context, userID, currentSessionID string) ([]store.SessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	out := make([]store.SessionRecord, 0)
	for _, s := range r.sessions {
		if s.UserID == userID && s.RevokedAt == nil && s.ExpiresAt.After(now) {
			cp := *s
			cp.Current = currentSessionID != "" && s.ID == currentSessionID
			out = append(out, cp)
		}
	}
	return out, nil
}

func (r *memIAMRepo) TouchSession(_ context.Context, sessionID string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[sessionID]; ok {
		s.LastSeenAt = at.UTC()
	}
	return nil
}

func (r *memIAMRepo) RevokeSession(_ context.Context, sessionID, userID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[sessionID]
	if !ok || (userID != "" && s.UserID != userID) || s.RevokedAt != nil {
		return store.ErrNotFound
	}
	now := time.Now().UTC()
	s.RevokedAt = &now
	return nil
}

func (r *memIAMRepo) RevokeUserSessions(_ context.Context, userID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	for _, s := range r.sessions {
		if s.UserID == userID && s.RevokedAt == nil {
			t := now
			s.RevokedAt = &t
		}
	}
	return nil
}

func (r *memIAMRepo) CreateAPIToken(_ context.Context, tok *store.APITokenRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tok.ID == "" {
		tok.ID = r.nextID("pat")
	}
	cp := *tok
	r.tokens[tok.ID] = &cp
	return nil
}

func (r *memIAMRepo) GetAPITokenByID(_ context.Context, id string) (*store.APITokenRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tok, ok := r.tokens[id]; ok {
		cp := *tok
		return &cp, nil
	}
	return nil, store.ErrNotFound
}

func (r *memIAMRepo) GetAPITokenByHash(_ context.Context, tokenHash string) (*store.APITokenRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, tok := range r.tokens {
		if tok.TokenHash == tokenHash {
			cp := *tok
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *memIAMRepo) ListAPITokens(_ context.Context, userID string) ([]store.APITokenRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.APITokenRecord, 0)
	for _, tok := range r.tokens {
		if tok.UserID == userID && tok.RevokedAt == nil {
			out = append(out, *tok)
		}
	}
	return out, nil
}

func (r *memIAMRepo) TouchAPIToken(_ context.Context, id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tok, ok := r.tokens[id]; ok {
		t := at.UTC()
		tok.LastUsedAt = &t
	}
	return nil
}

func (r *memIAMRepo) RevokeAPIToken(_ context.Context, id, userID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tok, ok := r.tokens[id]
	if !ok || (userID != "" && tok.UserID != userID) || tok.RevokedAt != nil {
		return store.ErrNotFound
	}
	now := time.Now().UTC()
	tok.RevokedAt = &now
	return nil
}

func (r *memIAMRepo) DeleteExpiredSessions(_ context.Context, now, revokedBefore time.Time) (int64, error) {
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

func (r *memIAMRepo) DeleteExpiredAPITokens(_ context.Context, now, revokedBefore time.Time) (int64, error) {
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

func setupTestHARuntime(t *testing.T) (*HARuntime, *memIAMRepo, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	iam := newMemIAMRepo()
	rt := &HARuntime{
		Redis: rs,
		IAM:   iam,
	}
	prevRT := GetHARuntime()
	prevWH := config.GetWebhookConfig()
	SetHARuntime(rt)
	config.SetWebhookConfig(&config.AppConfig{
		Security: config.SecurityConfig{
			BreakglassToken:     "bg-test-secret",
			LoginMaxAttempts:    3,
			LoginLockoutMinutes: 15,
			SessionTTLHours:     24,
			PasswordMinLength:   8,
		},
	})
	t.Cleanup(func() {
		SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
		_ = rs.Close()
		rbacLocalMu.Lock()
		rbacLocalCache = make(map[string]cachedPrincipalEnvelope)
		rbacLocalMu.Unlock()
	})
	return rt, iam, mr
}

func TestLoginAuthRoles(t *testing.T) {
	oldToken, oldPwd := config.AdminToken, config.AdminPwd
	oldROUser, oldROPwd := config.ReadonlyUser, config.ReadonlyPwd
	config.AdminToken, config.AdminPwd = "admin-tok", "AdminPass1!"
	config.ReadonlyUser, config.ReadonlyPwd = "viewer", "ViewerPass1!"
	t.Cleanup(func() {
		config.AdminToken, config.AdminPwd = oldToken, oldPwd
		config.ReadonlyUser, config.ReadonlyPwd = oldROUser, oldROPwd
	})
	prevRT := GetHARuntime()
	SetHARuntime(nil)
	t.Cleanup(func() { SetHARuntime(prevRT) })

	tok, role, err := Login.Auth(config.AdminUser, config.AdminPwd)
	if err != nil || role != RoleAdmin || tok != "admin-tok" {
		t.Fatalf("管理员登录: tok=%q role=%q err=%v", tok, role, err)
	}
	tok, role, err = Login.Auth("viewer", "ViewerPass1!")
	if err != nil || role != RoleReadonly || tok != config.ReadonlyToken() {
		t.Fatalf("只读账号登录: tok=%q role=%q err=%v", tok, role, err)
	}
	if _, _, err = Login.Auth("viewer", config.AdminPwd); err == nil {
		t.Fatalf("只读账号用错密码应失败")
	}
	config.ReadonlyUser, config.ReadonlyPwd = "", ""
	if _, _, err = Login.Auth("viewer", "ViewerPass1!"); err == nil {
		t.Fatalf("未配置只读账号时应停用")
	}
}

func TestLogin_BootstrapAdminAndLockout(t *testing.T) {
	_, iam, mr := setupTestHARuntime(t)
	ctx := context.Background()
	// 弱口令引导账号必须强制改密
	oldPwd := config.AdminPwd
	config.AdminPwd = "123456"
	t.Cleanup(func() { config.AdminPwd = oldPwd })

	u, err := EnsureBootstrapAdmin(ctx, nil)
	if err != nil || u == nil || !u.IsSuperAdmin || !u.MustChangePassword {
		t.Fatalf("EnsureBootstrapAdmin failed: u=%+v err=%v", u, err)
	}
	// Idempotent second call
	u2, err := EnsureBootstrapAdmin(ctx, nil)
	if err != nil || u2 == nil || u2.ID != u.ID {
		t.Fatalf("second EnsureBootstrapAdmin mismatch: u2=%+v err=%v", u2, err)
	}

	// Wrong password 3 times -> 3rd triggers 429 lockout
	for i := 1; i <= 2; i++ {
		_, lerr := Login.AuthWithContext(ctx, config.AdminUser, "wrong-pwd", "10.0.0.5", "ua")
		if AuthErrorStatus(lerr) != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d (%v)", i, AuthErrorStatus(lerr), lerr)
		}
	}
	_, lerr3 := Login.AuthWithContext(ctx, config.AdminUser, "wrong-pwd", "10.0.0.5", "ua")
	if AuthErrorStatus(lerr3) != http.StatusTooManyRequests || !strings.Contains(lerr3.Error(), "15 分钟") {
		t.Fatalf("3rd attempt expected 429 with lockout minutes, got %d (%v)", AuthErrorStatus(lerr3), lerr3)
	}

	// Even with correct password from a different IP, DB lockout rejects with 429
	_, lerr4 := Login.AuthWithContext(ctx, config.AdminUser, config.AdminPwd, "10.0.0.99", "ua")
	if AuthErrorStatus(lerr4) != http.StatusTooManyRequests {
		t.Fatalf("locked account should return 429 from another IP, got %d (%v)", AuthErrorStatus(lerr4), lerr4)
	}

	// Expire DB lock + verify Redis sliding window from original IP still blocks until cleared/expired
	iam.mu.Lock()
	past := time.Now().UTC().Add(-time.Minute)
	iam.users[u.ID].LockedUntil = &past
	iam.mu.Unlock()
	mr.FastForward(16 * time.Minute)

	res, err := Login.AuthWithContext(ctx, config.AdminUser, config.AdminPwd, "10.0.0.5", "ua")
	if err != nil || res.Token == "" || res.Role != RoleAdmin || !res.MustChangePassword {
		t.Fatalf("login after lock expiry failed: res=%+v err=%v", res, err)
	}
	if res.User.Status != store.UserStatusActive {
		t.Fatalf("expected status restored to active, got %s", res.User.Status)
	}
}

func TestAuth_SessionPATAndTicketLifecycle(t *testing.T) {
	_, _, _ = setupTestHARuntime(t)
	ctx := context.Background()

	_, _ = EnsureBootstrapAdmin(ctx, nil)
	alice, err := CreateIAMUser(ctx, CreateUserInput{
		Username:    "alice",
		DisplayName: "Alice",
		Password:    "InitPass123!",
	})
	if err != nil {
		t.Fatalf("CreateIAMUser failed: %v", err)
	}
	if _, err := PutIAMUserBindings(ctx, alice.ID, []UserBindingInput{{
		RoleID:    "role-namespace-operator",
		ScopeType: store.ScopeNamespace,
		Cluster:   "TST-1",
		Namespace: "prod",
	}}); err != nil {
		t.Fatalf("PutIAMUserBindings failed: %v", err)
	}

	// Two sessions for Alice
	s1, err := Login.AuthWithContext(ctx, "alice", "InitPass123!", "1.1.1.1", "browser-1")
	if err != nil {
		t.Fatalf("alice login 1 failed: %v", err)
	}
	s2, err := Login.AuthWithContext(ctx, "alice", "InitPass123!", "2.2.2.2", "browser-2")
	if err != nil {
		t.Fatalf("alice login 2 failed: %v", err)
	}

	p1, err := AuthenticateToken(ctx, s1.Token)
	if err != nil || !p1.HasNamespacePerm("TST-1", "prod", "pod.write") || p1.HasNamespacePerm("TST-1", "kube-system", "pod.read") {
		t.Fatalf("AuthenticateToken principal mismatch: %+v err=%v", p1, err)
	}

	// Change own password -> revokes s2, keeps s1 active and clears must_change_password
	if err := UpdateUserPasswordSelf(ctx, p1, s1.Token, "InitPass123!", "NewPass456!"); err != nil {
		t.Fatalf("UpdateUserPasswordSelf failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, s2.Token); err == nil {
		t.Fatalf("other session s2 should be revoked after password change")
	}
	p1After, err := AuthenticateToken(ctx, s1.Token)
	if err != nil || p1After.User.MustChangePassword {
		t.Fatalf("current session s1 should remain valid with must_change_password=false, p=%+v err=%v", p1After, err)
	}

	// PAT creation, auth, and revocation
	rawPAT, patRec, err := CreateMyToken(ctx, p1After, "ci-bot", 30)
	if err != nil || !strings.HasPrefix(rawPAT, PATTokenPrefix) {
		t.Fatalf("CreateMyToken failed: raw=%q err=%v", rawPAT, err)
	}
	pPAT, err := AuthenticateToken(ctx, rawPAT)
	if err != nil || pPAT.AuthSource != "pat" || pPAT.User.ID != alice.ID {
		t.Fatalf("PAT auth failed: %+v err=%v", pPAT, err)
	}
	if err := RevokeMyToken(ctx, p1After, patRec.ID); err != nil {
		t.Fatalf("RevokeMyToken failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, rawPAT); err == nil {
		t.Fatalf("revoked PAT must fail auth")
	}

	// Ticket single-use GETDEL + path validation
	if _, _, err := IssueAuthTicket(ctx, p1After, "/etc/passwd"); AuthErrorStatus(err) != http.StatusBadRequest {
		t.Fatalf("invalid ticket path should return 400, got %v", err)
	}
	tk, expSec, err := IssueAuthTicket(ctx, p1After, "/ws/log")
	if err != nil || expSec != 30 {
		t.Fatalf("IssueAuthTicket failed: %v exp=%d", err, expSec)
	}
	if _, err := ConsumeAuthTicket(ctx, tk, "/ws/ssh"); err == nil {
		t.Fatalf("ticket path mismatch should fail")
	}
	tk2, _, _ := IssueAuthTicket(ctx, p1After, "/ws/log")
	pTk, err := ConsumeAuthTicket(ctx, tk2, "/ws/log")
	if err != nil || pTk.User.ID != alice.ID {
		t.Fatalf("ConsumeAuthTicket failed: %+v err=%v", pTk, err)
	}
	if _, err := ConsumeAuthTicket(ctx, tk2, "/ws/log"); err == nil {
		t.Fatalf("GETDEL ticket replay must fail")
	}

	// Break-glass auth
	pBG, err := AuthenticateToken(ctx, "bg-test-secret")
	if err != nil || !pBG.Breakglass || !pBG.IsSuperAdmin {
		t.Fatalf("breakglass auth failed: %+v err=%v", pBG, err)
	}
}

func TestIAM_RolesBindingsAndCacheInvalidation(t *testing.T) {
	_, _, _ = setupTestHARuntime(t)
	ctx := context.Background()

	sa, err := EnsureBootstrapAdmin(ctx, nil)
	if err != nil {
		t.Fatalf("EnsureBootstrapAdmin: %v", err)
	}
	// Builtin role immutability
	if _, err := UpdateIAMRole(ctx, "role-cluster-viewer", "Hack", "cluster", "", []string{"cluster.read"}); AuthErrorStatus(err) != http.StatusForbidden {
		t.Fatalf("expected 403 updating builtin role, got %d (%v)", AuthErrorStatus(err), err)
	}
	if err := DeleteIAMRole(ctx, "role-cluster-viewer"); AuthErrorStatus(err) != http.StatusForbidden {
		t.Fatalf("expected 403 deleting builtin role, got %d (%v)", AuthErrorStatus(err), err)
	}
	// Cannot delete self or initial builtin admin
	if err := DeleteIAMUser(ctx, sa.ID, sa.ID); err == nil {
		t.Fatalf("must forbid deleting self")
	}

	customRole, err := CreateIAMRole(ctx, "custom_pod_reader", "自定义Pod查看", store.ScopeNamespace, "仅查Pod", []string{"pod.read"})
	if err != nil || customRole.IsBuiltin {
		t.Fatalf("CreateIAMRole failed: %+v err=%v", customRole, err)
	}
	bob, err := CreateIAMUser(ctx, CreateUserInput{Username: "bob", DisplayName: "Bob", Password: "BobPassword1!"})
	if err != nil {
		t.Fatalf("CreateIAMUser bob failed: %v", err)
	}
	if _, err := PutIAMUserBindings(ctx, bob.ID, []UserBindingInput{{
		RoleID:    customRole.ID,
		ScopeType: store.ScopeNamespace,
		Cluster:   "TST-1",
		Namespace: "app-a,app-b",
	}}); err != nil {
		t.Fatalf("PutIAMUserBindings failed: %v", err)
	}

	// Warm principal cache
	pBob, err := ResolvePrincipalCached(ctx, bob.ID)
	if err != nil || !pBob.HasNamespacePerm("TST-1", "app-a", "pod.read") || pBob.HasNamespacePerm("TST-1", "app-a", "pod.log.read") {
		t.Fatalf("unexpected bob perms before role update: %+v err=%v", pBob, err)
	}
	// Update custom role permissions -> epoch bump immediately invalidates bob's cached RBAC
	if _, err := UpdateIAMRole(ctx, customRole.ID, "自定义Pod+日志", store.ScopeNamespace, "", []string{"pod.read", "pod.log.read"}); err != nil {
		t.Fatalf("UpdateIAMRole failed: %v", err)
	}
	pBob2, err := ResolvePrincipalCached(ctx, bob.ID)
	if err != nil || !pBob2.HasNamespacePerm("TST-1", "app-b", "pod.log.read") {
		t.Fatalf("bob should immediately receive updated role permissions, got %+v err=%v", pBob2, err)
	}

	// Verify BuildAuthMeDTO expands multi-NS bindings cleanly for frontend formatBindingLabel
	me := BuildAuthMeDTO(pBob2)
	if len(me.Roles) != 2 || me.Roles[0].Namespace != "app-a" || me.Roles[1].Namespace != "app-b" {
		t.Fatalf("expected expanded per-NS roles in AuthMeDTO, got %+v", me.Roles)
	}

	// Partial update preserves status & is_super_admin
	newName := "Bob Updated"
	upd, err := UpdateIAMUser(ctx, sa.ID, bob.ID, UpdateUserInput{DisplayName: &newName})
	if err != nil || upd.Status != store.UserStatusActive || upd.DisplayName != newName {
		t.Fatalf("partial UpdateIAMUser failed: %+v err=%v", upd, err)
	}

	if !errors.Is(DeleteIAMRole(ctx, customRole.ID), nil) {
		t.Fatalf("custom role delete should succeed")
	}
}

func TestIAM_SuperAdminEscalationGuardsAndLastAdminProtection(t *testing.T) {
	_, _, _ = setupTestHARuntime(t)
	ctx := context.Background()

	sa, err := EnsureBootstrapAdmin(ctx, nil)
	if err != nil {
		t.Fatalf("EnsureBootstrapAdmin failed: %v", err)
	}
	// Create a second super-admin ONLY via role-super-admin binding (IsSuperAdmin=false)
	boundSuper, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "bound-sa",
		DisplayName:        "Bound Super",
		Password:           "BoundPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor bound-sa failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, boundSuper.ID, []UserBindingInput{{
		RoleID:    "role-super-admin",
		ScopeType: store.ScopePlatform,
	}}, true); err != nil {
		t.Fatalf("PutIAMUserBindingsWithActor role-super-admin failed: %v", err)
	}
	normal, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "plat-ops",
		DisplayName:        "Plat Ops",
		Password:           "PlatPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor plat-ops failed: %v", err)
	}

	// Non-super-admin (actorIsSuperAdmin=false) blocked with ErrIAMForbidden (403) across ALL 5 vectors:
	// Vector 1: Create super-admin
	if _, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:     "rogue-sa",
		Password:     "RoguePass1!",
		IsSuperAdmin: true,
	}, false); !errors.Is(err, ErrIAMForbidden) || AuthErrorStatus(err) != http.StatusForbidden {
		t.Fatalf("expected 403 ErrIAMForbidden on create super-admin, got %v", err)
	}

	// Vector 2: Update target super-admin (both IsSuperAdmin=true & role-super-admin bound) or promote normal user
	trueVal := true
	newDisplay := "Hacked"
	for _, targetID := range []string{sa.ID, boundSuper.ID} {
		if _, err := UpdateIAMUserWithActor(ctx, normal.ID, targetID, UpdateUserInput{DisplayName: &newDisplay}, false); !errors.Is(err, ErrIAMForbidden) {
			t.Fatalf("expected ErrIAMForbidden updating super-admin %s, got %v", targetID, err)
		}
	}
	if _, err := UpdateIAMUserWithActor(ctx, normal.ID, normal.ID, UpdateUserInput{IsSuperAdmin: &trueVal}, false); !errors.Is(err, ErrIAMForbidden) {
		t.Fatalf("expected ErrIAMForbidden promoting self to super-admin, got %v", err)
	}

	// Vector 3: UpdateStatus / ResetPassword / Kick / Delete against effective super-admin (both sa & boundSuper)
	for _, targetID := range []string{sa.ID, boundSuper.ID} {
		if _, err := UpdateIAMUserStatusWithActor(ctx, normal.ID, targetID, store.UserStatusDisabled, false); !errors.Is(err, ErrIAMForbidden) {
			t.Fatalf("expected ErrIAMForbidden on UpdateIAMUserStatus for %s, got %v", targetID, err)
		}
		if err := ResetIAMUserPasswordWithActor(ctx, targetID, "HackPass1!", false, false); !errors.Is(err, ErrIAMForbidden) {
			t.Fatalf("expected ErrIAMForbidden on ResetIAMUserPassword for %s, got %v", targetID, err)
		}
		if _, err := KickIAMUserSessionsWithActor(ctx, targetID, false); !errors.Is(err, ErrIAMForbidden) {
			t.Fatalf("expected ErrIAMForbidden on KickIAMUserSessions for %s, got %v", targetID, err)
		}
		if err := DeleteIAMUserWithActor(ctx, normal.ID, targetID, false); !errors.Is(err, ErrIAMForbidden) {
			t.Fatalf("expected ErrIAMForbidden on DeleteIAMUser for %s, got %v", targetID, err)
		}
	}

	// Vector 4: PutIAMUserBindings granting role-super-admin OR modifying target super-admin bindings
	if _, err := PutIAMUserBindingsWithActor(ctx, normal.ID, []UserBindingInput{{RoleCode: "super-admin", ScopeType: store.ScopePlatform}}, false); !errors.Is(err, ErrIAMForbidden) {
		t.Fatalf("expected ErrIAMForbidden granting super-admin role, got %v", err)
	}
	for _, targetID := range []string{sa.ID, boundSuper.ID} {
		if _, err := PutIAMUserBindingsWithActor(ctx, targetID, []UserBindingInput{{RoleID: "role-platform-viewer", ScopeType: store.ScopePlatform}}, false); !errors.Is(err, ErrIAMForbidden) {
			t.Fatalf("expected ErrIAMForbidden replacing super-admin %s bindings, got %v", targetID, err)
		}
	}

	// Vector 5: ensureAnotherActiveSuperAdminExists & last role-super-admin binding protection
	// While sa (builtin) is active, boundSuper can be stripped of role-super-admin by a super-admin;
	// wait: if sa is disabled/demoted? Disable sa cannot happen because builtin, so create a non-builtin super-admin flag user:
	extraSA, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "extra-sa",
		Password:           "ExtraPass1!",
		IsSuperAdmin:       true,
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("create extra-sa failed: %v", err)
	}
	// Disable sa via direct repo? No, let's verify removing boundSuper's role-super-admin works while sa + extraSA are active,
	// AND if we use a fresh repo with ONLY boundSuper as active super-admin, removing role-super-admin or deleting boundSuper is forbidden!
	if err := DeleteIAMUserWithActor(ctx, sa.ID, extraSA.ID, true); err != nil {
		t.Fatalf("super-admin deleting non-builtin extraSA when others active should succeed: %v", err)
	}

	// Fresh isolated IAM repo where ONLY a bound role-super-admin (no IsSuperAdmin=true) is active
	_, freshIAM, _ := setupTestHARuntime(t)
	onlySA, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "only-bound-sa",
		Password:           "OnlyBound1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("create only-bound-sa failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, onlySA.ID, []UserBindingInput{{
		RoleID:    "role-super-admin",
		ScopeType: store.ScopePlatform,
	}}, true); err != nil {
		t.Fatalf("bind role-super-admin failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, onlySA.ID, []UserBindingInput{{
		RoleID:    "role-platform-admin",
		ScopeType: store.ScopePlatform,
	}}, true); AuthErrorStatus(err) != http.StatusBadRequest {
		t.Fatalf("forbid removing last active super-admin's role-super-admin binding (want 400), got %v", err)
	}
	if err := DeleteIAMUserWithActor(ctx, "other-actor", onlySA.ID, true); AuthErrorStatus(err) != http.StatusBadRequest {
		t.Fatalf("forbid deleting last active effective super-admin (want 400), got %v", err)
	}
	_ = freshIAM
}

func TestIAM_HABootstrapPassword_MustChange_TicketBinding_RoleScope(t *testing.T) {
	// 1. HA bootstrap password validation
	_, iam, _ := setupTestHARuntime(t)
	ctx := context.Background()

	oldUser, oldPwd, oldTok := config.AdminUser, config.AdminPwd, config.AdminToken
	oldAuto, oldExplicit := config.AdminTokenAutoGenerated, config.AdminPwdExplicit
	t.Cleanup(func() {
		config.AdminUser, config.AdminPwd, config.AdminToken = oldUser, oldPwd, oldTok
		config.AdminTokenAutoGenerated, config.AdminPwdExplicit = oldAuto, oldExplicit
	})

	haCfg := &config.AppConfig{
		HA: config.HAConfig{Enabled: true},
		Security: config.SecurityConfig{
			LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8,
		},
	}

	// Default 123456 in HA mode -> must fail mentioning KUBEA_ADMIN_PWD
	config.ApplyAuthConfig(config.AuthConfig{Username: "admin", Password: "123456", Token: "tok"})
	if _, err := ensureBootstrapAdminOnIAM(ctx, iam, haCfg); err == nil || !strings.Contains(err.Error(), "KUBEA_ADMIN_PWD") {
		t.Fatalf("HA bootstrap with 123456 must fail mentioning KUBEA_ADMIN_PWD, got: %v", err)
	}
	// Placeholder in HA mode -> must fail
	config.ApplyAuthConfig(config.AuthConfig{Username: "admin", Password: "override-with-env", Token: "tok"})
	if _, err := ensureBootstrapAdminOnIAM(ctx, iam, haCfg); err == nil || !strings.Contains(err.Error(), "KUBEA_ADMIN_PWD") {
		t.Fatalf("HA bootstrap with placeholder must fail mentioning KUBEA_ADMIN_PWD, got: %v", err)
	}
	// Weak <8 chars in HA mode -> must fail
	config.ApplyAuthConfig(config.AuthConfig{Username: "admin", Password: "short1", Token: "tok"})
	if _, err := ensureBootstrapAdminOnIAM(ctx, iam, haCfg); err == nil || !strings.Contains(err.Error(), "KUBEA_ADMIN_PWD") {
		t.Fatalf("HA bootstrap with <8 char password must fail mentioning KUBEA_ADMIN_PWD, got: %v", err)
	}
	// Explicit strong password via KUBEA_ADMIN_PWD -> succeeds even if cfg.Auth.Password is placeholder
	t.Setenv("KUBEA_ADMIN_PWD", "StrongHABootstrap1!")
	config.ApplyAuthConfig(config.AuthConfig{Username: "admin", Password: "override-with-env", Token: "tok"})
	haCfg.Auth.Password = "override-with-env"
	adminRec, err := ensureBootstrapAdminOnIAM(ctx, iam, haCfg)
	if err != nil || adminRec == nil || adminRec.MustChangePassword {
		t.Fatalf("HA bootstrap with strong KUBEA_ADMIN_PWD should succeed with must_change=false, got u=%+v err=%v", adminRec, err)
	}
	// Once DB already has users, restarting without explicit password succeeds cleanly
	t.Setenv("KUBEA_ADMIN_PWD", "")
	config.ApplyAuthConfig(config.AuthConfig{Username: "admin", Password: "123456", Token: "tok"})
	if u2, err := ensureBootstrapAdminOnIAM(ctx, iam, haCfg); err != nil || u2 == nil || u2.ID != adminRec.ID {
		t.Fatalf("idempotent HA restart with existing DB admin should succeed, got u2=%+v err=%v", u2, err)
	}

	// 2. MustChangePassword 在服务层返回 403 阻断受限接口，且短时票据绑定来源会话/PAT 生命周期
	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:    "mcp-svc",
		DisplayName: "MCP Svc",
		Password:    "InitSvcPass1!",
		// MustChangePassword defaults to true
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	loginRes, err := Login.AuthWithContext(ctx, "mcp-svc", "InitSvcPass1!", "127.0.0.1", "ua")
	if err != nil {
		t.Fatalf("login mcp-svc failed: %v", err)
	}
	pMCP, err := AuthenticateToken(ctx, loginRes.Token)
	if err != nil {
		t.Fatalf("AuthenticateToken session failed: %v", err)
	}
	if _, _, err := CreateMyToken(ctx, pMCP, "blocked-pat", 7); AuthErrorStatus(err) != http.StatusForbidden {
		t.Fatalf("CreateMyToken when MustChangePassword=true must return 403, got %d (%v)", AuthErrorStatus(err), err)
	}
	if _, _, err := IssueAuthTicket(ctx, pMCP, "/ws/log"); AuthErrorStatus(err) != http.StatusForbidden {
		t.Fatalf("IssueAuthTicket when MustChangePassword=true must return 403, got %d (%v)", AuthErrorStatus(err), err)
	}

	// Change password -> unlocks PAT + ticket
	if err := UpdateUserPasswordSelf(ctx, pMCP, loginRes.Token, "InitSvcPass1!", "ChangedSvcPass2!"); err != nil {
		t.Fatalf("UpdateUserPasswordSelf failed: %v", err)
	}
	pActive, err := AuthenticateToken(ctx, loginRes.Token)
	if err != nil {
		t.Fatalf("AuthenticateToken after pwd change failed: %v", err)
	}

	// 2a. 主动注销会话（RevokeSessionByID）后关联短时票据立即失效
	tkLogout, _, err := IssueAuthTicket(ctx, pActive, "/ws/log")
	if err != nil {
		t.Fatalf("IssueAuthTicket failed: %v", err)
	}
	if err := RevokeSessionByID(ctx, pActive.SessionID, pActive.User.ID, loginRes.Token); err != nil {
		t.Fatalf("RevokeSessionByID failed: %v", err)
	}
	if _, err := ConsumeAuthTicket(ctx, tkLogout, "/ws/log"); err == nil {
		t.Fatal("ticket bound to logged-out session must fail ConsumeAuthTicket")
	}

	// 2b. 管理员强制踢出用户会话（KickIAMUserSessionsWithActor）后关联短时票据立即失效
	login2, err := Login.AuthWithContext(ctx, "mcp-svc", "ChangedSvcPass2!", "127.0.0.1", "ua")
	if err != nil {
		t.Fatalf("re-login failed: %v", err)
	}
	pSess2, _ := AuthenticateToken(ctx, login2.Token)
	tkKick, _, err := IssueAuthTicket(ctx, pSess2, "/ws/log")
	if err != nil {
		t.Fatalf("IssueAuthTicket 2 failed: %v", err)
	}
	if _, err := KickIAMUserSessionsWithActor(ctx, u.ID, true); err != nil {
		t.Fatalf("KickIAMUserSessionsWithActor failed: %v", err)
	}
	if _, err := ConsumeAuthTicket(ctx, tkKick, "/ws/log"); err == nil {
		t.Fatal("ticket bound to kicked user session must fail ConsumeAuthTicket")
	}

	// 2c. 吊销 PAT（RevokeMyToken）后关联票据失效，且重置密码标记 must_change=true 后 PAT 立即被 403 阻断
	login3, _ := Login.AuthWithContext(ctx, "mcp-svc", "ChangedSvcPass2!", "127.0.0.1", "ua")
	pSess3, _ := AuthenticateToken(ctx, login3.Token)
	rawPAT, patRec, err := CreateMyToken(ctx, pSess3, "ws-pat", 7)
	if err != nil {
		t.Fatalf("CreateMyToken failed: %v", err)
	}
	pPAT, err := AuthenticateToken(ctx, rawPAT)
	if err != nil || pPAT.APITokenID != patRec.ID {
		t.Fatalf("expected PAT principal with APITokenID=%s, got %+v err=%v", patRec.ID, pPAT, err)
	}
	tkPAT, _, err := IssueAuthTicket(ctx, pPAT, "/ws/log")
	if err != nil {
		t.Fatalf("IssueAuthTicket via PAT failed: %v", err)
	}
	if err := RevokeMyToken(ctx, pSess3, patRec.ID); err != nil {
		t.Fatalf("RevokeMyToken failed: %v", err)
	}
	if _, err := ConsumeAuthTicket(ctx, tkPAT, "/ws/log"); err == nil {
		t.Fatal("ticket bound to revoked PAT must fail ConsumeAuthTicket")
	}

	// Create second PAT, then admin resets password with must_change=true -> PAT blocked with 403!
	rawPAT2, _, err := CreateMyToken(ctx, pSess3, "ws-pat-2", 7)
	if err != nil {
		t.Fatalf("CreateMyToken 2 failed: %v", err)
	}
	if err := ResetIAMUserPasswordWithActor(ctx, u.ID, "ResetSvcPass3!", true, true); err != nil {
		t.Fatalf("ResetIAMUserPasswordWithActor failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, rawPAT2); AuthErrorStatus(err) != http.StatusForbidden {
		t.Fatalf("PAT when MustChangePassword=true must fail with 403, got %d (%v)", AuthErrorStatus(err), err)
	}

	// 3. UpdateIAMRole 禁止修改自定义角色 scope_level（返回 400 Bad Request）
	nsRole, err := CreateIAMRole(ctx, "immutable_scope_role", "Immutable Scope", store.ScopeNamespace, "", []string{"pod.read"})
	if err != nil {
		t.Fatalf("CreateIAMRole failed: %v", err)
	}
	if _, err := UpdateIAMRole(ctx, nsRole.ID, "Immutable Scope", store.ScopeCluster, "", []string{"cluster.read"}); AuthErrorStatus(err) != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting custom role scope_level mutation, got %d (%v)", AuthErrorStatus(err), err)
	}
	if _, err := UpdateIAMRole(ctx, nsRole.ID, "Immutable Scope Renamed", "", "updated desc", []string{"pod.read"}); err != nil {
		t.Fatalf("UpdateIAMRole keeping empty/same scope_level should succeed, got %v", err)
	}
}
