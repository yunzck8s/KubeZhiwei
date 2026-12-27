package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
)

const (
	// PATTokenPrefix 个人访问令牌固定前缀
	PATTokenPrefix = "kubea_pat_"
	// AuthTicketTTLSeconds WS/SSE 一次性短时票据有效期（秒）
	AuthTicketTTLSeconds = 30
	maxBcryptPasswordLen = 72
)

// AuthError 带 HTTP 状态码的认证/会话错误
type AuthError struct {
	Status int
	Msg    string
}

func (e *AuthError) Error() string {
	return e.Msg
}

func newAuthErr(status int, msg string) error {
	return &AuthError{Status: status, Msg: msg}
}

// AuthErrorStatus 提取错误对应的 HTTP 状态码（默认 500）
func AuthErrorStatus(err error) int {
	var ae *AuthError
	if errors.As(err, &ae) && ae.Status > 0 {
		return ae.Status
	}
	var ie *IAMError
	if errors.As(err, &ie) && ie.Status > 0 {
		return ie.Status
	}
	switch {
	case errors.Is(err, ErrIAMForbidden):
		return http.StatusForbidden
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, store.ErrConflict):
		return http.StatusConflict
	case errors.Is(err, store.ErrBuiltinImmutable):
		return http.StatusForbidden
	case errors.Is(err, store.ErrValidation):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

// TicketPayload Redis 一次性短时票据负载（绑定签发凭据与令牌版本）
type TicketPayload struct {
	UserID       string `json:"user_id"`
	Path         string `json:"path"`
	AuthSource   string `json:"auth_source"`
	Breakglass   bool   `json:"breakglass"`
	SessionID    string `json:"session_id,omitempty"`
	APITokenID   string `json:"api_token_id,omitempty"`
	TokenVersion int64  `json:"token_version,omitempty"`
}

var (
	memTicketMu sync.Mutex
	memTickets  = make(map[string]memTicketEntry)
)

type memTicketEntry struct {
	payload   TicketPayload
	expiresAt time.Time
}

// EffectiveSecurityConfig 读取当前生效的 SecurityConfig（叠加默认值与环境变量覆盖）
func EffectiveSecurityConfig() config.SecurityConfig {
	wh := config.GetWebhookConfig()
	var sec config.SecurityConfig
	if wh != nil {
		sec = wh.Security
	}
	tmp := config.AppConfig{Security: sec}
	config.ApplyHARBACDefaultsAndEnv(&tmp)
	return tmp.Security
}

// HashPassword 使用 bcrypt 哈希用户密码并校验最小/最大长度
func HashPassword(raw string) (string, error) {
	sec := EffectiveSecurityConfig()
	minLen := sec.PasswordMinLength
	if minLen <= 0 {
		minLen = config.DefaultPasswordMinLength
	}
	if len(raw) < minLen {
		return "", newAuthErr(http.StatusBadRequest, fmt.Sprintf("密码长度至少 %d 位", minLen))
	}
	if len(raw) > maxBcryptPasswordLen {
		return "", newAuthErr(http.StatusBadRequest, fmt.Sprintf("密码长度不能超过 %d 字节", maxBcryptPasswordLen))
	}
	sum, err := bcrypt.GenerateFromPassword([]byte(raw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(sum), nil
}

// HashBootstrapPassword 为引导管理员密码生成 bcrypt 摘要（支持非标准长度环境变量密码提示）
func HashBootstrapPassword(raw string) (string, error) {
	if raw == "" {
		raw = "123456"
	}
	if len(raw) > maxBcryptPasswordLen {
		return "", fmt.Errorf("引导管理员密码超过 bcrypt 72 字节上限")
	}
	sum, err := bcrypt.GenerateFromPassword([]byte(raw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(sum), nil
}

// VerifyPassword 校验明文密码与 bcrypt 摘要是否匹配
func VerifyPassword(hash, raw string) bool {
	if strings.TrimSpace(hash) == "" || raw == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(raw)) == nil
}

// GenerateOpaqueToken 生成指定随机字节数的 URL 安全不透明令牌
func GenerateOpaqueToken(byteLen int) (string, error) {
	if byteLen <= 0 {
		byteLen = 32
	}
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// GeneratePAT 生成 kubea_pat_ + 32 字符随机访问令牌及前缀摘要
func GeneratePAT() (rawToken, prefix string, err error) {
	suffix, err := GenerateOpaqueToken(24) // 24 bytes -> 32 base64url chars
	if err != nil {
		return "", "", err
	}
	raw := PATTokenPrefix + suffix
	pref := raw
	if len(pref) > 16 {
		pref = pref[:16]
	}
	return raw, pref, nil
}

// ConstantTimeTokenEqual 常数时间比对令牌，空串恒返回 false
func ConstantTimeTokenEqual(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// CreateSessionForUser 为登录用户签发 32 字节不透明会话令牌并写入 MySQL 与 Redis 缓存
func CreateSessionForUser(ctx context.Context, u *store.UserRecord, clientIP, userAgent string) (string, *store.SessionRecord, error) {
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil || u == nil {
		return "", nil, newAuthErr(http.StatusInternalServerError, "IAM 运行时未初始化")
	}
	rawToken, err := GenerateOpaqueToken(32)
	if err != nil {
		return "", nil, err
	}
	sec := EffectiveSecurityConfig()
	ttl := sec.SessionTTL()
	now := time.Now().UTC()
	expiresAt := now.Add(ttl)
	tokenHash := store.HashToken(rawToken)
	ua := strings.TrimSpace(userAgent)
	if len(ua) > 500 {
		ua = ua[:500]
	}
	sess := &store.SessionRecord{
		UserID:     u.ID,
		TokenHash:  tokenHash,
		ClientIP:   strings.TrimSpace(clientIP),
		UserAgent:  ua,
		ExpiresAt:  expiresAt,
		LastSeenAt: now,
		CreatedAt:  now,
	}
	if err := rt.IAM.CreateSession(ctx, sess); err != nil {
		return "", nil, err
	}
	cacheSessionInRedis(ctx, tokenHash, sess.ID, u.ID, u.TokenVersion, expiresAt)
	SetUserVersionCache(ctx, u.ID, u.TokenVersion, ttl)
	seedAsyncTouch("sess:"+sess.ID, now)
	return rawToken, sess, nil
}

// AuthenticateToken 按 Break-glass -> PAT -> Session 顺序校验 Bearer/Query 令牌并解析 Principal
func AuthenticateToken(ctx context.Context, rawToken string) (*store.Principal, error) {
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		return nil, newAuthErr(http.StatusUnauthorized, "未提供认证令牌")
	}

	sec := EffectiveSecurityConfig()
	if ConstantTimeTokenEqual(tok, sec.BreakglassToken) {
		return BuildBreakglassPrincipal(), nil
	}

	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return nil, newAuthErr(http.StatusUnauthorized, "未登录或登录已失效")
	}

	if strings.HasPrefix(tok, PATTokenPrefix) {
		return authenticatePAT(ctx, rt, tok)
	}
	return authenticateSessionToken(ctx, rt, tok)
}

func authenticatePAT(ctx context.Context, rt *HARuntime, rawToken string) (*store.Principal, error) {
	tokenHash := store.HashToken(rawToken)
	now := time.Now().UTC()

	if p, err, handled := authenticatePATFromRedis(ctx, rt, tokenHash, now); handled {
		return p, err
	}

	rec, err := rt.IAM.GetAPITokenByHash(ctx, tokenHash)
	if err != nil || rec == nil {
		return nil, newAuthErr(http.StatusUnauthorized, "访问令牌无效或不存在")
	}
	if rec.RevokedAt != nil || (rec.ExpiresAt != nil && now.After(*rec.ExpiresAt)) || isLocallyRevokedPAT(rec.ID, now) {
		return nil, newAuthErr(http.StatusUnauthorized, "访问令牌已过期或已吊销")
	}
	p, err := ResolvePrincipalCached(ctx, rec.UserID)
	if err != nil || p == nil || p.User.Status != store.UserStatusActive {
		return nil, newAuthErr(http.StatusUnauthorized, "所属账号已禁用或不存在")
	}
	if p.User.MustChangePassword {
		return nil, newAuthErr(http.StatusForbidden, "首次登录或密码已重置，请先修改密码")
	}
	if cachePATInRedis(ctx, rt, tokenHash, rec, p.User) {
		return nil, newAuthErr(http.StatusUnauthorized, "访问令牌已过期或已吊销")
	}
	SetUserVersionCache(ctx, p.User.ID, p.User.TokenVersion, EffectiveSecurityConfig().SessionTTL())
	if rec.LastUsedAt == nil || now.Sub(*rec.LastUsedAt) > touchAPITokenInterval {
		scheduleAsyncTouchPAT(rt.IAM, rec.ID, now)
	} else {
		seedAsyncTouch("pat:"+rec.ID, *rec.LastUsedAt)
	}
	out := p.Clone()
	out.AuthSource = "pat"
	out.SessionID = ""
	out.APITokenID = rec.ID
	return out, nil
}

func authenticateSessionToken(ctx context.Context, rt *HARuntime, rawToken string) (*store.Principal, error) {
	tokenHash := store.HashToken(rawToken)
	now := time.Now().UTC()

	if sessID, p, err, handled := authenticateSessionFromRedis(ctx, rt, tokenHash, now); handled {
		if err != nil {
			return nil, err
		}
		out := p.Clone()
		out.AuthSource = "session"
		out.SessionID = sessID
		out.APITokenID = ""
		return out, nil
	}

	sess, err := rt.IAM.GetSessionByTokenHash(ctx, tokenHash)
	if err != nil || sess == nil || sess.RevokedAt != nil || now.After(sess.ExpiresAt) {
		deleteCachedSessionFromRedis(ctx, rt, tokenHash, "")
		return nil, newAuthErr(http.StatusUnauthorized, "未登录或登录已失效")
	}
	u, err := rt.IAM.GetUserByID(ctx, sess.UserID)
	if err != nil || u == nil || u.Status != store.UserStatusActive {
		deleteCachedSessionFromRedis(ctx, rt, tokenHash, sess.ID)
		return nil, newAuthErr(http.StatusUnauthorized, "账号不可用或已被禁用")
	}
	cacheSessionInRedis(ctx, tokenHash, sess.ID, u.ID, u.TokenVersion, sess.ExpiresAt)
	SetUserVersionCache(ctx, u.ID, u.TokenVersion, EffectiveSecurityConfig().SessionTTL())
	if now.Sub(sess.LastSeenAt) > touchSessionInterval {
		scheduleAsyncTouchSession(rt.IAM, sess.ID, now)
	} else {
		seedAsyncTouch("sess:"+sess.ID, sess.LastSeenAt)
	}

	p, err := ResolvePrincipalCached(ctx, sess.UserID)
	if err != nil || p == nil || p.User.Status != store.UserStatusActive {
		deleteCachedSessionFromRedis(ctx, rt, tokenHash, sess.ID)
		return nil, newAuthErr(http.StatusUnauthorized, "账号不可用或已被禁用")
	}
	out := p.Clone()
	out.AuthSource = "session"
	out.SessionID = sess.ID
	out.APITokenID = ""
	return out, nil
}

// IssueAuthTicket 为 WS/SSE/受限下载签发 30 秒一次性短时票据
func IssueAuthTicket(ctx context.Context, p *store.Principal, rawPath string) (string, int, error) {
	if p == nil {
		return "", 0, newAuthErr(http.StatusUnauthorized, "未登录")
	}
	if !p.Breakglass && p.User.MustChangePassword {
		return "", 0, newAuthErr(http.StatusForbidden, "首次登录或密码已重置，请先修改密码")
	}
	cleanPath := strings.TrimSpace(rawPath)
	if idx := strings.IndexByte(cleanPath, '?'); idx >= 0 {
		cleanPath = cleanPath[:idx]
	}
	if cleanPath == "" || (!strings.HasPrefix(cleanPath, "/api/") && cleanPath != "/ws" && !strings.HasPrefix(cleanPath, "/ws/")) || strings.Contains(cleanPath, "..") {
		return "", 0, newAuthErr(http.StatusBadRequest, "非法的票据目标路径，仅允许 /ws 或 /api/ 前缀")
	}
	rawTicket, err := GenerateOpaqueToken(32)
	if err != nil {
		return "", 0, err
	}
	payload := TicketPayload{
		UserID:       p.User.ID,
		Path:         cleanPath,
		AuthSource:   p.AuthSource,
		Breakglass:   p.Breakglass,
		SessionID:    p.SessionID,
		APITokenID:   p.APITokenID,
		TokenVersion: p.User.TokenVersion,
	}
	ttl := time.Duration(AuthTicketTTLSeconds) * time.Second
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		encoded, merr := json.Marshal(payload)
		if merr != nil {
			return "", 0, merr
		}
		if err := rt.Redis.IssueTicket(ctx, store.RedisKeyAuthTicket(rawTicket), string(encoded), ttl); err != nil {
			return "", 0, err
		}
		return rawTicket, AuthTicketTTLSeconds, nil
	}

	memTicketMu.Lock()
	defer memTicketMu.Unlock()
	now := time.Now().UTC()
	for k, v := range memTickets {
		if now.After(v.expiresAt) {
			delete(memTickets, k)
		}
	}
	memTickets[rawTicket] = memTicketEntry{payload: payload, expiresAt: now.Add(ttl)}
	return rawTicket, AuthTicketTTLSeconds, nil
}

// ConsumeAuthTicket 原子消费一次性票据并校验请求路径完全匹配
func ConsumeAuthTicket(ctx context.Context, rawTicket, reqPath string) (*store.Principal, error) {
	ticket := strings.TrimSpace(rawTicket)
	if ticket == "" {
		return nil, newAuthErr(http.StatusUnauthorized, "票据不能为空")
	}

	var payload TicketPayload
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		rawJSON, err := rt.Redis.ConsumeTicket(ctx, store.RedisKeyAuthTicket(ticket))
		if err != nil {
			return nil, newAuthErr(http.StatusUnauthorized, "票据无效、已过期或已被使用")
		}
		if err := json.Unmarshal([]byte(rawJSON), &payload); err != nil {
			return nil, newAuthErr(http.StatusUnauthorized, "票据格式无效")
		}
	} else {
		memTicketMu.Lock()
		entry, ok := memTickets[ticket]
		if ok {
			delete(memTickets, ticket)
		}
		memTicketMu.Unlock()
		if !ok || time.Now().UTC().After(entry.expiresAt) {
			return nil, newAuthErr(http.StatusUnauthorized, "票据无效、已过期或已被使用")
		}
		payload = entry.payload
	}

	if payload.Path == "" || payload.Path != reqPath {
		return nil, newAuthErr(http.StatusUnauthorized, "票据目标路径不匹配")
	}
	if payload.Breakglass {
		return BuildBreakglassPrincipal(), nil
	}
	if payload.AuthSource == "legacy" {
		if payload.UserID == "legacy-readonly" {
			return BuildLegacyReadonlyPrincipal(), nil
		}
		return BuildLegacyAdminPrincipal(), nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return nil, newAuthErr(http.StatusUnauthorized, "IAM 运行时未初始化")
	}
	p, err := ResolvePrincipalCached(ctx, payload.UserID)
	if err != nil || p == nil || p.User.Status != store.UserStatusActive {
		return nil, newAuthErr(http.StatusUnauthorized, "账号不可用或已被禁用")
	}
	if p.User.MustChangePassword {
		return nil, newAuthErr(http.StatusForbidden, "首次登录或密码已重置，请先修改密码")
	}
	now := time.Now().UTC()
	switch payload.AuthSource {
	case "session":
		if strings.TrimSpace(payload.SessionID) == "" {
			return nil, newAuthErr(http.StatusUnauthorized, "票据未绑定有效会话")
		}
		if isSessionMarkedRevokedInRedis(ctx, rt, payload.SessionID) {
			return nil, newAuthErr(http.StatusUnauthorized, "关联会话已注销")
		}
		sess, serr := rt.IAM.GetSessionByID(ctx, payload.SessionID)
		if serr != nil || sess == nil || sess.UserID != payload.UserID || sess.RevokedAt != nil || now.After(sess.ExpiresAt) {
			return nil, newAuthErr(http.StatusUnauthorized, "关联会话已失效或已吊销")
		}
		if p.User.TokenVersion != payload.TokenVersion {
			return nil, newAuthErr(http.StatusUnauthorized, "会话令牌版本已失效")
		}
	case "pat":
		if strings.TrimSpace(payload.APITokenID) == "" {
			return nil, newAuthErr(http.StatusUnauthorized, "票据未绑定有效访问令牌")
		}
		tok, terr := rt.IAM.GetAPITokenByID(ctx, payload.APITokenID)
		if terr != nil || tok == nil || tok.UserID != payload.UserID || tok.RevokedAt != nil || (tok.ExpiresAt != nil && now.After(*tok.ExpiresAt)) {
			return nil, newAuthErr(http.StatusUnauthorized, "关联访问令牌已失效或已吊销")
		}
		marked, _ := isPATMarkedRevokedInRedis(ctx, rt, tok.ID)
		if marked || isLocallyRevokedPAT(tok.ID, now) {
			return nil, newAuthErr(http.StatusUnauthorized, "关联访问令牌已失效或已吊销")
		}
	default:
		return nil, newAuthErr(http.StatusUnauthorized, "票据认证来源无效")
	}
	out := p.Clone()
	out.AuthSource = payload.AuthSource
	out.SessionID = payload.SessionID
	out.APITokenID = payload.APITokenID
	return out, nil
}

// RevokeSessionByID 吊销指定会话并立即清理 Redis 缓存与写入吊销标记
func RevokeSessionByID(ctx context.Context, sessionID, userID, rawToken string) error {
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return nil
	}
	if strings.TrimSpace(sessionID) != "" {
		if err := rt.IAM.RevokeSession(ctx, sessionID, userID); err != nil {
			return err
		}
	}
	var tokenHash string
	if strings.TrimSpace(rawToken) != "" {
		tokenHash = store.HashToken(rawToken)
	}
	if rt.Redis != nil && rt.Redis.Client() != nil {
		if tokenHash == "" && strings.TrimSpace(sessionID) != "" {
			if h, err := rt.Redis.Client().Get(ctx, store.RedisKeyAuthSession("sid:"+sessionID)).Result(); err == nil {
				tokenHash = strings.TrimSpace(h)
			}
		}
		deleteCachedSessionFromRedis(ctx, rt, tokenHash, sessionID)
		if strings.TrimSpace(sessionID) != "" {
			_ = rt.Redis.Client().Set(ctx, store.RedisKeyAuthSession("revoked:"+sessionID), "1", EffectiveSecurityConfig().SessionTTL()).Err()
		}
	}
	return nil
}

// RevokeAllUserSessions 吊销目标用户的全部活跃会话并递增令牌版本
func RevokeAllUserSessions(ctx context.Context, userID string) (int, error) {
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return 0, nil
	}
	active, _ := rt.IAM.ListUserSessions(ctx, userID, "")
	for _, s := range active {
		_ = RevokeSessionByID(ctx, s.ID, userID, "")
	}
	if err := rt.IAM.RevokeUserSessions(ctx, userID); err != nil {
		return 0, err
	}
	ver, err := rt.IAM.BumpTokenVersion(ctx, userID)
	if err == nil {
		SetUserVersionCache(ctx, userID, ver, EffectiveSecurityConfig().SessionTTL())
	}
	InvalidateUserRBAC(ctx, userID)
	return len(active), nil
}

