package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// AuditPlatformLog 平台写操作与敏感读取审计条目
type AuditPlatformLog struct {
	ID         int64     `json:"id,omitempty"`
	EventID    string    `json:"event_id,omitempty"`
	Ts         time.Time `json:"ts"`
	UserID     string    `json:"user_id,omitempty"`
	Actor      string    `json:"actor"`
	ActorType  string    `json:"actor_type,omitempty"`
	ViaAgent   bool      `json:"via_agent,omitempty"`
	SessionID  string    `json:"session_id,omitempty"`
	TurnID     string    `json:"turn_id,omitempty"`
	ToolUseID  string    `json:"tool_use_id,omitempty"`
	ToolName   string    `json:"tool_name,omitempty"`
	ClientIP   string    `json:"client_ip"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Action     string    `json:"action"`
	Cluster    string    `json:"cluster,omitempty"`
	Kind       string    `json:"kind,omitempty"`
	Namespace  string    `json:"namespace,omitempty"`
	Name       string    `json:"name,omitempty"`
	Status     int       `json:"status"`
	DurationMs int64     `json:"duration_ms"`
}

// AuditPlatformFilter 平台审计日志查询过滤条件
type AuditPlatformFilter struct {
	UserID    string
	Actor     string
	ActorType string
	ViaAgent  *bool
	Source    string
	SessionID string
	TurnID    string
	ToolUseID string
	ToolName  string
	Cluster   string
	Method    string
	Kind      string
	Keyword   string
	Page      int
	PageSize  int
}

// AuditHostLog 主机 SSH 终端命令与 SFTP 文件变更审计条目
type AuditHostLog struct {
	ID           string    `json:"id"`
	Ts           time.Time `json:"ts"`
	UserID       string    `json:"user_id,omitempty"`
	Actor        string    `json:"actor"`
	ActorType    string    `json:"actor_type,omitempty"`
	ViaAgent     bool      `json:"via_agent,omitempty"`
	SessionID    string    `json:"session_id,omitempty"`
	TurnID       string    `json:"turn_id,omitempty"`
	ToolUseID    string    `json:"tool_use_id,omitempty"`
	ClientIP     string    `json:"client_ip,omitempty"`
	HostID       string    `json:"host_id"`
	HostName     string    `json:"host_name"`
	HostIP       string    `json:"host_ip"`
	SSHUser      string    `json:"ssh_user"`
	Action       string    `json:"action"`
	Command      string    `json:"command"`
	RiskLevel    string    `json:"risk_level"`
	RiskTier     string    `json:"risk_tier,omitempty"`
	ApprovalMode string    `json:"approval_mode,omitempty"`
	ExitCode     int       `json:"exit_code,omitempty"`
	DurationMs   int64     `json:"duration_ms,omitempty"`
}

// AuditHostFilter 主机命令审计查询过滤条件
type AuditHostFilter struct {
	UserID    string
	HostID    string
	Actor     string
	ActorType string
	ViaAgent  *bool
	Source    string
	SessionID string
	TurnID    string
	ToolUseID string
	RiskLevel string
	RiskTier  string
	Keyword   string
	Page      int
	PageSize  int
}

// AuditAgentLog AI Agent 工具调用与确认决策审计条目
type AuditAgentLog struct {
	ID               int64     `json:"id,omitempty"`
	EventID          string    `json:"event_id,omitempty"`
	AuditEventID     string    `json:"audit_event_id,omitempty"`
	Ts               time.Time `json:"ts"`
	UserID           string    `json:"user_id,omitempty"`
	Actor            string    `json:"actor,omitempty"`
	ActorType        string    `json:"actor_type,omitempty"`
	ViaAgent         bool      `json:"via_agent,omitempty"`
	SessionID        string    `json:"session_id"`
	SdkSessionID     string    `json:"sdk_session_id,omitempty"`
	TurnID           string    `json:"turn_id,omitempty"`
	ToolUseID        string    `json:"tool_use_id,omitempty"`
	ParentToolUseID  string    `json:"parent_tool_use_id,omitempty"`
	SourceIP         string    `json:"source_ip,omitempty"`
	Cluster          string    `json:"cluster,omitempty"`
	TargetKind       string    `json:"target_kind,omitempty"`
	TargetNamespace  string    `json:"target_namespace,omitempty"`
	TargetName       string    `json:"target_name,omitempty"`
	ToolName         string    `json:"tool_name"`
	ToolInputJSON    string    `json:"tool_input_json,omitempty"`
	DurationMs       int64     `json:"duration_ms,omitempty"`
	DurationRecorded bool      `json:"duration_recorded,omitempty"`
	IsError          *bool     `json:"is_error,omitempty"`
	Decision         string    `json:"decision,omitempty"`
	Reason           string    `json:"reason,omitempty"`
}

// AuditAgentFilter AI 工具审计查询过滤条件
type AuditAgentFilter struct {
	SessionID string
	TurnID    string
	ToolUseID string
	Actor     string
	ActorType string
	ViaAgent  *bool
	Source    string
	Cluster   string
	ToolName  string
	Decision  string // confirm | exec | allow | deny | ...
	Keyword   string
	Page      int
	PageSize  int
}

// NormalizeAuditSource 规范化审计来源过滤值（human / ai / system），其余视为空（不过滤）。
func NormalizeAuditSource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "human":
		return "human"
	case "ai":
		return "ai"
	case "system":
		return "system"
	default:
		return ""
	}
}

// MatchesAuditSource 按与 SQL 与前端一致的互斥来源分桶规则（system / ai / human）判定单条审计记录是否匹配。
func MatchesAuditSource(rawSource, actor, actorType string, viaAgent bool, hostAction string) bool {
	src := NormalizeAuditSource(rawSource)
	if src == "" {
		return true
	}
	act := strings.TrimSpace(actor)
	at := strings.ToLower(strings.TrimSpace(actorType))
	isSystem := at == "system" || at == "service" || strings.HasPrefix(act, "system:") || act == "anonymous"
	if src == "system" {
		return isSystem
	}
	if isSystem {
		return false
	}
	isAI := viaAgent || at == "human_via_ai" || act == "ai-agent" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(hostAction)), "ai_")
	if src == "ai" {
		return isAI
	}
	return !isAI
}

func buildAuditSourceSQLClause(rawSource string, includeHostAction bool) string {
	switch NormalizeAuditSource(rawSource) {
	case "system":
		return `(actor_type IN ('system', 'service') OR actor LIKE 'system:%' OR actor = 'anonymous')`
	case "ai":
		aiPred := `(via_agent = TRUE OR actor_type = 'human_via_ai' OR actor = 'ai-agent')`
		if includeHostAction {
			aiPred = `(via_agent = TRUE OR actor_type = 'human_via_ai' OR actor = 'ai-agent' OR LOWER(action) LIKE 'ai\_%' ESCAPE '\')`
		}
		return aiPred + ` AND actor_type NOT IN ('system', 'service') AND actor NOT LIKE 'system:%' AND actor <> 'anonymous'`
	case "human":
		base := `via_agent = FALSE AND actor_type NOT IN ('human_via_ai', 'system', 'service') AND actor NOT LIKE 'system:%' AND actor <> 'anonymous' AND actor <> 'ai-agent'`
		if includeHostAction {
			return base + ` AND LOWER(action) NOT LIKE 'ai\_%' ESCAPE '\'`
		}
		return base
	default:
		return ""
	}
}

