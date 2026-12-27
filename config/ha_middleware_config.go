package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v2"
)

const (
	// DefaultPGPort PostgreSQL 默认端口
	DefaultPGPort = 5432
	// DefaultPGDatabase PostgreSQL 默认库名
	DefaultPGDatabase = "kubea"
	// DefaultPGUser PostgreSQL 默认用户名
	DefaultPGUser = "kubea"
	// DefaultPGSSLMode PostgreSQL 默认 SSL 模式
	DefaultPGSSLMode = "disable"
	// DefaultPGMaxOpenConns PostgreSQL 连接池默认最大打开连接数
	DefaultPGMaxOpenConns = 50
	// DefaultPGMaxIdleConns PostgreSQL 连接池默认最大空闲连接数
	DefaultPGMaxIdleConns = 15
	// DefaultPGConnMaxLifetime PostgreSQL 连接最大生命周期
	DefaultPGConnMaxLifetime = "30m"
	// DefaultPGConnMaxIdleTime PostgreSQL 空闲连接最大保留时间
	DefaultPGConnMaxIdleTime = "5m"
	// DefaultPGQueryTimeoutSeconds PostgreSQL 单次查询默认超时（秒）
	DefaultPGQueryTimeoutSeconds = 10

	// DefaultRedisDialTimeoutSeconds Valkey/Redis 建连默认超时（秒）
	DefaultRedisDialTimeoutSeconds = 5
	// DefaultRedisReadTimeoutSeconds Valkey/Redis 读操作默认超时（秒）
	DefaultRedisReadTimeoutSeconds = 3
	// DefaultRedisWriteTimeoutSeconds Valkey/Redis 写操作默认超时（秒）
	DefaultRedisWriteTimeoutSeconds = 3
	// DefaultRedisPoolSize Valkey/Redis 连接池默认大小
	DefaultRedisPoolSize = 32

	// DefaultHALeaseName 多副本选主默认 K8s Lease 名称
	DefaultHALeaseName = "kubea-leader"
	// DefaultHALeaseDurationSeconds 选主 Lease 默认租约时长（秒）
	DefaultHALeaseDurationSeconds = 15
	// DefaultHARenewDeadlineSeconds 选主续约截止时间（秒）
	DefaultHARenewDeadlineSeconds = 10
	// DefaultHARetryPeriodSeconds 选主竞争重试间隔（秒）
	DefaultHARetryPeriodSeconds = 2
	// DefaultSidecarStorageMode 默认 sidecar 存储访问模式（local | remote）
	DefaultSidecarStorageMode = "local"
	// DefaultLegacyImportMode 默认存量数据导入策略（auto | strict | skip）
	DefaultLegacyImportMode = "auto"

	// DefaultSessionTTLHours 用户会话默认有效期（小时）
	DefaultSessionTTLHours = 24
	// DefaultLoginMaxAttempts 连续登录失败触发账户锁定的最大次数
	DefaultLoginMaxAttempts = 5
	// DefaultLoginLockoutMinutes 登录失败锁定持续时间（分钟）
	DefaultLoginLockoutMinutes = 15
	// DefaultPasswordMinLength 用户密码最小长度
	DefaultPasswordMinLength = 8
)

// PostgresConfig PostgreSQL 统一持久化配置（config.yaml 的 postgres / postgresql 段）
type PostgresConfig struct {
	Host                string `yaml:"host"`
	Port                int    `yaml:"port"`
	Database            string `yaml:"database"`
	User                string `yaml:"user"`
	Password            string `yaml:"password"`
	SSLMode             string `yaml:"ssl_mode"`
	DSN                 string `yaml:"dsn"`
	MaxOpenConns        int    `yaml:"max_open_conns"`
	MaxIdleConns        int    `yaml:"max_idle_conns"`
	ConnMaxLifetime     string `yaml:"conn_max_lifetime"`
	ConnMaxIdleTime     string `yaml:"conn_max_idle_time"`
	QueryTimeoutSeconds int    `yaml:"query_timeout_seconds"`
	AutoMigrate         *bool  `yaml:"auto_migrate"`
}

// ShouldAutoMigrate 返回是否启用启动期自动执行数据库迁移（默认 true）
func (c PostgresConfig) ShouldAutoMigrate() bool {
	return c.AutoMigrate == nil || *c.AutoMigrate
}