// RevokeOtherUserSessions 吊销除 keepSessionID 以外的其余活跃会话
func RevokeOtherUserSessions(ctx context.Context, userID, keepSessionID string) error {
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return nil
	}
	active, err := rt.IAM.ListUserSessions(ctx, userID, keepSessionID)
	if err != nil {
		return err
	}
	for _, s := range active {
		if keepSessionID != "" && s.ID == keepSessionID {
			continue
		}
		_ = RevokeSessionByID(ctx, s.ID, userID, "")
	}
	return nil
}

// UpdateUserPasswordSelf 当前用户自助修改密码：验证旧密码、更新哈希、吊销其他会话并刷新缓存
func UpdateUserPasswordSelf(ctx context.Context, p *store.Principal, currentRawToken, oldPassword, newPassword string) error {
	if p == nil || p.Breakglass || p.AuthSource == "legacy" || strings.TrimSpace(p.User.ID) == "" {
		return newAuthErr(http.StatusBadRequest, "当前凭证类型不支持修改密码")
	}
	if strings.TrimSpace(oldPassword) == "" {
		return newAuthErr(http.StatusBadRequest, "请输入当前密码")
	}
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return newAuthErr(http.StatusServiceUnavailable, "IAM 运行时未初始化")
	}
	u, err := rt.IAM.GetUserByID(ctx, p.User.ID)
	if err != nil {
		return err
	}
	if !VerifyPassword(u.PasswordHash, oldPassword) {
		return newAuthErr(http.StatusBadRequest, "当前密码不正确")
	}
	newHash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := rt.IAM.UpdateUserPassword(ctx, u.ID, newHash, false, true); err != nil {
		return err
	}
	updated, err := rt.IAM.GetUserByID(ctx, u.ID)
	if err != nil {
		return err
	}
	_ = RevokeOtherUserSessions(ctx, u.ID, p.SessionID)
	ttl := EffectiveSecurityConfig().SessionTTL()
	SetUserVersionCache(ctx, u.ID, updated.TokenVersion, ttl)
	if p.AuthSource == "session" && strings.TrimSpace(currentRawToken) != "" && p.SessionID != "" {
		tokenHash := store.HashToken(currentRawToken)
		expiresAt := time.Now().UTC().Add(ttl)
		if sess, serr := rt.IAM.GetSessionByTokenHash(ctx, tokenHash); serr == nil && sess != nil {
			expiresAt = sess.ExpiresAt
		}
		cacheSessionInRedis(ctx, tokenHash, p.SessionID, u.ID, updated.TokenVersion, expiresAt)
	}
	InvalidateUserRBAC(ctx, u.ID)
	return nil
}

