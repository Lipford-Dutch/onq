package api

import (
	"fmt"
	"net/http"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// Metrics uses the same access rules as GET /api/v1/health.
func (h *Handler) Metrics() http.Handler {
	started := h.opts.Now()
	return h.require(tokens.ScopeRead, func(w http.ResponseWriter, _ *http.Request, _ tokens.Principal) {
		health := h.opts.Service.Health()
		runner := h.opts.Service.Runner()
		totals := runner.Completed()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		fmt.Fprintln(w, "# TYPE onq_runs_total counter")
		for _, status := range []string{out.OK, out.Failed, out.Cancelled, out.Skipped} {
			fmt.Fprintf(w, "onq_runs_total{status=%q} %d\n", status, totals[status])
		}
		gauge := func(name string, value int) {
			fmt.Fprintf(w, "# TYPE %s gauge\n%s %d\n", name, name, value)
		}
		gauge("onq_runs_in_progress", runner.Running())
		gauge("onq_workflows_loaded", health.Workflows)
		gauge("onq_workflows_invalid", health.Invalid)
		gauge("onq_poll_errors", health.PollErrors)
		gauge("onq_uptime_seconds", int(h.opts.Now().Sub(started).Seconds()))
	})
}
