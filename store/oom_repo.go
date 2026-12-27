package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// OOMDumpRecord OOM Heap Dump 记录（含多副本 owner_pod 与 heartbeat_at 心跳租约）
type OOMDumpRecord struct {
	ID            string     `json:"id"`
	Cluster       string     `json:"cluster"`
	Namespace     string     `json:"namespace"`
	PodName       string     `json:"pod_name"`
	PodUID        string     `json:"pod_uid,omitempty"`
	ContainerName string     `json:"container_name"`
	ServiceName   string     `json:"service_name"`
	NodeName      string     `json:"node_name"`
	DumpType      string     `json:"dump_type"`
	Status        string     `json:"status"`
	FileName      string     `json:"file_name"`
	ObjectName    string     `json:"object_name"`
	FileSize      int64      `json:"file_size"`
	DownloadURL   string     `json:"download_url"`
	ErrorMessage  string     `json:"error_message"`
	OwnerPod      string     `json:"owner_pod,omitempty"`
	HeartbeatAt   *time.Time `json:"heartbeat_at,omitempty"`
	OccurredAt    *time.Time `json:"occurred_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
}

// OOMDumpRecordFilter OOM Dump 记录筛选与分页条件
type OOMDumpRecordFilter struct {
	Cluster string
	// IncludeUnattributed 仅供有全局权限的默认查询兼容旧记录。
	IncludeUnattributed bool
	Namespace           string
	// AllowedNamespaces 为 nil 时不限制；非 nil 空列表拒绝全部。
	AllowedNamespaces []string
	ServiceName       string
	PodName           string
	DumpType          string
	Status            string
	Page              int
	PageSize          int
}

// OOMDumpWindow OOM 自动 Dump 24h 去重空窗期记录
type OOMDumpWindow struct {
	DedupKey  string    `json:"dedup_key"`
	DumpedAt  time.Time `json:"dumped_at"`
	Image     string    `json:"image"`
	Failed    bool      `json:"failed"`
	UpdatedAt time.Time `json:"updated_at"`
}

// OOMRepository OOM Dump 记录与空窗期存储契约
type OOMRepository interface {
	CreateRecord(ctx context.Context, rec *OOMDumpRecord) error
	UpdateRecord(ctx context.Context, rec *OOMDumpRecord) error
	UpdateRecordHeartbeat(ctx context.Context, id, ownerPod string, at time.Time) error
	GetRecord(ctx context.Context, id string) (*OOMDumpRecord, error)
	GetRecordByObjectName(ctx context.Context, objectName string) (*OOMDumpRecord, error)
	ListRecords(ctx context.Context, filter OOMDumpRecordFilter) ([]OOMDumpRecord, int, error)
	QuarantineRecords(ctx context.Context, podNames []string) ([]OOMDumpRecord, error)
	DeleteRecord(ctx context.Context, id string) error
	ReclaimStaleRecords(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error)

	GetWindow(ctx context.Context, dedupKey string) (*OOMDumpWindow, error)
	ListWindows(ctx context.Context) ([]OOMDumpWindow, error)
	UpsertWindow(ctx context.Context, win *OOMDumpWindow) error
	MarkWindowFailed(ctx context.Context, dedupKey string, expectedDumpedAt time.Time) (bool, error)
	DeleteExpiredWindows(ctx context.Context, dumpedBefore time.Time) (int64, error)
}

// PostgresOOMRepo 基于 PostgreSQL 的 OOMRepository 实现
type PostgresOOMRepo struct {
	pg *PostgresStore
}

// NewPostgresOOMRepo 创建 PostgreSQL OOM 仓库实例
func NewPostgresOOMRepo(pg *PostgresStore) *PostgresOOMRepo {
	return &PostgresOOMRepo{pg: pg}
}

const oomRecordSelectColumns = `SELECT id, cluster, namespace, pod_name, pod_uid, container_name, service_name, node_name, dump_type, status, file_name, object_name, file_size, download_url, error_message, owner_pod, heartbeat_at, occurred_at, created_at, completed_at FROM oom_dump_records`

func scanOOMRecord(row interface{ Scan(dest ...any) error }) (*OOMDumpRecord, error) {
	var rec OOMDumpRecord
	var hb, occurred, completed sql.NullTime
	if err := row.Scan(
		&rec.ID, &rec.Cluster, &rec.Namespace, &rec.PodName, &rec.PodUID,
		&rec.ContainerName, &rec.ServiceName, &rec.NodeName, &rec.DumpType, &rec.Status,
		&rec.FileName, &rec.ObjectName, &rec.FileSize, &rec.DownloadURL, &rec.ErrorMessage,
		&rec.OwnerPod, &hb, &occurred, &rec.CreatedAt, &completed,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if hb.Valid {
		t := hb.Time.UTC()
		rec.HeartbeatAt = &t
	}
	if occurred.Valid {
		t := occurred.Time.UTC()
		rec.OccurredAt = &t
	}
	if completed.Valid {
		t := completed.Time.UTC()
		rec.CompletedAt = &t
	}
	return &rec, nil
}

func (r *PostgresOOMRepo) CreateRecord(ctx context.Context, rec *OOMDumpRecord) error {
	if rec == nil || strings.TrimSpace(rec.Namespace) == "" || strings.TrimSpace(rec.PodName) == "" {
		return fmt.Errorf("%w: oom record namespace and pod_name are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	now := time.Now().UTC()
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = uuid.NewString()
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO oom_dump_records (id, cluster, namespace, pod_name, pod_uid, container_name, service_name, node_name, dump_type, status, file_name, object_name, file_size, download_url, error_message, owner_pod, heartbeat_at, occurred_at, created_at, completed_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)`,
		rec.ID, rec.Cluster, rec.Namespace, rec.PodName, rec.PodUID,
		rec.ContainerName, rec.ServiceName, rec.NodeName, rec.DumpType, rec.Status,
		rec.FileName, rec.ObjectName, rec.FileSize, rec.DownloadURL, rec.ErrorMessage,
		rec.OwnerPod, rec.HeartbeatAt, rec.OccurredAt, rec.CreatedAt.UTC(), rec.CompletedAt,
	)
	return wrapDBError(err)
}