// AuditRepository 三类平台安全审计日志持久化与多维分页查询契约
type AuditRepository interface {
	AppendPlatformLog(ctx context.Context, entry AuditPlatformLog) error
	AppendPlatformLogsBatch(ctx context.Context, entries []AuditPlatformLog) (int, error)
	ListPlatformLogs(ctx context.Context, filter AuditPlatformFilter) ([]AuditPlatformLog, int, error)
	PrunePlatformLogsBefore(ctx context.Context, before time.Time) (int64, error)

	AppendHostLog(ctx context.Context, entry AuditHostLog) error
	AppendHostLogsBatch(ctx context.Context, entries []AuditHostLog) (int, error)
	ListHostLogs(ctx context.Context, filter AuditHostFilter) ([]AuditHostLog, int, error)
	CountHostLogsSummary(ctx context.Context, since time.Time) (total int, highRisk int, err error)
	PruneHostLogsBefore(ctx context.Context, before time.Time) (int64, error)

	AppendAgentLog(ctx context.Context, entry AuditAgentLog) error
	AppendAgentLogsBatch(ctx context.Context, entries []AuditAgentLog) (int, error)
	ListAgentLogs(ctx context.Context, filter AuditAgentFilter) ([]AuditAgentLog, int, error)
	PruneAgentLogsBefore(ctx context.Context, before time.Time) (int64, error)
}

