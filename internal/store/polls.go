package store

import (
	"database/sql"
	"errors"
	"time"
)

// MaxSeen is how many item hashes a poll keeps per workflow, unless its
// latest response held more: then it keeps every one of those.
const MaxSeen = 1000

// PollSeen notes the items one poll returned that were seen before and
// returns the others, in order, without marking them: the caller marks
// each with MarkSeen once its run has fired, so one that cannot fire now
// is offered again. On a workflow's first poll it marks them all and
// returns none, so adding a workflow does not flood. key is the workflow's
// key expression, "" for none: the hashes of one say nothing about those of
// another, so a poll after it changed counts as a first poll too.
func (d *DB) PollSeen(workflow, key string, hashes []string, now time.Time) ([]string, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	at := formatTime(now)
	var had string
	err = tx.QueryRow(`SELECT key_expr FROM polls WHERE workflow = ?`, workflow).Scan(&had)
	primed := err == nil && had == key
	if err == nil && !primed {
		if _, err := tx.Exec(`DELETE FROM poll_seen WHERE workflow = ?`, workflow); err != nil {
			return nil, err
		}
	}
	if !primed && (err == nil || errors.Is(err, sql.ErrNoRows)) {
		_, err = tx.Exec(`INSERT INTO polls (workflow, first_poll, key_expr) VALUES (?, ?, ?)
			ON CONFLICT (workflow) DO UPDATE SET first_poll = excluded.first_poll, key_expr = excluded.key_expr`, workflow, at, key)
	}
	if err != nil {
		return nil, err
	}
	var fresh []string
	for _, h := range hashes {
		res, err := tx.Exec(`UPDATE poll_seen SET seen = ? WHERE workflow = ? AND item = ?`, at, workflow, h)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		if primed {
			if !contains(fresh, h) {
				fresh = append(fresh, h)
			}
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO poll_seen (workflow, item, seen) VALUES (?, ?, ?)`, workflow, h, at); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`DELETE FROM poll_seen WHERE workflow = ? AND item NOT IN
		(SELECT item FROM poll_seen WHERE workflow = ? ORDER BY seen DESC LIMIT ?)`,
		workflow, workflow, max(MaxSeen, len(hashes))); err != nil {
		return nil, err
	}
	return fresh, tx.Commit()
}

// MarkSeen marks one item's hash seen, once its run has fired.
func (d *DB) MarkSeen(workflow, hash string, now time.Time) error {
	_, err := d.db.Exec(`INSERT INTO poll_seen (workflow, item, seen) VALUES (?, ?, ?)
		ON CONFLICT (workflow, item) DO UPDATE SET seen = excluded.seen`, workflow, hash, formatTime(now))
	return err
}

// PrunePollSeen keeps at most max(MaxSeen, keep) most recently seen item
// hashes for workflow.
func (d *DB) PrunePollSeen(workflow string, keep int) error {
	_, err := d.db.Exec(`DELETE FROM poll_seen WHERE workflow = ? AND item NOT IN
		(SELECT item FROM poll_seen WHERE workflow = ? ORDER BY seen DESC LIMIT ?)`,
		workflow, workflow, max(MaxSeen, keep))
	return err
}

// PollCursor returns the persisted cursor value for a cursor-based poll
// workflow, or ("", false, nil) if none has been saved yet or if the
// workflow's cursor expression changed.
func (d *DB) PollCursor(workflow, cursorExpr string) (string, bool, error) {
	var val, hadExpr string
	var set int
	err := d.db.QueryRow(
		`SELECT cursor_value, cursor_set, cursor_expr FROM polls WHERE workflow = ?`,
		workflow,
	).Scan(&val, &set, &hadExpr)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if set == 0 || hadExpr != cursorExpr {
		return "", false, nil
	}
	return val, true, nil
}

// SetPollCursor persists the cursor value for a cursor-based poll workflow
// and clears any saved page offset from the previous cursor.
func (d *DB) SetPollCursor(workflow, cursorExpr, value string, now time.Time) error {
	at := formatTime(now)
	_, err := d.db.Exec(
		`INSERT INTO polls (workflow, first_poll, key_expr, cursor_value, cursor_set, cursor_expr, cursor_offset, cursor_offset_for)
		 VALUES (?, ?, '', ?, 1, ?, 0, '')
		 ON CONFLICT (workflow) DO UPDATE SET
		   cursor_value      = excluded.cursor_value,
		   cursor_set        = 1,
		   cursor_expr       = excluded.cursor_expr,
		   cursor_offset     = 0,
		   cursor_offset_for = ''`,
		workflow, at, value, cursorExpr,
	)
	return err
}

// PollCursorOffset returns how many leading items of the page for cur have
// already fired for a response-only cursor poll without a key expression.
// Returns 0 if no offset is recorded, cursor_expr changed, or the stored
// offset belongs to a different cursor value.
func (d *DB) PollCursorOffset(workflow, cursorExpr, cur string) (int, error) {
	var hadExpr, offsetFor string
	var offset int
	err := d.db.QueryRow(
		`SELECT cursor_expr, cursor_offset, cursor_offset_for FROM polls WHERE workflow = ?`,
		workflow,
	).Scan(&hadExpr, &offset, &offsetFor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if hadExpr != cursorExpr || offsetFor != cur || offset < 0 {
		return 0, nil
	}
	return offset, nil
}

// SetPollCursorOffset records how many leading items of cur's page have fired
// so a refetch of the same cursor skips them and continues with the rest.
func (d *DB) SetPollCursorOffset(workflow, cursorExpr, cur string, offset int, now time.Time) error {
	at := formatTime(now)
	_, err := d.db.Exec(
		`INSERT INTO polls (workflow, first_poll, key_expr, cursor_expr, cursor_offset, cursor_offset_for)
		 VALUES (?, ?, '', ?, ?, ?)
		 ON CONFLICT (workflow) DO UPDATE SET
		   cursor_expr       = excluded.cursor_expr,
		   cursor_offset     = excluded.cursor_offset,
		   cursor_offset_for = excluded.cursor_offset_for`,
		workflow, at, cursorExpr, offset, cur,
	)
	return err
}

// PollItemSeen reports whether hash has already been seen for a cursor poll
// that also sets a key expression. If key_expr changed since the last check,
// previous seen hashes for the workflow are cleared.
func (d *DB) PollItemSeen(workflow, keyExpr, hash string, now time.Time) (bool, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	at := formatTime(now)
	var had string
	err = tx.QueryRow(`SELECT key_expr FROM polls WHERE workflow = ?`, workflow).Scan(&had)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.Exec(`INSERT INTO polls (workflow, first_poll, key_expr) VALUES (?, ?, ?)`, workflow, at, keyExpr); err != nil {
			return false, err
		}
		return false, tx.Commit()
	}
	if err != nil {
		return false, err
	}
	if had != keyExpr {
		if _, err := tx.Exec(`DELETE FROM poll_seen WHERE workflow = ?`, workflow); err != nil {
			return false, err
		}
		if _, err := tx.Exec(`UPDATE polls SET key_expr = ? WHERE workflow = ?`, keyExpr, workflow); err != nil {
			return false, err
		}
		return false, tx.Commit()
	}
	res, err := tx.Exec(`UPDATE poll_seen SET seen = ? WHERE workflow = ? AND item = ?`, at, workflow, hash)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, tx.Commit()
}

func contains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

// LastStarted is when the newest run of a workflow fired by trigger
// started; false when there is none.
func (d *DB) LastStarted(workflow, trigger string) (time.Time, bool, error) {
	var s string
	err := d.db.QueryRow(`SELECT started FROM runs WHERE workflow = ? AND trigger = ? ORDER BY id DESC LIMIT 1`, workflow, trigger).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return parseTime(s), true, nil
}
