package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (r *PostgresIAMRepo) CreateSession(ctx context.Context, sess *SessionRecord) error {
	if sess == nil || strings.TrimSpace(sess.UserID) == "" || strings.TrimSpace(sess.TokenHash) == "" {
		return fmt.Errorf("%w: user_id and token_hash are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	now := time.Now().UTC()
	if strings.TrimSpace(sess.ID) == "" {
		sess.ID = "sess-" + uuid.NewString()[:8]
	}
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	if sess.LastSeenAt.IsZero() {
		sess.LastSeenAt = now
	}
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO sessions (id, user_id, token_hash, client_ip, user_agent, expires_at, last_seen_at, revoked_at, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, NULL, $8)`,
		sess.ID, sess.UserID, sess.TokenHash, sess.ClientIP, sess.UserAgent, sess.ExpiresAt.UTC(), sess.LastSeenAt.UTC(), sess.CreatedAt.UTC(),
	)
	return wrapDBError(err)
}

func scanSessionRecord(row interface{ Scan(dest ...any) error }) (*SessionRecord, error) {
	var s SessionRecord
	var revoked sql.NullTime
	if err := row.Scan(&s.ID, &s.UserID, &s.TokenHash, &s.ClientIP, &s.UserAgent, &s.ExpiresAt, &s.LastSeenAt, &revoked, &s.CreatedAt); err != nil {
		return nil, wrapDBError(err)
	}
	if revoked.Valid {
		t := revoked.Time.UTC()
		s.RevokedAt = &t
	}
	return &s, nil
}

func (r *PostgresIAMRepo) GetSessionByID(ctx context.Context, id string) (*SessionRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanSessionRecord(r.pg.DB().QueryRowContext(qCtx,
		`SELECT id, user_id, token_hash, client_ip, user_agent, expires_at, last_seen_at, revoked_at, created_at
		 FROM sessions WHERE id = $1`,
		strings.TrimSpace(id),
	))
}

func (r *PostgresIAMRepo) GetSessionByTokenHash(ctx context.Context, tokenHash string) (*SessionRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanSessionRecord(r.pg.DB().QueryRowContext(qCtx,
		`SELECT id, user_id, token_hash, client_ip, user_agent, expires_at, last_seen_at, revoked_at, created_at
		 FROM sessions WHERE token_hash = $1`,
		strings.TrimSpace(tokenHash),
	))
}

func (r *PostgresIAMRepo) ListUserSessions(ctx context.Context, userID, currentSessionID string) ([]SessionRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, user_id, client_ip, user_agent, expires_at, last_seen_at, revoked_at, created_at
		 FROM sessions
		 WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > $2
		 ORDER BY last_seen_at DESC`,
		strings.TrimSpace(userID), time.Now().UTC(),
	)
	if err != nil {
		return []SessionRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]SessionRecord, 0)
	for rows.Next() {
		var s SessionRecord
		var revoked sql.NullTime
		if err := rows.Scan(&s.ID, &s.UserID, &s.ClientIP, &s.UserAgent, &s.ExpiresAt, &s.LastSeenAt, &revoked, &s.CreatedAt); err != nil {
			return []SessionRecord{}, wrapDBError(err)
		}
		if revoked.Valid {
			t := revoked.Time.UTC()
			s.RevokedAt = &t
		}
		s.Current = currentSessionID != "" && s.ID == currentSessionID
		out = append(out, s)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresIAMRepo) TouchSession(ctx context.Context, sessionID string, at time.Time) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := r.pg.DB().ExecContext(qCtx, `UPDATE sessions SET last_seen_at = $1 WHERE id = $2`, at.UTC(), strings.TrimSpace(sessionID))
	return wrapDBError(err)
}

func (r *PostgresIAMRepo) RevokeSession(ctx context.Context, sessionID, userID string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	now := time.Now().UTC()
	var res sql.Result
	var err error
	if strings.TrimSpace(userID) != "" {
		res, err = r.pg.DB().ExecContext(qCtx,
			`UPDATE sessions SET revoked_at = $1 WHERE id = $2 AND user_id = $3 AND revoked_at IS NULL`,
			now, strings.TrimSpace(sessionID), strings.TrimSpace(userID),
		)
	} else {
		res, err = r.pg.DB().ExecContext(qCtx,
			`UPDATE sessions SET revoked_at = $1 WHERE id = $2 AND revoked_at IS NULL`,
			now, strings.TrimSpace(sessionID),
		)
	}
	return checkRowsAffected(res, err)
}

func (r *PostgresIAMRepo) RevokeUserSessions(ctx context.Context, userID string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE sessions SET revoked_at = $1 WHERE user_id = $2 AND revoked_at IS NULL`,
		time.Now().UTC(), strings.TrimSpace(userID),
	)
	return wrapDBError(err)
}

func (r *PostgresIAMRepo) DeleteExpiredSessions(ctx context.Context, now, revokedBefore time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM sessions WHERE expires_at < $1 OR (revoked_at IS NOT NULL AND revoked_at < $2)`,
		now.UTC(), revokedBefore.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}

