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

// AlertLabelMatcher 静默规则标签匹配器
type AlertLabelMatcher struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	IsRegex bool   `json:"is_regex"`
	IsEqual bool   `json:"is_equal"`
}

// AlertSilenceRecord 告警静默规则持久化实体
type AlertSilenceRecord struct {
	ID        string              `json:"id"`
	Matchers  []AlertLabelMatcher `json:"matchers"`
	StartsAt  time.Time           `json:"starts_at"`
	EndsAt    time.Time           `json:"ends_at"`
	CreatedBy string              `json:"created_by"`
	Comment   string              `json:"comment"`
	CreatedAt time.Time           `json:"created_at"`
}

// AlertStateRecord 统一告警管道单指纹状态快照
type AlertStateRecord struct {
	Fingerprint       string               `json:"fingerprint"`
	AlertJSON         string               `json:"alert_json"`
	FirstSeen         time.Time            `json:"first_seen"`
	LastNotified      time.Time            `json:"last_notified"`
	Notified          bool                 `json:"notified"`
	MissingSince      *time.Time           `json:"missing_since,omitempty"`
	PendingRetry      bool                 `json:"pending_retry"`
	DeliveredChannels map[string]time.Time `json:"delivered_channels"`
	UpdatedAt         time.Time            `json:"updated_at"`
}

// AlertCycleSetRecord 周期性告警来源上一轮触发指纹集合
type AlertCycleSetRecord struct {
	SourceKey    string    `json:"source_key"`
	Fingerprints []string  `json:"fingerprints"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// NotifierEntry 平台自定义通知渠道实体（数据库内 url_enc 经 AES-256-GCM 加密）
type NotifierEntry struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	URL       string `json:"url"`
	Remark    string `json:"remark,omitempty"`
	CreatedAt string `json:"created_at"`
}

// LogSavedViewRecord 团队共享日志保存视图实体
type LogSavedViewRecord struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Query       string   `json:"query"`
	TimeRange   string   `json:"time_range"`
	ViewMode    string   `json:"view_mode"`
	Columns     []string `json:"columns"`
	Builtin     bool     `json:"builtin"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
	UpdatedBy   string   `json:"updated_by,omitempty"`
}

// AlertRepository 告警静默、管道状态机、通知渠道与共享日志视图存储契约
type AlertRepository interface {
	ListSilences(ctx context.Context) ([]AlertSilenceRecord, error)
	UpsertSilence(ctx context.Context, s *AlertSilenceRecord) error
	DeleteSilence(ctx context.Context, id string) error

	ListAlertStates(ctx context.Context) ([]AlertStateRecord, error)
	UpsertAlertState(ctx context.Context, st *AlertStateRecord) error
	DeleteAlertState(ctx context.Context, fingerprint string) error
	DeleteAlertStateByKey(ctx context.Context, fingerprint string) error
	ReplaceAlertStatesSnapshot(ctx context.Context, states []AlertStateRecord, cycleSets []AlertCycleSetRecord) error
	AcquireFencingEpoch(ctx context.Context, scope, holder string) (int64, error)
	ReplaceAlertStatesSnapshotFenced(ctx context.Context, expectedEpoch int64, states []AlertStateRecord, cycleSets []AlertCycleSetRecord) error

	ListCycleSets(ctx context.Context) ([]AlertCycleSetRecord, error)
	UpsertCycleSet(ctx context.Context, sourceKey string, fingerprints []string) error

	ListNotifiers(ctx context.Context) ([]NotifierEntry, error)
	UpsertNotifier(ctx context.Context, n *NotifierEntry) error
	DeleteNotifier(ctx context.Context, id string) error

	ListLogSavedViews(ctx context.Context) ([]LogSavedViewRecord, error)
	UpsertLogSavedView(ctx context.Context, v *LogSavedViewRecord) error
	DeleteLogSavedView(ctx context.Context, id string) error
}

// PostgresAlertRepo 基于 PostgreSQL + SecretCipher 的 AlertRepository 实现
type PostgresAlertRepo struct {
	pg     *PostgresStore
	cipher *SecretCipher
}

