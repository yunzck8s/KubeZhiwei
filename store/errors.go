package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrNotFound 目标记录不存在
	ErrNotFound = errors.New("record not found")
	// ErrConflict 唯一键冲突或并发版本冲突
	ErrConflict = errors.New("record conflict")
	// ErrBuiltinImmutable 内置角色/视图等受保护资源不可修改或删除
	ErrBuiltinImmutable = errors.New("builtin resource is immutable")
	// ErrValidation 参数校验失败
	ErrValidation = errors.New("validation failed")
	// ErrFencingStale 选主 Fencing 纪元已过期（检测到新任 Leader 接管）
	ErrFencingStale = errors.New("fencing epoch stale")
	// ErrLockTimeout 获取 PostgreSQL 咨询锁或行锁超时
	ErrLockTimeout = errors.New("lock timeout")
)

type sqlExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// advisoryLockKey 将命名锁稳定映射为 PostgreSQL int64 Advisory Lock Key
func advisoryLockKey(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.TrimSpace(name)))
	return int64(h.Sum64())
}

// HashToken 对会话令牌 / PAT / 一次性票据做 SHA-256 hex 摘要，数据库与 Valkey/Redis 绝不存明文凭证
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func parseFlexibleTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Now().UTC()
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

func formatRFC3339UTC(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func wrapDBError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			return fmt.Errorf("%w: %s", ErrConflict, pgErr.Message)
		case "55P03", "57014":
			return fmt.Errorf("%w: %s (%s)", ErrLockTimeout, pgErr.Message, pgErr.Code)
		}
	}
	return err
}

func checkRowsAffected(res sql.Result, err error) error {
	if err != nil {
		return wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	if rerr != nil {
		return rerr
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func normalizePage(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 200 {
		pageSize = 200
	}
	return page, pageSize
}
