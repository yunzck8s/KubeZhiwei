package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

const (
	migrationLockName        = "kubea_schema_migrate"
	migrationLockTimeout     = "30s"
	migrationStatementTimeout = "60s"
)

// MigrationInfo 描述一条内嵌 SQL 迁移及其校验摘要
type MigrationInfo struct {
	Version  string
	SQL      string
	Checksum string
}

// ListEmbeddedMigrations 返回按版本号升序排列的全部内嵌 SQL 迁移脚本
func ListEmbeddedMigrations() ([]MigrationInfo, error) {
	entries, err := fs.ReadDir(embeddedMigrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("读取内嵌迁移目录失败: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	out := make([]MigrationInfo, 0, len(names))
	for _, name := range names {
		raw, rerr := fs.ReadFile(embeddedMigrations, "migrations/"+name)
		if rerr != nil {
			return nil, fmt.Errorf("读取迁移文件 %s 失败: %w", name, rerr)
		}
		norm := strings.ReplaceAll(string(raw), "\r\n", "\n")
		sum := sha256.Sum256([]byte(norm))
		out = append(out, MigrationInfo{
			Version:  name,
			SQL:      norm,
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	return out, nil
}

// RunMigrations 在 PostgreSQL 事务级咨询锁（pg_advisory_xact_lock）保护下原子幂等执行内嵌迁移脚本，返回本次新应用的迁移版本列表
func RunMigrations(ctx context.Context, db *sql.DB) ([]string, error) {
	if db == nil {
		return nil, fmt.Errorf("PostgreSQL 连接句柄不能为空")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
	}

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		return nil, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("开启 PostgreSQL 迁移事务失败: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL statement_timeout = '%s'", migrationStatementTimeout)); err != nil {
		return nil, fmt.Errorf("设置数据库迁移语句超时失败: %w", wrapDBError(err))
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%s'", migrationLockTimeout)); err != nil {
		return nil, fmt.Errorf("设置数据库迁移锁超时失败: %w", wrapDBError(err))
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", advisoryLockKey(migrationLockName)); err != nil {
		return nil, fmt.Errorf("申请数据库迁移锁 %s 失败: %w", migrationLockName, wrapDBError(err))
	}

	const createSchemaTableSQL = `CREATE TABLE IF NOT EXISTS schema_migrations (
		version VARCHAR(64) NOT NULL PRIMARY KEY,
		checksum CHAR(64) NOT NULL,
		applied_at TIMESTAMPTZ(3) NOT NULL
	)`
	if _, err := tx.ExecContext(ctx, createSchemaTableSQL); err != nil {
		return nil, fmt.Errorf("初始化 schema_migrations 表失败: %w", wrapDBError(err))
	}

	applied := make(map[string]string)
	rows, err := tx.QueryContext(ctx, "SELECT version, checksum FROM schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("查询已执行迁移记录失败: %w", wrapDBError(err))
	}
	for rows.Next() {
		var ver, cksum string
		if scanErr := rows.Scan(&ver, &cksum); scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("读取迁移记录失败: %w", scanErr)
		}
		applied[ver] = cksum
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("遍历迁移记录失败: %w", wrapDBError(err))
	}
	rows.Close()

	newlyApplied := make([]string, 0)
	for _, m := range migrations {
		if existingChecksum, ok := applied[m.Version]; ok {
			if existingChecksum != m.Checksum {
				return nil, fmt.Errorf("迁移脚本 %s 校验和不一致（已应用=%s, 当前=%s）", m.Version, existingChecksum, m.Checksum)
			}
			continue
		}
		stmts := splitSQLStatements(m.SQL)
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return nil, fmt.Errorf("执行迁移 %s 失败: %w", m.Version, wrapDBError(err))
			}
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, checksum, applied_at) VALUES ($1, $2, $3)",
			m.Version, m.Checksum, time.Now().UTC(),
		); err != nil {
			return nil, fmt.Errorf("记录迁移状态 %s 失败: %w", m.Version, wrapDBError(err))
		}
		newlyApplied = append(newlyApplied, m.Version)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交数据库迁移事务失败: %w", wrapDBError(err))
	}
	return newlyApplied, nil
}

// matchDollarTag 检测 PostgreSQL $tag$ 定界符（如 $$ 或 $body$）
func matchDollarTag(sqlText string, pos int) (string, bool) {
	n := len(sqlText)
	if pos >= n || sqlText[pos] != '$' {
		return "", false
	}
	for j := pos + 1; j < n; j++ {
		c := sqlText[j]
		if c == '$' {
			return sqlText[pos : j+1], true
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return "", false
		}
	}
	return "", false
}

// splitSQLStatements 将多语句 PostgreSQL 文本安全拆分为单条语句（支持 -- / /* */ 注释、单双引号与 $$ 美元引用）
func splitSQLStatements(sqlText string) []string {
	stmts := make([]string, 0)
	var cur strings.Builder
	inSingleQuote := false
	inDoubleQuote := false
	dollarTag := ""
	inLineComment := false
	inBlockComment := false

	n := len(sqlText)
	for i := 0; i < n; i++ {
		ch := sqlText[i]
		next := byte(0)
		if i+1 < n {
			next = sqlText[i+1]
		}

		if inLineComment {
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && next == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if dollarTag != "" {
			if ch == '$' && strings.HasPrefix(sqlText[i:], dollarTag) {
				cur.WriteString(dollarTag)
				i += len(dollarTag) - 1
				dollarTag = ""
				continue
			}
			cur.WriteByte(ch)
			continue
		}

		if !inSingleQuote && !inDoubleQuote {
			if ch == '-' && next == '-' {
				inLineComment = true
				i++
				continue
			}
			if ch == '/' && next == '*' {
				inBlockComment = true
				i++
				continue
			}
			if ch == '$' {
				if tag, ok := matchDollarTag(sqlText, i); ok {
					dollarTag = tag
					cur.WriteString(tag)
					i += len(tag) - 1
					continue
				}
			}
			if ch == ';' {
				if trimmed := strings.TrimSpace(cur.String()); trimmed != "" {
					stmts = append(stmts, trimmed)
				}
				cur.Reset()
				continue
			}
		}

		if ch == '\'' && !inDoubleQuote {
			if inSingleQuote && next == '\'' {
				cur.WriteByte(ch)
				cur.WriteByte(next)
				i++
				continue
			}
			inSingleQuote = !inSingleQuote
		} else if ch == '"' && !inSingleQuote {
			if inDoubleQuote && next == '"' {
				cur.WriteByte(ch)
				cur.WriteByte(next)
				i++
				continue
			}
			inDoubleQuote = !inDoubleQuote
		}

		cur.WriteByte(ch)
	}
	if trimmed := strings.TrimSpace(cur.String()); trimmed != "" {
		stmts = append(stmts, trimmed)
	}
	return stmts
}
