package store

import "time"

// TriggerHealth records the last poll outcome and next scheduled/poll fire
// for a workflow, written by serve and read by `onq list --json`.
type TriggerHealth struct {
	LastPoll    time.Time `json:"last_poll,omitempty"`
	LastPollErr string    `json:"last_poll_error,omitempty"`
	NextFire    time.Time `json:"next_fire,omitempty"`
}

// SetTriggerHealth upserts the trigger health row for workflow.
func (d *DB) SetTriggerHealth(workflow string, h TriggerHealth) error {
	var lp, nf string
	if !h.LastPoll.IsZero() {
		lp = formatTime(h.LastPoll)
	}
	if !h.NextFire.IsZero() {
		nf = formatTime(h.NextFire)
	}
	_, err := d.db.Exec(`INSERT INTO trigger_health (workflow, last_poll, last_poll_error, next_fire)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(workflow) DO UPDATE SET
			last_poll = excluded.last_poll,
			last_poll_error = excluded.last_poll_error,
			next_fire = excluded.next_fire`,
		workflow, lp, h.LastPollErr, nf)
	return err
}

// ClearTriggerHealth removes the trigger health row for workflow.
func (d *DB) ClearTriggerHealth(workflow string) error {
	_, err := d.db.Exec(`DELETE FROM trigger_health WHERE workflow = ?`, workflow)
	return err
}

// TriggerHealths returns all stored trigger health rows keyed by workflow slug.
func (d *DB) TriggerHealths() (map[string]TriggerHealth, error) {
	rows, err := d.db.Query(`SELECT workflow, last_poll, last_poll_error, next_fire FROM trigger_health`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]TriggerHealth{}
	for rows.Next() {
		var wf, lp, lpe, nf string
		if err := rows.Scan(&wf, &lp, &lpe, &nf); err != nil {
			return nil, err
		}
		var h TriggerHealth
		if lp != "" {
			h.LastPoll = parseTime(lp)
		}
		h.LastPollErr = lpe
		if nf != "" {
			h.NextFire = parseTime(nf)
		}
		out[wf] = h
	}
	return out, rows.Err()
}
