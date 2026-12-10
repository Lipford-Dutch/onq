package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Limits are which finished runs Prune deletes; a run over either goes.
// Zero fields delete none.
type Limits struct {
	Before time.Time // runs that started before this
	Keep   int       // of each workflow, runs past this many of the newest
}

// pruneBatch is how many runs one transaction deletes, so that the runs a
// serve is storing meanwhile never wait long.
const pruneBatch = 500

// Prune deletes the runs l picks, with their steps, and returns how many.
// It always keeps:
//   - a run still running, which something is writing;
//   - the newest run of all, so that no later run gets an old run's id;
//   - each workflow's newest scheduled run, which catch_up counts from.
func (d *DB) Prune(ctx context.Context, l Limits) (int, error) {
	var over []string
	var args []any
	if !l.Before.IsZero() {
		over = append(over, `started < ?`)
		args = append(args, formatTime(l.Before))
	}
	if l.Keep > 0 {
		over = append(over, `nth > ?`)
		args = append(args, l.Keep)
	}
	if len(over) == 0 {
		return 0, nil
	}
	rows, err := d.db.QueryContext(ctx, `SELECT id FROM
		(SELECT id, status, started, row_number() OVER (PARTITION BY workflow ORDER BY id DESC) AS nth FROM runs)
		WHERE (`+strings.Join(over, ` OR `)+`) AND status NOT IN ('running', 'queued')
		AND id NOT IN (SELECT max(id) FROM runs)
		AND id NOT IN (SELECT max(id) FROM runs WHERE trigger = 'schedule' GROUP BY workflow)
		ORDER BY id`, args...)
	if err != nil {
		return 0, err
	}
	var ids []any
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	total := 0
	for len(ids) > 0 {
		batch := ids[:min(len(ids), pruneBatch)]
		ids = ids[len(batch):]
		res, err := d.db.ExecContext(ctx, `DELETE FROM runs WHERE status NOT IN ('running', 'queued') AND id IN (?`+
			strings.Repeat(`, ?`, len(batch)-1)+`)`, batch...)
		if err != nil {
			return total, fmt.Errorf("after deleting %d runs: %w", total, err)
		}
		n, _ := res.RowsAffected()
		total += int(n)
	}
	return total, nil
}