func (r *PostgresOOMRepo) UpdateRecord(ctx context.Context, rec *OOMDumpRecord) error {
	if rec == nil || strings.TrimSpace(rec.ID) == "" {
		return fmt.Errorf("%w: oom record id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE oom_dump_records
		 SET status=$1, file_name=$2, object_name=$3, file_size=$4, download_url=$5, error_message=$6, owner_pod=$7, heartbeat_at=$8, completed_at=$9
		 WHERE id=$10`,
		rec.Status, rec.FileName, rec.ObjectName, rec.FileSize, rec.DownloadURL, rec.ErrorMessage,
		rec.OwnerPod, rec.HeartbeatAt, rec.CompletedAt, rec.ID,
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresOOMRepo) UpdateRecordHeartbeat(ctx context.Context, id, ownerPod string, at time.Time) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE oom_dump_records SET owner_pod = $1, heartbeat_at = $2 WHERE id = $3`,
		strings.TrimSpace(ownerPod), at.UTC(), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresOOMRepo) GetRecord(ctx context.Context, id string) (*OOMDumpRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanOOMRecord(r.pg.DB().QueryRowContext(qCtx, oomRecordSelectColumns+` WHERE id = $1`, strings.TrimSpace(id)))
}

func (r *PostgresOOMRepo) GetRecordByObjectName(ctx context.Context, objectName string) (*OOMDumpRecord, error) {
	trimmed := strings.TrimSpace(objectName)
	if trimmed == "" {
		return nil, ErrNotFound
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanOOMRecord(r.pg.DB().QueryRowContext(
		qCtx,
		oomRecordSelectColumns+` WHERE object_name = $1 ORDER BY created_at DESC LIMIT 1`,
		trimmed,
	))
}

func (r *PostgresOOMRepo) ListRecords(ctx context.Context, filter OOMDumpRecordFilter) ([]OOMDumpRecord, int, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	where, args := buildOOMRecordWhere(filter)
	var total int
	if err := r.pg.DB().QueryRowContext(qCtx, `SELECT COUNT(1) FROM oom_dump_records`+where, args...).Scan(&total); err != nil {
		return []OOMDumpRecord{}, 0, wrapDBError(err)
	}

	page, size := normalizePage(filter.Page, filter.PageSize)
	offset := (page - 1) * size
	query := oomRecordSelectColumns + where + fmt.Sprintf(` ORDER BY created_at DESC LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	queryArgs := append(append([]any{}, args...), size, offset)

	rows, err := r.pg.DB().QueryContext(qCtx, query, queryArgs...)
	if err != nil {
		return []OOMDumpRecord{}, 0, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]OOMDumpRecord, 0)
	for rows.Next() {
		rec, serr := scanOOMRecord(rows)
		if serr != nil {
			return []OOMDumpRecord{}, 0, serr
		}
		out = append(out, *rec)
	}
	return out, total, wrapDBError(rows.Err())
}

// QuarantineRecords 一次读取候选 Pod 的所有状态，避免分页或分状态查询时漏掉切换中的任务。
func (r *PostgresOOMRepo) QuarantineRecords(ctx context.Context, podNames []string) ([]OOMDumpRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, oomRecordSelectColumns+" WHERE pod_name = ANY($1::text[])", podNames)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()
	var out []OOMDumpRecord
	for rows.Next() {
		rec, err := scanOOMRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

func buildOOMRecordWhere(f OOMDumpRecordFilter) (string, []any) {
	clauses := make([]string, 0, 6)
	args := make([]any, 0, 6)
	addEq := func(col, val string) {
		if v := strings.TrimSpace(val); v != "" {
			args = append(args, v)
			clauses = append(clauses, fmt.Sprintf(`%s = $%d`, col, len(args)))
		}
	}
	if cluster := strings.TrimSpace(f.Cluster); cluster != "" && f.IncludeUnattributed {
		args = append(args, cluster)
		clauses = append(clauses, fmt.Sprintf("(cluster = $%d OR cluster = '')", len(args)))
	} else {
		addEq("cluster", f.Cluster)
	}
	addEq("namespace", f.Namespace)
	if f.AllowedNamespaces != nil {
		args = append(args, f.AllowedNamespaces)
		clauses = append(clauses, fmt.Sprintf("namespace = ANY($%d::text[])", len(args)))
	}
	addEq("service_name", f.ServiceName)
	addEq("pod_name", f.PodName)
	addEq("dump_type", f.DumpType)
	addEq("status", f.Status)
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (r *PostgresOOMRepo) DeleteRecord(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM oom_dump_records WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresOOMRepo) ReclaimStaleRecords(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	now := time.Now().UTC()
	if strings.TrimSpace(errMsg) == "" {
		errMsg = "执行节点心跳超时（副本已重启或离线）"
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE oom_dump_records
		 SET status='failed', error_message=$1, completed_at=$2
		 WHERE status IN ('pending', 'dumping', 'uploading')
		   AND ((heartbeat_at IS NOT NULL AND heartbeat_at < $3) OR (heartbeat_at IS NULL AND created_at < $4))`,
		errMsg, now, staleBefore.UTC(), staleBefore.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

func (r *PostgresOOMRepo) GetWindow(ctx context.Context, dedupKey string) (*OOMDumpWindow, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var w OOMDumpWindow
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT dedup_key, dumped_at, image, failed, updated_at FROM oom_dump_windows WHERE dedup_key = $1`,
		strings.TrimSpace(dedupKey),
	).Scan(&w.DedupKey, &w.DumpedAt, &w.Image, &w.Failed, &w.UpdatedAt)
	if err != nil {
		return nil, wrapDBError(err)
	}
	return &w, nil
}

func (r *PostgresOOMRepo) ListWindows(ctx context.Context) ([]OOMDumpWindow, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT dedup_key, dumped_at, image, failed, updated_at FROM oom_dump_windows ORDER BY dumped_at DESC`,
	)
	if err != nil {
		return []OOMDumpWindow{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]OOMDumpWindow, 0)
	for rows.Next() {
		var w OOMDumpWindow
		if err := rows.Scan(&w.DedupKey, &w.DumpedAt, &w.Image, &w.Failed, &w.UpdatedAt); err != nil {
			return []OOMDumpWindow{}, wrapDBError(err)
		}
		out = append(out, w)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresOOMRepo) UpsertWindow(ctx context.Context, win *OOMDumpWindow) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertWindowWithExec(qCtx, r.pg.DB(), win)
}

func (r *PostgresOOMRepo) upsertWindowWithExec(ctx context.Context, exec sqlExecutor, win *OOMDumpWindow) error {
	if win == nil || strings.TrimSpace(win.DedupKey) == "" {
		return fmt.Errorf("%w: dedup_key is required", ErrValidation)
	}
	now := time.Now().UTC()
	if win.DumpedAt.IsZero() {
		win.DumpedAt = now
	}
	win.UpdatedAt = now
	_, err := exec.ExecContext(ctx,
		`INSERT INTO oom_dump_windows (dedup_key, dumped_at, image, failed, updated_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (dedup_key) DO UPDATE SET dumped_at=EXCLUDED.dumped_at, image=EXCLUDED.image, failed=EXCLUDED.failed, updated_at=EXCLUDED.updated_at`,
		strings.TrimSpace(win.DedupKey), win.DumpedAt.UTC(), win.Image, win.Failed, now,
	)
	return wrapDBError(err)
}

func (r *PostgresOOMRepo) MarkWindowFailed(ctx context.Context, dedupKey string, expectedDumpedAt time.Time) (bool, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE oom_dump_windows SET failed = TRUE, updated_at = $1 WHERE dedup_key = $2 AND dumped_at = $3`,
		time.Now().UTC(), strings.TrimSpace(dedupKey), expectedDumpedAt.UTC(),
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *PostgresOOMRepo) DeleteExpiredWindows(ctx context.Context, dumpedBefore time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM oom_dump_windows WHERE dumped_at < $1`,
		dumpedBefore.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}