// IsConfigured 判断是否已配置 PostgreSQL 连接（显式 DSN 或主机地址）
func (c PostgresConfig) IsConfigured() bool {
	return strings.TrimSpace(c.DSN) != "" || strings.TrimSpace(c.Host) != ""
}

// BuildDSN 优先返回显式 DSN，否则安全拼接 postgres:// URI（自动对用户名与口令进行 URL 转义）
func (c PostgresConfig) BuildDSN() string {
	if raw := strings.TrimSpace(c.DSN); raw != "" {
		return raw
	}
	host := strings.TrimSpace(c.Host)
	if host == "" {
		return ""
	}
	port := c.Port
	if port <= 0 {
		port = DefaultPGPort
	}
	db := strings.TrimSpace(c.Database)
	if db == "" {
		db = DefaultPGDatabase
	}
	user := strings.TrimSpace(c.User)
	if user == "" {
		user = DefaultPGUser
	}
	sslMode := strings.TrimSpace(c.SSLMode)
	if sslMode == "" {
		sslMode = DefaultPGSSLMode
	}

	var uInfo *url.Userinfo
	if c.Password != "" {
		uInfo = url.UserPassword(user, c.Password)
	} else {
		uInfo = url.User(user)
	}
	q := url.Values{}
	q.Set("sslmode", sslMode)
	u := url.URL{
		Scheme:   "postgres",
		User:     uInfo,
		Host:     net.JoinHostPort(host, strconv.Itoa(port)),
		Path:     "/" + db,
		RawQuery: q.Encode(),
	}
	return u.String()
}

// ConnMaxLifetimeDuration 返回解析后的连接最大生命周期，非法或为空时回退默认值
func (c PostgresConfig) ConnMaxLifetimeDuration() time.Duration {
	return parseDurationOrDefault(c.ConnMaxLifetime, 30*time.Minute)
}

// ConnMaxIdleTimeDuration 返回解析后的空闲连接保留时长，非法或为空时回退默认值
func (c PostgresConfig) ConnMaxIdleTimeDuration() time.Duration {
	return parseDurationOrDefault(c.ConnMaxIdleTime, 5*time.Minute)
}

// QueryTimeout 返回单次数据库操作默认超时
func (c PostgresConfig) QueryTimeout() time.Duration {
	if c.QueryTimeoutSeconds <= 0 {
		return time.Duration(DefaultPGQueryTimeoutSeconds) * time.Second
	}
	return time.Duration(c.QueryTimeoutSeconds) * time.Second
}

// RedisConfig Valkey / Redis（Standalone / Sentinel / Cluster）配置（config.yaml 的 valkey / redis 段）
type RedisConfig struct {
	Addrs               []string `yaml:"addrs"`
	Mode                string   `yaml:"mode"` // auto | standalone | sentinel | cluster
	MasterName          string   `yaml:"master_name"`
	Username            string   `yaml:"username"`
	Password            string   `yaml:"password"`
	SentinelUsername    string   `yaml:"sentinel_username"`
	SentinelPassword    string   `yaml:"sentinel_password"`
	SentinelAuth        *bool    `yaml:"sentinel_auth"`
	DB                  int      `yaml:"db"`
	TLSEnabled          bool     `yaml:"tls_enabled"`
	DialTimeoutSeconds  int      `yaml:"dial_timeout_seconds"`
	ReadTimeoutSeconds  int      `yaml:"read_timeout_seconds"`
	WriteTimeoutSeconds int      `yaml:"write_timeout_seconds"`
	PoolSize            int      `yaml:"pool_size"`
}

// IsConfigured 判断是否已配置至少一个 Valkey/Redis 节点地址
func (c RedisConfig) IsConfigured() bool {
	return len(c.Addrs) > 0
}

// ShouldUseSentinelAuth 返回连接 Sentinel 节点时是否启用认证（支持外部无密码 Sentinel 显式关闭认证）
func (c RedisConfig) ShouldUseSentinelAuth() bool {
	if c.SentinelAuth != nil {
		return *c.SentinelAuth
	}
	return true
}

// DialTimeout 返回建连超时
func (c RedisConfig) DialTimeout() time.Duration {
	if c.DialTimeoutSeconds <= 0 {
		return time.Duration(DefaultRedisDialTimeoutSeconds) * time.Second
	}
	return time.Duration(c.DialTimeoutSeconds) * time.Second
}

