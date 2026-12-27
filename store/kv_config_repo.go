package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// KVConfigEntry 表示 platform_kv_configs 表中的一条全局配置记录
type KVConfigEntry struct {
	Key       string    `json:"config_key"`
	Value     string    `json:"config_value"`
	Version   int64     `json:"version"`
	UpdatedBy string    `json:"updated_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

// KVConfigRepository 全局动态配置 KV 存储契约（SLA 设置、SLO 目标、PodMonitor、Dump 配置、AI 场景与 Sidecar 设置等）
type KVConfigRepository interface {
	Get(ctx context.Context, key string) (*KVConfigEntry, error)
	Set(ctx context.Context, key, value, updatedBy string) (int64, error)
	SetIfAbsent(ctx context.Context, key, value, updatedBy string) (bool, error)
	Delete(ctx context.Context, key string) error
	ListKeys(ctx context.Context, prefix string) ([]string, error)
}

// KVConfigCASRepository 提供基于数据库事务锁的原子读改写契约，确保跨副本 CAS 检查与写入不可分割。
type KVConfigCASRepository interface {
	CompareAndSet(ctx context.Context, key, updatedBy string, fn func(cur *KVConfigEntry) (nextValue string, changed bool, err error)) (int64, error)
}

// PostgresKVConfigRepo 基于 PostgreSQL platform_kv_configs 的 KVConfigRepository 实现
type PostgresKVConfigRepo struct {
	pg *PostgresStore
}

// NewPostgresKVConfigRepo 创建 PostgreSQL KV 配置仓库实例
func NewPostgresKVConfigRepo(pg *PostgresStore) *PostgresKVConfigRepo {
	return &PostgresKVConfigRepo{pg: pg}
}

func (r *PostgresKVConfigRepo) Get(ctx context.Context, key string) (*KVConfigEntry, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return nil, fmt.Errorf("%w: config_key cannot be empty", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var e KVConfigEntry
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT config_key, config_value, version, updated_by, updated_at FROM platform_kv_configs WHERE config_key = $1`,
		k,
	).Scan(&e.Key, &e.Value, &e.Version, &e.UpdatedBy, &e.UpdatedAt)
	if err != nil {
		return nil, wrapDBError(err)
	}
	return &e, nil
}

func (r *PostgresKVConfigRepo) Set(ctx context.Context, key, value, updatedBy string) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.setWithExec(qCtx, r.pg.DB(), key, value, updatedBy)
}

func (r *PostgresKVConfigRepo) setWithExec(ctx context.Context, exec sqlExecutor, key, value, updatedBy string) (int64, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return 0, fmt.Errorf("%w: config_key cannot be empty", ErrValidation)
	}

	now := time.Now().UTC()
	var version int64
	if err := exec.QueryRowContext(ctx,
		`INSERT INTO platform_kv_configs (config_key, config_value, version, updated_by, updated_at)
		 VALUES ($1, $2, 1, $3, $4)
		 ON CONFLICT (config_key) DO UPDATE SET config_value=EXCLUDED.config_value, version=platform_kv_configs.version+1, updated_by=EXCLUDED.updated_by, updated_at=EXCLUDED.updated_at
		 RETURNING version`,
		k, value, strings.TrimSpace(updatedBy), now,
	).Scan(&version); err != nil {
		return 0, wrapDBError(err)
	}
	return version, nil
}

func (r *PostgresKVConfigRepo) SetIfAbsent(ctx context.Context, key, value, updatedBy string) (bool, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return false, fmt.Errorf("%w: config_key cannot be empty", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	res, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO platform_kv_configs (config_key, config_value, version, updated_by, updated_at)
		 VALUES ($1, $2, 1, $3, $4)
		 ON CONFLICT (config_key) DO NOTHING`,
		k, value, strings.TrimSpace(updatedBy), time.Now().UTC(),
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// CompareAndSet 在 PostgreSQL 事务内通过按 key 的 advisory xact lock 串行化首次插入与更新，
// 防止多副本同时通过预期版本校验后互相覆盖。
func (r *PostgresKVConfigRepo) CompareAndSet(ctx context.Context, key, updatedBy string, fn func(cur *KVConfigEntry) (string, bool, error)) (int64, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return 0, fmt.Errorf("%w: config_key cannot be empty", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return 0, wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(qCtx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, k); err != nil {
		return 0, wrapDBError(err)
	}
	var cur KVConfigEntry
	var curPtr *KVConfigEntry
	err = tx.QueryRowContext(qCtx,
		`SELECT config_key, config_value, version, updated_by, updated_at FROM platform_kv_configs WHERE config_key = $1 FOR UPDATE`,
		k,
	).Scan(&cur.Key, &cur.Value, &cur.Version, &cur.UpdatedBy, &cur.UpdatedAt)
	if err == nil {
		curPtr = &cur
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, wrapDBError(err)
	}
	nextVal, changed, err := fn(curPtr)
	if err != nil {
		return 0, err
	}
	if !changed {
		var ver int64
		if curPtr != nil {
			ver = curPtr.Version
		}
		if err := tx.Commit(); err != nil {
			return 0, wrapDBError(err)
		}
		return ver, nil
	}
	ver, err := r.setWithExec(qCtx, tx, k, nextVal, updatedBy)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, wrapDBError(err)
	}
	return ver, nil
}

func (r *PostgresKVConfigRepo) Delete(ctx context.Context, key string) error {
	k := strings.TrimSpace(key)
	if k == "" {
		return fmt.Errorf("%w: config_key cannot be empty", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM platform_kv_configs WHERE config_key = $1`, k)
	return checkRowsAffected(res, err)
}

func (r *PostgresKVConfigRepo) ListKeys(ctx context.Context, prefix string) ([]string, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	p := strings.TrimSpace(prefix)
	query := `SELECT config_key FROM platform_kv_configs`
	var args []any
	if p != "" {
		query += ` WHERE config_key LIKE $1`
		args = append(args, p+"%")
	}
	query += ` ORDER BY config_key ASC`

	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []string{}, wrapDBError(err)
	}
	defer rows.Close()

	keys := make([]string, 0)
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return []string{}, wrapDBError(err)
		}
		keys = append(keys, k)
	}
	return keys, wrapDBError(rows.Err())
}

// GetKVJSON 读取并反序列化 JSON 配置对象（不存在时返回 false, nil）
func GetKVJSON[T any](ctx context.Context, repo KVConfigRepository, key string) (T, bool, error) {
	var zero T
	entry, err := repo.Get(ctx, key)
	if err != nil {
		if err == ErrNotFound {
			return zero, false, nil
		}
		return zero, false, err
	}
	if strings.TrimSpace(entry.Value) == "" {
		return zero, true, nil
	}
	var out T
	if err := json.Unmarshal([]byte(entry.Value), &out); err != nil {
		return zero, false, fmt.Errorf("反序列化 KV 配置 %s 失败: %w", key, err)
	}
	return out, true, nil
}

// SetKVJSON 序列化对象并写入 KV 配置表
func SetKVJSON(ctx context.Context, repo KVConfigRepository, key string, val any, updatedBy string) (int64, error) {
	raw, err := json.Marshal(val)
	if err != nil {
		return 0, fmt.Errorf("序列化 KV 配置 %s 失败: %w", key, err)
	}
	return repo.Set(ctx, key, string(raw), updatedBy)
}
