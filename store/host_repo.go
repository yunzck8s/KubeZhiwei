package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// HostCredential 托管 SSH 凭据（数据库内密码/私钥/口令经 AES-256-GCM enc:v2: 加密）
type HostCredential struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Username    string `json:"username"`
	AuthType    string `json:"auth_type"` // password | private_key
	Password    string `json:"password,omitempty"`
	PrivateKey  string `json:"private_key,omitempty"`
	Passphrase  string `json:"passphrase,omitempty"`
	HasSecret   bool   `json:"has_secret"`
	HostCount   int    `json:"host_count,omitempty"`
	Description string `json:"description,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// HostSystemInfo 主机硬件与系统指纹
type HostSystemInfo struct {
	OSName         string  `json:"os_name,omitempty"`
	Kernel         string  `json:"kernel,omitempty"`
	Arch           string  `json:"arch,omitempty"`
	Hostname       string  `json:"hostname,omitempty"`
	CPUCores       int     `json:"cpu_cores,omitempty"`
	CPUUsagePct    float64 `json:"cpu_usage_pct,omitempty"`
	MemTotalBytes  uint64  `json:"mem_total_bytes,omitempty"`
	MemUsedBytes   uint64  `json:"mem_used_bytes,omitempty"`
	MemUsagePct    float64 `json:"mem_usage_pct,omitempty"`
	DiskTotalBytes uint64  `json:"disk_total_bytes,omitempty"`
	DiskUsedBytes  uint64  `json:"disk_used_bytes,omitempty"`
	DiskUsagePct   float64 `json:"disk_usage_pct,omitempty"`
	UptimeSeconds  uint64  `json:"uptime_seconds,omitempty"`
}

// HostAsset 纳管主机资产实体
type HostAsset struct {
	ID                   string         `json:"id"`
	Name                 string         `json:"name"`
	IP                   string         `json:"ip"`
	Port                 int            `json:"port"`
	Group                string         `json:"group"`
	Tags                 []string       `json:"tags"`
	Description          string         `json:"description,omitempty"`
	K8sNodeName          string         `json:"k8s_node_name,omitempty"`
	ClusterName          string         `json:"cluster_name,omitempty"`
	Sensitivity          string         `json:"sensitivity,omitempty"`
	ReadonlyCredentialID string         `json:"readonly_credential_id,omitempty"`
	AuthMode             string         `json:"auth_mode"` // credential | inline
	CredentialID         string         `json:"credential_id,omitempty"`
	Username             string         `json:"username,omitempty"`
	AuthType             string         `json:"auth_type,omitempty"` // password | private_key
	Password             string         `json:"password,omitempty"`
	PrivateKey           string         `json:"private_key,omitempty"`
	Passphrase           string         `json:"passphrase,omitempty"`
	HasSecret            bool           `json:"has_secret"`
	Status               string         `json:"status"`
	LastCheckedAt        string         `json:"last_checked_at,omitempty"`
	LatencyMs            int64          `json:"latency_ms,omitempty"`
	ErrorMsg             string         `json:"error_msg,omitempty"`
	SystemInfo           HostSystemInfo `json:"system_info"`
	Version              int64          `json:"version,omitempty"`
	CreatedAt            string         `json:"created_at"`
	UpdatedAt            string         `json:"updated_at"`
}

// HostQuickCommand 终端快捷排障指令
type HostQuickCommand struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Command     string `json:"command"`
	Description string `json:"description,omitempty"`
	BuiltIn     bool   `json:"built_in,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// HostRepository 主机资产、托管凭据与快捷命令存储契约
type HostRepository interface {
	ListCredentials(ctx context.Context) ([]HostCredential, error)
	GetCredential(ctx context.Context, id string) (*HostCredential, error)
	UpsertCredential(ctx context.Context, cred *HostCredential) error
	DeleteCredential(ctx context.Context, id string) error

	ListHosts(ctx context.Context) ([]HostAsset, error)
	GetHost(ctx context.Context, id string) (*HostAsset, error)
	UpsertHost(ctx context.Context, host *HostAsset) error
	UpdateHostProbeStatus(ctx context.Context, id string, expectedVersion int64, status string, lastCheckedAt *time.Time, latencyMs int64, errorMsg string, systemInfoJSON string) (bool, error)
	DeleteHost(ctx context.Context, id string) error

	ListQuickCommands(ctx context.Context) ([]HostQuickCommand, error)
	UpsertQuickCommand(ctx context.Context, cmd *HostQuickCommand) error
	DeleteQuickCommand(ctx context.Context, id string) error
}