// PostgresAuditRepo 基于 PostgreSQL 的 AuditRepository 实现
type PostgresAuditRepo struct {
	pg *PostgresStore
}

// NewPostgresAuditRepo 创建 PostgreSQL 审计日志仓库实例
func NewPostgresAuditRepo(pg *PostgresStore) *PostgresAuditRepo {
	return &PostgresAuditRepo{pg: pg}
}

func nullableAuditEventID(v string) any {
	s := strings.TrimSpace(v)
	if s == "" {
		return nil
	}
	return s
}

func (r *PostgresAuditRepo) AppendPlatformLog(ctx context.Context, entry AuditPlatformLog) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	ts := entry.Ts
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO audit_platform_logs (ts, user_id, actor, actor_type, via_agent, session_id, turn_id, tool_use_id, tool_name, client_ip, method, path, action, cluster, kind, namespace, name, status, duration_ms, event_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
		 ON CONFLICT (event_id) DO NOTHING`,
		ts.UTC(), strings.TrimSpace(entry.UserID), strings.TrimSpace(entry.Actor),
		strings.TrimSpace(entry.ActorType), entry.ViaAgent, strings.TrimSpace(entry.SessionID),
		strings.TrimSpace(entry.TurnID), strings.TrimSpace(entry.ToolUseID), strings.TrimSpace(entry.ToolName),
		strings.TrimSpace(entry.ClientIP),
		strings.ToUpper(strings.TrimSpace(entry.Method)), entry.Path, entry.Action,
		strings.TrimSpace(entry.Cluster), strings.ToLower(strings.TrimSpace(entry.Kind)), strings.TrimSpace(entry.Namespace), strings.TrimSpace(entry.Name),
		entry.Status, entry.DurationMs, nullableAuditEventID(entry.EventID),
	)
	return wrapDBError(err)
}

func (r *PostgresAuditRepo) AppendPlatformLogsBatch(ctx context.Context, entries []AuditPlatformLog) (int, error) {
	if len(entries) == 0 {
		return 0, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.batchInsertPlatformLogsWithExec(qCtx, r.pg.DB(), entries)
}

func (r *PostgresAuditRepo) PrunePlatformLogsBefore(ctx context.Context, before time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM audit_platform_logs WHERE ts < $1`, before.UTC())
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

