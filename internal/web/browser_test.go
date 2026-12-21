package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// TestNarrowViewportNoOverflow opens the main web UI pages at 360px wide in
// headless Chromium (when chromedriver and chromium are available) and checks
// that no page overflows horizontally.
func TestNarrowViewportNoOverflow(t *testing.T) {
	driverBin, err := exec.LookPath("chromedriver")
	if err != nil {
		t.Skip("chromedriver not on PATH")
	}
	chromeBin, err := exec.LookPath("chromium")
	if err != nil {
		if chromeBin, err = exec.LookPath("google-chrome"); err != nil {
			t.Skip("chromium not on PATH")
		}
	}

	// Build a site with runs, a normal workflow, a long-slug workflow, an invalid
	// workflow, a 12-step pipeline with a 12-step last run, and a failed run with on_failure.
	runs := everyStatus()
	runs[0].FiredBy = "keith"
	runs[0].Workflow = "a"
	longSlug := "very-long-workflow-slug-that-must-not-push-the-viewport-past-360px-wide"
	runs[1].Workflow = longSlug

	var twelveSteps []*workflow.Step
	var twelveAttempts []store.Attempt
	for i := 1; i <= 12; i++ {
		name := fmt.Sprintf("step_%02d", i)
		twelveSteps = append(twelveSteps, &workflow.Step{Name: name, Kind: "command"})
		twelveAttempts = append(twelveAttempts, store.Attempt{Name: name, Kind: "command", Status: out.OK, Attempt: 1, Attempts: 1, Started: t0, Duration: 10 * time.Millisecond})
	}
	runs = append(runs,
		store.Run{ID: 10, Workflow: "long-pipeline", Trigger: "webhook", Status: out.OK, Started: t0, Finished: t0.Add(time.Second), Payload: map[string]any{}, Steps: twelveAttempts},
		store.Run{
			ID: 11, Workflow: "backup", Trigger: "manual", Status: out.Failed, Started: t0, Finished: t0.Add(2 * time.Second),
			Payload: map[string]any{"target": "prod"}, Error: `step "upload": exit code 7`,
			Steps: []store.Attempt{
				{Name: "dump", Kind: "command", Status: out.OK, Attempt: 1, Attempts: 1, Started: t0, Duration: time.Second,
					Input: map[string]any{"shell": "echo dumping; sleep 1; echo a line long enough to be wider than a phone screen by itself"}},
				{Name: "upload", Kind: "command", Status: out.Failed, Attempt: 1, Attempts: 1, Started: t0.Add(time.Second), Duration: time.Second, Error: "exit code 7"},
				{Name: "page", Kind: "command", Status: out.OK, Attempt: 1, Attempts: 1, Started: t0.Add(2 * time.Second), Duration: 10 * time.Millisecond},
			},
		},
	)
	wfA := &workflow.Workflow{
		Slug:    "a",
		Name:    "Alpha",
		Trigger: workflow.Trigger{Kind: workflow.Webhook, Path: "/hooks/a"},
		Steps:   []*workflow.Step{{Name: "fetch", Kind: "http"}},
	}
	wfLong := &workflow.Workflow{
		Slug:    longSlug,
		Name:    "Quarterly revenue report for the finance team and the two outside accountants",
		Trigger: workflow.Trigger{Kind: workflow.Webhook, Path: "/hooks/long"},
		Steps:   []*workflow.Step{{Name: "fetch", Kind: "http"}},
	}
	wfTwelve := &workflow.Workflow{
		Slug:    "long-pipeline",
		Name:    "Long pipeline",
		Trigger: workflow.Trigger{Kind: workflow.Webhook, Path: "/hooks/pipeline"},
		Steps:   twelveSteps,
	}
	wfBackup := &workflow.Workflow{
		Slug:    "backup",
		Name:    "Nightly backup",
		Trigger: workflow.Trigger{Kind: workflow.Schedule, Cron: "30 2 * * *"},
		Steps: []*workflow.Step{
			{Name: "dump", Kind: "command"},
			{Name: "upload", Kind: "command"},
			{Name: "verify", Kind: "command"},
			{Name: "announce", Kind: "command"},
		},
		OnFailure: []*workflow.Step{{Name: "page", Kind: "command"}},
	}
	wfBad := &workflow.Workflow{Slug: "disk-alert", Name: "Disk alert"}
	// One 300-character word, in a name, a run error and a step error.
	longWord := strings.Repeat("W", 300)
	wfWord := &workflow.Workflow{
		Slug:    "word",
		Name:    longWord,
		Trigger: workflow.Trigger{Kind: workflow.Schedule, Cron: "0 3 * * *"},
		Steps:   []*workflow.Step{{Name: "fetch", Kind: "command"}},
	}
	runs = append(runs, store.Run{
		ID: 12, Workflow: "word", Trigger: "manual", Status: out.Failed, Started: t0, Finished: t0.Add(time.Second),
		Payload: map[string]any{}, Error: `step "fetch": ` + longWord,
		Steps: []store.Attempt{{Name: "fetch", Kind: "command", Status: out.Failed, Attempt: 1, Attempts: 1, Started: t0, Duration: time.Second, Error: longWord}},
	})
	files := []File{
		{Path: "/data/workflows/a.yaml", Workflow: wfA, Active: true, Source: []byte("name: Alpha\n")},
		{Path: "/data/workflows/" + longSlug + ".yaml", Workflow: wfLong, Active: true, Source: []byte("name: Long\n")},
		{Path: "/data/workflows/long-pipeline.yaml", Workflow: wfTwelve, Active: true, Source: []byte("name: Long pipeline\n")},
		{Path: "/data/workflows/backup.yaml", Workflow: wfBackup, Active: true, Source: []byte("name: Nightly backup\n")},
		{Path: "/data/workflows/word.yaml", Workflow: wfWord, Active: true, Source: []byte("name: W\n")},
		{Path: "/data/workflows/disk-alert.yaml", Workflow: wfBad, Active: false, Errors: []string{`disk-alert.yaml: step "alert": http.json.topic: secret "ntfy_topic" is not defined (line 24)`}},
	}
	tokDir := t.TempDir()
	tokLive, err := tokens.OpenLive(filepath.Join(tokDir, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	// Settings with a secret, a missing one and a notification, so its tables show.
	secPath := filepath.Join(tokDir, "secrets")
	sf, err := secrets.OpenFile(secPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sf.Set("crm_token_with_a_long_name", "a-value-long-enough"); err != nil {
		t.Fatal(err)
	}
	openSrv := httptest.NewServer(New(Options{
		History: &fakeHistory{runs: runs}, Workflows: fakeWorkflows{files}, Runner: noRunner{},
		Redactor: secrets.NewRedactor(secrets.Map{}), Now: func() time.Time { return t0.Add(4 * time.Second) },
		Tokens: tokLive,
		Settings: Settings{
			DataDir: tokDir, SecretPath: secPath,
			SecretNames: func() []string { return []string{"crm_token_with_a_long_name"} },
			Notifications: []config.Notification{{
				URL: "https://hooks.a-rather-long-notification-host.example.com/x", SecretRef: "crm_token_with_a_long_name", Events: []string{"run.failed", "run.cancelled"},
			}},
		},
	}))
	t.Cleanup(openSrv.Close)

	// Start chromedriver on a free port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	cmd := exec.Command(driverBin, fmt.Sprintf("--port=%d", port))
	cmd.Env = append(os.Environ(), "TMPDIR=/tmp")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start chromedriver: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	// Wait for chromedriver to listen.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/status")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}

	wdCall := func(method, path string, body any) map[string]any {
		t.Helper()
		var r *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		} else {
			r = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, base+path, r)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode >= 400 {
			t.Fatalf("%s %s: HTTP %d: %v", method, path, resp.StatusCode, out)
		}
		return out
	}

	sess := wdCall("POST", "/session", map[string]any{
		"capabilities": map[string]any{
			"alwaysMatch": map[string]any{
				"browserName": "chrome",
				"goog:chromeOptions": map[string]any{
					"binary": chromeBin,
					"args":   []string{"--headless=new", "--no-sandbox", "--disable-gpu", "--window-size=360,800"},
				},
			},
		},
	})
	val, _ := sess["value"].(map[string]any)
	sid, _ := val["sessionId"].(string)
	if sid == "" {
		t.Fatalf("no sessionId: %v", sess)
	}
	t.Cleanup(func() {
		req, _ := http.NewRequest("DELETE", base+"/session/"+sid, nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	})

	// Set inner viewport width to 360px via window rect.
	wdCall("POST", "/session/"+sid+"/window/rect", map[string]any{"width": 360, "height": 800})

	checkPage := func(label, pageURL string) {
		t.Helper()
		wdCall("POST", "/session/"+sid+"/url", map[string]any{"url": pageURL})
		res := wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
			"script": `
				const cw = document.documentElement.clientWidth;
				const sw = document.documentElement.scrollWidth;
				const bad = [];
				if (sw > cw) {
					for (const el of document.querySelectorAll('*')) {
						const r = el.getBoundingClientRect();
						if (r.right > cw + 1) {
							bad.push(el.tagName + (el.className ? '.' + String(el.className).trim().replace(/\s+/g, '.') : '') + ' right=' + Math.round(r.right));
							if (bad.length >= 8) break;
						}
					}
				}
				return {cw, sw, bad};
			`,
			"args": []any{},
		})
		v, _ := res["value"].(map[string]any)
		cw, _ := v["cw"].(float64)
		sw, _ := v["sw"].(float64)
		if sw > cw {
			t.Errorf("%s overflows at 360px: scrollWidth=%.0f > clientWidth=%.0f (elements: %v)", label, sw, cw, v["bad"])
		}
	}

	for _, p := range []string{"/", "/runs", "/workflows/a", "/runs/1", "/runs/11", "/settings", "/tokens", "/workflows/word", "/runs/12"} {
		checkPage(p, openSrv.URL+p)
	}
	// The long name does not squeeze the other columns: each row's trigger
	// detail stays on one line.
	checkTriggers := func(width int) {
		t.Helper()
		wdCall("POST", "/session/"+sid+"/url", map[string]any{"url": openSrv.URL + "/"})
		res := wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
			"script": `const broken = [];
				for (const d of document.querySelectorAll('.trigger__detail')) {
					const lh = parseFloat(getComputedStyle(d).lineHeight) || 20;
					if (d.getBoundingClientRect().height > lh * 1.5) broken.push(d.textContent);
				}
				return broken;`,
			"args": []any{},
		})
		if broken, _ := res["value"].([]any); len(broken) > 0 {
			t.Errorf("at %dpx a long name breaks the trigger column: %v", width, broken)
		}
	}
	checkTriggers(360)

	// Opened inputs and outputs scroll inside their step, never the page.
	wdCall("POST", "/session/"+sid+"/url", map[string]any{"url": openSrv.URL + "/runs/11"})
	resOpen := wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
		"script": `document.querySelectorAll('details').forEach(d => d.open = true);
			return {cw: document.documentElement.clientWidth, sw: document.documentElement.scrollWidth};`,
		"args": []any{},
	})
	vo, _ := resOpen["value"].(map[string]any)
	if sw, cw := vo["sw"].(float64), vo["cw"].(float64); sw > cw {
		t.Errorf("/runs/11 with every disclosure open overflows at 360px: scrollWidth=%.0f > clientWidth=%.0f", sw, cw)
	}

	// Create a token in the browser and verify the reveal page has no overflow at 360px.
	wdCall("POST", "/session/"+sid+"/url", map[string]any{"url": openSrv.URL + "/tokens"})
	wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
		"script": `
			document.getElementById('tok-name').value = 'phone-agent';
			document.querySelector('form[action="/tokens"]').submit();
		`,
		"args": []any{},
	})
	time.Sleep(300 * time.Millisecond)
	resTok := wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
		"script": `const pre = document.querySelector('.payload--wrap pre');
			return {cw: document.documentElement.clientWidth, sw: document.documentElement.scrollWidth, hasTok: document.body.innerText.includes('onq_tk_'),
				preSW: pre ? pre.scrollWidth : -1, preCW: pre ? pre.clientWidth : -1};`,
		"args": []any{},
	})
	vt, _ := resTok["value"].(map[string]any)
	if hasTok, _ := vt["hasTok"].(bool); !hasTok {
		t.Errorf("POST /tokens did not reveal created token")
	}
	// All of the token is visible: it wraps, it does not scroll in its frame.
	if psw, pcw := vt["preSW"].(float64), vt["preCW"].(float64); pcw < 0 || psw > pcw {
		t.Errorf("the created token does not wrap at 360px: scrollWidth=%.0f > clientWidth=%.0f", psw, pcw)
	}
	if sw, cw := vt["sw"].(float64), vt["cw"].(float64); sw > cw {
		t.Errorf("POST /tokens reveal overflows at 360px: scrollWidth=%.0f > clientWidth=%.0f", sw, cw)
	}

	// Check 1280px desktop width: no page overflow and no table wider than its frame.
	wdCall("POST", "/session/"+sid+"/window/rect", map[string]any{"width": 1280, "height": 900})
	checkTriggers(1280)
	for _, p := range []string{"/", "/runs", "/runs/11", "/workflows/a", "/settings", "/tokens", "/workflows/word", "/runs/12", "token created"} {
		if p == "token created" {
			wdCall("POST", "/session/"+sid+"/url", map[string]any{"url": openSrv.URL + "/tokens"})
			wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
				"script": `document.getElementById('tok-name').value = 'desk-agent'; document.querySelector('form[action="/tokens"]').submit();`,
				"args":   []any{},
			})
			time.Sleep(300 * time.Millisecond)
		} else {
			wdCall("POST", "/session/"+sid+"/url", map[string]any{"url": openSrv.URL + p})
		}
		res := wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
			"script": `
				const cw = document.documentElement.clientWidth;
				const sw = document.documentElement.scrollWidth;
				const wide = [];
				for (const w of document.querySelectorAll('.table-wrap')) {
					const tbl = w.querySelector('table');
					if (tbl && tbl.scrollWidth > w.clientWidth + 1) {
						wide.push(tbl.className + ' ' + tbl.scrollWidth + '>' + w.clientWidth);
					}
				}
				return {cw, sw, wide};
			`,
			"args": []any{},
		})
		v, _ := res["value"].(map[string]any)
		if sw, cw := v["sw"].(float64), v["cw"].(float64); sw > cw {
			t.Errorf("%s overflows at 1280px: scrollWidth=%.0f > clientWidth=%.0f", p, sw, cw)
		}
		if wide, _ := v["wide"].([]any); len(wide) > 0 {
			t.Errorf("%s has table wider than its frame at 1280px: %v", p, wide)
		}
	}

	// Editor line-number alignment test: verify line N of the gutter sits beside
	// line N of the textarea at both 1280px and 360px for 1, 30, and 300 lines.
	makeYAML := func(lines int) string {
		if lines <= 1 {
			return "name: One"
		}
		var b strings.Builder
		b.WriteString("name: Lines\n")
		for i := 2; i <= lines; i++ {
			fmt.Fprintf(&b, "# line %d\n", i)
		}
		return strings.TrimSuffix(b.String(), "\n")
	}
	edSite := newSite(t, secrets.Map{}, map[string]string{
		"lead.yaml":     "\n" + makeYAML(5),
		"lines1.yaml":   makeYAML(1),
		"lines30.yaml":  makeYAML(30),
		"lines300.yaml": makeYAML(300),
	})
	for _, width := range []int{1280, 360} {
		wdCall("POST", "/session/"+sid+"/window/rect", map[string]any{"width": width, "height": 900})
		for _, tc := range []struct {
			slug  string
			check []int
		}{
			{"lead", []int{1, 2}},
			{"lines1", []int{1}},
			{"lines30", []int{1, 15, 30}},
			{"lines300", []int{1, 30, 150, 300}},
		} {
			wdCall("POST", "/session/"+sid+"/url", map[string]any{"url": edSite.URL + "/workflows/" + tc.slug + "/edit"})
			res := wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
				"script": `
					const checks = arguments[0];
					const ta = document.getElementById('text');
					const lines = document.querySelectorAll('.editor-gutter__line');
					const taStyle = getComputedStyle(ta);
					const taRect = ta.getBoundingClientRect();
					const padTop = parseFloat(taStyle.paddingTop);
					const lh = parseFloat(taStyle.lineHeight);
					const diffs = [];
					for (const n of checks) {
						const el = lines[n - 1];
						if (!el) { diffs.push({n, err: 'missing gutter line'}); continue; }
						const gTop = el.getBoundingClientRect().top;
						const tTop = taRect.top + padTop + (n - 1) * lh;
						diffs.push({n, diff: gTop - tTop, gTop, tTop});
					}
					return {
						cw: document.documentElement.clientWidth,
						sw: document.documentElement.scrollWidth,
						taScrollTop: ta.scrollTop,
						taScrollH: ta.scrollHeight,
						taClientH: ta.clientHeight,
						value: ta.value,
						diffs,
					};
				`,
				"args": []any{tc.check},
			})
			v, _ := res["value"].(map[string]any)
			if want := map[string]string{"lead": "\n" + makeYAML(5), "lines1": makeYAML(1), "lines30": makeYAML(30), "lines300": makeYAML(300)}[tc.slug]; v["value"] != want {
				t.Errorf("%s at %dpx: the editor does not hold the file byte for byte (starts %.20q)", tc.slug, width, v["value"])
			}
			if sw, cw := v["sw"].(float64), v["cw"].(float64); sw > cw {
				t.Errorf("%s editor overflows at %dpx: scrollWidth=%.0f > clientWidth=%.0f", tc.slug, width, sw, cw)
			}
			if sh, ch := v["taScrollH"].(float64), v["taClientH"].(float64); sh > ch+2 {
				t.Errorf("%s editor textarea scrolls vertically at %dpx: scrollHeight=%.0f > clientHeight=%.0f", tc.slug, width, sh, ch)
			}
			diffs, _ := v["diffs"].([]any)
			for _, raw := range diffs {
				d, _ := raw.(map[string]any)
				if errStr, ok := d["err"].(string); ok && errStr != "" {
					t.Errorf("%s at %dpx: %s", tc.slug, width, errStr)
					continue
				}
				if diff, _ := d["diff"].(float64); math.Abs(diff) > 1.5 {
					t.Errorf("%s at %dpx line %.0f misaligned by %.2fpx (gutter=%.1f, text=%.1f)", tc.slug, width, d["n"].(float64), diff, d["gTop"].(float64), d["tTop"].(float64))
				}
			}
		}
	}

	// Also check /users and /profile on an accounts site at 360px.
	wdCall("POST", "/session/"+sid+"/window/rect", map[string]any{"width": 360, "height": 800})
	accSrv := newAccountSite(t, accountSiteOpts{accounts: true})

	// Log in on accSrv in the browser.
	wdCall("POST", "/session/"+sid+"/url", map[string]any{"url": accSrv.URL + "/login"})
	checkPage("/login", accSrv.URL+"/login")
	wdCall("POST", "/session/"+sid+"/execute/sync", map[string]any{
		"script": `
			document.getElementById('name').value = 'ad';
			document.getElementById('password').value = arguments[0];
			document.querySelector('form').submit();
		`,
		"args": []any{pwAdmin},
	})
	time.Sleep(300 * time.Millisecond)
	checkPage("/users", accSrv.URL+"/users")
	checkPage("/profile", accSrv.URL+"/profile")
}