// ReadTimeout 返回读操作超时
func (c RedisConfig) ReadTimeout() time.Duration {
	if c.ReadTimeoutSeconds <= 0 {
		return time.Duration(DefaultRedisReadTimeoutSeconds) * time.Second
	}
	return time.Duration(c.ReadTimeoutSeconds) * time.Second
}

// WriteTimeout 返回写操作超时
func (c RedisConfig) WriteTimeout() time.Duration {
	if c.WriteTimeoutSeconds <= 0 {
		return time.Duration(DefaultRedisWriteTimeoutSeconds) * time.Second
	}
	return time.Duration(c.WriteTimeoutSeconds) * time.Second
}

// HAConfig 多副本高可用选主与 Pod 身份配置（config.yaml 的 ha 段）
type HAConfig struct {
	Enabled              bool   `yaml:"enabled"`
	LeaseName            string `yaml:"lease_name"`
	LeaseDurationSeconds int    `yaml:"lease_duration_seconds"`
	RenewDeadlineSeconds int    `yaml:"renew_deadline_seconds"`
	RetryPeriodSeconds   int    `yaml:"retry_period_seconds"`
	StartupTestNotify    bool   `yaml:"startup_test_notify"`
	SidecarStorageMode   string `yaml:"sidecar_storage_mode"` // local | remote
	LegacyImportMode     string `yaml:"legacy_import_mode"`   // auto | strict | skip
	PodName              string `yaml:"pod_name"`
	PodNamespace         string `yaml:"pod_namespace"`
	PodIP                string `yaml:"pod_ip"`
}

// EffectivePodIdentity 返回当前副本唯一标识（优先 POD_NAME，缺失时回退主机名）
func (c HAConfig) EffectivePodIdentity() string {
	if p := strings.TrimSpace(c.PodName); p != "" {
		return p
	}
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	return "kubea-local"
}

// EffectivePodNamespace 返回运行命名空间（优先 POD_NAMESPACE，其次 ServiceAccount 命名空间，默认 default）
func (c HAConfig) EffectivePodNamespace() string {
	if ns := strings.TrimSpace(c.PodNamespace); ns != "" {
		return ns
	}
	if raw, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if ns := strings.TrimSpace(string(raw)); ns != "" {
			return ns
		}
	}
	return DefaultOOMServiceNamespace
}

// SecurityConfig 加密主密钥、应急 Break-glass 令牌与登录安全策略（config.yaml 的 security 段）
type SecurityConfig struct {
	SecretKey                       string `yaml:"secret_key"`
	BreakglassToken                 string `yaml:"breakglass_token"`
	SessionTTLHours                 int    `yaml:"session_ttl_hours"`
	LoginMaxAttempts                int    `yaml:"login_max_attempts"`
	LoginLockoutMinutes             int    `yaml:"login_lockout_minutes"`
	PasswordMinLength               int    `yaml:"password_min_length"`
	RequireFirstLoginPasswordChange *bool  `yaml:"require_first_login_password_change"`
}

// ShouldRequirePasswordChange 返回首次登录是否强制改密（默认 true）
func (c SecurityConfig) ShouldRequirePasswordChange() bool {
	return c.RequireFirstLoginPasswordChange == nil || *c.RequireFirstLoginPasswordChange
}

// SessionTTL 返回会话有效期
func (c SecurityConfig) SessionTTL() time.Duration {
	if c.SessionTTLHours <= 0 {
		return time.Duration(DefaultSessionTTLHours) * time.Hour
	}
	return time.Duration(c.SessionTTLHours) * time.Hour
}

type middlewareYamlAliases struct {
	PostgreSQL *PostgresConfig `yaml:"postgresql"`
	Valkey     *RedisConfig    `yaml:"valkey"`
	Dump       *struct {
		S3     *MinIOYamlConfig `yaml:"s3"`
		RustFS *MinIOYamlConfig `yaml:"rustfs"`
	} `yaml:"dump"`
}

