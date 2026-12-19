package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// shout is a step kind that exists only in this test: it proves a kind is
// added by registering it, with no change to the engine or the validator.
type shout struct{}

func (shout) Check(cfg *steps.Node) []steps.FieldError {
	return steps.CheckMap(cfg, map[string]steps.Field{"text": {Type: steps.Text, Required: true}, "fail": {Type: steps.Bool}})
}

func (shout) Outputs() map[string]steps.Type { return map[string]steps.Type{"loud": steps.Text} }

func (shout) Run(ctx context.Context, raw any) (any, error) {
	in := raw.(map[string]any)
	if in["fail"] == true {
		return nil, errors.New("shout failed on purpose")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"loud": strings.ToUpper(in["text"].(string))}, nil
}

func init() { steps.Register("shout", shout{}) }

// tickClock moves one second every time it is read, and notes each wait
// without spending it.
type tickClock struct {
	t      time.Time
	sleeps []time.Duration
}

func (c *tickClock) Now() time.Time {
	c.t = c.t.Add(time.Second)
	return c.t
}

func (c *tickClock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	c.t = c.t.Add(d)
	return ctx.Err()
}

// events records what the engine reports, as one line per event.
type events []string

func (e *events) RunStarted(r *Result) { *e = append(*e, "run started "+r.Workflow+" "+r.Status) }
func (e *events) StepFinished(_ *Result, s StepResult) {
	*e = append(*e, fmt.Sprintf("step %s %s attempt %d", s.Name, s.Status, s.Attempt))
}
func (e *events) RunFinished(r *Result) { *e = append(*e, "run finished "+r.Status) }

func load(t *testing.T, src string) *workflow.Workflow {
	t.Helper()
	wf, errs := workflow.Parse("test.yaml", []byte(src), secrets.FromEnv([]string{"ONQ_SECRET_TOKEN=t0ken"}))
	if len(errs) > 0 {
		t.Fatalf("%v", errs)
	}
	return wf
}

const head = "name: test\non:\n  webhook:\n    path: /hooks/test\nsteps:\n"

func TestRunThroughRegisteredKind(t *testing.T) {
	wf := load(t, head+`  - name: first
    shout:
      text: hello ${trigger.who}
  - name: second
    shout:
      text: "${steps.first.loud} again"
`)
	var ev events
	res := Run(context.Background(), wf, map[string]any{"who": "ann"}, Options{Recorder: &ev, Clock: &tickClock{}})
	if res.Status != out.OK {
		t.Fatalf("status %s, error %s", res.Status, res.Error)
	}
	if got := res.Steps[1].Output.(map[string]any)["loud"]; got != "HELLO ANN AGAIN" {
		t.Errorf("second output = %v", got)
	}
	if !reflect.DeepEqual(res.Steps[1].Input, map[string]any{"text": "HELLO ANN again"}) {
		t.Errorf("second input = %v", res.Steps[1].Input)
	}
	want := events{"run started test running", "step first ok attempt 1", "step second ok attempt 1", "run finished ok"}
	if !reflect.DeepEqual(ev, want) {
		t.Errorf("events\n%v\nwant\n%v", ev, want)
	}
	// The tick clock makes every duration exact.
	if res.Steps[0].Duration != time.Second || res.Finished.Sub(res.Started) != 5*time.Second {
		t.Errorf("durations %s, %s", res.Steps[0].Duration, res.Finished.Sub(res.Started))
	}
}

