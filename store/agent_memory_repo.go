package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	PersonalMemoryKindInstruction = "instruction"
	PersonalMemoryKindNote        = "note"
	MemoryOperationCreate         = "create"
	MemoryOperationUpdate         = "update"

	ExperienceStatusDraft       = "draft"
	ExperienceStatusPublished   = "published"
	ExperienceStatusDeprecated  = "deprecated"
	ExperienceStatusQuarantined = "quarantined"
)

// AgentPersonalMemoryRecord 第 3 层个人记忆（严格按 user_id 隔离）
type AgentPersonalMemoryRecord struct {
	ID               string                  `json:"id"`
	UserID           string                  `json:"user_id"`
	Kind             string                  `json:"kind"` // instruction | note
	Title            string                  `json:"title"`
	Content          string                  `json:"content"`
	Tags             []string                `json:"tags"`
	LastReferencedAt string                  `json:"last_referenced_at,omitempty"`
	ExpiresAt        string                  `json:"expires_at,omitempty"`
	Confidence       float64                 `json:"confidence,omitempty"`
	SourceKind       string                  `json:"source_kind,omitempty"`
	CreatedAt        string                  `json:"created_at"`
	UpdatedAt        string                  `json:"updated_at"`
	Revision         int64                   `json:"revision,omitempty"`
	Operation        string                  `json:"-"` // 只返回本次写入的实际操作，不能从请求或文件恢复。
	Status           string                  `json:"status,omitempty"`
	EntityKey        string                  `json:"entity_key,omitempty"`
	ClusterScope     string                  `json:"cluster_scope,omitempty"`
	NamespaceScope   string                  `json:"namespace_scope,omitempty"`
	UserEdited       bool                    `json:"user_edited"`
	LastVerifiedAt   string                  `json:"last_verified_at,omitempty"`
	ValidTo          string                  `json:"valid_to,omitempty"`
	SourceSessionID  string                  `json:"source_session_id,omitempty"`
	SourceTurnID     string                  `json:"source_turn_id,omitempty"`
	ConflictNote     *PersonalMemoryConflict `json:"conflict_note,omitempty"`
}

// AgentTroubleshootingExperienceRecord 第 2 层全局排障经验（经脱敏与发布流转）
type AgentTroubleshootingExperienceRecord struct {
	ID                string   `json:"id"`
	Title             string   `json:"title"`
	Category          string   `json:"category"`
	Symptoms          string   `json:"symptoms"`
	RootCause         string   `json:"root_cause"`
	Resolution        string   `json:"resolution"`
	ClusterScope      string   `json:"cluster_scope"`
	Tags              []string `json:"tags"`
	Status            string   `json:"status"` // draft | published | deprecated | quarantined
	AuthorUserID      string   `json:"author_user_id"`
	AuthorName        string   `json:"author_name"`
	SourceSessionID   string   `json:"source_session_id"`
	HitCount          int      `json:"hit_count"`
	VerifiedAt        string   `json:"verified_at,omitempty"`
	QuarantinedAt     string   `json:"quarantined_at,omitempty"`
	QuarantineReason  string   `json:"quarantine_reason,omitempty"`
	LastReferencedAt  string   `json:"last_referenced_at,omitempty"`
	ExpiresAt         string   `json:"expires_at,omitempty"`
	Confidence        float64  `json:"confidence,omitempty"`
	SourceKind        string   `json:"source_kind,omitempty"`
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
	Revision          int64    `json:"revision"`
	NamespaceScope    string   `json:"namespace_scope"`
	Applicability     string   `json:"applicability"`
	VerificationSteps string   `json:"verification_steps"`
	IrrelevantCount   int      `json:"irrelevant_count"`
}

// ExperienceListFilter 团队排障经验 SQL 下推过滤条件
type ExperienceListFilter struct {
	Status            string
	Category          string
	Keyword           string
	ClusterScope      string
	NamespaceScope    string
	Diagnostic        bool
	Visibility        *ExperienceVisibility
	EnforceVisibility bool
	ViewerUserID      string
	Limit             int
}

