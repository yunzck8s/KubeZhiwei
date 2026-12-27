package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	MemorySourceKindManual       = "manual"
	MemorySourceKindDream        = "dream"
	MemorySourceKindAgentTool    = "agent_tool"
	MemorySourceKindAutoExtract  = "auto_extract"
	MemorySourceKindAgentPropose = "agent_propose"

	MemoryRefEventDetailRead = "detail_read"
	MemoryRefEventExplicit   = "explicit_reference"
	MemoryRefEventCite       = "cite"
	MemoryRefEventAdopt      = "adopt"
	MemoryRefEventIrrelevant = "irrelevant"
)

var safePGSchemaRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// ComputeMemoryContentHash 计算规范化内容 SHA-256（小写去首尾空白后以 \n 连接）。
func ComputeMemoryContentHash(parts ...string) string {
	norm := make([]string, len(parts))
	for i, p := range parts {
		norm[i] = strings.ToLower(strings.TrimSpace(p))
	}
	sum := sha256.Sum256([]byte(strings.Join(norm, "\n")))
	return hex.EncodeToString(sum[:])
}

// ExperienceHybridQuery 定义 PG 18 混合检索下推参数。
type ExperienceHybridQuery struct {
	NamespaceScope    string
	Diagnostic        bool
	Status            string
	Category          string
	ClusterScope      string
	EnforceVisibility bool
	ViewerUserID      string
	SearchText        string   // 规范化后的查询文本（供 websearch_to_tsquery('simple', ...)）
	RawTerms          []string // 保留 K8s 资源名/连字符/错误码/中文运维术语
	Tags              []string // tags_json ?| 精确标签集合
	Limit             int
	CandidateLimit    int
}

// ExperienceHybridCandidate 为混合检索返回的单条候选及其 PG 信号分。
type ExperienceHybridCandidate struct {
	Record           AgentTroubleshootingExperienceRecord
	ContentHash      string
	VerifiedAt       string
	LastReferencedAt string
	ExpiresAt        string
	Confidence       float64
	SourceKind       string
	FTSRank          float64
	TrgmSim          float64
	TagOverlap       int
	TermHits         int
	ClusterMatch     bool
}

// ExperienceReferenceEvent 记录显式引用或详情读取事件（用于幂等累加 hit_count 与 last_referenced_at）。
type ExperienceReferenceEvent struct {
	Revision     int64  `json:"experience_revision,omitempty"`
	Renewed      *bool  `json:"-"`
	ID           string `json:"id"`
	ExperienceID string `json:"experience_id"`
	UserID       string `json:"user_id"`
	SessionID    string `json:"session_id"`
	TurnID       string `json:"turn_id"`
	EventType    string `json:"event_type"`
	CreatedAt    string `json:"created_at"`
}

// AgentMemoryHybridRepository 定义混合检索、显式引用事件与经验生命周期元数据仓储契约。
type AgentMemoryHybridRepository interface {
	HasPgTrgm(ctx context.Context) bool
	SearchExperienceCandidates(ctx context.Context, q ExperienceHybridQuery) ([]ExperienceHybridCandidate, error)
	RecordExperienceReferenceEvent(ctx context.Context, ev ExperienceReferenceEvent) (bool, error)
	ListExperienceGovernanceCandidates(ctx context.Context, staleBefore time.Time, limit int) ([]ExperienceHybridCandidate, error)
	ExperienceContentHashExists(ctx context.Context, contentHash string) (bool, error)
	UpdateExperienceLifecycle(ctx context.Context, id string, expiresAt *time.Time, confidence *float64, sourceKind string) error
}

// PostgresAgentMemoryHybridRepo 基于 PostgreSQL 18 的混合检索与生命周期仓储实现。
type PostgresAgentMemoryHybridRepo struct {
	pg *PostgresStore

	trgmMu        sync.RWMutex
	trgmCheckedAt time.Time
	trgmSchema    string
	trgmTTL       time.Duration
}

// NewPostgresAgentMemoryHybridRepo 创建 PostgreSQL 18 混合记忆检索仓储实例。
func NewPostgresAgentMemoryHybridRepo(pg *PostgresStore) *PostgresAgentMemoryHybridRepo {
	return &PostgresAgentMemoryHybridRepo{
		pg:      pg,
		trgmTTL: 60 * time.Second,
	}
}

