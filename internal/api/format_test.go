package api

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// probe parses doc and returns the validator's messages by field.
func probe(t *testing.T, doc string) map[string]string {
	t.Helper()
	_, errs := workflow.Parse("x.yaml", []byte(doc), secrets.Map{"token": "v"})
	got := map[string]string{}
	for _, e := range errs {
		got[e.Field] = e.Message
	}
	return got
}

// words reads a list the validator writes, like "a, b and c" or "a, b or c".
func words(list string) []string {
	list = strings.TrimSuffix(strings.TrimSpace(list), ".")
	var out []string
	for _, part := range strings.Split(list, ", ") {
		for _, w := range regexp.MustCompile(` (and|or) `).Split(part, -1) {
			if w = strings.TrimSpace(w); w != "" {
				out = append(out, w)
			}
		}
	}
	sort.Strings(out)
	return out
}

func sorted(s []string) []string {
	c := append([]string(nil), s...)
	sort.Strings(c)
	return c
}

// groupKeys reads the keys and the required keys of the map at field, from
// the validator's answer to doc, which puts an unknown key "bogus" there.
func groupKeys(t *testing.T, doc, field string) (keys, required []string) {
	t.Helper()
	msgs := probe(t, doc)
	bogus := "bogus"
	if field != "" {
		bogus = field + ".bogus"
	}
	msg, ok := msgs[bogus]
	if !ok {
		t.Fatalf("no message for %s in %v", bogus, msgs)
	}
	_, list, ok := strings.Cut(msg, "the keys are ")
	if !ok {
		t.Fatalf("%s: %q lists no keys", bogus, msg)
	}
	for f, m := range msgs {
		if m == "is required" && strings.HasPrefix(f, field+".") {
			required = append(required, strings.TrimPrefix(f, field+"."))
		}
	}
	sort.Strings(required)
	return words(list), required
}

func sameSet(t *testing.T, what string, guideSays, validator []string) {
	t.Helper()
	if !slices.Equal(sorted(guideSays), sorted(validator)) {
		t.Errorf("%s: the guide says %v, the validator %v", what, sorted(guideSays), sorted(validator))
	}
}

const (
	sched = "on: {schedule: {cron: '* * * * *'}}\n"
	stop  = "steps: [{name: a, stop: x}]\n"
)

