package store

import (
	"context"
	"database/sql"
	"errors"
)

type MemorySessionPolicy struct {
	Disabled bool  `json:"memory_disabled"`
	Revision int64 `json:"policy_revision"`
}

const memoryPreferenceColumns = `dream_enabled,memory_auto_write,post_turn_extract_enabled,
 auto_memory_enabled,hygiene_enabled,memory_revision`

// ApplyMemoryPatch keeps legacy flags readable but never grants a new capability from a legacy PATCH.
func (p *PersonalMemoryPreferences) ApplyMemoryPatch(m PersonalMemoryPreferencesPatch) error {
	if m.ExpectedRevision > 0 && m.ExpectedRevision != p.Revision {
		return ErrConflict
	}
	if m.DreamEnabled != nil {
		p.DreamEnabled = *m.DreamEnabled
		if !p.DreamEnabled {
			p.HygieneEnabled = false
		}
	}
	if m.PostTurnExtractEnabled != nil {
		p.PostTurnExtractEnabled = *m.PostTurnExtractEnabled
	}
	if m.MemoryAutoWrite != nil {
		p.MemoryAutoWrite = *m.MemoryAutoWrite
	}
	if !p.MemoryAutoWrite || !p.PostTurnExtractEnabled {
		p.AutoMemoryEnabled = false
	}
	if m.AutoMemoryEnabled != nil {
		p.AutoMemoryEnabled = *m.AutoMemoryEnabled
		p.MemoryAutoWrite = p.AutoMemoryEnabled
		p.PostTurnExtractEnabled = p.AutoMemoryEnabled
	}
	if m.HygieneEnabled != nil {
		p.HygieneEnabled = *m.HygieneEnabled
		p.DreamEnabled = false
	}
	p.Revision++
	return nil
}

func lockMemoryPrefs(ctx context.Context, tx *sql.Tx, uid string) (p PersonalMemoryPreferences, err error) {
	if _, err = tx.ExecContext(ctx, `INSERT INTO user_ai_preferences(user_id,updated_at) VALUES($1,NOW()) ON CONFLICT DO NOTHING`, uid); err != nil {
		return p, wrapDBError(err)
	}
	err = tx.QueryRowContext(ctx, `SELECT `+memoryPreferenceColumns+` FROM user_ai_preferences WHERE user_id=$1 FOR UPDATE`, uid).Scan(&p.DreamEnabled, &p.MemoryAutoWrite, &p.PostTurnExtractEnabled, &p.AutoMemoryEnabled, &p.HygieneEnabled, &p.Revision)
	return p, wrapDBError(err)
}
func lockMemorySession(ctx context.Context, tx *sql.Tx, uid, sid string) (p MemorySessionPolicy, err error) {
	if _, err = tx.ExecContext(ctx, `INSERT INTO agent_memory_session_policies(session_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, sid, uid); err != nil {
		return p, wrapDBError(err)
	}
	err = tx.QueryRowContext(ctx, `SELECT memory_disabled,policy_revision FROM agent_memory_session_policies WHERE session_id=$1 AND user_id=$2 FOR UPDATE`, sid, uid).Scan(&p.Disabled, &p.Revision)
	return p, wrapDBError(err)
}

// CheckMemoryV4PolicyTx serializes the final mutation with preference and policy changes, including first use.
func CheckMemoryV4PolicyTx(ctx context.Context, tx *sql.Tx, uid, sid string, policyRevision, preferenceRevision int64) error {
	if policyRevision > 0 {
		p, err := lockMemorySession(ctx, tx, uid, sid)
		if err != nil {
			return err
		}
		if p.Disabled || p.Revision != policyRevision {
			return ErrConflict
		}
	}
	if preferenceRevision > 0 {
		prefs, err := lockMemoryPrefs(ctx, tx, uid)
		if err != nil {
			return err
		}
		if prefs.Revision != preferenceRevision {
			return ErrConflict
		}
	}
	return ctx.Err()
}

func (r *PostgresAgentMemoryInboxRepo) MemoryPolicy(ctx context.Context, uid, sid string, disabled *bool, expected int64) (p MemorySessionPolicy, err error) {
	ctx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if disabled == nil {
		err = r.pg.DB().QueryRowContext(ctx, `SELECT memory_disabled,policy_revision FROM agent_memory_session_policies WHERE session_id=$1 AND user_id=$2`, sid, uid).Scan(&p.Disabled, &p.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return MemorySessionPolicy{Revision: 1}, nil
		}
		return p, wrapDBError(err)
	}
	tx, err := r.pg.DB().BeginTx(ctx, nil)
	if err != nil {
		return p, wrapDBError(err)
	}
	defer tx.Rollback()
	p, err = lockMemorySession(ctx, tx, uid, sid)
	if err != nil {
		return p, err
	}
	if expected > 0 && expected != p.Revision {
		return p, ErrConflict
	}
	if p.Disabled != *disabled {
		p.Disabled = *disabled
		p.Revision++
		if _, err = tx.ExecContext(ctx, `UPDATE agent_memory_session_policies SET memory_disabled=$3,policy_revision=$4 WHERE session_id=$1 AND user_id=$2`, sid, uid, p.Disabled, p.Revision); err != nil {
			return p, wrapDBError(err)
		}
	}
	return p, wrapDBError(tx.Commit())
}