func (r *PostgresAuditRepo) ListPlatformLogs(ctx context.Context, filter AuditPlatformFilter) ([]AuditPlatformLog, int, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	where, args := buildPlatformAuditWhere(filter)
	var total int
	if err := r.pg.DB().QueryRowContext(qCtx, `SELECT COUNT(1) FROM audit_platform_logs`+where, args...).Scan(&total); err != nil {
		return []AuditPlatformLog{}, 0, wrapDBError(err)
	}

	page, size := normalizeAuditPage(filter.Page, filter.PageSize)
	offset := (page - 1) * size
	query := `SELECT id, ts, user_id, actor, actor_type, via_agent, session_id, turn_id, tool_use_id, tool_name, client_ip, method, path, action, cluster, kind, namespace, name, status, duration_ms
	          FROM audit_platform_logs` + where + fmt.Sprintf(` ORDER BY ts DESC, id DESC LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	queryArgs := append(append([]any{}, args...), size, offset)

	rows, err := r.pg.DB().QueryContext(qCtx, query, queryArgs...)
	if err != nil {
		return []AuditPlatformLog{}, 0, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AuditPlatformLog, 0)
	for rows.Next() {
		var e AuditPlatformLog
		if err := rows.Scan(&e.ID, &e.Ts, &e.UserID, &e.Actor, &e.ActorType, &e.ViaAgent, &e.SessionID, &e.TurnID, &e.ToolUseID, &e.ToolName, &e.ClientIP, &e.Method, &e.Path, &e.Action, &e.Cluster, &e.Kind, &e.Namespace, &e.Name, &e.Status, &e.DurationMs); err != nil {
			return []AuditPlatformLog{}, 0, wrapDBError(err)
		}
		out = append(out, e)
	}
	return out, total, wrapDBError(rows.Err())
}

func buildPlatformAuditWhere(f AuditPlatformFilter) (string, []any) {
	clauses := make([]string, 0, 12)
	args := make([]any, 0, 18)
	if v := strings.TrimSpace(f.UserID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`user_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.Actor); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`LOWER(actor) = LOWER($%d)`, len(args)))
	}
	if v := strings.TrimSpace(f.ActorType); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`actor_type = $%d`, len(args)))
	}
	if f.ViaAgent != nil {
		args = append(args, *f.ViaAgent)
		clauses = append(clauses, fmt.Sprintf(`via_agent = $%d`, len(args)))
	}
	if srcClause := buildAuditSourceSQLClause(f.Source, false); srcClause != "" {
		clauses = append(clauses, srcClause)
	}
	if v := strings.TrimSpace(f.SessionID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`session_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.TurnID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`turn_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.ToolUseID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`tool_use_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.ToolName); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`tool_name = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.Cluster); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`cluster = $%d`, len(args)))
	}
	if v := strings.ToUpper(strings.TrimSpace(f.Method)); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`method = $%d`, len(args)))
	}
	if v := strings.ToLower(strings.TrimSpace(f.Kind)); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`kind = $%d`, len(args)))
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		b := len(args) + 1
		clauses = append(clauses, fmt.Sprintf(`(path ILIKE $%d OR action ILIKE $%d OR name ILIKE $%d OR namespace ILIKE $%d OR client_ip ILIKE $%d OR actor ILIKE $%d OR kind ILIKE $%d OR session_id ILIKE $%d OR tool_name ILIKE $%d)`, b, b+1, b+2, b+3, b+4, b+5, b+6, b+7, b+8))
		args = append(args, like, like, like, like, like, like, like, like, like)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (r *PostgresAuditRepo) AppendHostLog(ctx context.Context, entry AuditHostLog) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if strings.TrimSpace(entry.ID) == "" {
		entry.ID = "ha-" + uuid.NewString()[:8]
	}
	ts := entry.Ts
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	actor := strings.TrimSpace(entry.Actor)
	if strings.TrimSpace(entry.RiskLevel) == "" {
		entry.RiskLevel = "normal"
	}
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO audit_host_logs (id, ts, user_id, actor, actor_type, via_agent, session_id, turn_id, tool_use_id, client_ip, host_id, host_name, host_ip, ssh_user, action, command, risk_level, risk_tier, approval_mode, exit_code, duration_ms)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
		 ON CONFLICT (id) DO NOTHING`,
		entry.ID, ts.UTC(), strings.TrimSpace(entry.UserID), actor,
		strings.TrimSpace(entry.ActorType), entry.ViaAgent, strings.TrimSpace(entry.SessionID),
		strings.TrimSpace(entry.TurnID), strings.TrimSpace(entry.ToolUseID),
		strings.TrimSpace(entry.ClientIP), entry.HostID, entry.HostName, entry.HostIP, strings.TrimSpace(entry.SSHUser),
		entry.Action, entry.Command, entry.RiskLevel,
		strings.TrimSpace(entry.RiskTier), strings.TrimSpace(entry.ApprovalMode),
		entry.ExitCode, entry.DurationMs,
	)
	return wrapDBError(err)
}

func (r *PostgresAuditRepo) AppendHostLogsBatch(ctx context.Context, entries []AuditHostLog) (int, error) {
	if len(entries) == 0 {
		return 0, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.batchInsertHostLogsWithExec(qCtx, r.pg.DB(), entries)
}

func (r *PostgresAuditRepo) CountHostLogsSummary(ctx context.Context, since time.Time) (int, int, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var (
		query string
		args  []any
	)
	if since.IsZero() {
		query = `SELECT COUNT(1), COALESCE(SUM(CASE WHEN risk_level IN ('high_risk_blocked', 'high_risk_confirmed', 'warning') THEN 1 ELSE 0 END), 0) FROM audit_host_logs`
	} else {
		query = `SELECT COUNT(1), COALESCE(SUM(CASE WHEN risk_level IN ('high_risk_blocked', 'high_risk_confirmed', 'warning') THEN 1 ELSE 0 END), 0) FROM audit_host_logs WHERE ts >= $1`
		args = []any{since.UTC()}
	}
	var total, highRisk int
	if err := r.pg.DB().QueryRowContext(qCtx, query, args...).Scan(&total, &highRisk); err != nil {
		return 0, 0, wrapDBError(err)
	}
	return total, highRisk, nil
}

func (r *PostgresAuditRepo) PruneHostLogsBefore(ctx context.Context, before time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM audit_host_logs WHERE ts < $1`, before.UTC())
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