// AgentMemoryRepository 三层记忆之个人记忆与全局排障经验持久化契约
type AgentMemoryRepository interface {
	ListPersonalMemories(ctx context.Context, userID, kind string) ([]AgentPersonalMemoryRecord, error)
	GetPersonalMemory(ctx context.Context, userID, id string) (*AgentPersonalMemoryRecord, error)
	UpsertPersonalMemory(ctx context.Context, rec *AgentPersonalMemoryRecord) error
	DeletePersonalMemory(ctx context.Context, userID, id string) error

	ListExperiences(ctx context.Context, status, category, keyword string, limit int) ([]AgentTroubleshootingExperienceRecord, error)
	ListExperiencesFiltered(ctx context.Context, filter ExperienceListFilter) ([]AgentTroubleshootingExperienceRecord, error)
	GetExperience(ctx context.Context, id string) (*AgentTroubleshootingExperienceRecord, error)
	CreateExperience(ctx context.Context, rec *AgentTroubleshootingExperienceRecord) error
	UpdateExperience(ctx context.Context, rec AgentTroubleshootingExperienceRecord) (*AgentTroubleshootingExperienceRecord, error)
	UpdateExperienceStatus(ctx context.Context, expected AgentTroubleshootingExperienceRecord, status string) (*AgentTroubleshootingExperienceRecord, error)
	QuarantineExperience(ctx context.Context, id string, expectedRevision int64, reason string) (*AgentTroubleshootingExperienceRecord, error)
	IncrementExperienceHit(ctx context.Context, id string) error
	DeleteExperience(ctx context.Context, expected AgentTroubleshootingExperienceRecord) error
}

// PostgresAgentMemoryRepo 基于 PostgreSQL 的 AgentMemoryRepository 实现
type PostgresAgentMemoryRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentMemoryRepo 创建 PostgreSQL 记忆与经验仓库实例
func NewPostgresAgentMemoryRepo(pg *PostgresStore) *PostgresAgentMemoryRepo {
	return &PostgresAgentMemoryRepo{pg: pg}
}

func decodeStringSliceJSON(raw string) []string {
	out := make([]string, 0)
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		return make([]string, 0)
	}
	return out
}

func encodeStringSliceJSON(items []string) string {
	if items == nil {
		items = []string{}
	}
	raw, _ := json.Marshal(items)
	return string(raw)
}

func parseOptionalRFC3339(raw string) sql.NullTime {
	s := strings.TrimSpace(raw)
	if s == "" {
		return sql.NullTime{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, s); err == nil {
			return sql.NullTime{Time: ts.UTC(), Valid: true}
		}
	}
	return sql.NullTime{}
}

func scanPersonalMemory(scanner interface{ Scan(dest ...any) error }) (*AgentPersonalMemoryRecord, error) {
	var rec AgentPersonalMemoryRecord
	var tagsRaw string
	var lastRef, expiresAt sql.NullTime
	var createdAt, updatedAt time.Time
	if err := scanner.Scan(
		&rec.ID, &rec.UserID, &rec.Kind, &rec.Title, &rec.Content, &tagsRaw,
		&lastRef, &expiresAt, &rec.Confidence, &rec.SourceKind,
		&createdAt, &updatedAt, &rec.Revision,
	); err != nil {
		return nil, wrapDBError(err)
	}
	rec.Tags = decodeStringSliceJSON(tagsRaw)
	if lastRef.Valid {
		rec.LastReferencedAt = formatRFC3339UTC(lastRef.Time)
	}
	if expiresAt.Valid {
		rec.ExpiresAt = formatRFC3339UTC(expiresAt.Time)
	}
	rec.CreatedAt = formatRFC3339UTC(createdAt)
	rec.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &rec, nil
}

const personalMemorySelectColumns = `SELECT id, user_id, kind, title, content, tags_json, last_referenced_at, expires_at, confidence, source_kind, created_at, updated_at, revision FROM agent_personal_memories`

