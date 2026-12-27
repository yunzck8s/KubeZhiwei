package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// 用户状态常量
const (
	UserStatusActive   = "active"
	UserStatusDisabled = "disabled"
	UserStatusLocked   = "locked"
)

// UserRecord 数据库持久化用户完整记录（PasswordHash 永不序列化出网）
type UserRecord struct {
	UserSummary
	PasswordHash     string     `json:"-"`
	FailedLoginCount int        `json:"failed_login_count"`
	LockedUntil      *time.Time `json:"locked_until,omitempty"`
}

// UserFilter 用户分页与筛选条件
type UserFilter struct {
	Keyword  string
	Status   string
	Page     int
	PageSize int
}

// Role RBAC 角色实体
type Role struct {
	ID          string    `json:"id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ScopeLevel  string    `json:"scope_level"` // platform | cluster | namespace
	Builtin     bool      `json:"builtin"`
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// UserRoleBinding 用户-角色-范围绑定关系
type UserRoleBinding struct {
	ID            string     `json:"id"`
	UserID        string     `json:"user_id"`
	RoleID        string     `json:"role_id"`
	RoleCode      string     `json:"role_code"`
	RoleName      string     `json:"role_name"`
	ScopeType     string     `json:"scope_type"` // platform | cluster | namespace
	Cluster       string     `json:"cluster,omitempty"`
	AllNamespaces bool       `json:"all_namespaces"`
	Namespaces    []string   `json:"namespaces"`
	HostScope     *HostScope `json:"host_scope,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// SessionRecord 登录会话记录（仅存 TokenHash）
type SessionRecord struct {
	ID         string     `json:"id"`
	UserID     string     `json:"user_id"`
	TokenHash  string     `json:"-"`
	ClientIP   string     `json:"client_ip"`
	UserAgent  string     `json:"user_agent"`
	Current    bool       `json:"current"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastSeenAt time.Time  `json:"last_seen_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// APITokenRecord 个人访问令牌（PAT）记录（仅存 TokenHash）
type APITokenRecord struct {
	ID          string     `json:"id"`
	UserID      string     `json:"user_id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	TokenHash   string     `json:"-"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// IAMRepository 定义用户、角色、绑定、会话与 PAT 持久化契约
type IAMRepository interface {
	EnsureBuiltinCatalog(ctx context.Context) error
	EnsureInitialAdmin(ctx context.Context, username, passwordHash string) (*UserRecord, bool, error)

	ListUsers(ctx context.Context, filter UserFilter) ([]UserSummary, int, error)
	GetUserByID(ctx context.Context, id string) (*UserRecord, error)
	GetUserByUsername(ctx context.Context, username string) (*UserRecord, error)
	CreateUser(ctx context.Context, user *UserRecord) error
	UpdateUser(ctx context.Context, id, displayName, email, status string, isSuperAdmin, mustChangePassword bool) error
	UpdateUserStatus(ctx context.Context, id, status string) error
	UpdateUserPassword(ctx context.Context, id, passwordHash string, mustChangePassword, bumpTokenVersion bool) error
	RecordLoginSuccess(ctx context.Context, id, clientIP string, at time.Time) error
	RecordLoginFailure(ctx context.Context, id string, maxAttempts int, lockDuration time.Duration, at time.Time) (int, *time.Time, error)
	BumpTokenVersion(ctx context.Context, id string) (int64, error)
	DeleteUser(ctx context.Context, id string) error

	ListRoles(ctx context.Context) ([]Role, error)
	GetRoleByID(ctx context.Context, id string) (*Role, error)
	GetRoleByCode(ctx context.Context, code string) (*Role, error)
	CreateRole(ctx context.Context, role *Role) error
	UpdateRole(ctx context.Context, id, name, description, scopeLevel string, perms []string) error
	DeleteRole(ctx context.Context, id string) error

	ListUserBindings(ctx context.Context, userID string) ([]UserRoleBinding, error)
	ReplaceUserBindings(ctx context.Context, userID string, bindings []UserRoleBinding) error
	ResolvePrincipal(ctx context.Context, userID string) (*Principal, error)

	CreateSession(ctx context.Context, sess *SessionRecord) error
	GetSessionByID(ctx context.Context, id string) (*SessionRecord, error)
	GetSessionByTokenHash(ctx context.Context, tokenHash string) (*SessionRecord, error)
	ListUserSessions(ctx context.Context, userID, currentSessionID string) ([]SessionRecord, error)
	TouchSession(ctx context.Context, sessionID string, at time.Time) error
	RevokeSession(ctx context.Context, sessionID, userID string) error
	RevokeUserSessions(ctx context.Context, userID string) error
	DeleteExpiredSessions(ctx context.Context, now, revokedBefore time.Time) (int64, error)

	CreateAPIToken(ctx context.Context, tok *APITokenRecord) error
	GetAPITokenByID(ctx context.Context, id string) (*APITokenRecord, error)
	GetAPITokenByHash(ctx context.Context, tokenHash string) (*APITokenRecord, error)
	ListAPITokens(ctx context.Context, userID string) ([]APITokenRecord, error)
	TouchAPIToken(ctx context.Context, id string, at time.Time) error
	RevokeAPIToken(ctx context.Context, id, userID string) error
	DeleteExpiredAPITokens(ctx context.Context, now, revokedBefore time.Time) (int64, error)
}

// PostgresIAMRepo 基于 PostgreSQL 的 IAMRepository 实现
type PostgresIAMRepo struct {
	pg *PostgresStore
}

// NewPostgresIAMRepo 创建 PostgreSQL IAM 仓库实例
func NewPostgresIAMRepo(pg *PostgresStore) *PostgresIAMRepo {
	return &PostgresIAMRepo{pg: pg}
}

func (r *PostgresIAMRepo) EnsureBuiltinCatalog(ctx context.Context) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	for _, spec := range BuiltinRoleCatalog() {
		if _, err := tx.ExecContext(qCtx,
			`INSERT INTO roles (id, code, name, description, scope_level, builtin, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, TRUE, $6, $7)
			 ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, scope_level=EXCLUDED.scope_level, builtin=TRUE, updated_at=EXCLUDED.updated_at`,
			spec.ID, spec.Code, spec.Name, spec.Description, spec.ScopeLevel, now, now,
		); err != nil {
			return wrapDBError(err)
		}
		if _, err := tx.ExecContext(qCtx, `DELETE FROM role_permissions WHERE role_id = $1`, spec.ID); err != nil {
			return wrapDBError(err)
		}
		for _, perm := range spec.Permissions {
			if _, err := tx.ExecContext(qCtx,
				`INSERT INTO role_permissions (role_id, perm_code) VALUES ($1, $2)`,
				spec.ID, perm,
			); err != nil {
				return wrapDBError(err)
			}
		}
	}
	return tx.Commit()
}

func (r *PostgresIAMRepo) EnsureInitialAdmin(ctx context.Context, username, passwordHash string) (*UserRecord, bool, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	uname := strings.TrimSpace(username)
	if uname == "" || strings.TrimSpace(passwordHash) == "" {
		return nil, false, fmt.Errorf("%w: initial admin username and password_hash are required", ErrValidation)
	}

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRowContext(qCtx, `SELECT COUNT(1) FROM users`).Scan(&count); err != nil {
		return nil, false, wrapDBError(err)
	}
	if count > 0 {
		existing, gerr := scanUserQuery(tx.QueryRowContext(qCtx, userSelectColumns+` WHERE LOWER(username) = LOWER($1)`, uname))
		if gerr == nil {
			_ = tx.Commit()
			return existing, false, nil
		}
		_ = tx.Commit()
		return nil, false, nil
	}

	now := time.Now().UTC()
	u := &UserRecord{
		UserSummary: UserSummary{
			ID:                 "u-" + uuid.NewString()[:8],
			Username:           uname,
			DisplayName:        "System Admin",
			Status:             UserStatusActive,
			IsSuperAdmin:       true,
			MustChangePassword: true,
			TokenVersion:       1,
			CreatedAt:          now,
			UpdatedAt:          now,
		},
		PasswordHash: passwordHash,
	}
	if _, err := tx.ExecContext(qCtx,
		`INSERT INTO users (id, username, display_name, email, password_hash, status, is_super_admin, must_change_password, token_version, failed_login_count, locked_until, last_login_at, last_login_ip, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, NULL, NULL, '', $10, $11)`,
		u.ID, u.Username, u.DisplayName, u.Email, u.PasswordHash, u.Status, u.IsSuperAdmin, u.MustChangePassword, u.TokenVersion, now, now,
	); err != nil {
		return nil, false, wrapDBError(err)
	}
	if _, err := tx.ExecContext(qCtx,
		`INSERT INTO user_role_bindings (id, user_id, role_id, scope_type, cluster, all_namespaces, namespaces_json, created_at)
		 VALUES ($1, $2, 'role-super-admin', 'platform', '', TRUE, '[]', $3)`,
		"urb-"+uuid.NewString()[:8], u.ID, now,
	); err != nil {
		return nil, false, wrapDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return u, true, nil
}

const userSelectColumns = `SELECT id, username, display_name, email, password_hash, status, is_super_admin, must_change_password, token_version, failed_login_count, locked_until, last_login_at, last_login_ip, created_at, updated_at FROM users`

func scanUserQuery(row interface{ Scan(dest ...any) error }) (*UserRecord, error) {
	var u UserRecord
	var lockedUntil, lastLogin sql.NullTime
	if err := row.Scan(
		&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.PasswordHash, &u.Status,
		&u.IsSuperAdmin, &u.MustChangePassword, &u.TokenVersion, &u.FailedLoginCount,
		&lockedUntil, &lastLogin, &u.LastLoginIP, &u.CreatedAt, &u.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if lockedUntil.Valid {
		t := lockedUntil.Time.UTC()
		u.LockedUntil = &t
	}
	if lastLogin.Valid {
		t := lastLogin.Time.UTC()
		u.LastLoginAt = &t
	}
	return &u, nil
}

func (r *PostgresIAMRepo) ListUsers(ctx context.Context, filter UserFilter) ([]UserSummary, int, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	where, args := buildUserWhere(filter)
	var total int
	if err := r.pg.DB().QueryRowContext(qCtx, `SELECT COUNT(1) FROM users`+where, args...).Scan(&total); err != nil {
		return []UserSummary{}, 0, wrapDBError(err)
	}

	page, size := normalizePage(filter.Page, filter.PageSize)
	offset := (page - 1) * size
	query := userSelectColumns + where + fmt.Sprintf(` ORDER BY created_at DESC LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	queryArgs := append(append([]any{}, args...), size, offset)

	rows, err := r.pg.DB().QueryContext(qCtx, query, queryArgs...)
	if err != nil {
		return []UserSummary{}, 0, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]UserSummary, 0)
	for rows.Next() {
		u, serr := scanUserQuery(rows)
		if serr != nil {
			return []UserSummary{}, 0, serr
		}
		out = append(out, u.UserSummary)
	}
	if err := rows.Err(); err != nil {
		return []UserSummary{}, 0, wrapDBError(err)
	}
	return out, total, nil
}

func buildUserWhere(f UserFilter) (string, []any) {
	clauses := make([]string, 0, 2)
	args := make([]any, 0, 4)
	if st := strings.TrimSpace(f.Status); st != "" {
		args = append(args, st)
		clauses = append(clauses, fmt.Sprintf(`status = $%d`, len(args)))
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		p1 := len(args) + 1
		p2 := len(args) + 2
		p3 := len(args) + 3
		clauses = append(clauses, fmt.Sprintf(`(username ILIKE $%d OR display_name ILIKE $%d OR email ILIKE $%d)`, p1, p2, p3))
		args = append(args, like, like, like)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (r *PostgresIAMRepo) GetUserByID(ctx context.Context, id string) (*UserRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanUserQuery(r.pg.DB().QueryRowContext(qCtx, userSelectColumns+` WHERE id = $1`, strings.TrimSpace(id)))
}

func (r *PostgresIAMRepo) GetUserByUsername(ctx context.Context, username string) (*UserRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanUserQuery(r.pg.DB().QueryRowContext(qCtx, userSelectColumns+` WHERE LOWER(username) = LOWER($1)`, strings.TrimSpace(username)))
}

func (r *PostgresIAMRepo) CreateUser(ctx context.Context, user *UserRecord) error {
	if user == nil || strings.TrimSpace(user.Username) == "" || strings.TrimSpace(user.PasswordHash) == "" {
		return fmt.Errorf("%w: username and password_hash are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	now := time.Now().UTC()
	if strings.TrimSpace(user.ID) == "" {
		user.ID = "u-" + uuid.NewString()[:8]
	}
	user.Username = strings.TrimSpace(user.Username)
	if strings.TrimSpace(user.Status) == "" {
		user.Status = UserStatusActive
	}
	if user.TokenVersion <= 0 {
		user.TokenVersion = 1
	}
	user.CreatedAt = now
	user.UpdatedAt = now

	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO users (id, username, display_name, email, password_hash, status, is_super_admin, must_change_password, token_version, failed_login_count, locked_until, last_login_at, last_login_ip, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, NULL, NULL, '', $10, $11)`,
		user.ID, user.Username, user.DisplayName, user.Email, user.PasswordHash,
		user.Status, user.IsSuperAdmin, user.MustChangePassword, user.TokenVersion, now, now,
	)
	return wrapDBError(err)
}

func (r *PostgresIAMRepo) UpdateUser(ctx context.Context, id, displayName, email, status string, isSuperAdmin, mustChangePassword bool) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE users SET display_name=$1, email=$2, status=$3, is_super_admin=$4, must_change_password=$5, updated_at=$6 WHERE id=$7`,
		strings.TrimSpace(displayName), strings.TrimSpace(email), strings.TrimSpace(status),
		isSuperAdmin, mustChangePassword, time.Now().UTC(), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresIAMRepo) UpdateUserStatus(ctx context.Context, id, status string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	st := strings.TrimSpace(status)
	var lockedUntil any
	var failedCount any = 0
	if st == UserStatusActive {
		lockedUntil = nil
		res, err := r.pg.DB().ExecContext(qCtx,
			`UPDATE users SET status=$1, failed_login_count=$2, locked_until=$3, updated_at=$4 WHERE id=$5`,
			st, failedCount, lockedUntil, time.Now().UTC(), strings.TrimSpace(id),
		)
		return checkRowsAffected(res, err)
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE users SET status=$1, updated_at=$2 WHERE id=$3`,
		st, time.Now().UTC(), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresIAMRepo) UpdateUserPassword(ctx context.Context, id, passwordHash string, mustChangePassword, bumpTokenVersion bool) error {
	if strings.TrimSpace(passwordHash) == "" {
		return fmt.Errorf("%w: password_hash cannot be empty", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	query := `UPDATE users SET password_hash=$1, must_change_password=$2, updated_at=$3 WHERE id=$4`
	if bumpTokenVersion {
		query = `UPDATE users SET password_hash=$1, must_change_password=$2, token_version=token_version+1, updated_at=$3 WHERE id=$4`
	}
	res, err := r.pg.DB().ExecContext(qCtx, query, passwordHash, mustChangePassword, time.Now().UTC(), strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresIAMRepo) RecordLoginSuccess(ctx context.Context, id, clientIP string, at time.Time) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE users SET failed_login_count=0, locked_until=NULL, last_login_at=$1, last_login_ip=$2, updated_at=$3 WHERE id=$4`,
		at.UTC(), strings.TrimSpace(clientIP), at.UTC(), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresIAMRepo) RecordLoginFailure(ctx context.Context, id string, maxAttempts int, lockDuration time.Duration, at time.Time) (int, *time.Time, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRowContext(qCtx, `SELECT failed_login_count FROM users WHERE id = $1 FOR UPDATE`, strings.TrimSpace(id)).Scan(&count); err != nil {
		return 0, nil, wrapDBError(err)
	}
	count++
	var lockedUntil *time.Time
	status := UserStatusActive
	if maxAttempts > 0 && count >= maxAttempts && lockDuration > 0 {
		t := at.UTC().Add(lockDuration)
		lockedUntil = &t
		status = UserStatusLocked
	}
	if _, err := tx.ExecContext(qCtx,
		`UPDATE users SET failed_login_count=$1, locked_until=$2, status=CASE WHEN status='disabled' THEN 'disabled' ELSE $3 END, updated_at=$4 WHERE id=$5`,
		count, lockedUntil, status, at.UTC(), strings.TrimSpace(id),
	); err != nil {
		return 0, nil, wrapDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return count, lockedUntil, nil
}

func (r *PostgresIAMRepo) BumpTokenVersion(ctx context.Context, id string) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var ver int64
	if err := r.pg.DB().QueryRowContext(qCtx,
		`UPDATE users SET token_version = token_version + 1, updated_at = $1 WHERE id = $2 RETURNING token_version`,
		time.Now().UTC(), strings.TrimSpace(id),
	).Scan(&ver); err != nil {
		return 0, wrapDBError(err)
	}
	return ver, nil
}

func (r *PostgresIAMRepo) DeleteUser(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM users WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresIAMRepo) ListRoles(ctx context.Context) ([]Role, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, code, name, description, scope_level, builtin, created_at, updated_at FROM roles ORDER BY builtin DESC, code ASC`)
	if err != nil {
		return []Role{}, wrapDBError(err)
	}
	defer rows.Close()

	roles := make([]Role, 0)
	roleIdx := make(map[string]int)
	for rows.Next() {
		var rl Role
		if err := rows.Scan(&rl.ID, &rl.Code, &rl.Name, &rl.Description, &rl.ScopeLevel, &rl.Builtin, &rl.CreatedAt, &rl.UpdatedAt); err != nil {
			return []Role{}, wrapDBError(err)
		}
		rl.Permissions = []string{}
		roleIdx[rl.ID] = len(roles)
		roles = append(roles, rl)
	}
	if err := rows.Err(); err != nil {
		return []Role{}, wrapDBError(err)
	}

	pRows, err := r.pg.DB().QueryContext(qCtx, `SELECT role_id, perm_code FROM role_permissions ORDER BY role_id ASC, perm_code ASC`)
	if err != nil {
		return []Role{}, wrapDBError(err)
	}
	defer pRows.Close()
	for pRows.Next() {
		var roleID, perm string
		if err := pRows.Scan(&roleID, &perm); err != nil {
			return []Role{}, wrapDBError(err)
		}
		if idx, ok := roleIdx[roleID]; ok {
			roles[idx].Permissions = append(roles[idx].Permissions, perm)
		}
	}
	if err := pRows.Err(); err != nil {
		return []Role{}, wrapDBError(err)
	}
	return roles, nil
}

func (r *PostgresIAMRepo) GetRoleByID(ctx context.Context, id string) (*Role, error) {
	return r.getRoleByColumn(ctx, "id", id)
}

func (r *PostgresIAMRepo) GetRoleByCode(ctx context.Context, code string) (*Role, error) {
	return r.getRoleByColumn(ctx, "code", code)
}

func (r *PostgresIAMRepo) getRoleByColumn(ctx context.Context, col, val string) (*Role, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var rl Role
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT id, code, name, description, scope_level, builtin, created_at, updated_at FROM roles WHERE `+col+` = $1`,
		strings.TrimSpace(val),
	).Scan(&rl.ID, &rl.Code, &rl.Name, &rl.Description, &rl.ScopeLevel, &rl.Builtin, &rl.CreatedAt, &rl.UpdatedAt)
	if err != nil {
		return nil, wrapDBError(err)
	}
	perms, err := r.loadRolePermissions(qCtx, rl.ID)
	if err != nil {
		return nil, err
	}
	rl.Permissions = perms
	return &rl, nil
}

func (r *PostgresIAMRepo) loadRolePermissions(ctx context.Context, roleID string) ([]string, error) {
	rows, err := r.pg.DB().QueryContext(ctx, `SELECT perm_code FROM role_permissions WHERE role_id = $1 ORDER BY perm_code ASC`, roleID)
	if err != nil {
		return []string{}, wrapDBError(err)
	}
	defer rows.Close()
	perms := make([]string, 0)
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return []string{}, wrapDBError(err)
		}
		perms = append(perms, p)
	}
	return perms, wrapDBError(rows.Err())
}

func (r *PostgresIAMRepo) CreateRole(ctx context.Context, role *Role) error {
	if role == nil || strings.TrimSpace(role.Code) == "" || strings.TrimSpace(role.Name) == "" {
		return fmt.Errorf("%w: role code and name are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	if strings.TrimSpace(role.ID) == "" {
		role.ID = "role-" + uuid.NewString()[:8]
	}
	role.Builtin = false
	role.Permissions = dedupeSortStrings(role.Permissions)
	role.CreatedAt = now
	role.UpdatedAt = now

	if _, err := tx.ExecContext(qCtx,
		`INSERT INTO roles (id, code, name, description, scope_level, builtin, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, FALSE, $6, $7)`,
		role.ID, strings.TrimSpace(role.Code), strings.TrimSpace(role.Name), role.Description, role.ScopeLevel, now, now,
	); err != nil {
		return wrapDBError(err)
	}
	for _, p := range role.Permissions {
		if _, err := tx.ExecContext(qCtx, `INSERT INTO role_permissions (role_id, perm_code) VALUES ($1, $2)`, role.ID, p); err != nil {
			return wrapDBError(err)
		}
	}
	return tx.Commit()
}

func (r *PostgresIAMRepo) UpdateRole(ctx context.Context, id, name, description, scopeLevel string, perms []string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var builtin bool
	if err := tx.QueryRowContext(qCtx, `SELECT builtin FROM roles WHERE id = $1 FOR UPDATE`, strings.TrimSpace(id)).Scan(&builtin); err != nil {
		return wrapDBError(err)
	}
	if builtin {
		return fmt.Errorf("%w: cannot modify builtin role %s", ErrBuiltinImmutable, id)
	}
	if _, err := tx.ExecContext(qCtx,
		`UPDATE roles SET name=$1, description=$2, scope_level=$3, updated_at=$4 WHERE id=$5`,
		strings.TrimSpace(name), description, scopeLevel, time.Now().UTC(), strings.TrimSpace(id),
	); err != nil {
		return wrapDBError(err)
	}
	if _, err := tx.ExecContext(qCtx, `DELETE FROM role_permissions WHERE role_id = $1`, strings.TrimSpace(id)); err != nil {
		return wrapDBError(err)
	}
	for _, p := range dedupeSortStrings(perms) {
		if _, err := tx.ExecContext(qCtx, `INSERT INTO role_permissions (role_id, perm_code) VALUES ($1, $2)`, strings.TrimSpace(id), p); err != nil {
			return wrapDBError(err)
		}
	}
	return tx.Commit()
}

func (r *PostgresIAMRepo) DeleteRole(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var builtin bool
	if err := r.pg.DB().QueryRowContext(qCtx, `SELECT builtin FROM roles WHERE id = $1`, strings.TrimSpace(id)).Scan(&builtin); err != nil {
		return wrapDBError(err)
	}
	if builtin {
		return fmt.Errorf("%w: cannot delete builtin role %s", ErrBuiltinImmutable, id)
	}
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM roles WHERE id = $1 AND builtin = FALSE`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresIAMRepo) ListUserBindings(ctx context.Context, userID string) ([]UserRoleBinding, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT b.id, b.user_id, b.role_id, COALESCE(r.code, ''), COALESCE(r.name, ''), b.scope_type, b.cluster, b.all_namespaces, b.namespaces_json, b.host_scope_json, b.created_at
		 FROM user_role_bindings b
		 LEFT JOIN roles r ON r.id = b.role_id
		 WHERE b.user_id = $1
		 ORDER BY b.created_at ASC, b.id ASC`,
		strings.TrimSpace(userID),
	)
	if err != nil {
		return []UserRoleBinding{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]UserRoleBinding, 0)
	for rows.Next() {
		var b UserRoleBinding
		var nsJSON string
		var hostScopeJSON string
		if err := rows.Scan(&b.ID, &b.UserID, &b.RoleID, &b.RoleCode, &b.RoleName, &b.ScopeType, &b.Cluster, &b.AllNamespaces, &nsJSON, &hostScopeJSON, &b.CreatedAt); err != nil {
			return []UserRoleBinding{}, wrapDBError(err)
		}
		b.Namespaces = []string{}
		if strings.TrimSpace(nsJSON) != "" {
			_ = json.Unmarshal([]byte(nsJSON), &b.Namespaces)
			if b.Namespaces == nil {
				b.Namespaces = []string{}
			}
		}
		if trimmedHS := strings.TrimSpace(hostScopeJSON); trimmedHS != "" && trimmedHS != "{}" && trimmedHS != "null" {
			var hs HostScope
			if json.Unmarshal([]byte(trimmedHS), &hs) == nil && !hs.IsZero() {
				norm := hs.Normalize()
				b.HostScope = &norm
			}
		}
		out = append(out, b)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresIAMRepo) ReplaceUserBindings(ctx context.Context, userID string, bindings []UserRoleBinding) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	uid := strings.TrimSpace(userID)
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(qCtx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, uid).Scan(&exists); err != nil {
		return wrapDBError(err)
	}
	if _, err := tx.ExecContext(qCtx, `DELETE FROM user_role_bindings WHERE user_id = $1`, uid); err != nil {
		return wrapDBError(err)
	}
	now := time.Now().UTC()
	for _, b := range bindings {
		bid := strings.TrimSpace(b.ID)
		if bid == "" {
			bid = "urb-" + uuid.NewString()[:8]
		}
		nsList := dedupeSortStrings(b.Namespaces)
		nsRaw, _ := json.Marshal(nsList)
		hostScopeRaw := "{}"
		if b.HostScope != nil && !b.HostScope.IsZero() {
			if raw, merr := json.Marshal(b.HostScope.Normalize()); merr == nil {
				hostScopeRaw = string(raw)
			}
		}
		if _, err := tx.ExecContext(qCtx,
			`INSERT INTO user_role_bindings (id, user_id, role_id, scope_type, cluster, all_namespaces, namespaces_json, host_scope_json, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			bid, uid, strings.TrimSpace(b.RoleID), strings.TrimSpace(b.ScopeType), strings.TrimSpace(b.Cluster), b.AllNamespaces, string(nsRaw), hostScopeRaw, now,
		); err != nil {
			return wrapDBError(err)
		}
	}
	if _, err := tx.ExecContext(qCtx, `UPDATE users SET token_version = token_version + 1, updated_at = $1 WHERE id = $2`, now, uid); err != nil {
		return wrapDBError(err)
	}
	return tx.Commit()
}

func (r *PostgresIAMRepo) ResolvePrincipal(ctx context.Context, userID string) (*Principal, error) {
	u, err := r.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	bindings, err := r.ListUserBindings(ctx, userID)
	if err != nil {
		return nil, err
	}
	rolePerms := make(map[string][]string)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	for _, b := range bindings {
		if _, loaded := rolePerms[b.RoleID]; loaded {
			continue
		}
		perms, perr := r.loadRolePermissions(qCtx, b.RoleID)
		if perr != nil {
			return nil, perr
		}
		rolePerms[b.RoleID] = perms
	}
	return BuildPrincipalFromBindings(u.UserSummary, bindings, rolePerms), nil
}