func (r *PostgresAuditRepo) ListHostLogs(ctx context.Context, filter AuditHostFilter) ([]AuditHostLog, int, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	where, args := buildHostAuditWhere(filter)
	var total int
	if err := r.pg.DB().QueryRowContext(qCtx, `SELECT COUNT(1) FROM audit_host_logs`+where, args...).Scan(&total); err != nil {
		return []AuditHostLog{}, 0, wrapDBError(err)
	}

	page, size := normalizeAuditPage(filter.Page, filter.PageSize)
	offset := (page - 1) * size
	query := `SELECT id, ts, user_id, actor, actor_type, via_agent, session_id, turn_id, tool_use_id, client_ip, host_id, host_name, host_ip, ssh_user, action, command, risk_level, risk_tier, approval_mode, exit_code, duration_ms
	          FROM audit_host_logs` + where + fmt.Sprintf(` ORDER BY ts DESC, id DESC LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	queryArgs := append(append([]any{}, args...), size, offset)

	rows, err := r.pg.DB().QueryContext(qCtx, query, queryArgs...)
	if err != nil {
		return []AuditHostLog{}, 0, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AuditHostLog, 0)
	for rows.Next() {
		var e AuditHostLog
		if err := rows.Scan(&e.ID, &e.Ts, &e.UserID, &e.Actor, &e.ActorType, &e.ViaAgent, &e.SessionID, &e.TurnID, &e.ToolUseID, &e.ClientIP, &e.HostID, &e.HostName, &e.HostIP, &e.SSHUser, &e.Action, &e.Command, &e.RiskLevel, &e.RiskTier, &e.ApprovalMode, &e.ExitCode, &e.DurationMs); err != nil {
			return []AuditHostLog{}, 0, wrapDBError(err)
		}
		out = append(out, e)
	}
	return out, total, wrapDBError(rows.Err())
}

func buildHostAuditWhere(f AuditHostFilter) (string, []any) {
	clauses := make([]string, 0, 11)
	args := make([]any, 0, 18)
	if v := strings.TrimSpace(f.UserID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`user_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.HostID); v != "" {
		b := len(args) + 1
		clauses = append(clauses, fmt.Sprintf(`(host_id = $%d OR host_ip = $%d OR LOWER(host_name) = LOWER($%d))`, b, b+1, b+2))
		args = append(args, v, v, v)
	}
	if v := strings.TrimSpace(f.Actor); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`LOWER(actor) = LOWER($%d)`, len(args)))
	}
	if v := strings.TrimSpace(f.ActorType); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`actor_type = $%d`, len(args)))
	}
	if f.ViaAgent != nil {
		args = append(args, *f.ViaAgent)
		clauses = append(clauses, fmt.Sprintf(`via_agent = $%d`, len(args)))
	}
	if srcClause := buildAuditSourceSQLClause(f.Source, true); srcClause != "" {
		clauses = append(clauses, srcClause)
	}
	if v := strings.TrimSpace(f.SessionID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`session_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.TurnID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`turn_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.ToolUseID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`tool_use_id = $%d`, len(args)))
	}
	if v := strings.ToLower(strings.TrimSpace(f.RiskLevel)); v != "" {
		if v == "high_risk" {
			clauses = append(clauses, `risk_level IN ('high_risk_blocked', 'high_risk_confirmed', 'warning')`)
		} else {
			args = append(args, v)
			clauses = append(clauses, fmt.Sprintf(`LOWER(risk_level) = $%d`, len(args)))
		}
	}
	if v := strings.TrimSpace(f.RiskTier); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`risk_tier = $%d`, len(args)))
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		b := len(args) + 1
		clauses = append(clauses, fmt.Sprintf(`(command ILIKE $%d OR host_name ILIKE $%d OR host_ip ILIKE $%d OR ssh_user ILIKE $%d OR action ILIKE $%d OR client_ip ILIKE $%d OR session_id ILIKE $%d)`, b, b+1, b+2, b+3, b+4, b+5, b+6))
		args = append(args, like, like, like, like, like, like, like)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func resolveAgentLogViaAgent(entry AuditAgentLog) bool {
	if entry.ViaAgent {
		return true
	}
	return !strings.EqualFold(strings.TrimSpace(entry.ActorType), "human")
}