func (r *PostgresAgentMemoryRepo) ListPersonalMemories(ctx context.Context, userID, kind string) ([]AgentPersonalMemoryRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return []AgentPersonalMemoryRecord{}, fmt.Errorf("%w: user_id is required", ErrValidation)
	}
	clauses := []string{"user_id = $1"}
	args := []any{uid}
	if k := strings.TrimSpace(kind); k != "" {
		args = append(args, k)
		clauses = append(clauses, fmt.Sprintf("kind = $%d", len(args)))
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		personalMemorySelectColumns+` WHERE `+strings.Join(clauses, " AND ")+` ORDER BY updated_at DESC, id ASC`,
		args...,
	)
	if err != nil {
		return []AgentPersonalMemoryRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentPersonalMemoryRecord, 0)
	for rows.Next() {
		rec, serr := scanPersonalMemory(rows)
		if serr != nil {
			return []AgentPersonalMemoryRecord{}, serr
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentMemoryRepo) GetPersonalMemory(ctx context.Context, userID, id string) (*AgentPersonalMemoryRecord, error) {
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(id)
	if uid == "" || mid == "" {
		return nil, fmt.Errorf("%w: user_id and id are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanPersonalMemory(r.pg.DB().QueryRowContext(qCtx,
		personalMemorySelectColumns+` WHERE id = $1 AND user_id = $2`,
		mid, uid,
	))
}

func (r *PostgresAgentMemoryRepo) UpsertPersonalMemory(ctx context.Context, rec *AgentPersonalMemoryRecord) error {
	if rec == nil || strings.TrimSpace(rec.UserID) == "" {
		return fmt.Errorf("%w: personal memory user_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return wrapDBError(err)
	}
	defer tx.Rollback()
	if err := lockPersonalMemoryHash(qCtx, tx, strings.TrimSpace(rec.UserID), ComputeMemoryContentHash(rec.Title, rec.Content)); err != nil {
		return err
	}
	if err := upsertPersonalMemory(qCtx, tx, rec, false); err != nil {
		return err
	}
	return wrapDBError(tx.Commit())
}

// upsertPersonalMemory 在调用者已持有内容哈希锁的事务中写入。指定自动更新目标时禁止插入。
func upsertPersonalMemory(ctx context.Context, db sqlExecutor, rec *AgentPersonalMemoryRecord, updateOnly bool) error {
	if rec == nil || strings.TrimSpace(rec.UserID) == "" {
		return fmt.Errorf("%w: personal memory user_id is required", ErrValidation)
	}
	rec.UserID = strings.TrimSpace(rec.UserID)
	if strings.TrimSpace(rec.ID) == "" {
		if updateOnly {
			return ErrNotFound
		}
		rec.ID = "pm-" + uuid.NewString()[:8]
	} else {
		rec.ID = strings.TrimSpace(rec.ID)
	}
	rec.Kind = strings.TrimSpace(rec.Kind)
	if rec.Kind == "" {
		rec.Kind = PersonalMemoryKindNote
	}
	if rec.Kind != PersonalMemoryKindInstruction && rec.Kind != PersonalMemoryKindNote {
		return fmt.Errorf("%w: invalid personal memory kind %q", ErrValidation, rec.Kind)
	}
	rec.Tags = nonNilStrings(rec.Tags)
	if rec.Confidence <= 0 {
		rec.Confidence = 1.0
	}
	rec.SourceKind = strings.TrimSpace(rec.SourceKind)
	if rec.SourceKind == "" {
		rec.SourceKind = MemorySourceKindManual
	}
	lastRefParam := parseOptionalRFC3339(rec.LastReferencedAt)
	expiresParam := parseOptionalRFC3339(rec.ExpiresAt)
	createdAt := parseFlexibleTime(rec.CreatedAt)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(rec.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(rec.UpdatedAt)
	}

	args := []any{rec.ID, rec.UserID, rec.Kind, strings.TrimSpace(rec.Title), rec.Content, encodeStringSliceJSON(rec.Tags),
		lastRefParam, expiresParam, rec.Confidence, rec.SourceKind, updatedAt}
	query := `UPDATE agent_personal_memories SET kind=$3, title=$4, content=$5, tags_json=$6,
		last_referenced_at=COALESCE($7, last_referenced_at), expires_at=COALESCE($8, expires_at),
		confidence=$9, source_kind=$10, updated_at=$11 WHERE id=$1 AND user_id=$2`
	if !updateOnly {
		args = append(args, createdAt)
		// 只有本人明确采纳的旧建议才标记为已保护，其余兼容写入保持未知。
		edited := "NULL"
		if rec.UserEdited {
			edited = "TRUE"
		}
		query = `INSERT INTO agent_personal_memories (id, user_id, kind, title, content, tags_json, last_referenced_at, expires_at, confidence, source_kind, updated_at, created_at,user_edited)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,` + edited + `)
		 ON CONFLICT (id) DO UPDATE SET
		     kind=EXCLUDED.kind,
		     title=EXCLUDED.title,
		     content=EXCLUDED.content,
		     tags_json=EXCLUDED.tags_json,
		     last_referenced_at=COALESCE(EXCLUDED.last_referenced_at, agent_personal_memories.last_referenced_at),
		     expires_at=COALESCE(EXCLUDED.expires_at, agent_personal_memories.expires_at),
		     confidence=EXCLUDED.confidence,
		     source_kind=EXCLUDED.source_kind,
		     updated_at=EXCLUDED.updated_at
		 WHERE agent_personal_memories.user_id = EXCLUDED.user_id`
	}
	// PG 18 的 OLD 反映实际命中分支，避免并发预读误判新建或更新。
	query += ` RETURNING last_referenced_at, expires_at, confidence, source_kind, created_at, updated_at, revision, OLD.id IS NULL`
	var lastRefOut, expiresOut sql.NullTime
	var created bool
	err := db.QueryRowContext(ctx, query, args...).Scan(&lastRefOut, &expiresOut, &rec.Confidence, &rec.SourceKind, &createdAt, &updatedAt, &rec.Revision, &created)
	if err != nil {
		return wrapDBError(err)
	}
	rec.Operation = MemoryOperationUpdate
	if created {
		rec.Operation = MemoryOperationCreate
	}
	if lastRefOut.Valid {
		rec.LastReferencedAt = formatRFC3339UTC(lastRefOut.Time)
	} else {
		rec.LastReferencedAt = ""
	}
	if expiresOut.Valid {
		rec.ExpiresAt = formatRFC3339UTC(expiresOut.Time)
	} else {
		rec.ExpiresAt = ""
	}
	rec.CreatedAt = formatRFC3339UTC(createdAt)
	rec.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

func (r *PostgresAgentMemoryRepo) DeletePersonalMemory(ctx context.Context, userID, id string) error {
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(id)
	if uid == "" || mid == "" {
		return fmt.Errorf("%w: user_id and id are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return wrapDBError(err)
	}
	defer tx.Rollback()
	if err := deletePersonalMemoryTx(qCtx, tx, uid, mid, 0); err != nil {
		return err
	}
	return wrapDBError(tx.Commit())
}

func scanExperience(scanner interface{ Scan(dest ...any) error }) (*AgentTroubleshootingExperienceRecord, error) {
	var rec AgentTroubleshootingExperienceRecord
	var tagsRaw string
	var verifiedAt, quarantinedAt, lastRef, expiresAt sql.NullTime
	var createdAt, updatedAt time.Time
	if err := scanner.Scan(
		&rec.ID, &rec.Title, &rec.Category, &rec.Symptoms, &rec.RootCause, &rec.Resolution,
		&rec.ClusterScope, &tagsRaw, &rec.Status, &rec.AuthorUserID, &rec.AuthorName,
		&rec.SourceSessionID, &rec.HitCount,
		&verifiedAt, &quarantinedAt, &rec.QuarantineReason, &lastRef, &expiresAt, &rec.Confidence, &rec.SourceKind,
		&createdAt, &updatedAt, &rec.Revision,
		&rec.NamespaceScope, &rec.Applicability, &rec.VerificationSteps, &rec.IrrelevantCount,
	); err != nil {
		return nil, wrapDBError(err)
	}
	rec.Tags = decodeStringSliceJSON(tagsRaw)
	if verifiedAt.Valid {
		rec.VerifiedAt = formatRFC3339UTC(verifiedAt.Time)
	}
	if quarantinedAt.Valid {
		rec.QuarantinedAt = formatRFC3339UTC(quarantinedAt.Time)
	}
	if lastRef.Valid {
		rec.LastReferencedAt = formatRFC3339UTC(lastRef.Time)
	}
	if expiresAt.Valid {
		rec.ExpiresAt = formatRFC3339UTC(expiresAt.Time)
	}
	rec.CreatedAt = formatRFC3339UTC(createdAt)
	rec.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &rec, nil
}

const experienceColumns = `id, title, category, symptoms, root_cause, resolution, cluster_scope, tags_json, status, author_user_id, author_name, source_session_id, hit_count, verified_at, quarantined_at, quarantine_reason, last_referenced_at, expires_at, confidence, source_kind, created_at, updated_at, revision,
	namespace_scope, applicability, verification_steps,
	(SELECT COUNT(*) FROM agent_memory_reference_events AS ev
	  WHERE ev.experience_id = agent_troubleshooting_experiences.id
	    AND ev.experience_revision = agent_troubleshooting_experiences.revision AND ev.event_type = 'irrelevant') AS irrelevant_count`
const experienceSelectColumns = `SELECT ` + experienceColumns + ` FROM agent_troubleshooting_experiences`

func escapeSQLLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func (r *PostgresAgentMemoryRepo) ListExperiences(ctx context.Context, status, category, keyword string, limit int) ([]AgentTroubleshootingExperienceRecord, error) {
	return r.ListExperiencesFiltered(ctx, ExperienceListFilter{
		Status:   status,
		Category: category,
		Keyword:  keyword,
		Limit:    limit,
	})
}

func (r *PostgresAgentMemoryRepo) ListExperiencesFiltered(ctx context.Context, filter ExperienceListFilter) ([]AgentTroubleshootingExperienceRecord, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	clauses := make([]string, 0, 5)
	args := make([]any, 0, 6)
	if st := strings.TrimSpace(filter.Status); st != "" {
		args = append(args, st)
		clauses = append(clauses, fmt.Sprintf("status = $%d", len(args)))
	}
	if cat := strings.TrimSpace(filter.Category); cat != "" {
		args = append(args, cat)
		clauses = append(clauses, fmt.Sprintf("category = $%d", len(args)))
	}
	if filter.Diagnostic {
		clauses = append(clauses, "status = 'published' AND expires_at > NOW()")
		args = append(args, strings.TrimSpace(filter.ClusterScope), strings.TrimSpace(filter.NamespaceScope))
		clauses = append(clauses, fmt.Sprintf("(cluster_scope = '' OR cluster_scope = $%d) AND (namespace_scope = '' OR (cluster_scope <> '' AND namespace_scope = $%d))", len(args)-1, len(args)))
	} else if cs := strings.TrimSpace(filter.ClusterScope); cs != "" {
		args = append(args, cs)
		clauses = append(clauses, fmt.Sprintf("(cluster_scope = '' OR LOWER(cluster_scope) = LOWER($%d))", len(args)))
	}
	if ns := strings.TrimSpace(filter.NamespaceScope); !filter.Diagnostic && ns != "" {
		args = append(args, ns)
		clauses = append(clauses, fmt.Sprintf("(namespace_scope = '' OR LOWER(namespace_scope) = LOWER($%d))", len(args)))
	}
	if filter.EnforceVisibility {
		if uid := strings.TrimSpace(filter.ViewerUserID); uid != "" {
			args = append(args, uid)
			clauses = append(clauses, fmt.Sprintf("(status = 'published' OR author_user_id = $%d)", len(args)))
		} else {
			clauses = append(clauses, "status = 'published'")
		}
	}
	if filter.Visibility != nil {
		clauses = append(clauses, filter.Visibility.where(&args))
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		args = append(args, "%"+escapeSQLLikePattern(strings.ToLower(kw))+"%")
		idx := len(args)
		clauses = append(clauses, fmt.Sprintf(
			`(LOWER(title) LIKE $%d ESCAPE '\' OR LOWER(symptoms) LIKE $%d ESCAPE '\' OR LOWER(root_cause) LIKE $%d ESCAPE '\' OR LOWER(resolution) LIKE $%d ESCAPE '\' OR LOWER(cluster_scope) LIKE $%d ESCAPE '\' OR LOWER(namespace_scope) LIKE $%d ESCAPE '\' OR LOWER(applicability) LIKE $%d ESCAPE '\' OR LOWER(verification_steps) LIKE $%d ESCAPE '\' OR LOWER(category) LIKE $%d ESCAPE '\' OR LOWER(tags_json::text) LIKE $%d ESCAPE '\')`,
			idx, idx, idx, idx, idx, idx, idx, idx, idx, idx,
		))
	}
	query := experienceSelectColumns
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY hit_count DESC, updated_at DESC, id ASC LIMIT $%d`, len(args))

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentTroubleshootingExperienceRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentTroubleshootingExperienceRecord, 0)
	for rows.Next() {
		rec, serr := scanExperience(rows)
		if serr != nil {
			return []AgentTroubleshootingExperienceRecord{}, serr
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentMemoryRepo) GetExperience(ctx context.Context, id string) (*AgentTroubleshootingExperienceRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanExperience(r.pg.DB().QueryRowContext(qCtx,
		experienceSelectColumns+` WHERE id = $1`,
		strings.TrimSpace(id),
	))
}

func (r *PostgresAgentMemoryRepo) CreateExperience(ctx context.Context, rec *AgentTroubleshootingExperienceRecord) error {
	if rec == nil || strings.TrimSpace(rec.Title) == "" {
		return fmt.Errorf("%w: experience title is required", ErrValidation)
	}
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = "exp-" + uuid.NewString()[:8]
	} else {
		rec.ID = strings.TrimSpace(rec.ID)
	}
	rec.Status = ExperienceStatusDraft
	rec.HitCount = 0
	rec.Tags = nonNilStrings(rec.Tags)
	if rec.Confidence <= 0 {
		rec.Confidence = 1.0
	}
	rec.SourceKind = strings.TrimSpace(rec.SourceKind)
	if rec.SourceKind == "" {
		rec.SourceKind = MemorySourceKindManual
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	err := r.pg.DB().QueryRowContext(qCtx,
		`INSERT INTO agent_troubleshooting_experiences (id, title, category, symptoms, root_cause, resolution, cluster_scope, tags_json, status, author_user_id, author_name, source_session_id, hit_count, confidence, source_kind, created_at, updated_at, namespace_scope, applicability, verification_steps)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 0, $13, $14, $15, $15, $16, $17, $18)
		 RETURNING revision`,
		rec.ID, strings.TrimSpace(rec.Title), strings.TrimSpace(rec.Category), rec.Symptoms, rec.RootCause, rec.Resolution,
		strings.TrimSpace(rec.ClusterScope), encodeStringSliceJSON(rec.Tags), rec.Status,
		strings.TrimSpace(rec.AuthorUserID), strings.TrimSpace(rec.AuthorName), strings.TrimSpace(rec.SourceSessionID),
		rec.Confidence, rec.SourceKind, now, rec.NamespaceScope, rec.Applicability, rec.VerificationSteps,
	).Scan(&rec.Revision)
	if err != nil {
		return wrapDBError(err)
	}
	rec.CreatedAt = formatRFC3339UTC(now)
	rec.UpdatedAt = rec.CreatedAt
	return nil
}

func (r *PostgresAgentMemoryRepo) UpdateExperience(ctx context.Context, rec AgentTroubleshootingExperienceRecord) (*AgentTroubleshootingExperienceRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanExperienceMutation(r.pg.DB().QueryRowContext(qCtx,
		`UPDATE agent_troubleshooting_experiences
		 SET title = $1, category = $2, symptoms = $3, root_cause = $4, resolution = $5, cluster_scope = $6, tags_json = $7, updated_at = $8,
		     namespace_scope = $13, applicability = $14, verification_steps = $15, verified_at = NULL, expires_at = NULL,
		     status = CASE WHEN status = 'published' THEN 'draft' ELSE status END
		 WHERE id = $9 AND revision = $10 AND status = $11 AND author_user_id = $12
		 RETURNING `+experienceColumns,
		rec.Title, rec.Category, rec.Symptoms, rec.RootCause, rec.Resolution, rec.ClusterScope, encodeStringSliceJSON(rec.Tags), time.Now().UTC(),
		rec.ID, rec.Revision, rec.Status, rec.AuthorUserID, rec.NamespaceScope, rec.Applicability, rec.VerificationSteps,
	))
}

func (r *PostgresAgentMemoryRepo) UpdateExperienceStatus(ctx context.Context, expected AgentTroubleshootingExperienceRecord, status string) (*AgentTroubleshootingExperienceRecord, error) {
	if expected.Status != ExperienceStatusPublished || status != ExperienceStatusPublished {
		if err := ValidateExperienceTransition(expected.Status, status); err != nil {
			return nil, err
		}
	}
	if status == ExperienceStatusQuarantined && strings.TrimSpace(expected.QuarantineReason) == "" {
		return nil, fmt.Errorf("%w: quarantine reason is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	now := time.Now().UTC()
	switch status {
	case ExperienceStatusPublished:
		return scanExperienceMutation(r.pg.DB().QueryRowContext(qCtx,
			`UPDATE agent_troubleshooting_experiences
			 SET status = $1,
			     verified_at = NOW(),
			     quarantined_at = NULL,
			     quarantine_reason = '',
			     expires_at = NOW() + INTERVAL '90 days',
			     updated_at = $2
			 WHERE id = $3 AND revision = $4 AND status = $5 AND author_user_id = $6
			   AND (status <> 'published' OR expires_at <= NOW())
			 RETURNING `+experienceColumns,
			status, now, expected.ID, expected.Revision, expected.Status, expected.AuthorUserID,
		))
	case ExperienceStatusQuarantined:
		return scanExperienceMutation(r.pg.DB().QueryRowContext(qCtx,
			`UPDATE agent_troubleshooting_experiences
			 SET status = $1, quarantined_at = NOW(), quarantine_reason = $2, updated_at = $3
			 WHERE id = $4 AND revision = $5 AND status = $6 AND author_user_id = $7
			 RETURNING `+experienceColumns,
			status, strings.TrimSpace(expected.QuarantineReason), now, expected.ID, expected.Revision, expected.Status, expected.AuthorUserID,
		))
	default:
		return scanExperienceMutation(r.pg.DB().QueryRowContext(qCtx,
			`UPDATE agent_troubleshooting_experiences SET status = $1, updated_at = $2
			 WHERE id = $3 AND revision = $4 AND status = $5 AND author_user_id = $6
			 RETURNING `+experienceColumns,
			status, now, expected.ID, expected.Revision, expected.Status, expected.AuthorUserID,
		))
	}
}

// QuarantineExperience 将排障经验置为 quarantined 隔离态并记录隔离原因（基于 expectedRevision 乐观并发校验）。
func (r *PostgresAgentMemoryRepo) QuarantineExperience(ctx context.Context, id string, expectedRevision int64, reason string) (*AgentTroubleshootingExperienceRecord, error) {
	eid := strings.TrimSpace(id)
	if strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("%w: quarantine reason is required", ErrValidation)
	}
	if eid == "" {
		return nil, fmt.Errorf("%w: experience id is required", ErrValidation)
	}
	if expectedRevision <= 0 {
		return nil, fmt.Errorf("%w: expected_revision must be > 0", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rec, err := scanExperience(r.pg.DB().QueryRowContext(qCtx,
		`UPDATE agent_troubleshooting_experiences
		 SET status = $1, quarantined_at = NOW(), quarantine_reason = $2, updated_at = $3
		 WHERE id = $4 AND revision = $5 AND status <> 'quarantined'
		 RETURNING `+experienceColumns,
		ExperienceStatusQuarantined, strings.TrimSpace(reason), time.Now().UTC(), eid, expectedRevision,
	))
	if errors.Is(err, ErrNotFound) {
		var exists bool
		if eerr := r.pg.DB().QueryRowContext(qCtx,
			`SELECT EXISTS (SELECT 1 FROM agent_troubleshooting_experiences WHERE id = $1)`,
			eid,
		).Scan(&exists); eerr != nil {
			return nil, wrapDBError(eerr)
		}
		if !exists {
			return nil, ErrNotFound
		}
		return nil, ErrConflict
	}
	return rec, err
}

// ValidateExperienceTransition 限定经验发布、废弃与隔离的四态状态流转
func ValidateExperienceTransition(from, to string) error {
	switch to {
	case ExperienceStatusPublished:
		if from == ExperienceStatusDraft || from == ExperienceStatusDeprecated || from == ExperienceStatusQuarantined {
			return nil
		}
	case ExperienceStatusDeprecated:
		if from == ExperienceStatusDraft || from == ExperienceStatusPublished || from == ExperienceStatusQuarantined {
			return nil
		}
	case ExperienceStatusQuarantined:
		if from == ExperienceStatusDraft || from == ExperienceStatusPublished || from == ExperienceStatusDeprecated {
			return nil
		}
	default:
		return fmt.Errorf("%w: invalid experience status %q", ErrValidation, to)
	}
	return ErrConflict
}

func scanExperienceMutation(row *sql.Row) (*AgentTroubleshootingExperienceRecord, error) {
	record, err := scanExperience(row)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrConflict
	}
	return record, err
}

func (r *PostgresAgentMemoryRepo) IncrementExperienceHit(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_troubleshooting_experiences SET hit_count = hit_count + 1 WHERE id = $1`,
		strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentMemoryRepo) DeleteExperience(ctx context.Context, expected AgentTroubleshootingExperienceRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM agent_troubleshooting_experiences WHERE id = $1 AND revision = $2 AND status = $3 AND author_user_id = $4`,
		expected.ID, expected.Revision, expected.Status, expected.AuthorUserID,
	)
	checkedErr := checkRowsAffected(res, err)
	if errors.Is(checkedErr, ErrNotFound) {
		return ErrConflict
	}
	return checkedErr
}
