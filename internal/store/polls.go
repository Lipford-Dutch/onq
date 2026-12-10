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
		_, err = tx.Exec(`INSERT OR REPLACE INTO polls (workflow, first_poll, key_expr) VALUES (?, ?, ?)`, workflow, at, key)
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