// applyMiddlewareYamlAliases 支持 config.yaml 使用 postgresql:/valkey:/dump.s3/dump.rustfs 等现代键名别名
func applyMiddlewareYamlAliases(raw []byte, cfg *AppConfig) {
	if len(raw) == 0 || cfg == nil {
		return
	}
	var alias middlewareYamlAliases
	if err := yaml.Unmarshal(raw, &alias); err != nil {
		return
	}
	if alias.PostgreSQL != nil && !cfg.Postgres.IsConfigured() {
		cfg.Postgres = *alias.PostgreSQL
	}
	if alias.Valkey != nil && !cfg.Redis.IsConfigured() {
		cfg.Redis = *alias.Valkey
	}
	if alias.Dump != nil && strings.TrimSpace(cfg.Dump.MinIO.Endpoint) == "" {
		if alias.Dump.S3 != nil && strings.TrimSpace(alias.Dump.S3.Endpoint) != "" {
			cfg.Dump.MinIO = *alias.Dump.S3
		} else if alias.Dump.RustFS != nil && strings.TrimSpace(alias.Dump.RustFS.Endpoint) != "" {
			cfg.Dump.MinIO = *alias.Dump.RustFS
		}
	}
}

// ApplyHARBACDefaultsAndEnv 应用 PostgreSQL/Valkey(Redis)/HA/Security 的默认值与环境变量覆盖（优先级：env > config.yaml > default）
func ApplyHARBACDefaultsAndEnv(cfg *AppConfig) {
	if cfg == nil {
		return
	}
	applyPostgresDefaultsAndEnv(&cfg.Postgres)
	applyRedisDefaultsAndEnv(&cfg.Redis)
	applyHADefaultsAndEnv(&cfg.HA)
	applySecurityDefaultsAndEnv(&cfg.Security)
	applyAuditDefaultsAndEnv(&cfg.Audit)
}

func applyPostgresDefaultsAndEnv(p *PostgresConfig) {
	p.Host = strings.TrimSpace(p.Host)
	p.Database = strings.TrimSpace(p.Database)
	p.User = strings.TrimSpace(p.User)
	p.SSLMode = strings.TrimSpace(p.SSLMode)
	p.DSN = strings.TrimSpace(p.DSN)

	if p.Port <= 0 {
		p.Port = DefaultPGPort
	}
	if p.Database == "" {
		p.Database = DefaultPGDatabase
	}
	if p.User == "" {
		p.User = DefaultPGUser
	}
	if p.SSLMode == "" {
		p.SSLMode = DefaultPGSSLMode
	}
	if p.MaxOpenConns <= 0 {
		p.MaxOpenConns = DefaultPGMaxOpenConns
	}
	if p.MaxIdleConns <= 0 {
		p.MaxIdleConns = DefaultPGMaxIdleConns
	}
	if strings.TrimSpace(p.ConnMaxLifetime) == "" {
		p.ConnMaxLifetime = DefaultPGConnMaxLifetime
	}
	if strings.TrimSpace(p.ConnMaxIdleTime) == "" {
		p.ConnMaxIdleTime = DefaultPGConnMaxIdleTime
	}
	if p.QueryTimeoutSeconds <= 0 {
		p.QueryTimeoutSeconds = DefaultPGQueryTimeoutSeconds
	}
	if p.AutoMigrate == nil {
		v := true
		p.AutoMigrate = &v
	}

	if v, ok := lookupTrimmedEnv("KUBEA_PG_HOST"); ok {
		p.Host = v
	}
	if v, ok := lookupTrimmedEnv("KUBEA_PG_PORT"); ok {
		if port, err := strconv.Atoi(v); err == nil && port > 0 {
			p.Port = port
		}
	}
	if v, ok := lookupTrimmedEnv("KUBEA_PG_DATABASE"); ok {
		p.Database = v
	}
	if v, ok := lookupTrimmedEnv("KUBEA_PG_USER"); ok {
		p.User = v
	}
	if v, ok := os.LookupEnv("KUBEA_PG_PASSWORD"); ok && v != "" {
		p.Password = v
	}
	if v, ok := lookupTrimmedEnv("KUBEA_PG_SSLMODE"); ok {
		p.SSLMode = v
	}
	if v, ok := lookupTrimmedEnv("KUBEA_PG_DSN"); ok {
		p.DSN = v
	}
}