func (r *PostgresAuditRepo) AppendAgentLog(ctx context.Context, entry AuditAgentLog) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	ts := entry.Ts
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	var isErr any
	if entry.IsError != nil {
		isErr = *entry.IsError
	}
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO audit_agent_logs (ts, user_id, actor, actor_type, via_agent, session_id, sdk_session_id, turn_id, tool_use_id, source_ip, cluster, target_kind, target_namespace, target_name, tool_name, tool_input_json, duration_ms, duration_recorded, is_error, parent_tool_use_id, decision, reason, event_id, audit_event_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)
		 ON CONFLICT DO NOTHING`,
		ts.UTC(), strings.TrimSpace(entry.UserID), strings.TrimSpace(entry.Actor),
		strings.TrimSpace(entry.ActorType), resolveAgentLogViaAgent(entry),
		strings.TrimSpace(entry.SessionID), strings.TrimSpace(entry.SdkSessionID),
		strings.TrimSpace(entry.TurnID), strings.TrimSpace(entry.ToolUseID),
		strings.TrimSpace(entry.SourceIP), strings.TrimSpace(entry.Cluster),
		strings.TrimSpace(entry.TargetKind), strings.TrimSpace(entry.TargetNamespace), strings.TrimSpace(entry.TargetName),
		strings.TrimSpace(entry.ToolName), entry.ToolInputJSON,
		entry.DurationMs, entry.DurationRecorded, isErr, strings.TrimSpace(entry.ParentToolUseID),
		strings.TrimSpace(entry.Decision), entry.Reason, nullableAuditEventID(entry.EventID), strings.TrimSpace(entry.AuditEventID),
	)
	return wrapDBError(err)
}

func (r *PostgresAuditRepo) AppendAgentLogsBatch(ctx context.Context, entries []AuditAgentLog) (int, error) {
	if len(entries) == 0 {
		return 0, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.batchInsertAgentLogsWithExec(qCtx, r.pg.DB(), entries)
}

func (r *PostgresAuditRepo) PruneAgentLogsBefore(ctx context.Context, before time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM audit_agent_logs WHERE ts < $1`, before.UTC())
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