// PostgresHostRepo 基于 PostgreSQL + SecretCipher 的 HostRepository 实现
type PostgresHostRepo struct {
	pg     *PostgresStore
	cipher *SecretCipher
}

// NewPostgresHostRepo 创建 PostgreSQL 主机资产仓库实例
func NewPostgresHostRepo(pg *PostgresStore, cipher *SecretCipher) *PostgresHostRepo {
	return &PostgresHostRepo{pg: pg, cipher: cipher}
}

func (r *PostgresHostRepo) encryptSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if r.cipher == nil {
		return "", ErrSecretKeyMissing
	}
	return r.cipher.EncryptIfPlain(plain)
}

func (r *PostgresHostRepo) decryptSecret(val string) (string, error) {
	if val == "" {
		return "", nil
	}
	if r.cipher == nil {
		return "", ErrSecretKeyMissing
	}
	plain, _, err := r.cipher.DecryptCompat(val)
	return plain, err
}

func (r *PostgresHostRepo) ListCredentials(ctx context.Context) ([]HostCredential, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT c.id, c.name, c.username, c.auth_type, c.password_enc, c.private_key_enc, c.passphrase_enc, c.description, c.created_at, c.updated_at,
		        (SELECT COUNT(1) FROM host_assets h WHERE (h.auth_mode='credential' AND h.credential_id=c.id) OR h.readonly_credential_id=c.id) AS host_count
		 FROM host_credentials c ORDER BY c.created_at ASC, c.id ASC`,
	)
	if err != nil {
		return []HostCredential{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]HostCredential, 0)
	for rows.Next() {
		c, serr := r.scanCredential(rows, true)
		if serr != nil {
			return []HostCredential{}, serr
		}
		out = append(out, *c)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresHostRepo) GetCredential(ctx context.Context, id string) (*HostCredential, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	row := r.pg.DB().QueryRowContext(qCtx,
		`SELECT id, name, username, auth_type, password_enc, private_key_enc, passphrase_enc, description, created_at, updated_at
		 FROM host_credentials WHERE id = $1`,
		strings.TrimSpace(id),
	)
	return r.scanCredential(row, false)
}

func (r *PostgresHostRepo) scanCredential(scanner interface{ Scan(dest ...any) error }, withCount bool) (*HostCredential, error) {
	var c HostCredential
	var pwEnc, pkEnc, ppEnc string
	var createdAt, updatedAt time.Time
	var err error
	if withCount {
		err = scanner.Scan(&c.ID, &c.Name, &c.Username, &c.AuthType, &pwEnc, &pkEnc, &ppEnc, &c.Description, &createdAt, &updatedAt, &c.HostCount)
	} else {
		err = scanner.Scan(&c.ID, &c.Name, &c.Username, &c.AuthType, &pwEnc, &pkEnc, &ppEnc, &c.Description, &createdAt, &updatedAt)
	}
	if err != nil {
		return nil, wrapDBError(err)
	}
	if c.Password, err = r.decryptSecret(pwEnc); err != nil {
		return nil, err
	}
	if c.PrivateKey, err = r.decryptSecret(pkEnc); err != nil {
		return nil, err
	}
	if c.Passphrase, err = r.decryptSecret(ppEnc); err != nil {
		return nil, err
	}
	c.HasSecret = c.Password != "" || c.PrivateKey != ""
	c.CreatedAt = formatRFC3339UTC(createdAt)
	c.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &c, nil
}

func (r *PostgresHostRepo) UpsertCredential(ctx context.Context, cred *HostCredential) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertCredentialWithExec(qCtx, r.pg.DB(), cred)
}

func (r *PostgresHostRepo) upsertCredentialWithExec(ctx context.Context, exec sqlExecutor, cred *HostCredential) error {
	if cred == nil || strings.TrimSpace(cred.Name) == "" || strings.TrimSpace(cred.Username) == "" {
		return fmt.Errorf("%w: credential name and username are required", ErrValidation)
	}

	if strings.TrimSpace(cred.ID) == "" {
		cred.ID = "hc-" + uuid.NewString()[:8]
	}
	createdAt := parseFlexibleTime(cred.CreatedAt)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(cred.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(cred.UpdatedAt)
	}
	pwEnc, err := r.encryptSecret(cred.Password)
	if err != nil {
		return err
	}
	pkEnc, err := r.encryptSecret(cred.PrivateKey)
	if err != nil {
		return err
	}
	ppEnc, err := r.encryptSecret(cred.Passphrase)
	if err != nil {
		return err
	}

	_, err = exec.ExecContext(ctx,
		`INSERT INTO host_credentials (id, name, username, auth_type, password_enc, private_key_enc, passphrase_enc, description, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, username=EXCLUDED.username, auth_type=EXCLUDED.auth_type, password_enc=EXCLUDED.password_enc, private_key_enc=EXCLUDED.private_key_enc, passphrase_enc=EXCLUDED.passphrase_enc, description=EXCLUDED.description, updated_at=EXCLUDED.updated_at`,
		cred.ID, strings.TrimSpace(cred.Name), strings.TrimSpace(cred.Username), strings.TrimSpace(cred.AuthType),
		pwEnc, pkEnc, ppEnc, cred.Description, createdAt, updatedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	cred.HasSecret = cred.Password != "" || cred.PrivateKey != ""
	cred.CreatedAt = formatRFC3339UTC(createdAt)
	cred.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

func (r *PostgresHostRepo) DeleteCredential(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM host_credentials WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresHostRepo) ListHosts(ctx context.Context) ([]HostAsset, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, hostSelectColumns+` ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return []HostAsset{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]HostAsset, 0)
	for rows.Next() {
		h, serr := r.scanHost(rows)
		if serr != nil {
			return []HostAsset{}, serr
		}
		out = append(out, *h)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresHostRepo) GetHost(ctx context.Context, id string) (*HostAsset, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.scanHost(r.pg.DB().QueryRowContext(qCtx, hostSelectColumns+` WHERE id = $1`, strings.TrimSpace(id)))
}

const hostSelectColumns = `SELECT id, name, ip, port, host_group, tags_json, description, k8s_node_name, cluster_name, sensitivity, readonly_credential_id, auth_mode, credential_id, username, auth_type, password_enc, private_key_enc, passphrase_enc, status, last_checked_at, latency_ms, error_msg, system_info_json, version, created_at, updated_at FROM host_assets`

func (r *PostgresHostRepo) scanHost(scanner interface{ Scan(dest ...any) error }) (*HostAsset, error) {
	var h HostAsset
	var tagsJSON, sysInfoJSON string
	var pwEnc, pkEnc, ppEnc string
	var createdAt, updatedAt time.Time
	err := scanner.Scan(
		&h.ID, &h.Name, &h.IP, &h.Port, &h.Group, &tagsJSON, &h.Description, &h.K8sNodeName,
		&h.ClusterName, &h.Sensitivity, &h.ReadonlyCredentialID,
		&h.AuthMode, &h.CredentialID, &h.Username, &h.AuthType, &pwEnc, &pkEnc, &ppEnc,
		&h.Status, &h.LastCheckedAt, &h.LatencyMs, &h.ErrorMsg, &sysInfoJSON, &h.Version, &createdAt, &updatedAt,
	)
	if err != nil {
		return nil, wrapDBError(err)
	}
	if strings.TrimSpace(h.Sensitivity) == "" {
		h.Sensitivity = "standard"
	}
	h.Tags = []string{}
	if strings.TrimSpace(tagsJSON) != "" {
		_ = json.Unmarshal([]byte(tagsJSON), &h.Tags)
		if h.Tags == nil {
			h.Tags = []string{}
		}
	}
	if strings.TrimSpace(sysInfoJSON) != "" {
		_ = json.Unmarshal([]byte(sysInfoJSON), &h.SystemInfo)
	}
	if h.Password, err = r.decryptSecret(pwEnc); err != nil {
		return nil, err
	}
	if h.PrivateKey, err = r.decryptSecret(pkEnc); err != nil {
		return nil, err
	}
	if h.Passphrase, err = r.decryptSecret(ppEnc); err != nil {
		return nil, err
	}
	h.HasSecret = h.Password != "" || h.PrivateKey != ""
	h.CreatedAt = formatRFC3339UTC(createdAt)
	h.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &h, nil
}

func (r *PostgresHostRepo) UpsertHost(ctx context.Context, host *HostAsset) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertHostWithExec(qCtx, r.pg.DB(), host)
}

