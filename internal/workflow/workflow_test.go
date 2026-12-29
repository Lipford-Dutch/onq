package workflow

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
)

// testSecrets are the secrets the fixtures use.
var testSecrets = secrets.FromEnv([]string{
	"ONQ_SECRET_CHAT_WEBHOOK=https://chat.example.com/hook",
	"ONQ_SECRET_API_TOKEN=token-for-tests",
	"ONQ_SECRET_HOOK_TOKEN=hook-token-for-tests",
})

func fixtures(t *testing.T, kind string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "workflows", kind, "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no %s fixtures", kind)
	}
	return files
}

func TestValidFixtures(t *testing.T) {
	ctx := fixtureMCP(t)
	for _, f := range fixtures(t, "valid") {
		wf, errs := LoadFile(f, testSecrets)
		errs = Merge(errs, Link(ctx, wf, false))
		for _, e := range errs {
			t.Errorf("%s", e)
		}
		if len(errs) == 0 && (wf.Name == "" || wf.Trigger.Kind == "" || len(wf.Steps) == 0) {
			t.Errorf("%s: incomplete workflow %+v", f, wf)
		}
	}
}

func TestInvalidFixtures(t *testing.T) {
	files := fixtures(t, "invalid")
	if len(files) < 15 {
		t.Fatalf("want at least 15 invalid fixtures, have %d", len(files))
	}
	ctx := fixtureMCP(t)
	for _, f := range files {
		wf, errs := LoadFile(f, testSecrets)
		errs = Merge(errs, Link(ctx, wf, false))
		if len(errs) == 0 {
			t.Errorf("%s: no error", f)
		}
		for i, e := range errs {
			if e.File != filepath.Base(f) || e.Message == "" {
				t.Errorf("%s: error without file or message: %+v", f, e)
			}
			if i > 0 && e.Line < errs[i-1].Line {
				t.Errorf("%s: errors are not in file order: %v", f, errs)
			}
		}
	}
}

// fixtureMCP returns a context with the MCP servers and the agents the
// fixtures name.
func fixtureMCP(t *testing.T) context.Context {
	t.Helper()
	var b []byte
	for _, name := range []string{"mcp-servers.yaml", "agents.yaml"} {
		part, err := os.ReadFile(filepath.Join("..", "..", "testdata", "config", name))
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, part...)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), b, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := mcp.NewManager(cfg.MCPServers, testSecrets)
	t.Cleanup(func() { m.Close() })
	return steps.WithAgents(mcp.WithManager(context.Background(), m), cfg.Agents)
}

func TestLinkNamesTheStep(t *testing.T) {
	src := "name: W\non:\n  webhook:\n    path: /hooks/w\nsteps:\n  - name: ok\n    stop: fine\n  - mcp: {server: nope, tool: t}\n"
	wf, errs := Parse("w.yaml", []byte(src), testSecrets)
	errs = Merge(errs, Link(fixtureMCP(t), wf, false))
	if len(errs) != 2 || errs[0].Step != "#2" || errs[1].Field != "mcp.server" || errs[1].Step != "#2" {
		t.Fatalf("%+v", errs)
	}
	if want := `MCP server "nope" is not in config.yaml; the servers are files and tracker`; errs[1].Message != want {
		t.Errorf("message %q, want %q", errs[1].Message, want)
	}
	// Without a Manager in the context there is nothing to check against.
	if errs := Link(context.Background(), wf, false); len(errs) != 0 {
		t.Errorf("%+v", errs)
	}
}

func TestTriggers(t *testing.T) {
	wf, errs := LoadFile(filepath.Join("..", "..", "testdata", "workflows", "valid", "poll-skip.yaml"), testSecrets)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	tr := wf.Trigger
	if tr.Kind != Poll || tr.Every != 5*time.Minute || tr.URL == nil || tr.Items == nil || tr.Headers == nil {
		t.Errorf("poll trigger = %+v", tr)
	}
	items, err := Resolve(context.Background(), tr.Items, Vars{Response: map[string]any{"body": map[string]any{"issues": []any{"a"}}}})
	if err != nil || !reflect.DeepEqual(items, []any{"a"}) {
		t.Errorf("items = %v, %v", items, err)
	}
	h, err := Resolve(context.Background(), tr.Headers, Vars{Secrets: testSecrets})
	if err != nil || h.(map[string]any)["Authorization"] != "Bearer token-for-tests" {
		t.Errorf("headers = %v, %v", h, err)
	}
}