// ResetTrgmCache 清空 pg_trgm 探测缓存（供测试在切换扩展状态后复测）。
func (r *PostgresAgentMemoryHybridRepo) ResetTrgmCache() {
	r.trgmMu.Lock()
	r.trgmCheckedAt = time.Time{}
	r.trgmSchema = ""
	r.trgmMu.Unlock()
}

func (r *PostgresAgentMemoryHybridRepo) detectTrgmSchema(ctx context.Context) string {
	r.trgmMu.RLock()
	if !r.trgmCheckedAt.IsZero() && time.Since(r.trgmCheckedAt) < r.trgmTTL {
		s := r.trgmSchema
		r.trgmMu.RUnlock()
		return s
	}
	r.trgmMu.RUnlock()

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var schema string
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT n.nspname
		 FROM pg_extension e
		 JOIN pg_namespace n ON n.oid = e.extnamespace
		 JOIN pg_proc p ON p.pronamespace = e.extnamespace
		 WHERE e.extname = 'pg_trgm' AND p.proname = 'similarity'
		 LIMIT 1`,
	).Scan(&schema)
	if err != nil || !safePGSchemaRe.MatchString(schema) {
		schema = ""
	}
	r.trgmMu.Lock()
	r.trgmSchema = schema
	r.trgmCheckedAt = time.Now()
	r.trgmMu.Unlock()
	return schema
}

// HasPgTrgm 返回当前 PG 实例是否已启用 pg_trgm 且 similarity() 函数可用。
func (r *PostgresAgentMemoryHybridRepo) HasPgTrgm(ctx context.Context) bool {
	return r.detectTrgmSchema(ctx) != ""
}

// SearchExperienceCandidates 在 SQL LIMIT 前完成可见性/状态/集群/过期预过滤，并返回 FTS + 可选 pg_trgm + 标签重叠信号。
func (r *PostgresAgentMemoryHybridRepo) SearchExperienceCandidates(ctx context.Context, q ExperienceHybridQuery) ([]ExperienceHybridCandidate, error) {
	candLimit := q.CandidateLimit
	if candLimit <= 0 {
		candLimit = q.Limit * 6
		if candLimit < 40 {
			candLimit = 40
		}
		if candLimit > 200 {
			candLimit = 200
		}
	}
	trgmSchema := r.detectTrgmSchema(ctx)

	where := []string{"(expires_at IS NULL OR expires_at > NOW())"}
	args := make([]any, 0, 16)
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	if st := strings.TrimSpace(q.Status); st != "" {
		where = append(where, "status = "+addArg(st))
	}
	if cat := strings.TrimSpace(q.Category); cat != "" {
		where = append(where, "category = "+addArg(cat))
	}
	clusterArg := ""
	if cs := strings.TrimSpace(q.ClusterScope); cs != "" {
		clusterArg = addArg(cs)
		where = append(where, fmt.Sprintf("(cluster_scope = '' OR LOWER(cluster_scope) = LOWER(%s))", clusterArg))
	}
	if q.Diagnostic {
		where = append(where, "expires_at IS NOT NULL")
		if clusterArg == "" {
			where = append(where, "cluster_scope = ''")
		}
		where = append(where, "status='published'", "(namespace_scope='' OR namespace_scope="+addArg(q.NamespaceScope)+")")
	}
	if q.EnforceVisibility {
		if uid := strings.TrimSpace(q.ViewerUserID); uid != "" {
			where = append(where, fmt.Sprintf("(status = 'published' OR author_user_id = %s)", addArg(uid)))
		} else {
			where = append(where, "status = 'published'")
		}
	}

	ftsExpr := "0.0"
	matchClauses := make([]string, 0, 4)
	searchText := strings.TrimSpace(q.SearchText)
	if searchText != "" {
		tsqArg := addArg(searchText)
		tsqExpr := fmt.Sprintf("websearch_to_tsquery('simple', %s)", tsqArg)
		ftsExpr = fmt.Sprintf("COALESCE(ts_rank_cd(search_tsv, %s), 0.0)", tsqExpr)
		matchClauses = append(matchClauses, fmt.Sprintf("search_tsv @@ %s", tsqExpr))
	}

	trgmExpr := "0.0"
	if trgmSchema != "" && searchText != "" {
		rawArg := addArg(searchText)
		simFn := trgmSchema + ".similarity"
		trgmExpr = fmt.Sprintf("GREATEST(COALESCE(%s(title, %s), 0.0), COALESCE(%s(symptoms, %s), 0.0))", simFn, rawArg, simFn, rawArg)
		matchClauses = append(matchClauses, fmt.Sprintf("(%s(title, %s) >= 0.2 OR %s(symptoms, %s) >= 0.2)", simFn, rawArg, simFn, rawArg))
	}

	tagOverlapExpr := "0"
	if len(q.Tags) > 0 {
		tagsJSON, _ := json.Marshal(nonNilStrings(q.Tags))
		tagsArg := addArg(string(tagsJSON))
		tagArrExpr := fmt.Sprintf("ARRAY(SELECT jsonb_array_elements_text(%s::jsonb))", tagsArg)
		tagOverlapExpr = fmt.Sprintf(
			"COALESCE((SELECT COUNT(*) FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(tags_json)='array' THEN tags_json ELSE '[]'::jsonb END) AS t WHERE LOWER(t) IN (SELECT LOWER(x) FROM jsonb_array_elements_text(%s::jsonb) AS x)), 0)",
			tagsArg,
		)
		matchClauses = append(matchClauses, fmt.Sprintf("tags_json ?| %s", tagArrExpr))
	}

	termHitExprs := make([]string, 0, len(q.RawTerms))
	for _, term := range q.RawTerms {
		clean := strings.ToLower(strings.TrimSpace(term))
		if clean == "" {
			continue
		}
		patArg := addArg("%" + escapeSQLLikePattern(clean) + "%")
		cond := fmt.Sprintf(
			"(LOWER(title) LIKE %s ESCAPE '\\' OR LOWER(symptoms) LIKE %s ESCAPE '\\' OR LOWER(root_cause) LIKE %s ESCAPE '\\' OR LOWER(resolution) LIKE %s ESCAPE '\\' OR LOWER(cluster_scope) LIKE %s ESCAPE '\\' OR LOWER(category) LIKE %s ESCAPE '\\' OR LOWER(tags_json::text) LIKE %s ESCAPE '\\')",
			patArg, patArg, patArg, patArg, patArg, patArg, patArg,
		)
		termHitExprs = append(termHitExprs, "CASE WHEN "+cond+" THEN 1 ELSE 0 END")
		matchClauses = append(matchClauses, cond)
	}
	termHitsExpr := "0"
	if len(termHitExprs) > 0 {
		termHitsExpr = "(" + strings.Join(termHitExprs, " + ") + ")"
	}

	if len(matchClauses) == 0 {
		return []ExperienceHybridCandidate{}, nil
	}
	where = append(where, "("+strings.Join(matchClauses, " OR ")+")")

	clusterMatchExpr := "FALSE"
	if clusterArg != "" {
		clusterMatchExpr = fmt.Sprintf("(cluster_scope <> '' AND LOWER(cluster_scope) = LOWER(%s))", clusterArg)
	}

	limitArg := addArg(candLimit)
	query := fmt.Sprintf(
		`SELECT * FROM (
		    SELECT %s, content_hash,
		           (%s)::double precision AS fts_rank,
		           (%s)::double precision AS trgm_sim,
		           (%s)::int AS tag_overlap,
		           (%s)::int AS term_hits,
		           (%s)::boolean AS cluster_match
		    FROM agent_troubleshooting_experiences
		    WHERE %s
		 ) AS scored
		 ORDER BY (fts_rank * 2.5 + trgm_sim * 1.6 + tag_overlap * 0.9 + term_hits * 0.7) DESC,
		          COALESCE(last_referenced_at, updated_at) DESC,
		          id ASC
		 LIMIT %s`,
		experienceColumns,
		ftsExpr, trgmExpr, tagOverlapExpr, termHitsExpr, clusterMatchExpr,
		strings.Join(where, " AND "),
		limitArg,
	)

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []ExperienceHybridCandidate{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]ExperienceHybridCandidate, 0)
	for rows.Next() {
		cand, serr := scanHybridCandidate(rows)
		if serr != nil {
			return []ExperienceHybridCandidate{}, serr
		}
		out = append(out, *cand)
	}
	return out, wrapDBError(rows.Err())
}

func scanHybridCandidate(scanner interface{ Scan(dest ...any) error }) (*ExperienceHybridCandidate, error) {
	var cand ExperienceHybridCandidate
	var tagsRaw string
	var verifiedAt, quarantinedAt, lastRef, expiresAt sql.NullTime
	var createdAt, updatedAt time.Time
	if err := scanner.Scan(
		&cand.Record.ID, &cand.Record.Title, &cand.Record.Category, &cand.Record.Symptoms,
		&cand.Record.RootCause, &cand.Record.Resolution, &cand.Record.ClusterScope, &tagsRaw,
		&cand.Record.Status, &cand.Record.AuthorUserID, &cand.Record.AuthorName, &cand.Record.SourceSessionID,
		&cand.Record.HitCount,
		&verifiedAt, &quarantinedAt, &cand.Record.QuarantineReason, &lastRef, &expiresAt, &cand.Record.Confidence, &cand.Record.SourceKind,
		&createdAt, &updatedAt, &cand.Record.Revision, &cand.Record.NamespaceScope, &cand.Record.Applicability, &cand.Record.VerificationSteps, &cand.Record.IrrelevantCount,
		&cand.ContentHash,
		&cand.FTSRank, &cand.TrgmSim, &cand.TagOverlap, &cand.TermHits, &cand.ClusterMatch,
	); err != nil {
		return nil, wrapDBError(err)
	}
	cand.Record.Tags = decodeStringSliceJSON(tagsRaw)
	cand.Record.CreatedAt = formatRFC3339UTC(createdAt)
	cand.Record.UpdatedAt = formatRFC3339UTC(updatedAt)
	cand.ContentHash = strings.TrimSpace(cand.ContentHash)
	if verifiedAt.Valid {
		cand.Record.VerifiedAt = formatRFC3339UTC(verifiedAt.Time)
		cand.VerifiedAt = cand.Record.VerifiedAt
	}
	if quarantinedAt.Valid {
		cand.Record.QuarantinedAt = formatRFC3339UTC(quarantinedAt.Time)
	}
	if lastRef.Valid {
		cand.Record.LastReferencedAt = formatRFC3339UTC(lastRef.Time)
		cand.LastReferencedAt = cand.Record.LastReferencedAt
	}
	if expiresAt.Valid {
		cand.Record.ExpiresAt = formatRFC3339UTC(expiresAt.Time)
		cand.ExpiresAt = cand.Record.ExpiresAt
	}
	cand.Confidence = cand.Record.Confidence
	cand.SourceKind = cand.Record.SourceKind
	return &cand, nil
}

// RecordExperienceReferenceEvent 幂等写入引用事件；cite/adopt 首次记录时同步续期 verified_at 与 90 天 expires_at，
// detail_read/explicit_reference 仅更新 hit_count 与 last_referenced_at，irrelevant 仅落事件不更新经验行（均不递增 business revision）。
func (r *PostgresAgentMemoryHybridRepo) RecordExperienceReferenceEvent(ctx context.Context, ev ExperienceReferenceEvent) (bool, error) {
	expID := strings.TrimSpace(ev.ExperienceID)
	uid := strings.TrimSpace(ev.UserID)
	evType := strings.TrimSpace(ev.EventType)
	if expID == "" || uid == "" {
		return false, fmt.Errorf("%w: experience_id and user_id are required", ErrValidation)
	}
	if evType == "" {
		evType = MemoryRefEventExplicit
	}
	switch evType {
	case MemoryRefEventDetailRead, MemoryRefEventExplicit, MemoryRefEventCite, MemoryRefEventAdopt, MemoryRefEventIrrelevant:
	default:
		return false, fmt.Errorf("%w: invalid experience reference event_type %q", ErrValidation, evType)
	}
	id := strings.TrimSpace(ev.ID)
	if id == "" {
		id = "mre-" + uuid.NewString()[:12]
	}
	turnID := strings.TrimSpace(ev.TurnID)
	sessionID := strings.TrimSpace(ev.SessionID)

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return false, wrapDBError(err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(qCtx,
		`INSERT INTO agent_memory_reference_events (id, experience_id, user_id, session_id, turn_id, event_type, created_at,experience_revision)
		 VALUES ($1, $2, $3, $4, $5, $6, NOW(),NULLIF($7::bigint,0))
		 ON CONFLICT (experience_id, user_id, turn_id, event_type) DO NOTHING`,
		id, expID, uid, sessionID, turnID, evType, ev.Revision,
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, wrapDBError(err)
	}
	if affected == 0 {
		if err := tx.Commit(); err != nil {
			return false, wrapDBError(err)
		}
		return false, nil
	}

	renewed := false
	if evType != MemoryRefEventIrrelevant {
		positive := (evType == MemoryRefEventCite || evType == MemoryRefEventAdopt) && ev.Revision > 0 && turnID != ""
		if positive {
			upd, e := tx.ExecContext(qCtx, `UPDATE agent_troubleshooting_experiences
 SET hit_count=hit_count+1,last_referenced_at=clock_timestamp(),verified_at=clock_timestamp(),expires_at=clock_timestamp()+INTERVAL '90 days'
 WHERE id=$1 AND revision=$2 AND status='published' AND expires_at>clock_timestamp()`, expID, ev.Revision)
			if e != nil {
				return false, wrapDBError(e)
			}
			n, e := upd.RowsAffected()
			if e != nil {
				return false, wrapDBError(e)
			}
			renewed = n == 1
			if renewed {
				if _, e = tx.ExecContext(qCtx, `UPDATE agent_memory_reference_events SET renewed=TRUE WHERE id=$1`, id); e != nil {
					return false, wrapDBError(e)
				}
			}
		} else if evType == MemoryRefEventDetailRead || evType == MemoryRefEventExplicit {
			_, e := tx.ExecContext(qCtx, `UPDATE agent_troubleshooting_experiences SET hit_count = hit_count + 1, last_referenced_at = NOW()
 WHERE id = $1 AND ($2::bigint=0 OR revision=$2) AND status='published' AND expires_at>clock_timestamp()`, expID, ev.Revision)
			if e != nil {
				return false, wrapDBError(e)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, wrapDBError(err)
	}
	if ev.Renewed != nil {
		*ev.Renewed = renewed
	}
	return true, nil
}

// ListExperienceGovernanceCandidates 读取已发布的排障经验用于梦境巡检识别过期/陈旧/重复条目（只读，不自动删除）。
func (r *PostgresAgentMemoryHybridRepo) ListExperienceGovernanceCandidates(ctx context.Context, staleBefore time.Time, limit int) ([]ExperienceHybridCandidate, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT `+experienceColumns+`, content_hash,
		        0.0::double precision, 0.0::double precision, 0::int, 0::int, FALSE::boolean
		 FROM agent_troubleshooting_experiences
		 WHERE status = 'published'
		 ORDER BY updated_at ASC, id ASC
		 LIMIT $1`,
		limit,
	)
	if err != nil {
		return []ExperienceHybridCandidate{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]ExperienceHybridCandidate, 0)
	for rows.Next() {
		cand, serr := scanHybridCandidate(rows)
		if serr != nil {
			return []ExperienceHybridCandidate{}, serr
		}
		out = append(out, *cand)
	}
	_ = staleBefore
	return out, wrapDBError(rows.Err())
}

