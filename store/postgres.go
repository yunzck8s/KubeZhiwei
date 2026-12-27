package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// PostgresStore 封装带连接池参数与有界超时的 PostgreSQL 客户端（底层采用 pgx/v5/stdlib）
type PostgresStore struct {
	db           *sql.DB
	rawDSN       string
	queryTimeout time.Duration
	maskedDSN    string
}

// OpenPostgres 解析并规范化 PostgreSQL DSN，建立连接池并探测连通性
func OpenPostgres(ctx context.Context, cfg config.PostgresConfig) (*PostgresStore, error) {
	rawDSN := strings.TrimSpace(cfg.BuildDSN())
	if rawDSN == "" {
		return nil, fmt.Errorf("PostgreSQL 连接配置不能为空（请配置 postgres.host / KUBEA_PG_HOST 或 KUBEA_PG_DSN）")
	}
	queryTimeout := cfg.QueryTimeout()
	pgCfg, maskedDSN, err := parseAndNormalizePGConfig(rawDSN, queryTimeout)
	if err != nil {
		return nil, err
	}

	db := stdlib.OpenDB(*pgCfg)

	maxOpen := cfg.MaxOpenConns
	if maxOpen <= 0 {
		maxOpen = config.DefaultPGMaxOpenConns
	}
	maxIdle := cfg.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = config.DefaultPGMaxIdleConns
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(cfg.ConnMaxLifetimeDuration())
	db.SetConnMaxIdleTime(cfg.ConnMaxIdleTimeDuration())

	pingTimeout := 5 * time.Second
	if queryTimeout > 0 && queryTimeout < pingTimeout {
		pingTimeout = queryTimeout
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("PostgreSQL 连通性探测失败 (%s): %w", maskedDSN, err)
	}

	return &PostgresStore{
		db:           db,
		rawDSN:       rawDSN,
		queryTimeout: queryTimeout,
		maskedDSN:    maskedDSN,
	}, nil
}

// OpenPostgresWithRetry 在冷启动（如内置 PG StatefulSet 初始化期间）按有界退避重试建连
func OpenPostgresWithRetry(ctx context.Context, cfg config.PostgresConfig, maxWait time.Duration) (*PostgresStore, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxWait <= 0 {
		return OpenPostgres(ctx, cfg)
	}
	deadline := time.Now().Add(maxWait)
	var lastErr error
	backoff := 1 * time.Second
	for {
		st, err := OpenPostgres(ctx, cfg)
		if err == nil {
			return st, nil
		}
		lastErr = err
		if ctx.Err() != nil || time.Now().After(deadline) {
			return nil, lastErr
		}
		wait := backoff
		if rem := time.Until(deadline); rem < wait {
			wait = rem
		}
		if wait <= 0 {
			return nil, lastErr
		}
		select {
		case <-ctx.Done():
			return nil, lastErr
		case <-time.After(wait):
		}
		if backoff < 3*time.Second {
			backoff += time.Second
		}
	}
}

// NewPostgresStoreFromDB 使用已有 *sql.DB 构造 PostgresStore（供单测注入 sqlmock）
func NewPostgresStoreFromDB(db *sql.DB, queryTimeout time.Duration) *PostgresStore {
	if queryTimeout <= 0 {
		queryTimeout = time.Duration(config.DefaultPGQueryTimeoutSeconds) * time.Second
	}
	return &PostgresStore{
		db:           db,
		queryTimeout: queryTimeout,
		maskedDSN:    "mock://postgres",
	}
}

// DB 返回底层 *sql.DB
func (s *PostgresStore) DB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// MaskedDSN 返回脱敏后的 DSN 摘要（隐藏密码），供日志与诊断输出
func (s *PostgresStore) MaskedDSN() string {
	if s == nil {
		return ""
	}
	return s.maskedDSN
}

// WithTimeout 为数据库操作派生有界超时 Context
func (s *PostgresStore) WithTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	timeout := 10 * time.Second
	if s != nil && s.queryTimeout > 0 {
		timeout = s.queryTimeout
	}
	return context.WithTimeout(parent, timeout)
}

// Ping 执行有界超时探活
func (s *PostgresStore) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("PostgreSQL 未初始化")
	}
	pCtx, cancel := s.WithTimeout(ctx)
	defer cancel()
	return s.db.PingContext(pCtx)
}