func TestErrorString(t *testing.T) {
	e := Error{File: "new-lead.yaml", Step: "post", Field: "http.url", Line: 9, Message: `secret "chat" is not defined`}
	if got := e.String(); got != `new-lead.yaml: step "post": http.url: secret "chat" is not defined (line 9)` {
		t.Error(got)
	}
	if got := (Error{File: "a.yaml", Message: "x"}).String(); got != "a.yaml: x" {
		t.Error(got)
	}
}

func TestScanTemplate(t *testing.T) {
	cases := []struct {
		in    string
		parts []rawPart
		err   string
	}{
		{"plain", []rawPart{{text: "plain"}}, ""},
		{"${a}", []rawPart{{text: "a", isExpr: true}}, ""},
		{"x ${a} y", []rawPart{{text: "x "}, {text: "a", isExpr: true}, {text: " y"}}, ""},
		{"$${a}", []rawPart{{text: "${a}"}}, ""},
		{"${ {'k': '}'}.k }", []rawPart{{text: " {'k': '}'}.k ", isExpr: true}}, ""},
		{`${"a\"}"}`, []rawPart{{text: `"a\"}"`, isExpr: true}}, ""},
		{"${a", nil, "not closed"},
		{"${ }", nil, "empty"},
		{"cost $5", []rawPart{{text: "cost $5"}}, ""},
	}
	for _, c := range cases {
		parts, msg := scanTemplate(c.in)
		if c.err != "" {
			if !strings.Contains(msg, c.err) {
				t.Errorf("%q: message %q, want %q", c.in, msg, c.err)
			}
			continue
		}
		if msg != "" || !reflect.DeepEqual(parts, c.parts) {
			t.Errorf("%q: %+v %q", c.in, parts, msg)
		}
	}
}

// stepScope is the scope of the second of two steps: lookup (http) then post.
func stepScope() *scope {
	return &scope{
		roots:   []string{"trigger", "steps", "secrets"},
		steps:   map[string]int{"lookup": 0, "post": 1},
		kinds:   []string{"http", "command"},
		self:    1,
		secrets: testSecrets,
	}
}

func TestCompileString(t *testing.T) {
	cases := []struct {
		src  string
		typ  steps.Type
		msgs string // substring of the first message; "" for none
	}{
		{"${steps.lookup.status}", steps.Int, ""},
		{"${steps.lookup.ok}", steps.Bool, ""},
		{"${steps.lookup.body.items}", steps.Any, ""},
		{"${steps.lookup}", steps.Map, ""},
		{"status ${steps.lookup.status}", steps.Text, ""},
		{"${[1, 2].map(x, x * 2)}", steps.List, ""},
		{"${[1, 2].map(x, [3].map(y, x + y))}", steps.List, ""},
		{"${[1, 2].map(x, z)}", steps.Any, `unknown name "z"`},
		{"${trigger.body.n > 3 && secrets.api_token != ''}", steps.Bool, ""},
		{"${steps.lookup.status == '200'}", steps.Any, "cannot compare a number with text"},
		{"${steps.lookup.stauts}", steps.Any, `no output "stauts" (did you mean "status"?)`},
		{"${steps.post.stdout}", steps.Any, "cannot use its own output"},
		{"${steps.nope.x}", steps.Any, `step "nope" does not exist`},
		{"${steps}", steps.Any, "steps.<name>.<output>"},
		{"${secrets.nope}", steps.Any, `secret "nope" is not defined`},
		{"${secrets}", steps.Any, "secrets.<name>"},
		{"${trigerr}", steps.Any, `(did you mean "trigger"?)`},
		{"x ${steps.lookup.headers}", steps.Any, "gives a map"},
		{"${nofunc(1)}", steps.Any, `unknown function or name "nofunc"`},
		{"${1 +}", steps.Any, "is not a valid expression"},
	}
	for _, c := range cases {
		tmpl, typ, msgs := compileString(c.src, stepScope())
		if c.msgs == "" {
			if len(msgs) > 0 || tmpl == nil || typ != c.typ {
				t.Errorf("%s: type %v, messages %v", c.src, typ, msgs)
			}
			continue
		}
		if len(msgs) == 0 || !strings.Contains(msgs[0], c.msgs) {
			t.Errorf("%s: messages %v, want %q", c.src, msgs, c.msgs)
		}
	}
}

