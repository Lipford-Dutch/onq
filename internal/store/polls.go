package store

import (
	"database/sql"
	"errors"
	"time"
)

// MaxSeen is how many item hashes a poll keeps per workflow, unless its
// latest response held more: then it keeps every one of those.
const MaxSeen = 1000

// PollSeen records the hashes of the items one poll returned and returns
// those not seen before, in order. On a workflow's first poll it records
// them all and returns none, so adding a workflow does not flood.
func (d *DB) PollSeen(workflow string, hashes []string, now time.Time) ([]string, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	at := formatTime(now)
	var first string
	err = tx.QueryRow(`SELECT first_poll FROM polls WHERE workflow = ?`, workflow).Scan(&first)
	primed := err == nil
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.Exec(`INSERT INTO polls (workflow, first_poll) VALUES (?, ?)`, workflow, at)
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
		if _, err := tx.Exec(`INSERT INTO poll_seen (workflow, item, seen) VALUES (?, ?, ?)`, workflow, h, at); err != nil {
			return nil, err
		}
		if primed {
			fresh = append(fresh, h)
		}
	}
	if _, err := tx.Exec(`DELETE FROM poll_seen WHERE workflow = ? AND item NOT IN
		(SELECT item FROM poll_seen WHERE workflow = ? ORDER BY seen DESC LIMIT ?)`,
		workflow, workflow, max(MaxSeen, len(hashes))); err != nil {
		return nil, err
	}
	return fresh, tx.Commit()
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