// NewPostgresAlertRepo 创建 PostgreSQL 告警与通知仓库实例
func NewPostgresAlertRepo(pg *PostgresStore, cipher *SecretCipher) *PostgresAlertRepo {
	return &PostgresAlertRepo{pg: pg, cipher: cipher}
}

func (r *PostgresAlertRepo) ListSilences(ctx context.Context) ([]AlertSilenceRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, matchers_json, starts_at, ends_at, created_by, comment_text, created_at FROM alert_silences ORDER BY created_at DESC, id ASC`,
	)
	if err != nil {
		return []AlertSilenceRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AlertSilenceRecord, 0)
	for rows.Next() {
		var s AlertSilenceRecord
		var matchersJSON string
		if err := rows.Scan(&s.ID, &matchersJSON, &s.StartsAt, &s.EndsAt, &s.CreatedBy, &s.Comment, &s.CreatedAt); err != nil {
			return []AlertSilenceRecord{}, wrapDBError(err)
		}
		s.Matchers = []AlertLabelMatcher{}
		if strings.TrimSpace(matchersJSON) != "" {
			_ = json.Unmarshal([]byte(matchersJSON), &s.Matchers)
			if s.Matchers == nil {
				s.Matchers = []AlertLabelMatcher{}
			}
		}
		out = append(out, s)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAlertRepo) UpsertSilence(ctx context.Context, s *AlertSilenceRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertSilenceWithExec(qCtx, r.pg.DB(), s)
}

func (r *PostgresAlertRepo) upsertSilenceWithExec(ctx context.Context, exec sqlExecutor, s *AlertSilenceRecord) error {
	if s == nil {
		return fmt.Errorf("%w: silence cannot be nil", ErrValidation)
	}
	if strings.TrimSpace(s.ID) == "" {
		s.ID = "sil-" + uuid.NewString()[:8]
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now().UTC()
	}
	if s.Matchers == nil {
		s.Matchers = []AlertLabelMatcher{}
	}
	matchersRaw, _ := json.Marshal(s.Matchers)
	_, err := exec.ExecContext(ctx,
		`INSERT INTO alert_silences (id, matchers_json, starts_at, ends_at, created_by, comment_text, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (id) DO UPDATE SET matchers_json=EXCLUDED.matchers_json, starts_at=EXCLUDED.starts_at, ends_at=EXCLUDED.ends_at, created_by=EXCLUDED.created_by, comment_text=EXCLUDED.comment_text`,
		s.ID, string(matchersRaw), s.StartsAt.UTC(), s.EndsAt.UTC(), s.CreatedBy, s.Comment, s.CreatedAt.UTC(),
	)
	return wrapDBError(err)
}

func (r *PostgresAlertRepo) DeleteSilence(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM alert_silences WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresAlertRepo) ListAlertStates(ctx context.Context) ([]AlertStateRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT fingerprint, alert_json, first_seen, last_notified, notified, missing_since, pending_retry, delivered_channels_json, updated_at
		 FROM alert_states ORDER BY first_seen ASC, fingerprint ASC`,
	)
	if err != nil {
		return []AlertStateRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AlertStateRecord, 0)
	for rows.Next() {
		var st AlertStateRecord
		var missing sql.NullTime
		var deliveredJSON string
		if err := rows.Scan(&st.Fingerprint, &st.AlertJSON, &st.FirstSeen, &st.LastNotified, &st.Notified, &missing, &st.PendingRetry, &deliveredJSON, &st.UpdatedAt); err != nil {
			return []AlertStateRecord{}, wrapDBError(err)
		}
		if missing.Valid {
			t := missing.Time.UTC()
			st.MissingSince = &t
		}
		st.DeliveredChannels = make(map[string]time.Time)
		if strings.TrimSpace(deliveredJSON) != "" {
			_ = json.Unmarshal([]byte(deliveredJSON), &st.DeliveredChannels)
			if st.DeliveredChannels == nil {
				st.DeliveredChannels = make(map[string]time.Time)
			}
		}
		out = append(out, st)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAlertRepo) UpsertAlertState(ctx context.Context, st *AlertStateRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertAlertStateWithExec(qCtx, r.pg.DB(), st)
}

func (r *PostgresAlertRepo) upsertAlertStateWithExec(ctx context.Context, exec sqlExecutor, st *AlertStateRecord) error {
	if st == nil || strings.TrimSpace(st.Fingerprint) == "" {
		return fmt.Errorf("%w: alert fingerprint is required", ErrValidation)
	}
	if st.DeliveredChannels == nil {
		st.DeliveredChannels = make(map[string]time.Time)
	}
	deliveredRaw, _ := json.Marshal(st.DeliveredChannels)
	now := time.Now().UTC()
	st.UpdatedAt = now
	_, err := exec.ExecContext(ctx,
		`INSERT INTO alert_states (fingerprint, alert_json, first_seen, last_notified, notified, missing_since, pending_retry, delivered_channels_json, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (fingerprint) DO UPDATE SET alert_json=EXCLUDED.alert_json, first_seen=EXCLUDED.first_seen, last_notified=EXCLUDED.last_notified, notified=EXCLUDED.notified, missing_since=EXCLUDED.missing_since, pending_retry=EXCLUDED.pending_retry, delivered_channels_json=EXCLUDED.delivered_channels_json, updated_at=EXCLUDED.updated_at`,
		st.Fingerprint, st.AlertJSON, nonZeroTime(st.FirstSeen, now), nonZeroTime(st.LastNotified, now),
		st.Notified, st.MissingSince, st.PendingRetry, string(deliveredRaw), now,
	)
	return wrapDBError(err)
}

func (r *PostgresAlertRepo) DeleteAlertState(ctx context.Context, fingerprint string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM alert_states WHERE fingerprint = $1`, strings.TrimSpace(fingerprint))
	return wrapDBError(err)
}

func (r *PostgresAlertRepo) DeleteAlertStateByKey(ctx context.Context, fingerprint string) error {
	return r.DeleteAlertState(ctx, fingerprint)
}

func (r *PostgresAlertRepo) AcquireFencingEpoch(ctx context.Context, scope, holder string) (int64, error) {
	trimmedScope := strings.TrimSpace(scope)
	if trimmedScope == "" {
		return 0, fmt.Errorf("%w: fencing scope is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var epoch int64
	if err := r.pg.DB().QueryRowContext(qCtx,
		`INSERT INTO ha_fencing_epochs (scope, epoch, holder, updated_at)
		 VALUES ($1, 1, $2, $3)
		 ON CONFLICT (scope) DO UPDATE SET epoch = ha_fencing_epochs.epoch + 1, holder = EXCLUDED.holder, updated_at = EXCLUDED.updated_at
		 RETURNING epoch`,
		trimmedScope, strings.TrimSpace(holder), time.Now().UTC(),
	).Scan(&epoch); err != nil {
		return 0, wrapDBError(err)
	}
	return epoch, nil
}

func (r *PostgresAlertRepo) ReplaceAlertStatesSnapshot(ctx context.Context, states []AlertStateRecord, cycleSets []AlertCycleSetRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceAlertStatesSnapshotTx(qCtx, tx, states, cycleSets); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *PostgresAlertRepo) ReplaceAlertStatesSnapshotFenced(ctx context.Context, expectedEpoch int64, states []AlertStateRecord, cycleSets []AlertCycleSetRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var dbEpoch int64
	err = tx.QueryRowContext(qCtx, `SELECT epoch FROM ha_fencing_epochs WHERE scope = 'leader' FOR UPDATE`).Scan(&dbEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrFencingStale
	}
	if err != nil {
		return wrapDBError(err)
	}
	if expectedEpoch <= 0 || dbEpoch != expectedEpoch {
		return ErrFencingStale
	}
	if err := replaceAlertStatesSnapshotTx(qCtx, tx, states, cycleSets); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceAlertStatesSnapshotTx(ctx context.Context, tx *sql.Tx, states []AlertStateRecord, cycleSets []AlertCycleSetRecord) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM alert_states`); err != nil {
		return wrapDBError(err)
	}
	now := time.Now().UTC()
	for _, st := range states {
		delivered := st.DeliveredChannels
		if delivered == nil {
			delivered = make(map[string]time.Time)
		}
		deliveredRaw, _ := json.Marshal(delivered)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO alert_states (fingerprint, alert_json, first_seen, last_notified, notified, missing_since, pending_retry, delivered_channels_json, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			st.Fingerprint, st.AlertJSON, nonZeroTime(st.FirstSeen, now), nonZeroTime(st.LastNotified, now),
			st.Notified, st.MissingSince, st.PendingRetry, string(deliveredRaw), now,
		); err != nil {
			return wrapDBError(err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM alert_cycle_sets`); err != nil {
		return wrapDBError(err)
	}
	for _, cs := range cycleSets {
		fps := nonNilStrings(cs.Fingerprints)
		fpsRaw, _ := json.Marshal(fps)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO alert_cycle_sets (source_key, fingerprints_json, updated_at) VALUES ($1, $2, $3)`,
			cs.SourceKey, string(fpsRaw), now,
		); err != nil {
			return wrapDBError(err)
		}
	}
	return nil
}

func (r *PostgresAlertRepo) ListCycleSets(ctx context.Context) ([]AlertCycleSetRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, `SELECT source_key, fingerprints_json, updated_at FROM alert_cycle_sets ORDER BY source_key ASC`)
	if err != nil {
		return []AlertCycleSetRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AlertCycleSetRecord, 0)
	for rows.Next() {
		var cs AlertCycleSetRecord
		var fpJSON string
		if err := rows.Scan(&cs.SourceKey, &fpJSON, &cs.UpdatedAt); err != nil {
			return []AlertCycleSetRecord{}, wrapDBError(err)
		}
		cs.Fingerprints = []string{}
		if strings.TrimSpace(fpJSON) != "" {
			_ = json.Unmarshal([]byte(fpJSON), &cs.Fingerprints)
			if cs.Fingerprints == nil {
				cs.Fingerprints = []string{}
			}
		}
		out = append(out, cs)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAlertRepo) UpsertCycleSet(ctx context.Context, sourceKey string, fingerprints []string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertCycleSetWithExec(qCtx, r.pg.DB(), sourceKey, fingerprints)
}

func (r *PostgresAlertRepo) upsertCycleSetWithExec(ctx context.Context, exec sqlExecutor, sourceKey string, fingerprints []string) error {
	k := strings.TrimSpace(sourceKey)
	if k == "" {
		return fmt.Errorf("%w: source_key cannot be empty", ErrValidation)
	}
	fpRaw, _ := json.Marshal(nonNilStrings(fingerprints))
	_, err := exec.ExecContext(ctx,
		`INSERT INTO alert_cycle_sets (source_key, fingerprints_json, updated_at) VALUES ($1, $2, $3)
		 ON CONFLICT (source_key) DO UPDATE SET fingerprints_json=EXCLUDED.fingerprints_json, updated_at=EXCLUDED.updated_at`,
		k, string(fpRaw), time.Now().UTC(),
	)
	return wrapDBError(err)
}

func (r *PostgresAlertRepo) ListNotifiers(ctx context.Context) ([]NotifierEntry, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, notifier_type, url_enc, remark, created_at FROM notifiers ORDER BY created_at ASC, id ASC`,
	)
	if err != nil {
		return []NotifierEntry{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]NotifierEntry, 0)
	for rows.Next() {
		var n NotifierEntry
		var urlEnc string
		var createdAt time.Time
		if err := rows.Scan(&n.ID, &n.Type, &urlEnc, &n.Remark, &createdAt); err != nil {
			return []NotifierEntry{}, wrapDBError(err)
		}
		if urlEnc != "" {
			if r.cipher == nil {
				return []NotifierEntry{}, ErrSecretKeyMissing
			}
			u, _, derr := r.cipher.DecryptCompat(urlEnc)
			if derr != nil {
				return []NotifierEntry{}, derr
			}
			n.URL = u
		} else {
			n.URL = urlEnc
		}
		n.CreatedAt = formatRFC3339UTC(createdAt)
		out = append(out, n)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAlertRepo) UpsertNotifier(ctx context.Context, n *NotifierEntry) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertNotifierWithExec(qCtx, r.pg.DB(), n)
}

func (r *PostgresAlertRepo) upsertNotifierWithExec(ctx context.Context, exec sqlExecutor, n *NotifierEntry) error {
	if n == nil || strings.TrimSpace(n.Type) == "" || strings.TrimSpace(n.URL) == "" {
		return fmt.Errorf("%w: notifier type and url are required", ErrValidation)
	}
	if strings.TrimSpace(n.ID) == "" {
		n.ID = "n-" + uuid.NewString()[:8]
	}
	if r.cipher == nil {
		return ErrSecretKeyMissing
	}
	urlEnc, err := r.cipher.EncryptIfPlain(n.URL)
	if err != nil {
		return err
	}
	createdAt := parseFlexibleTime(n.CreatedAt)
	_, err = exec.ExecContext(ctx,
		`INSERT INTO notifiers (id, notifier_type, url_enc, remark, created_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (id) DO UPDATE SET notifier_type=EXCLUDED.notifier_type, url_enc=EXCLUDED.url_enc, remark=EXCLUDED.remark`,
		n.ID, strings.TrimSpace(n.Type), urlEnc, strings.TrimSpace(n.Remark), createdAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	n.CreatedAt = formatRFC3339UTC(createdAt)
	return nil
}

func (r *PostgresAlertRepo) DeleteNotifier(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM notifiers WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func (r *PostgresAlertRepo) ListLogSavedViews(ctx context.Context) ([]LogSavedViewRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, name, description, query, time_range, view_mode, columns_json, builtin, updated_by, updated_at FROM log_saved_views ORDER BY builtin DESC, updated_at DESC, id ASC`,
	)
	if err != nil {
		return []LogSavedViewRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]LogSavedViewRecord, 0)
	for rows.Next() {
		var v LogSavedViewRecord
		var colsJSON string
		var updatedAt time.Time
		if err := rows.Scan(&v.ID, &v.Name, &v.Description, &v.Query, &v.TimeRange, &v.ViewMode, &colsJSON, &v.Builtin, &v.UpdatedBy, &updatedAt); err != nil {
			return []LogSavedViewRecord{}, wrapDBError(err)
		}
		v.Columns = []string{}
		if strings.TrimSpace(colsJSON) != "" {
			_ = json.Unmarshal([]byte(colsJSON), &v.Columns)
			if v.Columns == nil {
				v.Columns = []string{}
			}
		}
		v.UpdatedAt = formatRFC3339UTC(updatedAt)
		out = append(out, v)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAlertRepo) UpsertLogSavedView(ctx context.Context, v *LogSavedViewRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertLogSavedViewWithExec(qCtx, r.pg.DB(), v)
}

func (r *PostgresAlertRepo) upsertLogSavedViewWithExec(ctx context.Context, exec sqlExecutor, v *LogSavedViewRecord) error {
	if v == nil || strings.TrimSpace(v.Name) == "" {
		return fmt.Errorf("%w: log saved view name is required", ErrValidation)
	}
	if strings.TrimSpace(v.ID) == "" {
		v.ID = "view-" + uuid.NewString()[:8]
	}
	if strings.TrimSpace(v.TimeRange) == "" {
		v.TimeRange = "15m"
	}
	if strings.TrimSpace(v.ViewMode) == "" {
		v.ViewMode = "list"
	}
	v.Columns = nonNilStrings(v.Columns)
	colsRaw, _ := json.Marshal(v.Columns)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(v.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(v.UpdatedAt)
	}
	_, err := exec.ExecContext(ctx,
		`INSERT INTO log_saved_views (id, name, description, query, time_range, view_mode, columns_json, builtin, updated_by, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, description=EXCLUDED.description, query=EXCLUDED.query, time_range=EXCLUDED.time_range, view_mode=EXCLUDED.view_mode, columns_json=EXCLUDED.columns_json, updated_by=EXCLUDED.updated_by, updated_at=EXCLUDED.updated_at`,
		v.ID, strings.TrimSpace(v.Name), v.Description, v.Query, v.TimeRange, v.ViewMode, string(colsRaw), v.Builtin, v.UpdatedBy, updatedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	v.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

func (r *PostgresAlertRepo) DeleteLogSavedView(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM log_saved_views WHERE id = $1 AND builtin = FALSE`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

func nonZeroTime(t, fallback time.Time) time.Time {
	if t.IsZero() {
		return fallback.UTC()
	}
	return t.UTC()
}
