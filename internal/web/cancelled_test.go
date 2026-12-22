package web

import (
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// A cancelled run has its own pill and marker, says who, shows no red
// problem, is not counted failing, and can be resumed; a resume that would
// pass on a redacted output shows why in place of its button.
func TestCancelledRunPage(t *testing.T) {
	step := func(name, status string, output any) store.Attempt {
		return store.Attempt{Name: name, Kind: "command", Status: status, Attempt: 1, Attempts: 1, Started: t0, Output: output}
	}
	runs := []store.Run{
		{ID: 1, Workflow: "w", Trigger: "manual", Status: out.Cancelled, CancelledBy: "keith", Error: "cancelled by keith", Started: t0, Finished: t0.Add(time.Second), Payload: map[string]any{},
			Steps: []store.Attempt{step("a", out.OK, map[string]any{"stdout": "x"}), {Name: "b", Kind: "command", Status: out.Cancelled, Attempt: 1, Attempts: 1, Started: t0, Error: "cancelled by keith"}}},
		{ID: 2, Workflow: "v", Trigger: "manual", Status: out.Failed, Error: `step "b": exit status 1`, Started: t0, Finished: t0.Add(time.Second), Payload: map[string]any{},
			Steps: []store.Attempt{step("login", out.OK, map[string]any{"stdout": "•••• ${secrets.tok}\n"}), step("b", out.Failed, nil)}},
	}
	files := []File{
		{Path: "/data/workflows/w.yaml", Workflow: &workflow.Workflow{Slug: "w", Name: "Dub"}, Active: true},
		{Path: "/data/workflows/v.yaml", Workflow: &workflow.Workflow{Slug: "v", Name: "Vee"}, Active: true},
	}
	srv := fakeSite(t, secrets.Map{}, runs, files)

	_, body := fetch(t, srv.URL+"/runs/1")
	for _, w := range []string{
		`<span class="status status--cancelled">`, "cancelled by keith", `chain__step--cancelled`,
		"Re-run from b", `name="from_step" value="b"`,
	} {
		if !strings.Contains(body, w) {
			t.Errorf("/runs/1 lacks %q", w)
		}
	}
	if strings.Contains(body, `class="problem"`) {
		t.Error("/runs/1 shows a red problem for a cancel")
	}

	_, body = fetch(t, srv.URL+"/runs/2")
	if !strings.Contains(body, `Cannot re-run from b: the stored output of step &#34;login&#34; (a secret in it was redacted) cannot be passed on; Re-run all steps re-runs every step`) || strings.Contains(body, "onq rerun") {
		t.Errorf("/runs/2 does not say why it cannot resume:\n%s", body)
	}
	if strings.Contains(body, "Re-run from failed step") || !strings.Contains(body, "Re-run all steps") {
		t.Error("/runs/2 offers the refused resume, or not the full re-run")
	}

	resp, body := fetch(t, srv.URL+"/runs?status=cancelled")
	if resp.StatusCode != 200 || !strings.Contains(body, ">Cancelled<") || !strings.Contains(body, `href="/runs/1"`) || strings.Contains(body, `href="/runs/2"`) {
		t.Errorf("/runs?status=cancelled: %d", resp.StatusCode)
	}

	_, body = fetch(t, srv.URL+"/")
	if !strings.Contains(body, "1 failing") {
		t.Errorf("/ does not count only the failed run as failing")
	}
}