func TestValidatorKnowsRegisteredKind(t *testing.T) {
	_, errs := workflow.Parse("t.yaml", []byte(head+"  - name: a\n    shout: {txt: x}\n  - name: b\n    shout:\n      text: ${steps.a.quiet}\n"), nil)
	var got []string
	for _, e := range errs {
		got = append(got, e.Field+": "+e.Message)
	}
	want := []string{
		`shout.txt: unknown key "txt" (did you mean "text"?); the keys are fail and text`,
		"shout.text: is required",
		`shout.text: step "a" has no output "quiet"; shout steps give loud`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("errors\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRunStatuses(t *testing.T) {
	cases := []struct {
		name   string
		steps  string
		status string
		want   []string // step: status
		err    string
	}{
		{"a failure stops the run", `  - name: a
    shout: {text: x, fail: true}
  - name: b
    shout: {text: y}
`, out.Failed, []string{"a failed"}, `step "a": shout failed on purpose`},
		{"if false skips a step", `  - name: a
    if: ${trigger.go == "no"}
    shout: {text: x}
  - name: b
    shout: {text: y}
`, out.OK, []string{"a skipped", "b ok"}, ""},
		{"every step skipped", `  - name: a
    if: ${false}
    shout: {text: x}
`, out.Skipped, []string{"a skipped"}, ""},
		{"stop before any work", `  - name: halt
    if: ${trigger.go == "yes"}
    stop: nothing to do
  - name: b
    shout: {text: y}
`, out.Skipped, []string{"halt ok"}, ""},
		{"stop after work", `  - name: a
    shout: {text: x}
  - name: halt
    stop: done early
  - name: b
    shout: {text: y}
`, out.OK, []string{"a ok", "halt ok"}, ""},
		{"if that errors fails the step", `  - name: a
    if: ${trigger.missing == 1}
    shout: {text: x}
`, out.Failed, []string{"a failed"}, "no such key"},
		{"using a skipped step's output fails", `  - name: a
    if: ${false}
    shout: {text: x}
  - name: b
    shout: {text: "${steps.a.loud}"}
`, out.Failed, []string{"a skipped", "b failed"}, `step "a" did not run`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := Run(context.Background(), load(t, head+c.steps), map[string]any{"go": "yes"}, Options{Clock: &tickClock{}})
			var got []string
			for _, s := range res.Steps {
				got = append(got, s.Name+" "+s.Status)
			}
			if res.Status != c.status || !reflect.DeepEqual(got, c.want) {
				t.Errorf("status %s steps %v, want %s %v (error %q)", res.Status, got, c.status, c.want, res.Error)
			}
			if !strings.Contains(res.Error, c.err) {
				t.Errorf("error %q, want %q", res.Error, c.err)
			}
		})
	}
}

func TestStopIsRecorded(t *testing.T) {
	res := Run(context.Background(), load(t, head+"  - name: halt\n    stop: reason ${secrets.token}\n"), nil, Options{
		Secrets: secrets.FromEnv([]string{"ONQ_SECRET_TOKEN=t0ken"}),
	})
	s := res.Steps[0]
	if !s.Stopped || s.Output.(map[string]any)["reason"] != "reason t0ken" {
		t.Errorf("step = %+v", s)
	}
}

func TestCancelledRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := Run(ctx, load(t, head+"  - name: a\n    shout: {text: x}\n"), nil, Options{})
	if res.Status != out.Failed || !strings.Contains(res.Error, "stopped") {
		t.Errorf("status %s error %q", res.Status, res.Error)
	}
}

// flaky fails the first fail_times attempts for each key, then succeeds.
type flaky struct {
	mu    sync.Mutex
	tries map[string]int
}

func (*flaky) Check(cfg *steps.Node) []steps.FieldError {
	return steps.CheckMap(cfg, map[string]steps.Field{"key": {Type: steps.Text, Required: true}, "fail_times": {Type: steps.Int, Required: true}})
}

func (*flaky) Outputs() map[string]steps.Type { return map[string]steps.Type{"tries": steps.Int} }

func (f *flaky) Run(_ context.Context, raw any) (any, error) {
	in := raw.(map[string]any)
	f.mu.Lock()
	defer f.mu.Unlock()
	key := in["key"].(string)
	f.tries[key]++
	if int64(f.tries[key]) <= in["fail_times"].(int64) {
		return nil, fmt.Errorf("try %d failed", f.tries[key])
	}
	return map[string]any{"tries": int64(f.tries[key])}, nil
}

var flakyKind = &flaky{tries: map[string]int{}}

func init() { steps.Register("flaky", flakyKind) }