func applyRedisDefaultsAndEnv(r *RedisConfig) {
	r.Addrs = trimNonEmptySlice(r.Addrs)
	if r.Addrs == nil {
		r.Addrs = []string{}
	}
	r.Mode = strings.ToLower(strings.TrimSpace(r.Mode))
	r.MasterName = strings.TrimSpace(r.MasterName)
	if r.DialTimeoutSeconds <= 0 {
		r.DialTimeoutSeconds = DefaultRedisDialTimeoutSeconds
	}
	if r.ReadTimeoutSeconds <= 0 {
		r.ReadTimeoutSeconds = DefaultRedisReadTimeoutSeconds
	}
	if r.WriteTimeoutSeconds <= 0 {
		r.WriteTimeoutSeconds = DefaultRedisWriteTimeoutSeconds
	}
	if r.PoolSize <= 0 {
		r.PoolSize = DefaultRedisPoolSize
	}

	// 兼容旧版 KUBEA_REDIS_* 环境变量，再叠加新版 KUBEA_VALKEY_*（后者优先级更高）
	for _, key := range []string{"KUBEA_REDIS_ADDRS", "KUBEA_VALKEY_ADDRS"} {
		if v, ok := lookupTrimmedEnv(key); ok {
			if parsed := trimNonEmptySlice(strings.Split(v, ",")); len(parsed) > 0 {
				r.Addrs = parsed
			}
		}
	}
	if v, ok := lookupTrimmedEnv("KUBEA_VALKEY_MODE"); ok {
		r.Mode = strings.ToLower(v)
	}
	if v, ok := lookupTrimmedEnv("KUBEA_VALKEY_MASTER_NAME"); ok {
		r.MasterName = v
	}
	if v, ok := lookupTrimmedEnv("KUBEA_VALKEY_DB"); ok {
		if db, err := strconv.Atoi(v); err == nil && db >= 0 {
			r.DB = db
		}
	}
	for _, key := range []string{"KUBEA_REDIS_USERNAME", "KUBEA_VALKEY_USERNAME"} {
		if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
			r.Username = strings.TrimSpace(v)
		}
	}
	for _, key := range []string{"KUBEA_REDIS_PASSWORD", "KUBEA_VALKEY_PASSWORD"} {
		if v, ok := os.LookupEnv(key); ok && v != "" {
			r.Password = v
		}
	}
	if v, ok := os.LookupEnv("KUBEA_VALKEY_SENTINEL_USERNAME"); ok && strings.TrimSpace(v) != "" {
		r.SentinelUsername = strings.TrimSpace(v)
	}
	if v, ok := os.LookupEnv("KUBEA_VALKEY_SENTINEL_PASSWORD"); ok && v != "" {
		r.SentinelPassword = v
	}
	if b, ok := parseEnvBool("KUBEA_VALKEY_SENTINEL_AUTH"); ok {
		r.SentinelAuth = &b
	}
	for _, key := range []string{"KUBEA_REDIS_TLS", "KUBEA_VALKEY_TLS"} {
		if b, ok := parseEnvBool(key); ok {
			r.TLSEnabled = b
		}
	}
}

func applyHADefaultsAndEnv(h *HAConfig) {
	h.LeaseName = strings.TrimSpace(h.LeaseName)
	if h.LeaseName == "" {
		h.LeaseName = DefaultHALeaseName
	}
	if h.LeaseDurationSeconds <= 0 {
		h.LeaseDurationSeconds = DefaultHALeaseDurationSeconds
	}
	if h.RenewDeadlineSeconds <= 0 {
		h.RenewDeadlineSeconds = DefaultHARenewDeadlineSeconds
	}
	if h.RetryPeriodSeconds <= 0 {
		h.RetryPeriodSeconds = DefaultHARetryPeriodSeconds
	}
	h.SidecarStorageMode = strings.ToLower(strings.TrimSpace(h.SidecarStorageMode))
	if h.SidecarStorageMode == "" {
		h.SidecarStorageMode = DefaultSidecarStorageMode
	}
	h.LegacyImportMode = strings.ToLower(strings.TrimSpace(h.LegacyImportMode))
	h.PodName = strings.TrimSpace(h.PodName)
	h.PodNamespace = strings.TrimSpace(h.PodNamespace)
	h.PodIP = strings.TrimSpace(h.PodIP)

	if b, ok := parseEnvBool("KUBEA_HA_ENABLED"); ok {
		h.Enabled = b
	}
	if v, ok := lookupTrimmedEnv("KUBEA_HA_LEASE_NAME"); ok {
		h.LeaseName = v
	}
	if b, ok := parseEnvBool("KUBEA_HA_STARTUP_TEST_NOTIFY"); ok {
		h.StartupTestNotify = b
	}
	if v, ok := lookupTrimmedEnv("KUBEA_SIDECAR_STORAGE_MODE"); ok {
		h.SidecarStorageMode = strings.ToLower(v)
	}
	if v, ok := lookupTrimmedEnv("KUBEA_LEGACY_IMPORT_MODE"); ok {
		h.LegacyImportMode = strings.ToLower(v)
	}
	switch h.LegacyImportMode {
	case "auto", "strict", "skip":
	default:
		h.LegacyImportMode = DefaultLegacyImportMode
	}
	if v, ok := lookupTrimmedEnv("POD_NAME"); ok {
		h.PodName = v
	}
	if v, ok := lookupTrimmedEnv("POD_NAMESPACE"); ok {
		h.PodNamespace = v
	}
	if v, ok := lookupTrimmedEnv("POD_IP"); ok {
		h.PodIP = v
	}
}