// ExperienceContentHashExists 判断是否存在相同 content_hash 的经验记录（含草稿、已发布、已废弃与已隔离，用于去重防复活）。
func (r *PostgresAgentMemoryHybridRepo) ExperienceContentHashExists(ctx context.Context, contentHash string) (bool, error) {
	h := strings.TrimSpace(contentHash)
	if h == "" {
		return false, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var exists bool
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT EXISTS (SELECT 1 FROM agent_troubleshooting_experiences WHERE content_hash = $1)`,
		h,
	).Scan(&exists)
	return exists, wrapDBError(err)
}

// UpdateExperienceLifecycle 仅更新生命周期辅助字段（不触发 kubea_experience_revision 递增 revision）。
func (r *PostgresAgentMemoryHybridRepo) UpdateExperienceLifecycle(ctx context.Context, id string, expiresAt *time.Time, confidence *float64, sourceKind string) error {
	eid := strings.TrimSpace(id)
	if eid == "" {
		return fmt.Errorf("%w: experience id is required", ErrValidation)
	}
	sets := make([]string, 0, 3)
	args := make([]any, 0, 4)
	if expiresAt != nil {
		args = append(args, expiresAt.UTC())
		sets = append(sets, fmt.Sprintf("expires_at = $%d", len(args)))
	}
	if confidence != nil {
		args = append(args, *confidence)
		sets = append(sets, fmt.Sprintf("confidence = $%d", len(args)))
	}
	if sk := strings.TrimSpace(sourceKind); sk != "" {
		args = append(args, sk)
		sets = append(sets, fmt.Sprintf("source_kind = $%d", len(args)))
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, eid)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_troubleshooting_experiences SET `+strings.Join(sets, ", ")+` WHERE id = $`+fmt.Sprintf("%d", len(args)),
		args...,
	)
	return checkRowsAffected(res, err)
}
