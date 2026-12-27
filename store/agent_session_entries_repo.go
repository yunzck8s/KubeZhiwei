package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrSessionEntryOwnerMismatch 表示调用方 user_id 与该会话已有条目归属用户不一致。
var ErrSessionEntryOwnerMismatch = errors.New("session entries belong to another user")

// AgentSessionEntry 表示无状态 HA 模式下 Pi Agent 会话的单条树状日志条目。
type AgentSessionEntry struct {
	SessionID string          `json:"session_id"`
	UserID    string          `json:"user_id,omitempty"`
	EntryID   string          `json:"entry_id"`
	ParentID  string          `json:"parent_id,omitempty"`
	Seq       int             `json:"seq"`
	EntryType string          `json:"entry_type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt string          `json:"created_at,omitempty"`
}

// AgentSessionEntriesRepository 定义 AI 会话条目的持久化读写契约。
type AgentSessionEntriesRepository interface {
	ListEntries(ctx context.Context, sessionID, userID string) ([]AgentSessionEntry, error)
	AppendEntries(ctx context.Context, sessionID, userID string, entries []AgentSessionEntry) error
}

func normalizeAndValidateSessionID(sessionID string) (string, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return "", fmt.Errorf("%w: session_id is required", ErrValidation)
	}
	if len(sid) > 128 {
		return "", fmt.Errorf("%w: session_id exceeds 128 chars", ErrValidation)
	}
	return sid, nil
}

var jsonNullEscape = []byte(`\u0000`)

// stripJSONNullEscapes 移除 JSON 文本中的裸 0x00 字节及字符串内真正的 \u0000 转义，
// 防止 PostgreSQL jsonb 抛出 SQLSTATE 22P05；保留字面量文本 \\u0000 与其他 Unicode 转义。
func stripJSONNullEscapes(raw []byte) []byte {
	if !bytes.ContainsRune(raw, 0) && !bytes.Contains(raw, jsonNullEscape) {
		return raw
	}
	out := make([]byte, 0, len(raw))
	inString := false
	escaped := false
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if !inString {
			if b == 0 {
				continue
			}
			if b == '"' {
				inString = true
			}
			out = append(out, b)
			continue
		}
		if escaped {
			out = append(out, b)
			escaped = false
			continue
		}
		if b == 0 {
			continue
		}
		if b == '\\' {
			if i+6 <= len(raw) && bytes.Equal(raw[i:i+6], jsonNullEscape) {
				i += 5
				continue
			}
			out = append(out, b)
			escaped = true
			continue
		}
		if b == '"' {
			inString = false
		}
		out = append(out, b)
	}
	return out
}

func normalizeSessionEntries(sessionID, userID string, entries []AgentSessionEntry) ([]AgentSessionEntry, error) {
	out := make([]AgentSessionEntry, 0, len(entries))
	now := time.Now().UTC()
	for i, e := range entries {
		entryID := strings.TrimSpace(e.EntryID)
		if entryID == "" {
			return nil, fmt.Errorf("%w: entries[%d].entry_id is required", ErrValidation, i)
		}
		if len(entryID) > 128 {
			return nil, fmt.Errorf("%w: entries[%d].entry_id exceeds 128 chars", ErrValidation, i)
		}
		parentID := strings.TrimSpace(e.ParentID)
		if len(parentID) > 128 {
			return nil, fmt.Errorf("%w: entries[%d].parent_id exceeds 128 chars", ErrValidation, i)
		}
		entryType := strings.TrimSpace(e.EntryType)
		if entryType == "" {
			return nil, fmt.Errorf("%w: entries[%d].entry_type is required", ErrValidation, i)
		}
		if len(entryType) > 64 {
			return nil, fmt.Errorf("%w: entries[%d].entry_type exceeds 64 chars", ErrValidation, i)
		}
		if e.Seq < 0 {
			return nil, fmt.Errorf("%w: entries[%d].seq must be >= 0", ErrValidation, i)
		}
		payload := bytes.TrimSpace(e.Payload)
		if len(payload) == 0 {
			payload = []byte("{}")
		} else if !json.Valid(payload) {
			return nil, fmt.Errorf("%w: entries[%d].payload must be valid JSON", ErrValidation, i)
		} else {
			payload = stripJSONNullEscapes(payload)
		}
		createdAt := now
		if strings.TrimSpace(e.CreatedAt) != "" {
			createdAt = parseFlexibleTime(e.CreatedAt)
		}
		out = append(out, AgentSessionEntry{
			SessionID: sessionID,
			UserID:    userID,
			EntryID:   entryID,
			ParentID:  parentID,
			Seq:       e.Seq,
			EntryType: entryType,
			Payload:   append(json.RawMessage(nil), payload...),
			CreatedAt: formatRFC3339UTC(createdAt),
		})
	}
	return out, nil
}

func sortSessionEntries(entries []AgentSessionEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Seq != entries[j].Seq {
			return entries[i].Seq < entries[j].Seq
		}
		return entries[i].EntryID < entries[j].EntryID
	})
}

// PostgresAgentSessionEntriesRepo 基于 PostgreSQL 18 的 AgentSessionEntriesRepository 实现。
type PostgresAgentSessionEntriesRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentSessionEntriesRepo 创建 PostgreSQL 会话条目仓储实例。
func NewPostgresAgentSessionEntriesRepo(pg *PostgresStore) *PostgresAgentSessionEntriesRepo {
	return &PostgresAgentSessionEntriesRepo{pg: pg}
}

func checkOwnerPG(ctx context.Context, q sqlExecutor, sessionID, userID string) error {
	var existingUser string
	err := q.QueryRowContext(ctx,
		`SELECT user_id FROM agent_session_entries WHERE session_id = $1 AND user_id <> '' LIMIT 1`,
		sessionID,
	).Scan(&existingUser)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return wrapDBError(err)
	}
	if strings.TrimSpace(existingUser) != "" && strings.TrimSpace(existingUser) != userID {
		return ErrSessionEntryOwnerMismatch
	}
	return nil
}

func (r *PostgresAgentSessionEntriesRepo) ListEntries(ctx context.Context, sessionID, userID string) ([]AgentSessionEntry, error) {
	sid, err := normalizeAndValidateSessionID(sessionID)
	if err != nil {
		return nil, err
	}
	uid := strings.TrimSpace(userID)
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	if err := checkOwnerPG(qCtx, r.pg.DB(), sid, uid); err != nil {
		return nil, err
	}

	var rows *sql.Rows
	if uid != "" {
		rows, err = r.pg.DB().QueryContext(qCtx,
			`SELECT session_id, user_id, entry_id, parent_id, seq, entry_type, payload_jsonb, created_at
			 FROM agent_session_entries
			 WHERE session_id = $1 AND user_id = $2
			 ORDER BY seq ASC, entry_id ASC`,
			sid, uid,
		)
	} else {
		rows, err = r.pg.DB().QueryContext(qCtx,
			`SELECT session_id, user_id, entry_id, parent_id, seq, entry_type, payload_jsonb, created_at
			 FROM agent_session_entries
			 WHERE session_id = $1
			 ORDER BY seq ASC, entry_id ASC`,
			sid,
		)
	}
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentSessionEntry, 0)
	for rows.Next() {
		var e AgentSessionEntry
		var payload []byte
		var createdAt time.Time
		if err := rows.Scan(&e.SessionID, &e.UserID, &e.EntryID, &e.ParentID, &e.Seq, &e.EntryType, &payload, &createdAt); err != nil {
			return nil, wrapDBError(err)
		}
		e.Payload = append(json.RawMessage(nil), payload...)
		e.CreatedAt = formatRFC3339UTC(createdAt)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDBError(err)
	}
	return out, nil
}

func (r *PostgresAgentSessionEntriesRepo) AppendEntries(ctx context.Context, sessionID, userID string, entries []AgentSessionEntry) error {
	sid, err := normalizeAndValidateSessionID(sessionID)
	if err != nil {
		return err
	}
	uid := strings.TrimSpace(userID)
	if len(entries) == 0 {
		return nil
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := appendSessionEntriesTx(qCtx, tx, sid, uid, entries); err != nil {
		return err
	}
	return wrapDBError(tx.Commit())
}

func appendSessionEntriesTx(qCtx context.Context, tx *sql.Tx, sessionID, userID string, entries []AgentSessionEntry) error {
	sid, err := normalizeAndValidateSessionID(sessionID)
	if err != nil {
		return err
	}
	uid := strings.TrimSpace(userID)
	normalized, err := normalizeSessionEntries(sid, uid, entries)
	if err != nil {
		return err
	}

	head, err := lookupSDKBranch(qCtx, tx, sid, uid, true)
	if err != nil {
		return err
	}
	if err := checkOwnerPG(qCtx, tx, sid, uid); err != nil {
		return err
	}

	if head != nil && head.Branched {
		if err := appendBranchedEntries(qCtx, tx, head, normalized); err != nil {
			return err
		}
		return nil
	}
	inserted := false
	for _, e := range normalized {
		createdAt := parseFlexibleTime(e.CreatedAt)
		res, err := tx.ExecContext(qCtx,
			`INSERT INTO agent_session_entries (session_id, user_id, entry_id, parent_id, seq, entry_type, payload_jsonb, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8)
			 ON CONFLICT (session_id, entry_id) DO NOTHING`,
			e.SessionID, e.UserID, e.EntryID, e.ParentID, e.Seq, e.EntryType, string(e.Payload), createdAt)
		if err != nil {
			return wrapDBError(err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return wrapDBError(err)
		}
		inserted = inserted || n > 0
	}
	if inserted && head != nil {
		if _, err := tx.ExecContext(qCtx, `UPDATE agent_sessions SET branch_revision=branch_revision+1 WHERE id=$1`, head.SessionID); err != nil {
			return wrapDBError(err)
		}
	}
	return nil
}

// FileAgentSessionEntriesRepo 单机非 HA 模式下的 JSONL 本地文件回退实现。
// 使用 session_id 的 SHA-256 摘要作为文件名，跨平台安全且天然防路径穿越。
type FileAgentSessionEntriesRepo struct {
	mu      sync.Mutex
	baseDir string
}

// NewFileAgentSessionEntriesRepo 创建本地 JSONL 文件会话条目仓储。
func NewFileAgentSessionEntriesRepo(baseDir string) *FileAgentSessionEntriesRepo {
	return &FileAgentSessionEntriesRepo{baseDir: filepath.Clean(strings.TrimSpace(baseDir))}
}

func (r *FileAgentSessionEntriesRepo) sessionFilePath(sessionID string) (string, error) {
	if r.baseDir == "" || r.baseDir == "." {
		return "", fmt.Errorf("%w: session entries baseDir is required", ErrValidation)
	}
	sum := sha256.Sum256([]byte(sessionID))
	name := hex.EncodeToString(sum[:16]) + ".jsonl"
	full := filepath.Join(r.baseDir, name)
	rel, err := filepath.Rel(r.baseDir, full)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%w: invalid session entry path", ErrValidation)
	}
	return full, nil
}

func (r *FileAgentSessionEntriesRepo) readAllLocked(path string) ([]AgentSessionEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []AgentSessionEntry{}, nil
		}
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	seen := make(map[string]struct{})
	out := make([]AgentSessionEntry, 0)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var e AgentSessionEntry
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		if e.EntryID == "" {
			continue
		}
		if _, dup := seen[e.EntryID]; dup {
			continue
		}
		seen[e.EntryID] = struct{}{}
		out = append(out, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func checkOwnerEntries(existing []AgentSessionEntry, userID string) error {
	uid := strings.TrimSpace(userID)
	for _, e := range existing {
		owner := strings.TrimSpace(e.UserID)
		if owner != "" && owner != uid {
			return ErrSessionEntryOwnerMismatch
		}
	}
	return nil
}

func (r *FileAgentSessionEntriesRepo) ListEntries(ctx context.Context, sessionID, userID string) ([]AgentSessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sid, err := normalizeAndValidateSessionID(sessionID)
	if err != nil {
		return nil, err
	}
	uid := strings.TrimSpace(userID)

	r.mu.Lock()
	defer r.mu.Unlock()

	path, err := r.sessionFilePath(sid)
	if err != nil {
		return nil, err
	}
	all, err := r.readAllLocked(path)
	if err != nil {
		return nil, err
	}
	if err := checkOwnerEntries(all, uid); err != nil {
		return nil, err
	}
	out := make([]AgentSessionEntry, 0, len(all))
	for _, e := range all {
		if e.SessionID != sid {
			continue
		}
		if uid != "" && strings.TrimSpace(e.UserID) != uid {
			continue
		}
		out = append(out, e)
	}
	sortSessionEntries(out)
	return out, nil
}

func (r *FileAgentSessionEntriesRepo) AppendEntries(ctx context.Context, sessionID, userID string, entries []AgentSessionEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sid, err := normalizeAndValidateSessionID(sessionID)
	if err != nil {
		return err
	}
	uid := strings.TrimSpace(userID)
	if len(entries) == 0 {
		return nil
	}
	normalized, err := normalizeSessionEntries(sid, uid, entries)
	if err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	path, err := r.sessionFilePath(sid)
	if err != nil {
		return err
	}
	existing, err := r.readAllLocked(path)
	if err != nil {
		return err
	}
	if err := checkOwnerEntries(existing, uid); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(existing)+len(normalized))
	for _, e := range existing {
		seen[e.EntryID] = struct{}{}
	}
	var buf bytes.Buffer
	appended := 0
	for _, e := range normalized {
		if _, dup := seen[e.EntryID]; dup {
			continue
		}
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		seen[e.EntryID] = struct{}{}
		buf.Write(raw)
		buf.WriteByte('\n')
		appended++
	}
	if appended == 0 {
		return nil
	}
	if err := os.MkdirAll(r.baseDir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