// ListMySessions 列出当前用户活跃会话
func ListMySessions(ctx context.Context, p *store.Principal) ([]store.SessionRecord, error) {
	if p == nil || p.Breakglass || p.AuthSource == "legacy" {
		return []store.SessionRecord{}, nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return []store.SessionRecord{}, nil
	}
	items, err := rt.IAM.ListUserSessions(ctx, p.User.ID, p.SessionID)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return []store.SessionRecord{}, nil
	}
	return items, nil
}

// ListMyTokens 列出当前用户个人访问令牌
func ListMyTokens(ctx context.Context, p *store.Principal) ([]store.APITokenRecord, error) {
	if p == nil || p.Breakglass || p.AuthSource == "legacy" {
		return []store.APITokenRecord{}, nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return []store.APITokenRecord{}, nil
	}
	items, err := rt.IAM.ListAPITokens(ctx, p.User.ID)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return []store.APITokenRecord{}, nil
	}
	return items, nil
}

// CreateMyToken 为当前用户签发个人访问令牌（仅返回一次明文）
func CreateMyToken(ctx context.Context, p *store.Principal, name string, expiresInDays int) (string, *store.APITokenRecord, error) {
	if p == nil || p.Breakglass || p.AuthSource == "legacy" || p.User.ID == "" {
		return "", nil, newAuthErr(http.StatusBadRequest, "当前凭证类型不支持签发个人访问令牌")
	}
	if p.User.MustChangePassword {
		return "", nil, newAuthErr(http.StatusForbidden, "首次登录或密码已重置，请先修改密码")
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > 128 {
		return "", nil, newAuthErr(http.StatusBadRequest, "令牌名称不能为空且不超过 128 字符")
	}
	if expiresInDays < 0 || expiresInDays > 3650 {
		return "", nil, newAuthErr(http.StatusBadRequest, "有效期天数须在 0~3650 之间")
	}
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return "", nil, newAuthErr(http.StatusServiceUnavailable, "IAM 运行时未初始化")
	}
	raw, prefix, err := GeneratePAT()
	if err != nil {
		return "", nil, err
	}
	now := time.Now().UTC()
	var exp *time.Time
	if expiresInDays > 0 {
		t := now.Add(time.Duration(expiresInDays) * 24 * time.Hour)
		exp = &t
	}
	rec := &store.APITokenRecord{
		UserID:      p.User.ID,
		Name:        trimmed,
		TokenPrefix: prefix,
		TokenHash:   store.HashToken(raw),
		ExpiresAt:   exp,
		CreatedAt:   now,
	}
	if err := rt.IAM.CreateAPIToken(ctx, rec); err != nil {
		return "", nil, err
	}
	forgetLocalRevokedPAT(rec.ID)
	return raw, rec, nil
}