// TestFormatGuideMatchesValidator is A1: every trigger key, step key, step
// kind and status the agent guide names is one the validator takes, and
// every one the validator takes is named.
func TestFormatGuideMatchesValidator(t *testing.T) {
	g := guide

	msg := probe(t, "bogus: 1\nname: x\n"+sched+stop)["bogus"]
	_, list, _ := strings.Cut(msg, "a workflow has ")
	need, may, _ := strings.Cut(list, ", and may have ")
	sameSet(t, "top-level keys", g.Top.Keys, append(words(need), words(may)...))
	sameSet(t, "required top-level keys", g.Top.Required, words(need))

	_, list, _ = strings.Cut(probe(t, "name: x\noverlap: bogus\n"+sched+stop)["overlap"], "must be ")
	sameSet(t, "overlap", g.Overlap, words(list))

	_, list, _ = strings.Cut(probe(t, "name: x\non: {bogus: {}}\n"+stop)["on.bogus"], "; use ")
	var names []string
	for _, tr := range g.Triggers {
		names = append(names, tr.Name)
	}
	sameSet(t, "triggers", names, words(list))
	for _, tr := range g.Triggers {
		keys, req := groupKeys(t, "name: x\non: {"+tr.Name+": {bogus: 1}}\n"+stop, "on."+tr.Name)
		sameSet(t, tr.Name+" keys", tr.Keys, keys)
		sameSet(t, tr.Name+" required keys", tr.Required, req)
	}
	parts := map[string]string{
		"webhook.signature": "on: {webhook: {path: /hooks/a, secret: token, signature: {bogus: 1}}}\n",
		"webhook.respond":   "on: {webhook: {path: /hooks/a, respond: {bogus: 1}}}\n",
		"poll.cursor":       "on: {poll: {url: 'http://x', every: 1m, items: '${response.body}', cursor: {bogus: 1}}}\n",
	}
	if len(parts) != len(g.TriggerParts) {
		t.Errorf("the guide has %d trigger parts, this test %d", len(g.TriggerParts), len(parts))
	}
	for _, p := range g.TriggerParts {
		doc, ok := parts[p.Name]
		if !ok {
			t.Errorf("no probe for %s", p.Name)
			continue
		}
		keys, req := groupKeys(t, "name: x\n"+doc+stop, "on."+p.Name)
		sameSet(t, p.Name+" keys", p.Keys, keys)
		sameSet(t, p.Name+" required keys", p.Required, req)
	}
	_, list, _ = strings.Cut(probe(t, "name: x\non: {run: {status: bogus}}\n"+stop)["on.run.status"], "; use ")
	sameSet(t, "on.run statuses", g.RunStatuses, words(list))

	msg = probe(t, "name: x\n"+sched+"steps: [{name: a, bogus: 1}]\n")["bogus"]
	_, list, _ = strings.Cut(msg, "a step has ")
	common, kinds, _ := strings.Cut(list, " and one of ")
	sameSet(t, "step keys", g.StepKeys, words(common))
	names = nil
	for _, k := range g.Kinds {
		names = append(names, k.Name)
	}
	sameSet(t, "step kinds", names, words(kinds))
	keys, req := groupKeys(t, "name: x\n"+sched+"steps: [{name: a, retry: {bogus: 1}, stop: x}]\n", "retry")
	sameSet(t, "retry keys", g.Retry.Keys, keys)
	sameSet(t, "retry required keys", g.Retry.Required, req)
	for _, k := range g.Kinds {
		doc := "name: x\n" + sched + "steps: [{name: a, " + k.Name + ": {bogus: 1}}]\n"
		if len(k.Keys) == 0 {
			if m := probe(t, doc)[k.Name]; !strings.HasPrefix(m, "must be text") {
				t.Errorf("%s: the guide gives it no keys; the validator says %q", k.Name, m)
			}
			continue
		}
		keys, req := groupKeys(t, doc, k.Name)
		sameSet(t, k.Name+" keys", k.Keys, keys)
		sameSet(t, k.Name+" required keys", k.Required, req)
	}

	// Every name and helper the guide shows is one an expression may use.
	var exprs []string
	for _, r := range g.Roots {
		exprs = append(exprs, r)
	}
	for _, h := range g.Helpers {
		if !strings.HasPrefix(h.Example, h.Name+"(") {
			t.Errorf("helper %s: example %q does not use it", h.Name, h.Example)
		}
		exprs = append(exprs, h.Example)
	}
	for _, e := range exprs {
		doc := "name: x\n" + sched + "steps:\n  - name: first\n    command: {argv: [\"true\"]}\n  - name: b\n    http: {url: 'http://x', json: '${" + e + "}'}\n"
		if msgs := probe(t, doc); len(msgs) > 0 {
			t.Errorf("expression %s: %v", e, msgs)
		}
	}

	sameSet(t, "run statuses", g.Statuses, []string{out.Queued, out.Running, out.OK, out.Failed, out.Skipped, out.Cancelled})
	for _, s := range g.Statuses {
		if !validRunStatus(s) {
			t.Errorf("status %q is not one the API filters by", s)
		}
	}

	// The text names every key it lists.
	text := FormatGuide("https://docs.example/")
	for _, grp := range append(append(append([]keyGroup{g.Top, g.Retry}, g.Triggers...), g.TriggerParts...), g.Kinds...) {
		for _, k := range grp.Keys {
			if !strings.Contains(text, "`"+k+"`") {
				t.Errorf("the guide's text leaves out %s key %q", grp.Name, k)
			}
		}
	}
	if !strings.Contains(text, "https://docs.example/FORMAT/") {
		t.Error("the guide does not link the full format")
	}
}

// TestSkillMDCarriesFormatGuide checks that skill.md is the one guide, and
// names the real keys (the review found tz and verify there).
func TestSkillMDCarriesFormatGuide(t *testing.T) {
	env := newTestEnv(t)
	rr := env.do("GET", "/api/v1/skill.md", env.runToken, "", nil)
	body := rr.Body.String()
	if !strings.Contains(body, FormatGuide("https://lipfordutch.com/onq/docs/")) {
		t.Fatalf("skill.md does not carry the format guide:\n%s", body)
	}
	for _, wrong := range []string{"`tz`", "`verify`"} {
		if strings.Contains(body, wrong) {
			t.Errorf("skill.md names %s", wrong)
		}
	}
	// A token with a list is told what the list limits.
	if !strings.Contains(body, "`echo`") || !strings.Contains(body, "on.run") {
		t.Errorf("skill.md does not explain the token's workflow list:\n%s", body)
	}
}