// HealthCheck 执行 `SELECT 1` 验证 PostgreSQL 读写服务健康度
func (s *PostgresStore) HealthCheck(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("PostgreSQL 未初始化")
	}
	hCtx, cancel := s.WithTimeout(ctx)
	defer cancel()
	var one int
	return s.db.QueryRowContext(hCtx, "SELECT 1").Scan(&one)
}

// Close 关闭 PostgreSQL 连接池
func (s *PostgresStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// openDedicatedSession 打开短生命周期单连接池（仅用于跨事务会话级 Advisory Lock，Close 时确保物理断连释放锁）
func (s *PostgresStore) openDedicatedSession() (*sql.DB, error) {
	if s == nil || strings.TrimSpace(s.rawDSN) == "" {
		return nil, nil
	}
	pgCfg, _, err := parseAndNormalizePGConfig(s.rawDSN, 0)
	if err != nil {
		return nil, err
	}
	db := stdlib.OpenDB(*pgCfg)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

func parseAndNormalizePGConfig(rawDSN string, queryTimeout time.Duration) (*pgx.ConnConfig, string, error) {
	cfg, err := pgx.ParseConfig(rawDSN)
	if err != nil {
		return nil, "", sanitizePGParseError(rawDSN, err)
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 5 * time.Second
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	if _, ok := cfg.RuntimeParams["TimeZone"]; !ok {
		cfg.RuntimeParams["TimeZone"] = "UTC"
	}
	if _, ok := cfg.RuntimeParams["statement_timeout"]; !ok && queryTimeout > 0 {
		cfg.RuntimeParams["statement_timeout"] = strconv.FormatInt(queryTimeout.Milliseconds(), 10)
	}
	masked := MaskPostgresDSN(rawDSN, cfg)
	return cfg, masked, nil
}

// MaskPostgresDSN 返回不包含明文密码的连接摘要
func MaskPostgresDSN(rawDSN string, parsed *pgx.ConnConfig) string {
	if parsed != nil {
		dbName := strings.TrimSpace(parsed.Database)
		if dbName == "" {
			dbName = "postgres"
		}
		user := strings.TrimSpace(parsed.User)
		if user == "" {
			user = "postgres"
		}
		port := parsed.Port
		if port == 0 {
			port = 5432
		}
		return fmt.Sprintf("postgres://%s:***@%s:%d/%s", user, parsed.Host, port, dbName)
	}
	return config.MaskDSN(rawDSN)
}

// sanitizePGParseError 生成不含原始口令的 PostgreSQL DSN 解析失败诊断，避免 *pgconn.ParseConfigError 透出 URL 查询参数或畸形口令
func sanitizePGParseError(rawDSN string, err error) error {
	masked := config.MaskDSN(rawDSN)
	var reason string
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		reason = "无效的连接 URL 格式"
	} else {
		msg := strings.ToLower(err.Error())
		switch {
		case strings.Contains(msg, "failed to parse as url"):
			reason = "无效的连接 URL 格式"
		case strings.Contains(msg, "failed to parse as keyword/value"):
			reason = "无效的 keyword/value 连接串格式"
		case strings.Contains(msg, "invalid port"):
			reason = "端口号无效"
		case strings.Contains(msg, "invalid connect_timeout"):
			reason = "connect_timeout 参数无效"
		case strings.Contains(msg, "failed to configure tls") || strings.Contains(msg, "sslmode"):
			reason = "TLS/SSL 配置参数无效"
		case strings.Contains(msg, "target_session_attrs"):
			reason = "target_session_attrs 参数无效"
		case strings.Contains(msg, "min_protocol_version") || strings.Contains(msg, "max_protocol_version"):
			reason = "协议版本参数无效"
		case strings.Contains(msg, "channel_binding"):
			reason = "channel_binding 参数无效"
		case strings.Contains(msg, "require_auth"):
			reason = "require_auth 参数无效"
		default:
			reason = "连接参数格式无效"
		}
	}
	if masked == "" {
		return fmt.Errorf("解析 PostgreSQL DSN 失败: %s", reason)
	}
	return fmt.Errorf("解析 PostgreSQL DSN 失败 (%s): %s", masked, reason)
}