// RevokeMyToken 吊销当前用户自己的个人访问令牌
func RevokeMyToken(ctx context.Context, p *store.Principal, tokenID string) error {
	if p == nil || p.Breakglass || p.AuthSource == "legacy" {
		return newAuthErr(http.StatusNotFound, "令牌不存在")
	}
	tid := strings.TrimSpace(tokenID)
	if tid == "" {
		return newAuthErr(http.StatusNotFound, "令牌不存在")
	}
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return newAuthErr(http.StatusServiceUnavailable, "IAM 运行时未初始化")
	}
	tok, err := rt.IAM.GetAPITokenByID(ctx, tid)
	if err != nil {
		return err
	}
	if tok == nil || tok.UserID != p.User.ID {
		return store.ErrNotFound
	}
	if tok.RevokedAt != nil {
		rememberLocalRevokedPAT(tid, patRevokedMarkerTTL)
		return markPATRevokedInRedis(ctx, rt, tid, tok.TokenHash)
	}

	// 预算覆盖本地排队、分布式加锁及 PostgreSQL 写入和确认。
	if ctx == nil {
		ctx = context.Background()
	}
	workCtx, cancel := context.WithTimeout(ctx, patRevokeWorkTimeout)
	defer cancel()
	releaseLocal, err := acquireLocalPATRevokeLock(workCtx, tid)
	if err != nil {
		return err
	}
	defer releaseLocal()

	opToken, err := GenerateOpaqueToken(16)
	if err != nil {
		return err
	}
	releaseRedis, err := acquireRedisPATRevokeLock(workCtx, rt, tid, opToken)
	if err != nil {
		return err
	}
	defer releaseRedis()

	if err := markPATRevokedPendingInRedis(workCtx, rt, tid, tok.TokenHash, opToken); err != nil {
		return err
	}
	rememberLocalPendingRevokedPAT(tid, opToken, patRevokedMarkerTTL)
	if err := workCtx.Err(); err != nil {
		return err
	}
	if err := rt.IAM.RevokeAPIToken(workCtx, tid, p.User.ID); err != nil {
		cur, getErr := rt.IAM.GetAPITokenByID(workCtx, tid)
		if getErr != nil || cur == nil || cur.UserID != p.User.ID {
			return err
		}
		if cur.RevokedAt == nil {
			if patRevokeDefinitelyRejected(err) && clearPATRevokedPendingInRedis(workCtx, rt, tid, opToken) {
				forgetLocalRevokedPATIfOwned(tid, opToken)
			}
			return err
		}
	}
	rememberLocalRevokedPAT(tid, patRevokedMarkerTTL)
	return markPATRevokedInRedis(ctx, rt, tid, tok.TokenHash)
}

// PostgreSQL 明确拒绝语句或驱动未发送语句时允许回滚本次标记。超时、断连和响应丢失后的读回可能早于原语句提交。
func patRevokeDefinitelyRejected(err error) bool {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrLockTimeout) || pgconn.SafeToRetry(err) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.SeverityUnlocalized == "ERROR" || pgErr.Severity == "ERROR")
}