func TestResolve(t *testing.T) {
	sc := stepScope()
	node := func(s string) *steps.Node {
		n := &steps.Node{Value: s}
		tmpl, typ, msgs := compileString(s, sc)
		if len(msgs) > 0 {
			t.Fatalf("%s: %v", s, msgs)
		}
		if tmpl != nil {
			n.Expr, n.ExprType = tmpl, typ
		}
		return n
	}
	vars := Vars{
		Trigger: map[string]any{"body": map[string]any{"n": int64(5), "name": "Ann", "f": 1.5}},
		Steps:   map[string]any{"lookup": map[string]any{"status": int64(200), "ok": true, "body": map[string]any{"tags": []any{"a", "b"}}}},
		Secrets: testSecrets,
	}
	cases := []struct {
		src  string
		want any
		err  string
	}{
		{"${steps.lookup.status}", int64(200), ""},
		{"${steps.lookup.body.tags}", []any{"a", "b"}, ""},
		{"${trigger.body}", map[string]any{"n": int64(5), "name": "Ann", "f": 1.5}, ""},
		{"Hi ${trigger.body.name}, n=${trigger.body.n} f=${trigger.body.f} ok=${steps.lookup.ok}", "Hi Ann, n=5 f=1.5 ok=true", ""},
		{"${trigger.body.n > 3}", true, ""},
		{"${trigger.body.n == 5.0}", true, ""},
		{"${secrets.api_token}", "token-for-tests", ""},
		{"no expression", "no expression", ""},
		{"x ${trigger.body}", nil, "gave a map"},
		{"${trigger.body.missing}", nil, "no such key"},
		{"${trigger.body.name > 3}", nil, "no such overload"},
	}
	for _, c := range cases {
		got, err := Resolve(context.Background(), node(c.src), vars)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: error %v, want %q", c.src, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %#v, %v; want %#v", c.src, got, err, c.want)
		}
	}
}

func TestResolveSkippedStep(t *testing.T) {
	tmpl, _, msgs := compileString("${steps.lookup.status}", stepScope())
	if len(msgs) > 0 {
		t.Fatal(msgs)
	}
	_, err := Resolve(context.Background(), &steps.Node{Expr: tmpl}, Vars{Steps: map[string]any{}})
	if err == nil || !strings.Contains(err.Error(), `step "lookup" did not run`) {
		t.Errorf("error %v", err)
	}
}

// An expression that would run for a very long time or build a huge value
// is stopped by CEL's cost limit.
func TestExpressionCostLimit(t *testing.T) {
	src := "${[1,2,3,4,5,6,7,8,9,10].map(a, [1,2,3,4,5,6,7,8,9,10].map(b, [1,2,3,4,5,6,7,8,9,10].map(c, [1,2,3,4,5,6,7,8,9,10].map(d, [1,2,3,4,5,6,7,8,9,10].map(e, [1,2,3,4,5,6,7,8,9,10].map(f, a+b+c+d+e+f))))))}"
	tmpl, _, msgs := compileString(src, stepScope())
	if len(msgs) > 0 {
		t.Fatal(msgs)
	}
	start := time.Now()
	_, err := Resolve(context.Background(), &steps.Node{Expr: tmpl}, Vars{})
	if err == nil || !strings.Contains(err.Error(), "too much work") {
		t.Fatalf("error %v, want the cost limit", err)
	}
	// A loose bound: the race detector on a busy machine is slow, and the
	// error above already proves the limit fired.
	if time.Since(start) > time.Minute {
		t.Error("the cost limit did not stop it")
	}
}