func applySecurityDefaultsAndEnv(s *SecurityConfig) {
	if s.SessionTTLHours <= 0 {
		s.SessionTTLHours = DefaultSessionTTLHours
	}
	if s.LoginMaxAttempts <= 0 {
		s.LoginMaxAttempts = DefaultLoginMaxAttempts
	}
	if s.LoginLockoutMinutes <= 0 {
		s.LoginLockoutMinutes = DefaultLoginLockoutMinutes
	}
	if s.PasswordMinLength <= 0 {
		s.PasswordMinLength = DefaultPasswordMinLength
	}
	if s.RequireFirstLoginPasswordChange == nil {
		v := true
		s.RequireFirstLoginPasswordChange = &v
	}
	if v, ok := lookupTrimmedEnv("KUBEA_SECRET_KEY"); ok {
		s.SecretKey = v
	}
	if v, ok := os.LookupEnv("KUBEA_BREAKGLASS_TOKEN"); ok && strings.TrimSpace(v) != "" {
		s.BreakglassToken = strings.TrimSpace(v)
	}
}

func lookupTrimmedEnv(key string) (string, bool) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return "", false
	}
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

func parseEnvBool(key string) (bool, bool) {
	v, ok := lookupTrimmedEnv(key)
	if !ok {
		return false, false
	}
	parsed, err := strconv.ParseBool(strings.ToLower(v))
	if err != nil {
		return false, false
	}
	return parsed, true
}

func parseDurationOrDefault(raw string, fallback time.Duration) time.Duration {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

// MaskDSN 对 DSN 进行日志脱敏（仅保留诊断必要的非敏感信息）
func MaskDSN(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if u, err := url.Parse(trimmed); err == nil && u.Scheme != "" {
		if u.Opaque != "" || u.Fragment != "" || u.RawFragment != "" || strings.Contains(trimmed, "#") {
			return fmt.Sprintf("dsn(%d bytes)", len(trimmed))
		}
		if port := u.Port(); port != "" {
			for _, r := range port {
				if r < '0' || r > '9' {
					return fmt.Sprintf("dsn(%d bytes)", len(trimmed))
				}
			}
		}
		if u.User != nil {
			if _, hasPwd := u.User.Password(); hasPwd {
				u.User = url.UserPassword(u.User.Username(), "***")
			}
		}
		if u.RawQuery != "" {
			q, qerr := url.ParseQuery(u.RawQuery)
			if qerr != nil {
				return fmt.Sprintf("dsn(%d bytes)", len(trimmed))
			}
			changed := false
			for k, vals := range q {
				switch strings.ToLower(strings.TrimSpace(k)) {
				case "password", "pass", "passwd", "sslpassword":
					for i := range vals {
						if vals[i] != "" {
							vals[i] = "REDACTED"
							changed = true
						}
					}
					q[k] = vals
				}
			}
			if changed {
				u.RawQuery = q.Encode()
			}
		}
		u.Fragment = ""
		u.RawFragment = ""
		return u.String()
	}
	return fmt.Sprintf("dsn(%d bytes)", len(trimmed))
}
