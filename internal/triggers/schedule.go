package triggers

import (
	"context"
	"time"

	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// schedule fires wf at each time its cron line matches, until ctx is done.
// With catch_up set and startup true, it first fires once for the first
// time missed since the last scheduled run, if any.
func (s *Service) schedule(ctx context.Context, wf *workflow.Workflow, startup bool) {
	t := wf.Trigger
	if startup && wf.CatchUp {
		last, ok, err := s.opts.DB.LastStarted(wf.Slug, workflow.Schedule)
		if err != nil {
			s.log.Log("catch-up-failed", "workflow", wf.Slug, "error", err)
		}
		if ok {
			if at := t.Schedule.Next(last, t.Location); !at.IsZero() && !at.After(s.clock.Now()) {
				s.log.Log("catch-up", "workflow", wf.Slug, "missed", at.UTC().Format(time.RFC3339))
				s.fire(wf, workflow.Schedule, schedulePayload(at))
			}
		}
	}
	prev := s.clock.Now()
	for {
		from := s.clock.Now()
		if from.Before(prev) {
			from = prev
		}
		next := t.Schedule.Next(from, t.Location)
		if next.IsZero() {
			s.log.Log("never", "workflow", wf.Slug, "cron", t.Cron)
			return
		}
		s.setNextFire(wf.Slug, next)
		select {
		case <-ctx.Done():
			return
		case <-s.clock.After(next.Sub(s.clock.Now())):
		}
		s.fire(wf, workflow.Schedule, schedulePayload(next))
		prev = next
	}
}

// schedulePayload is a scheduled run's trigger: {time}.
func schedulePayload(at time.Time) map[string]any {
	return map[string]any{"time": at.UTC().Format(time.RFC3339)}
}
