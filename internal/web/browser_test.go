package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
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

	// Build a site with runs, a normal workflow, and a long-slug workflow (as in
	// the /runs workflow filter <select> and /workflows/<slug> recent runs table).
	runs := everyStatus()
	runs[0].FiredBy = "keith"
	runs[0].Workflow = "a"
	longSlug := "very-long-workflow-slug-that-must-not-push-the-viewport-past-360px-wide"
	runs[1].Workflow = longSlug
	wfA := &workflow.Workflow{
		Slug:    "a",
		Name:    "Alpha",
		Trigger: workflow.Trigger{Kind: workflow.Webhook, Path: "/hooks/a"},
		Steps:   []*workflow.Step{{Name: "fetch", Kind: "http"}},
	}
	wfLong := &workflow.Workflow{
		Slug:    longSlug,
		Name:    "Long",
		Trigger: workflow.Trigger{Kind: workflow.Webhook, Path: "/hooks/long"},
		Steps:   []*workflow.Step{{Name: "fetch", Kind: "http"}},
	}
	files := []File{
		{Path: "/data/workflows/a.yaml", Workflow: wfA, Active: true, Source: []byte("name: Alpha\n")},
		{Path: "/data/workflows/" + longSlug + ".yaml", Workflow: wfLong, Active: true, Source: []byte("name: Long\n")},
	}
	openSrv := fakeSite(t, secrets.Map{}, runs, files)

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

	for _, p := range []string{"/", "/runs", "/workflows/a", "/runs/1", "/settings"} {
		checkPage(p, openSrv.URL+p)
	}

	// Also check /users and /profile on an accounts site.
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
