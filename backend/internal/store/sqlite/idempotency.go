package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

const (
	defaultIdemLimit = 100
	maxIdemLimit     = 1000

	idemColumns = `idem_key, user_id, tool, state, started_at, finished_at, result, suspended, settle_until`
)

func scanIdem(row scanner) (store.IdemRecord, error) {
	var r store.IdemRecord
	var state, result string
	var started int64
	var finished sql.NullInt64
	var suspended, settle int64
	if err := row.Scan(&r.Key, &r.UserID, &r.Tool, &state, &started, &finished, &result, &suspended, &settle); err != nil {
		return store.IdemRecord{}, err
	}
	r.State = store.IdemState(state)
	r.Suspended = suspended != 0
	if settle != 0 {
		r.SettleUntil = fromMS(settle)
	}
	r.StartedAt = fromMS(started)
	if finished.Valid {
		f := fromMS(finished.Int64)
		r.FinishedAt = &f
	}
	if result != "" {
		r.Result = json.RawMessage(result)
	}
	return r, nil
}

// BeginIdempotent implements store.Tx.
func (t *tx) BeginIdempotent(rec store.IdemRecord) (*store.IdemRecord, error) {
	if rec.Key == "" || rec.UserID == "" || rec.Tool == "" {
		return nil, store.Invalid("an idempotency record needs a key, a user id and a tool")
	}
	res, err := t.q.ExecContext(t.ctx,
		`INSERT INTO idempotency(idem_key, user_id, tool, state, started_at, result)
		 VALUES(?, ?, ?, 'started', ?, '')
		 ON CONFLICT(idem_key) DO NOTHING`, rec.Key, rec.UserID, rec.Tool, ms(t.now()))
	if isForeignKey(err) {
		return nil, fmt.Errorf("%w: user", store.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: begin idempotent call: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil, nil
	}
	existing, err := scanIdem(t.q.QueryRowContext(t.ctx,
		`SELECT `+idemColumns+` FROM idempotency WHERE idem_key = ?`, rec.Key))
	if err != nil {
		return nil, err
	}
	if existing.UserID != rec.UserID {
		return nil, fmt.Errorf("%w: the idempotency key belongs to another user", store.ErrConflict)
	}
	return &existing, nil
}

// FinishIdempotent implements store.Tx.
func (t *tx) FinishIdempotent(userID, key string, state store.IdemState, result json.RawMessage) error {
	if state != store.IdemDone && state != store.IdemFailed {
		return store.Invalid("an idempotency record finishes as done or failed, got %q", state)
	}
	if len(result) > 0 && !json.Valid(result) {
		return store.Invalid("the idempotency result must be valid JSON")
	}
	res, err := t.q.ExecContext(t.ctx,
		`UPDATE idempotency SET state = ?, finished_at = ?, suspended = 0, settle_until = 0,
		     result = CASE WHEN ? = '' THEN result ELSE ? END
		 WHERE idem_key = ? AND user_id = ? AND state = 'started'`,
		string(state), ms(t.now()), string(result), string(result), key, userID)
	if err != nil {
		return fmt.Errorf("sqlite: finish idempotent call: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		cur, err := t.GetIdempotent(userID, key)
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: the idempotency record is %s", store.ErrConflict, cur.State)
	}
	return nil
}

// SuspendIdempotent implements store.Tx.
func (t *tx) SuspendIdempotent(userID, key string, result json.RawMessage) error {
	if len(result) == 0 || !json.Valid(result) {
		return store.Invalid("the partial result must be valid JSON")
	}
	return t.markIdem(userID, key, `UPDATE idempotency SET suspended = 1, result = ?
		 WHERE idem_key = ? AND user_id = ? AND state = 'started'`, string(result), key, userID)
}

// NoteIdempotent implements store.Tx.
func (t *tx) NoteIdempotent(userID, key string, result json.RawMessage) error {
	if len(result) == 0 || !json.Valid(result) {
		return store.Invalid("the partial result must be valid JSON")
	}
	return t.markIdem(userID, key, `UPDATE idempotency SET result = ?
		 WHERE idem_key = ? AND user_id = ? AND state = 'started'`, string(result), key, userID)
}

// ResumeIdempotent implements store.Tx.
func (t *tx) ResumeIdempotent(userID, key string) error {
	return t.markIdem(userID, key, `UPDATE idempotency SET suspended = 0, settle_until = 0, started_at = ?
		 WHERE idem_key = ? AND user_id = ? AND state = 'started' AND suspended = 1`, ms(t.now()), key, userID)
}

// DeferIdempotent implements store.Tx.
func (t *tx) DeferIdempotent(userID, key string, until time.Time) error {
	var v int64
	if !until.IsZero() {
		v = ms(until)
	}
	return t.markIdem(userID, key, `UPDATE idempotency SET settle_until = ?
		 WHERE idem_key = ? AND user_id = ? AND state = 'started'`, v, key, userID)
}

// markIdem runs an update of one record; no row is ErrNotFound or
// ErrConflict.
func (t *tx) markIdem(userID, key, query string, args ...any) error {
	res, err := t.q.ExecContext(t.ctx, query, args...)
	if err != nil {
		return fmt.Errorf("sqlite: update idempotent call: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		cur, err := t.GetIdempotent(userID, key)
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: the idempotency record is %s (suspended %v)", store.ErrConflict, cur.State, cur.Suspended)
	}
	return nil
}

// GetIdempotent implements store.Tx.
func (t *tx) GetIdempotent(userID, key string) (store.IdemRecord, error) {
	r, err := scanIdem(t.q.QueryRowContext(t.ctx,
		`SELECT `+idemColumns+` FROM idempotency WHERE idem_key = ? AND user_id = ?`, key, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return store.IdemRecord{}, store.ErrNotFound
	}
	return r, err
}

// ListStartedIdempotent implements store.Tx.
func (t *tx) ListStartedIdempotent(olderThan time.Time, limit int) ([]store.IdemRecord, error) {
	return t.listIdem(
		`SELECT `+idemColumns+` FROM idempotency WHERE state = 'started' AND started_at <= ?
		 ORDER BY started_at, idem_key LIMIT ?`, olderThan, limit)
}

// ListStartedIdempotentOfEndedJobs implements store.Tx. The job id is the
// key's prefix before the first ":" (the whole key if it has none), matched
// against the record user's jobs only.
func (t *tx) ListStartedIdempotentOfEndedJobs(olderThan, endedBefore time.Time, limit int) ([]store.IdemRecord, error) {
	return t.listIdem(
		`SELECT i.idem_key, i.user_id, i.tool, i.state, i.started_at, i.finished_at, i.result, i.suspended, i.settle_until
		 FROM idempotency i
		 LEFT JOIN jobs j ON j.user_id = i.user_id AND j.id = CASE
		     WHEN instr(i.idem_key, ':') > 0 THEN substr(i.idem_key, 1, instr(i.idem_key, ':') - 1)
		     ELSE i.idem_key END
		 WHERE i.state = 'started' AND i.started_at <= ?
		   AND (j.id IS NULL OR (j.state IN `+terminalJobStates+` AND j.ended_at <= ?))
		 ORDER BY i.started_at, i.idem_key LIMIT ?`, olderThan, limit, ms(endedBefore))
}

// listIdem runs query with ms(olderThan), then extra (placed before the
// limit), then the capped limit as its arguments.
func (t *tx) listIdem(query string, olderThan time.Time, limit int, extra ...any) ([]store.IdemRecord, error) {
	if limit <= 0 {
		limit = defaultIdemLimit
	}
	if limit > maxIdemLimit {
		limit = maxIdemLimit
	}
	args := append(append([]any{ms(olderThan)}, extra...), limit)
	rows, err := t.q.QueryContext(t.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.IdemRecord
	for rows.Next() {
		r, err := scanIdem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