func TestExpressionSizeLimit(t *testing.T) {
	_, _, msgs := compileString("${"+strings.Repeat("1 + ", 2000)+"1}", stepScope())
	if len(msgs) == 0 {
		t.Error("an expression over the size limit compiled")
	}
}

func TestCheckCron(t *testing.T) {
	cases := map[string]string{
		"0 9 * * 1-5":     "",
		"*/15 * * * *":    "",
		"0 0 1,15 * 0":    "",
		"0 9 * *":         "has 4 fields",
		"60 * * * *":      "60 is outside 0-59",
		"0 9 * * MON":     `"MON" is not a number`,
		"0 9-5 * * *":     "runs backwards",
		"*/0 * * * *":     "step",
		"0 0 0 * *":       "0 is outside 1-31",
		"0 0 * 13 *":      "13 is outside 1-12",
		"0 0 * * 7":       "",
		"0 0 * * 1-5/2 x": "has 6 fields",
	}
	for in, want := range cases {
		_, got := parseCron(in)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestLiteralDollarBrace(t *testing.T) {
	src := "name: x\non:\n  webhook:\n    path: /hooks/x\nsteps:\n  - name: a\n    command:\n      argv: [echo, \"$${literal}\"]\n"
	wf, errs := Parse("x.yaml", []byte(src), nil)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	got, err := Resolve(context.Background(), wf.Steps[0].Config, Vars{})
	if err != nil || !reflect.DeepEqual(got, map[string]any{"argv": []any{"echo", "${literal}"}}) {
		t.Errorf("%v %v", got, err)
	}
}

func TestEmptyFile(t *testing.T) {
	_, errs := Parse("e.yaml", nil, nil)
	if len(errs) != 1 || !strings.Contains(errs[0].Message, "empty") {
		t.Errorf("%v", errs)
	}
}

func TestUnreadableFile(t *testing.T) {
	wf, errs := LoadFile(filepath.Join(t.TempDir(), "gone.yaml"), nil)
	if wf == nil || wf.File != "gone.yaml" || len(errs) != 1 || !strings.Contains(errs[0].Message, "cannot read") {
		t.Errorf("%+v %v", wf, errs)
	}
}

func TestShellVariableInBraces(t *testing.T) {
	src := "name: t\non: {webhook: {path: /hooks/t}}\nsteps:\n  - name: a\n    command:\n      shell: echo \"${S%%/*} ${S#*/} ${HOME}\"\n"
	_, errs := Parse("t.yaml", []byte(src), nil)
	if len(errs) != 3 {
		t.Fatalf("want one error per expression, got %d: %v", len(errs), errs)
	}
	for _, e := range errs[:2] {
		if !strings.Contains(e.Message, "is not a valid expression") || !strings.HasSuffix(e.Message, "write $${ for a literal ${, or use $S without braces") || strings.Contains(e.Message, "expecting") {
			t.Errorf("message %q", e.Message)
		}
	}
	if !strings.HasSuffix(errs[2].Message, "for a shell variable, write $${HOME} or $HOME") {
		t.Errorf("message %q", errs[2].Message)
	}
}

func TestCronNext(t *testing.T) {
	utc := time.UTC
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	paris, _ := time.LoadLocation("Europe/Paris")
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name, cron string
		loc        *time.Location
		after      string
		want       []string // the next times, in order
	}{
		{"every minute", "* * * * *", utc, "2026-11-30T09:00:30Z", []string{"2026-11-30T09:01:00Z", "2026-11-30T09:02:00Z"}},
		{"a number", "5 9 * * *", utc, "2026-11-30T09:05:00Z", []string{"2026-12-01T09:05:00Z"}},
		{"a range", "0 9-10 * * *", utc, "2026-11-30T08:00:00Z", []string{"2026-11-30T09:00:00Z", "2026-11-30T10:00:00Z", "2026-12-01T09:00:00Z"}},
		{"a list", "0,30 12 * * *", utc, "2026-11-30T12:00:00Z", []string{"2026-11-30T12:30:00Z", "2026-12-01T12:00:00Z"}},
		{"a step", "*/20 * * * *", utc, "2026-11-30T09:00:00Z", []string{"2026-11-30T09:20:00Z", "2026-11-30T09:40:00Z", "2026-11-30T10:00:00Z"}},
		{"a step from a number", "10/25 * * * *", utc, "2026-11-30T09:00:00Z", []string{"2026-11-30T09:10:00Z", "2026-11-30T09:35:00Z", "2026-11-30T10:10:00Z"}},
		{"a range with a step", "0 1-9/4 * * *", utc, "2026-11-30T00:00:00Z", []string{"2026-11-30T01:00:00Z", "2026-11-30T05:00:00Z", "2026-11-30T09:00:00Z", "2026-12-01T01:00:00Z"}},
		{"day of month", "0 0 31 * *", utc, "2026-11-30T00:00:00Z", []string{"2026-12-31T00:00:00Z", "2027-01-31T00:00:00Z", "2027-03-31T00:00:00Z"}},
		{"month", "0 0 1 2 *", utc, "2026-11-30T00:00:00Z", []string{"2027-02-01T00:00:00Z"}},
		// 2026-11-30 is a Monday.
		{"day of week", "0 9 * * 1-5", utc, "2026-12-04T10:00:00Z", []string{"2026-12-07T09:00:00Z"}},
		{"Sunday as 7", "0 9 * * 7", utc, "2026-11-30T00:00:00Z", []string{"2026-12-06T09:00:00Z"}},
		{"Sunday as 0", "0 9 * * 0", utc, "2026-11-30T00:00:00Z", []string{"2026-12-06T09:00:00Z"}},
		// Both day fields set: either one matches. The 13th, or any Friday.
		{"both day fields", "0 0 13 * 5", utc, "2026-11-30T00:00:00Z", []string{"2026-12-04T00:00:00Z", "2026-12-11T00:00:00Z", "2026-12-13T00:00:00Z", "2026-12-18T00:00:00Z"}},
		// A day field starting with * does not count as set: both must match.
		{"star step day of month", "0 0 */2 * 5", utc, "2026-11-30T00:00:00Z", []string{"2026-12-11T00:00:00Z", "2026-12-25T00:00:00Z"}},
		{"leap day", "0 0 29 2 *", utc, "2026-11-30T00:00:00Z", []string{"2028-02-29T00:00:00Z"}},
		{"a time zone", "0 9 * * *", paris, "2026-11-30T00:00:00Z", []string{"2026-11-30T08:00:00Z", "2026-12-01T08:00:00Z"}},
		// New York springs forward on 2027-03-14: 02:30 does not happen that day.
		{"spring forward", "30 2 * * *", ny, "2027-03-13T00:00:00Z", []string{"2027-03-13T07:30:00Z", "2027-03-15T06:30:00Z"}},
		{"spring forward hourly", "0 * * * *", ny, "2027-03-14T05:30:00Z", []string{"2027-03-14T06:00:00Z", "2027-03-14T07:00:00Z", "2027-03-14T08:00:00Z"}},
		// New York falls back on 2026-11-01: 01:30 happens twice and fires once, the first time.
		{"fall back", "30 1 * * *", ny, "2026-10-31T12:00:00Z", []string{"2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"}},
		{"fall back every 15 minutes", "*/15 1 * * *", ny, "2026-11-01T05:40:00Z", []string{"2026-11-01T05:45:00Z", "2026-11-02T06:00:00Z"}},
		{"started in the repeated hour", "30 1 * * *", ny, "2026-11-01T06:10:00Z", []string{"2026-11-02T06:30:00Z"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cron, msg := parseCron(c.cron)
			if msg != "" {
				t.Fatal(msg)
			}
			got := at(c.after)
			for _, w := range c.want {
				got = cron.Next(got, c.loc)
				if !got.Equal(at(w)) {
					t.Fatalf("next %s, want %s", got.UTC().Format(time.RFC3339), w)
				}
			}
		})
	}
}

func TestCronNeverHappens(t *testing.T) {
	if _, msg := parseCron("0 0 30 2 *"); !strings.Contains(msg, "never happens") {
		t.Errorf("got %q", msg)
	}
	if _, msg := parseCron("0 0 30 2 1"); msg != "" {
		t.Errorf("with a day of week set it happens on Mondays in February: %q", msg)
	}
}

func TestOverlapAndCatchUp(t *testing.T) {
	cases := []struct {
		src     string
		overlap string
		catchUp bool
		err     string
	}{
		{"", OverlapSkip, false, ""}, // a schedule skips by default
		{"overlap: queue\n", OverlapQueue, false, ""},
		{"overlap: allow\ncatch_up: true\n", OverlapAllow, true, ""},
		{"overlap: sometimes\n", "", false, "overlap: must be skip, queue or allow"},
		{"catch_up: yes please\n", "", false, "catch_up: must be true or false"},
	}
	for _, c := range cases {
		wf, errs := Parse("x.yaml", []byte(c.src+"name: x\non:\n  schedule:\n    cron: \"0 9 * * *\"\nsteps:\n  - name: a\n    stop: done\n"), nil)
		if c.err != "" {
			if len(errs) != 1 || !strings.Contains(errs[0].String(), c.err) {
				t.Errorf("%q: errors %v, want %q", c.src, errs, c.err)
			}
			continue
		}
		if len(errs) > 0 || wf.Overlap != c.overlap || wf.CatchUp != c.catchUp {
			t.Errorf("%q: %v %q %v", c.src, errs, wf.Overlap, wf.CatchUp)
		}
	}
	for _, on := range []string{"webhook:\n    path: /hooks/x", "poll:\n    url: https://example.com\n    every: 1m\n    items: ${response.body}"} {
		wf, errs := Parse("x.yaml", []byte("name: x\non:\n  "+on+"\nsteps:\n  - name: a\n    stop: done\n"), nil)
		if len(errs) > 0 || wf.Overlap != OverlapQueue {
			t.Errorf("%s: overlap %q by default, want queue (%v)", on, wf.Overlap, errs)
		}
	}
	_, errs := Parse("x.yaml", []byte("catch_up: true\nname: x\non:\n  webhook:\n    path: /hooks/x\nsteps:\n  - name: a\n    stop: done\n"), nil)
	if len(errs) != 1 || !strings.Contains(errs[0].String(), "catch_up: only applies to a schedule trigger") {
		t.Errorf("catch_up on a webhook: %v", errs)
	}
}

// TestShellTakesNoExpression checks no ${...} gets into a shell line,
// however it is written, and that $${ stays the shell's own.
func TestShellTakesNoExpression(t *testing.T) {
	parse := func(line string) []Error {
		src := "name: t\non: {webhook: {path: /hooks/t}}\nsteps:\n  - name: a\n    command:\n      shell: '" + line + "'\n"
		_, errs := Parse("t.yaml", []byte(src), nil)
		return errs
	}
	for _, line := range []string{
		`echo ${trigger.body.x}`,
		`echo ${"}" + trigger.body.x}`,
		`echo ${{"a": trigger.body.x}["a"]}`,
		`${"}" + trigger.body.x}`,
		`echo $${HOME} ${"}" + trigger.body.x}`,
	} {
		if errs := parse(line); len(errs) != 1 || !strings.Contains(errs[0].Message, "a shell line takes no ${...} value") {
			t.Errorf("%s: %v", line, errs)
		}
	}
	for _, line := range []string{
		`echo $HOME`, `echo $${HOME}`, `echo "$${S%%/*}"`, `echo $${trigger.body.x}`, `echo $${steps}`,
	} {
		if errs := parse(line); len(errs) != 0 {
			t.Errorf("%s: %v, want no error", line, errs)
		}
	}
}

func TestPollKeyErrors(t *testing.T) {
	for key, want := range map[string]string{
		"${item.id}":                    "",
		"${item.id}-${item.version}":    "",
		"${string(item.id) + item.tag}": "",
		"id":                            "must be an expression that tells one item from another",
		"5":                             "must be an expression that tells one item from another",
		"[a]":                           "must be an expression that tells one item from another",
		"${response.body.id}":           "the only name here is item",
		"${secrets.hook_token}":         "the only name here is item",
		"${[item.id]}":                  "must give text, a number or true or false, not a list",
		"${null}":                       "must give text, a number or true or false, not null",
		"${item.}":                      "is not a valid expression",
		`'${{"id": item.id}}'`:          "must give text, a number or true or false, not a map",
	} {
		src := "name: t\non:\n  poll:\n    url: https://example.com\n    every: 1m\n    items: ${response.body}\n    key: " + key + "\nsteps:\n  - name: a\n    command: {argv: [echo, hi]}\n"
		wf, errs := Parse("t.yaml", []byte(src), testSecrets)
		switch {
		case want == "" && (len(errs) != 0 || wf.Trigger.Key == nil):
			t.Errorf("%s: %v", key, errs)
		case want != "" && (len(errs) != 1 || errs[0].Field != "on.poll.key" && !strings.HasPrefix(errs[0].Field, "on.poll.key[") || !strings.Contains(errs[0].Message, want)):
			t.Errorf("%s: %v, want %q", key, errs, want)
		}
	}
}

// D7: parse_json keeps whole numbers exact, as trigger.body does.
func TestParseJSONKeepsIntegers(t *testing.T) {
	sc := stepScope()
	vars := Vars{Trigger: map[string]any{"body": map[string]any{"raw": `{"id": 1234567890123456789, "f": 1.5, "big": 123456789012345678901234567890}`}}}
	for src, want := range map[string]any{
		`${string(parse_json(trigger.body.raw).id)}`: "1234567890123456789",
		`${parse_json(trigger.body.raw).id}`:         int64(1234567890123456789),
		`${parse_json(trigger.body.raw).f}`:          1.5,
		`${parse_json("9007199254740993")}`:          int64(9007199254740993),
		`${parse_json("9007199254740993.0")}`:        int64(9007199254740993),
		`${parse_json("9.007199254740993e15")}`:      int64(9007199254740993),
		`${parse_json(trigger.body.raw).big}`:        1.2345678901234568e+29,
	} {
		tmpl, _, msgs := compileString(src, sc)
		if len(msgs) > 0 {
			t.Fatalf("%s: %v", src, msgs)
		}
		got, err := Resolve(context.Background(), &steps.Node{Expr: tmpl}, vars)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %#v, %v; want %#v", src, got, err, want)
		}
	}
	for _, bad := range []string{`${parse_json("{")}`, `${parse_json("1 2")}`, `${parse_json("")}`} {
		tmpl, _, msgs := compileString(bad, sc)
		if len(msgs) > 0 {
			t.Fatalf("%s: %v", bad, msgs)
		}
		if _, err := Resolve(context.Background(), &steps.Node{Expr: tmpl}, vars); err == nil || !strings.Contains(err.Error(), "parse_json") {
			t.Errorf("%s: error %v", bad, err)
		}
	}
}

func TestWebhookSecretExpressionHint(t *testing.T) {
	src := `name: Hook
on:
  webhook:
    path: /hooks/test
    secret: ${secrets.hook_token}
steps:
  - name: s
    stop: ok
`
	_, errs := Parse("hook.yaml", []byte(src), secrets.Map{"hook_token": "12345678"})
	if len(errs) == 0 {
		t.Fatal("expected error for expression in on.webhook.secret")
	}
	want := "write the secret's name, like hook_token, not ${secrets.hook_token}"
	if !strings.Contains(errs[0].Message, want) {
		t.Errorf("got %q, want substring %q", errs[0].Message, want)
	}
}