func TestRetries(t *testing.T) {
	// Counts start from zero each time, so -count=2 passes.
	flakyKind.mu.Lock()
	flakyKind.tries = map[string]int{}
	flakyKind.mu.Unlock()
	cases := []struct {
		name   string
		retry  string
		fails  int
		status string
		want   []string
		sleeps []time.Duration
	}{
		{"fails twice then succeeds", "{attempts: 3, delay: 2s}", 2, out.OK,
			[]string{"failed 1/3 try 1 failed", "failed 2/3 try 2 failed", "ok 3/3 "}, []time.Duration{2 * time.Second, 2 * time.Second}},
		{"exhausts its retries", "{attempts: 3}", 5, out.Failed,
			[]string{"failed 1/3 try 1 failed", "failed 2/3 try 2 failed", "failed 3/3 try 3 failed"}, []time.Duration{time.Second, time.Second}},
		{"exponential backoff with a cap", "{attempts: 5, delay: 1s, backoff: exponential, max_delay: 5s}", 4, out.OK,
			[]string{"failed 1/5 try 1 failed", "failed 2/5 try 2 failed", "failed 3/5 try 3 failed", "failed 4/5 try 4 failed", "ok 5/5 "},
			[]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second}},
		{"no retry key is one attempt", "", 1, out.Failed, []string{"failed 1/1 try 1 failed"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			retry := ""
			if c.retry != "" {
				retry = "    retry: " + c.retry + "\n"
			}
			src := fmt.Sprintf("%s  - name: a\n%s    flaky: {key: %q, fail_times: %d}\n", head, retry, c.name, c.fails)
			var ev events
			clock := &tickClock{}
			res := Run(context.Background(), load(t, src), nil, Options{Clock: clock, Recorder: &ev})
			var got []string
			for _, s := range res.Steps {
				got = append(got, fmt.Sprintf("%s %d/%d %s", s.Status, s.Attempt, s.Attempts, s.Error))
			}
			if res.Status != c.status || !reflect.DeepEqual(got, c.want) {
				t.Errorf("status %s attempts\n%s\nwant %s\n%s", res.Status, strings.Join(got, "\n"), c.status, strings.Join(c.want, "\n"))
			}
			if !reflect.DeepEqual(clock.sleeps, c.sleeps) {
				t.Errorf("waits %v, want %v", clock.sleeps, c.sleeps)
			}
			if len(ev) != len(c.want)+2 {
				t.Errorf("the recorder was told %d events, want one per attempt: %v", len(ev), ev)
			}
		})
	}
}

func TestRetryNotAfterResolveError(t *testing.T) {
	src := head + "  - name: a\n    retry: {attempts: 3}\n    shout:\n      text: ${trigger.missing}\n"
	res := Run(context.Background(), load(t, src), nil, Options{Clock: &tickClock{}})
	if len(res.Steps) != 1 || res.Status != out.Failed {
		t.Errorf("an expression error was retried: %+v", res.Steps)
	}
}

func TestTimeoutKillsAndRetries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	pids := filepath.Join(t.TempDir(), "pids")
	// The shell starts a child that would outlive it if only the shell were killed.
	src := fmt.Sprintf(`%s  - name: slow
    timeout: 300ms
    retry: {attempts: 2, delay: 1s}
    command:
      shell: sleep 30 & echo $! >> %s; wait
`, head, pids)
	clock := &tickClock{}
	began := time.Now()
	res := Run(context.Background(), load(t, src), nil, Options{Clock: clock})
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("took %s; the timeout did not stop the step", took)
	}
	if res.Status != out.Failed || len(res.Steps) != 2 {
		t.Fatalf("status %s, %d attempts", res.Status, len(res.Steps))
	}
	for _, s := range res.Steps {
		if !strings.Contains(s.Error, "timed out after 300ms") {
			t.Errorf("attempt %d error %q", s.Attempt, s.Error)
		}
	}
	b, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(b))
	if len(lines) != 2 {
		t.Fatalf("want 2 attempts to have started sleep, got %q", b)
	}
	for _, l := range lines {
		pid, _ := strconv.Atoi(l)
		deadline := time.Now().Add(5 * time.Second)
		for processAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if processAlive(pid) {
			t.Errorf("sleep %d outlived the timeout", pid)
		}
	}
}

func TestCancelDuringBackoffStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	src := head + "  - name: a\n    retry: {attempts: 3}\n    flaky: {key: cancel, fail_times: 5}\n"
	res := Run(ctx, load(t, src), nil, Options{Clock: &tickClock{}})
	if len(res.Steps) != 1 || res.Status != out.Failed {
		t.Errorf("a stopped run kept retrying: %d attempts", len(res.Steps))
	}
}

func TestLiteralShellBraces(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	src := head + "  - name: a\n    command:\n      shell: echo \"$${S%%/*} $S\"\n      env: {S: a/b}\n"
	res := Run(context.Background(), load(t, src), nil, Options{Clock: &tickClock{}})
	if got := res.Steps[0].Output.(map[string]any)["stdout"]; got != "a a/b\n" {
		t.Errorf("stdout %q (error %q)", got, res.Error)
	}
}

// patient waits until its context ends and reports the secret it finds
// there; its steps get their own default timeout.
type patient struct{}

func (patient) Check(cfg *steps.Node) []steps.FieldError { return nil }

func (patient) Outputs() map[string]steps.Type { return nil }

func (patient) DefaultTimeout() time.Duration { return 50 * time.Millisecond }

func (patient) Run(ctx context.Context, raw any) (any, error) {
	if s := secrets.FromContext(ctx); s != nil {
		if v, ok := s.Get("token"); ok && raw == "peek" {
			return v, nil
		}
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func init() { steps.Register("patient", patient{}) }

// A kind's own default timeout applies when the step sets none, the
// step's timeout wins over it, and the run's secrets are in the context.
func TestKindDefaultTimeoutAndSecrets(t *testing.T) {
	res := Run(context.Background(), load(t, head+"  - name: a\n    patient: wait\n"), nil, Options{Clock: &tickClock{}})
	if res.Status != out.Failed || !strings.Contains(res.Steps[0].Error, "timed out after 50ms") {
		t.Errorf("status %s, error %q", res.Status, res.Error)
	}
	res = Run(context.Background(), load(t, head+"  - name: a\n    timeout: 120ms\n    patient: wait\n"), nil, Options{Clock: &tickClock{}})
	if !strings.Contains(res.Steps[0].Error, "timed out after 120ms") {
		t.Errorf("error %q", res.Error)
	}
	res = Run(context.Background(), load(t, head+"  - name: a\n    patient: peek\n"), nil, Options{Clock: &tickClock{}, Secrets: secrets.Map{"token": "engine-secret-1"}})
	if res.Status != out.OK || res.Steps[0].Output != "engine-secret-1" {
		t.Errorf("status %s, output %v", res.Status, res.Steps[0].Output)
	}
}

func TestResumeRequiresCompatibleHistory(t *testing.T) {
	wf := load(t, head+`  - name: first
    shout: {text: original}
  - name: second
    shout: {text: "${steps.first.loud} ${trigger.word}"}
`)
	prior := StepResult{Name: "first", Kind: "shout", Status: out.OK, Output: map[string]any{"loud": "stored"}}
	run := func(from string, p ...StepResult) *Result {
		return Run(context.Background(), wf, map[string]any{"word": "edited"}, Options{FromStep: from, Prior: p})
	}
	res := run("second", prior)
	if res.Status != out.OK || res.Steps[0].Status != out.Reused || res.Steps[1].Output.(map[string]any)["loud"] != "STORED EDITED" {
		t.Fatalf("%+v", res)
	}
	noOutput := prior
	noOutput.Output = nil
	wrongKind := prior
	wrongKind.Kind = "command"
	for _, r := range []*Result{run("second"), run("second", noOutput), run("second", wrongKind), run("missing", prior)} {
		if r.Status != out.Failed || len(r.Steps) != 0 {
			t.Fatalf("unexpected execution: %+v", r)
		}
	}
}
