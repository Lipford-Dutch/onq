package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/store"
)

// The run page's re-run buttons go through the shared plan: a re-run with
// the stored payload that would hand a step a value history did not keep
// starts nothing, records no run, and the page says so on load in its own
// words, leaving "Re-run with this payload".
func TestRunPageMaskedRerun(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{
		"hdr.yaml": "name: Hdr\non: {webhook: {path: /hooks/hdr}}\nsteps:\n  - name: b\n    command: {argv: [sh, -c, 'test -n \"$0\"', '${trigger.body.go}']}\n  - name: send\n    command: {argv: [echo, '${trigger.headers[\"x-api-key\"]}']}\n",
	})
	run := s.fire(t, "hdr", `{"headers":{"x-api-key":"•••• (not stored)"},"body":{"go":""}}`)
	count := func() int {
		runs, err := s.folder.DB.List(store.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		return len(runs)
	}
	_, body, _ := s.get(t, run)
	want := `Edit the trigger payload before re-running: step &#34;send&#34; reads trigger.headers[&#34;x-api-key&#34;], which was not stored.`
	if !strings.Contains(body, want) || strings.Contains(body, "Re-run from b") || strings.Contains(body, "Re-run all steps") ||
		!strings.Contains(body, "Re-run with this payload") || strings.Contains(body, "--payload") || strings.Contains(body, "onq rerun") {
		t.Fatalf("%s on load:\n%s", run, body)
	}
	tok := s.token(t, run)
	before := count()
	for _, form := range []url.Values{{"csrf": {tok}, "from_step": {"b"}}, {"csrf": {tok}, "all": {"true"}}} {
		code, _, page := s.post(t, run+"/rerun", form, nil)
		if code != http.StatusUnprocessableEntity || !strings.Contains(page, want) || strings.Contains(page, "--payload") {
			t.Errorf("POST %v: %d\n%s", form, code, page)
		}
	}
	if count() != before {
		t.Fatal("a refused re-run recorded a run")
	}
	code, loc, _ := s.post(t, run+"/rerun", url.Values{"csrf": {tok}, "all": {"true"}, "payload": {`{"headers":{"x-api-key":"realkey-ABCDEF-123"},"body":{"go":"y"}}`}}, nil)
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/runs/") {
		t.Fatalf("re-run with a payload: %d %q", code, loc)
	}
}