func (r *PostgresAuditRepo) ListAgentLogs(ctx context.Context, filter AuditAgentFilter) ([]AuditAgentLog, int, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	where, args := buildAgentAuditWhere(filter)
	var total int
	if err := r.pg.DB().QueryRowContext(qCtx, `SELECT COUNT(1) FROM audit_agent_logs`+where, args...).Scan(&total); err != nil {
		return []AuditAgentLog{}, 0, wrapDBError(err)
	}

	page, size := normalizeAuditPage(filter.Page, filter.PageSize)
	offset := (page - 1) * size
	query := `SELECT id, ts, user_id, actor, actor_type, via_agent, session_id, sdk_session_id, turn_id, tool_use_id, source_ip, cluster, target_kind, target_namespace, target_name, tool_name, tool_input_json, duration_ms, duration_recorded, is_error, parent_tool_use_id, decision, reason, audit_event_id
	          FROM audit_agent_logs` + where + fmt.Sprintf(` ORDER BY ts DESC, id DESC LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	queryArgs := append(append([]any{}, args...), size, offset)

	rows, err := r.pg.DB().QueryContext(qCtx, query, queryArgs...)
	if err != nil {
		return []AuditAgentLog{}, 0, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AuditAgentLog, 0)
	for rows.Next() {
		var e AuditAgentLog
		var isErr sql.NullBool
		if err := rows.Scan(&e.ID, &e.Ts, &e.UserID, &e.Actor, &e.ActorType, &e.ViaAgent, &e.SessionID, &e.SdkSessionID, &e.TurnID, &e.ToolUseID, &e.SourceIP, &e.Cluster, &e.TargetKind, &e.TargetNamespace, &e.TargetName, &e.ToolName, &e.ToolInputJSON, &e.DurationMs, &e.DurationRecorded, &isErr, &e.ParentToolUseID, &e.Decision, &e.Reason, &e.AuditEventID); err != nil {
			return []AuditAgentLog{}, 0, wrapDBError(err)
		}
		if isErr.Valid {
			v := isErr.Bool
			e.IsError = &v
		}
		out = append(out, e)
	}
	return out, total, wrapDBError(rows.Err())
}

func buildAgentAuditWhere(f AuditAgentFilter) (string, []any) {
	clauses := make([]string, 0, 10)
	args := make([]any, 0, 14)
	if v := strings.TrimSpace(f.SessionID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`session_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.TurnID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`turn_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.ToolUseID); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`tool_use_id = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.Actor); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`LOWER(actor) = LOWER($%d)`, len(args)))
	}
	if v := strings.TrimSpace(f.ActorType); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`actor_type = $%d`, len(args)))
	}
	if f.ViaAgent != nil {
		args = append(args, *f.ViaAgent)
		clauses = append(clauses, fmt.Sprintf(`via_agent = $%d`, len(args)))
	}
	if srcClause := buildAuditSourceSQLClause(f.Source, false); srcClause != "" {
		clauses = append(clauses, srcClause)
	}
	if v := strings.TrimSpace(f.Cluster); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`cluster = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.ToolName); v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf(`tool_name = $%d`, len(args)))
	}
	if v := strings.TrimSpace(f.Decision); v != "" {
		switch v {
		case "confirm":
			clauses = append(clauses, `decision <> ''`)
		case "exec":
			clauses = append(clauses, `decision = ''`)
		default:
			args = append(args, v)
			clauses = append(clauses, fmt.Sprintf(`decision = $%d`, len(args)))
		}
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		b := len(args) + 1
		clauses = append(clauses, fmt.Sprintf(`(tool_name ILIKE $%d OR session_id ILIKE $%d OR actor ILIKE $%d OR reason ILIKE $%d OR turn_id ILIKE $%d OR target_name ILIKE $%d)`, b, b+1, b+2, b+3, b+4, b+5))
		args = append(args, like, like, like, like, like, like)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

const auditImportBatchSize = 200

func batchInsertAuditRows[T any](ctx context.Context, exec sqlExecutor, prefix, suffix string, items []T, appendArgs func([]any, T) []any, colCount int) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	total := 0
	for start := 0; start < len(items); start += auditImportBatchSize {
		end := start + auditImportBatchSize
		if end > len(items) {
			end = len(items)
		}
		chunk := items[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)*colCount)
		paramIdx := 1
		for i, item := range chunk {
			cols := make([]string, colCount)
			for c := 0; c < colCount; c++ {
				cols[c] = fmt.Sprintf("$%d", paramIdx)
				paramIdx++
			}
			placeholders[i] = "(" + strings.Join(cols, ",") + ")"
			args = appendArgs(args, item)
		}
		stmt := prefix + " VALUES " + strings.Join(placeholders, ",")
		if suffix != "" {
			stmt += " " + suffix
		}
		res, err := exec.ExecContext(ctx, stmt, args...)
		if err != nil {
			return total, wrapDBError(err)
		}
		if n, rerr := res.RowsAffected(); rerr == nil {
			total += int(n)
		} else {
			total += len(chunk)
		}
	}
	return total, nil
}

func (r *PostgresAuditRepo) batchInsertPlatformLogsWithExec(ctx context.Context, exec sqlExecutor, entries []AuditPlatformLog) (int, error) {
	const prefix = `INSERT INTO audit_platform_logs (ts, user_id, actor, actor_type, via_agent, session_id, turn_id, tool_use_id, tool_name, client_ip, method, path, action, cluster, kind, namespace, name, status, duration_ms, event_id)`
	return batchInsertAuditRows(ctx, exec, prefix, `ON CONFLICT (event_id) DO NOTHING`, entries, func(args []any, entry AuditPlatformLog) []any {
		ts := entry.Ts
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		return append(args,
			ts.UTC(), strings.TrimSpace(entry.UserID), strings.TrimSpace(entry.Actor),
			strings.TrimSpace(entry.ActorType), entry.ViaAgent, strings.TrimSpace(entry.SessionID),
			strings.TrimSpace(entry.TurnID), strings.TrimSpace(entry.ToolUseID), strings.TrimSpace(entry.ToolName),
			strings.TrimSpace(entry.ClientIP),
			strings.ToUpper(strings.TrimSpace(entry.Method)), entry.Path, entry.Action,
			strings.TrimSpace(entry.Cluster), strings.ToLower(strings.TrimSpace(entry.Kind)), strings.TrimSpace(entry.Namespace), strings.TrimSpace(entry.Name),
			entry.Status, entry.DurationMs, nullableAuditEventID(entry.EventID),
		)
	}, 20)
}

func (r *PostgresAuditRepo) batchInsertHostLogsWithExec(ctx context.Context, exec sqlExecutor, entries []AuditHostLog) (int, error) {
	const prefix = `INSERT INTO audit_host_logs (id, ts, user_id, actor, actor_type, via_agent, session_id, turn_id, tool_use_id, client_ip, host_id, host_name, host_ip, ssh_user, action, command, risk_level, risk_tier, approval_mode, exit_code, duration_ms)`
	return batchInsertAuditRows(ctx, exec, prefix, `ON CONFLICT (id) DO NOTHING`, entries, func(args []any, entry AuditHostLog) []any {
		if strings.TrimSpace(entry.ID) == "" {
			entry.ID = "ha-" + uuid.NewString()[:8]
		}
		ts := entry.Ts
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		actor := strings.TrimSpace(entry.Actor)
		if strings.TrimSpace(entry.RiskLevel) == "" {
			entry.RiskLevel = "normal"
		}
		return append(args,
			entry.ID, ts.UTC(), strings.TrimSpace(entry.UserID), actor,
			strings.TrimSpace(entry.ActorType), entry.ViaAgent, strings.TrimSpace(entry.SessionID),
			strings.TrimSpace(entry.TurnID), strings.TrimSpace(entry.ToolUseID),
			strings.TrimSpace(entry.ClientIP), entry.HostID, entry.HostName, entry.HostIP, strings.TrimSpace(entry.SSHUser),
			entry.Action, entry.Command, entry.RiskLevel,
			strings.TrimSpace(entry.RiskTier), strings.TrimSpace(entry.ApprovalMode),
			entry.ExitCode, entry.DurationMs,
		)
	}, 21)
}

func (r *PostgresAuditRepo) batchInsertAgentLogsWithExec(ctx context.Context, exec sqlExecutor, entries []AuditAgentLog) (int, error) {
	const prefix = `INSERT INTO audit_agent_logs (ts, user_id, actor, actor_type, via_agent, session_id, sdk_session_id, turn_id, tool_use_id, source_ip, cluster, target_kind, target_namespace, target_name, tool_name, tool_input_json, duration_ms, duration_recorded, is_error, parent_tool_use_id, decision, reason, event_id, audit_event_id)`
	return batchInsertAuditRows(ctx, exec, prefix, `ON CONFLICT DO NOTHING`, entries, func(args []any, entry AuditAgentLog) []any {
		ts := entry.Ts
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		var isErr any
		if entry.IsError != nil {
			isErr = *entry.IsError
		}
		return append(args,
			ts.UTC(), strings.TrimSpace(entry.UserID), strings.TrimSpace(entry.Actor),
			strings.TrimSpace(entry.ActorType), resolveAgentLogViaAgent(entry),
			strings.TrimSpace(entry.SessionID), strings.TrimSpace(entry.SdkSessionID),
			strings.TrimSpace(entry.TurnID), strings.TrimSpace(entry.ToolUseID),
			strings.TrimSpace(entry.SourceIP), strings.TrimSpace(entry.Cluster),
			strings.TrimSpace(entry.TargetKind), strings.TrimSpace(entry.TargetNamespace), strings.TrimSpace(entry.TargetName),
			strings.TrimSpace(entry.ToolName), entry.ToolInputJSON,
			entry.DurationMs, entry.DurationRecorded, isErr, strings.TrimSpace(entry.ParentToolUseID),
			strings.TrimSpace(entry.Decision), entry.Reason, nullableAuditEventID(entry.EventID), strings.TrimSpace(entry.AuditEventID),
		)
	}, 24)
}

func normalizeAuditPage(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 50
	}
	return page, pageSize
}