func (r *PostgresHostRepo) upsertHostWithExec(ctx context.Context, exec sqlExecutor, host *HostAsset) error {
	if host == nil || strings.TrimSpace(host.Name) == "" || strings.TrimSpace(host.IP) == "" {
		return fmt.Errorf("%w: host name and ip are required", ErrValidation)
	}

	if strings.TrimSpace(host.ID) == "" {
		host.ID = "h-" + uuid.NewString()[:8]
	}
	if host.Port <= 0 {
		host.Port = 22
	}
	if strings.TrimSpace(host.Status) == "" {
		host.Status = "unknown"
	}
	host.ClusterName = strings.TrimSpace(host.ClusterName)
	host.Sensitivity = strings.TrimSpace(host.Sensitivity)
	if host.Sensitivity == "" {
		host.Sensitivity = "standard"
	}
	host.ReadonlyCredentialID = strings.TrimSpace(host.ReadonlyCredentialID)
	host.Tags = nonNilStrings(host.Tags)
	tagsRaw, _ := json.Marshal(host.Tags)
	sysInfoRaw, _ := json.Marshal(host.SystemInfo)

	pwEnc, err := r.encryptSecret(host.Password)
	if err != nil {
		return err
	}
	pkEnc, err := r.encryptSecret(host.PrivateKey)
	if err != nil {
		return err
	}
	ppEnc, err := r.encryptSecret(host.Passphrase)
	if err != nil {
		return err
	}
	createdAt := parseFlexibleTime(host.CreatedAt)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(host.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(host.UpdatedAt)
	}

	err = exec.QueryRowContext(ctx,
		`INSERT INTO host_assets (id, name, ip, port, host_group, tags_json, description, k8s_node_name, cluster_name, sensitivity, readonly_credential_id, auth_mode, credential_id, username, auth_type, password_enc, private_key_enc, passphrase_enc, status, last_checked_at, latency_ms, error_msg, system_info_json, version, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, 1, $24, $25)
		 ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, ip=EXCLUDED.ip, port=EXCLUDED.port, host_group=EXCLUDED.host_group, tags_json=EXCLUDED.tags_json, description=EXCLUDED.description, k8s_node_name=EXCLUDED.k8s_node_name, cluster_name=EXCLUDED.cluster_name, sensitivity=EXCLUDED.sensitivity, readonly_credential_id=EXCLUDED.readonly_credential_id, auth_mode=EXCLUDED.auth_mode, credential_id=EXCLUDED.credential_id, username=EXCLUDED.username, auth_type=EXCLUDED.auth_type, password_enc=EXCLUDED.password_enc, private_key_enc=EXCLUDED.private_key_enc, passphrase_enc=EXCLUDED.passphrase_enc, status=EXCLUDED.status, last_checked_at=EXCLUDED.last_checked_at, latency_ms=EXCLUDED.latency_ms, error_msg=EXCLUDED.error_msg, system_info_json=EXCLUDED.system_info_json, version=host_assets.version+1, updated_at=EXCLUDED.updated_at RETURNING version`,
		host.ID, strings.TrimSpace(host.Name), strings.TrimSpace(host.IP), host.Port, host.Group,
		string(tagsRaw), host.Description, host.K8sNodeName, host.ClusterName, host.Sensitivity, host.ReadonlyCredentialID,
		host.AuthMode, host.CredentialID,
		host.Username, host.AuthType, pwEnc, pkEnc, ppEnc,
		host.Status, host.LastCheckedAt, host.LatencyMs, host.ErrorMsg, string(sysInfoRaw),
		createdAt, updatedAt,
	).Scan(&host.Version)
	if err != nil {
		return wrapDBError(err)
	}
	host.HasSecret = host.Password != "" || host.PrivateKey != ""
	host.CreatedAt = formatRFC3339UTC(createdAt)
	host.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

// UpdateHostProbeStatus 仅在主机存在（且可选 version 匹配）时原位刷新探测状态，绝不 INSERT 重建已删主机或覆写配置/凭据字段。
func (r *PostgresHostRepo) UpdateHostProbeStatus(ctx context.Context, id string, expectedVersion int64, status string, lastCheckedAt *time.Time, latencyMs int64, errorMsg string, systemInfoJSON string) (bool, error) {
	trimmedID := strings.TrimSpace(id)
	if trimmedID == "" {
		return false, fmt.Errorf("%w: host id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	lastChecked := ""
	if lastCheckedAt != nil && !lastCheckedAt.IsZero() {
		lastChecked = formatRFC3339UTC(*lastCheckedAt)
	}
	cleanSysInfo := strings.TrimSpace(systemInfoJSON)
	if cleanSysInfo == "" {
		cleanSysInfo = "{}"
	}
	cleanStatus := strings.TrimSpace(status)
	if cleanStatus == "" {
		cleanStatus = "unknown"
	}

	query := `UPDATE host_assets SET status=$1, last_checked_at=$2, latency_ms=$3, error_msg=$4, system_info_json=$5 WHERE id=$6`
	args := []any{cleanStatus, lastChecked, latencyMs, errorMsg, cleanSysInfo, trimmedID}
	if expectedVersion > 0 {
		query += ` AND version=$7`
		args = append(args, expectedVersion)
	}
	res, err := r.pg.DB().ExecContext(qCtx, query, args...)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	if rerr != nil {
		return false, rerr
	}
	return n > 0, nil
}

func (r *PostgresHostRepo) DeleteHost(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM host_assets WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresHostRepo) ListQuickCommands(ctx context.Context) ([]HostQuickCommand, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, name, category, command, description, built_in, created_at FROM host_quick_commands ORDER BY built_in DESC, created_at ASC, id ASC`,
	)
	if err != nil {
		return []HostQuickCommand{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]HostQuickCommand, 0)
	for rows.Next() {
		var c HostQuickCommand
		var createdAt time.Time
		if err := rows.Scan(&c.ID, &c.Name, &c.Category, &c.Command, &c.Description, &c.BuiltIn, &createdAt); err != nil {
			return []HostQuickCommand{}, wrapDBError(err)
		}
		c.CreatedAt = formatRFC3339UTC(createdAt)
		out = append(out, c)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresHostRepo) UpsertQuickCommand(ctx context.Context, cmd *HostQuickCommand) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertQuickCommandWithExec(qCtx, r.pg.DB(), cmd)
}

func (r *PostgresHostRepo) upsertQuickCommandWithExec(ctx context.Context, exec sqlExecutor, cmd *HostQuickCommand) error {
	if cmd == nil || strings.TrimSpace(cmd.Name) == "" || strings.TrimSpace(cmd.Command) == "" {
		return fmt.Errorf("%w: quick command name and command are required", ErrValidation)
	}
	if strings.TrimSpace(cmd.ID) == "" {
		cmd.ID = "qc-" + uuid.NewString()[:8]
	}
	createdAt := parseFlexibleTime(cmd.CreatedAt)
	_, err := exec.ExecContext(ctx,
		`INSERT INTO host_quick_commands (id, name, category, command, description, built_in, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, category=EXCLUDED.category, command=EXCLUDED.command, description=EXCLUDED.description, built_in=EXCLUDED.built_in`,
		cmd.ID, strings.TrimSpace(cmd.Name), strings.TrimSpace(cmd.Category), cmd.Command, cmd.Description, cmd.BuiltIn, createdAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	cmd.CreatedAt = formatRFC3339UTC(createdAt)
	return nil
}

func (r *PostgresHostRepo) DeleteQuickCommand(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM host_quick_commands WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}