func (r *PostgresIAMRepo) CreateAPIToken(ctx context.Context, tok *APITokenRecord) error {
	if tok == nil || strings.TrimSpace(tok.UserID) == "" || strings.TrimSpace(tok.TokenHash) == "" {
		return fmt.Errorf("%w: user_id and token_hash are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	now := time.Now().UTC()
	if strings.TrimSpace(tok.ID) == "" {
		tok.ID = "pat-" + uuid.NewString()[:8]
	}
	if tok.CreatedAt.IsZero() {
		tok.CreatedAt = now
	}
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO api_tokens (id, user_id, name, token_prefix, token_hash, expires_at, last_used_at, revoked_at, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, NULL, NULL, $7)`,
		tok.ID, tok.UserID, strings.TrimSpace(tok.Name), tok.TokenPrefix, tok.TokenHash, tok.ExpiresAt, tok.CreatedAt.UTC(),
	)
	return wrapDBError(err)
}

func scanAPITokenRecord(row interface{ Scan(dest ...any) error }) (*APITokenRecord, error) {
	var t APITokenRecord
	var expiresAt, lastUsed, revoked sql.NullTime
	if err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenPrefix, &t.TokenHash, &expiresAt, &lastUsed, &revoked, &t.CreatedAt); err != nil {
		return nil, wrapDBError(err)
	}
	scanTokenTimestamps(&t, expiresAt, lastUsed, revoked)
	return &t, nil
}

func (r *PostgresIAMRepo) GetAPITokenByID(ctx context.Context, id string) (*APITokenRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanAPITokenRecord(r.pg.DB().QueryRowContext(qCtx,
		`SELECT id, user_id, name, token_prefix, token_hash, expires_at, last_used_at, revoked_at, created_at
		 FROM api_tokens WHERE id = $1`,
		strings.TrimSpace(id),
	))
}

func (r *PostgresIAMRepo) GetAPITokenByHash(ctx context.Context, tokenHash string) (*APITokenRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanAPITokenRecord(r.pg.DB().QueryRowContext(qCtx,
		`SELECT id, user_id, name, token_prefix, token_hash, expires_at, last_used_at, revoked_at, created_at
		 FROM api_tokens WHERE token_hash = $1`,
		strings.TrimSpace(tokenHash),
	))
}

func (r *PostgresIAMRepo) ListAPITokens(ctx context.Context, userID string) ([]APITokenRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT id, user_id, name, token_prefix, expires_at, last_used_at, revoked_at, created_at
		 FROM api_tokens WHERE user_id = $1 AND revoked_at IS NULL ORDER BY created_at DESC`,
		strings.TrimSpace(userID),
	)
	if err != nil {
		return []APITokenRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]APITokenRecord, 0)
	for rows.Next() {
		var t APITokenRecord
		var expiresAt, lastUsed, revoked sql.NullTime
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenPrefix, &expiresAt, &lastUsed, &revoked, &t.CreatedAt); err != nil {
			return []APITokenRecord{}, wrapDBError(err)
		}
		scanTokenTimestamps(&t, expiresAt, lastUsed, revoked)
		out = append(out, t)
	}
	return out, wrapDBError(rows.Err())
}

func scanTokenTimestamps(t *APITokenRecord, expiresAt, lastUsed, revoked sql.NullTime) {
	if expiresAt.Valid {
		v := expiresAt.Time.UTC()
		t.ExpiresAt = &v
	}
	if lastUsed.Valid {
		v := lastUsed.Time.UTC()
		t.LastUsedAt = &v
	}
	if revoked.Valid {
		v := revoked.Time.UTC()
		t.RevokedAt = &v
	}
}

func (r *PostgresIAMRepo) TouchAPIToken(ctx context.Context, id string, at time.Time) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := r.pg.DB().ExecContext(qCtx, `UPDATE api_tokens SET last_used_at = $1 WHERE id = $2`, at.UTC(), strings.TrimSpace(id))
	return wrapDBError(err)
}

func (r *PostgresIAMRepo) RevokeAPIToken(ctx context.Context, id, userID string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE api_tokens SET revoked_at = $1 WHERE id = $2 AND user_id = $3 AND revoked_at IS NULL`,
		time.Now().UTC(), strings.TrimSpace(id), strings.TrimSpace(userID),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresIAMRepo) DeleteExpiredAPITokens(ctx context.Context, now, revokedBefore time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM api_tokens WHERE (expires_at IS NOT NULL AND expires_at < $1) OR (revoked_at IS NOT NULL AND revoked_at < $2)`,
		now.UTC(), revokedBefore.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}
