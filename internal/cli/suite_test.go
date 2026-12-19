package cli

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

// The suite recipes in examples/suite/ run here against fakes of the
// sibling apps, so no Rapport, Cairn, TeChat, Datum or Penciled is needed:
// one HTTP server stands in for the REST APIs and a model, one MCP server
// for Cairn. The recipes and the example config are used as they are, but
// for the address of the local model.

// suiteCall is one request a fake saw.
type suiteCall struct {
	App, Method, Path, Auth, IdemKey string
	Body                             map[string]any
}

type suiteFake struct {
	mu       sync.Mutex
	calls    []suiteCall
	cards    []map[string]any
	cairnTok []string
	contacts map[string]int // external_id or email -> id
	bookings []map[string]any
}

func (f *suiteFake) record(c suiteCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

// find returns the calls to app whose path has the given suffix.
func (f *suiteFake) find(app, path string) []suiteCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []suiteCall
	for _, c := range f.calls {
		if c.App == app && strings.HasSuffix(c.Path, path) {
			out = append(out, c)
		}
	}
	return out
}

func (f *suiteFake) cardList() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.cards...)
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// ServeHTTP answers /<app>/... as that app would, for the calls the
// recipes make; anything else is a 404 so a wrong path fails the run.
func (f *suiteFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	app, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	path = "/" + path
	c := suiteCall{App: app, Method: r.Method, Path: path, Auth: r.Header.Get("Authorization"), IdemKey: r.Header.Get("Idempotency-Key")}
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		if err := json.Unmarshal(b, &c.Body); err != nil {
			reply(w, 400, map[string]any{"error": err.Error()})
			return
		}
	}
	f.record(c)
	want := map[string]string{"rapport": "Bearer rapport-token-for-tests", "techat": "Bearer techat-token-for-tests", "penciled": "Bearer penciled-token-for-tests"}
	if tok, ok := want[app]; ok && c.Auth != tok {
		reply(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	switch {
	case app == "rapport" && r.Method == "GET" && strings.HasPrefix(path, "/api/v1/deals/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(path, "/api/v1/deals/"))
		reply(w, 200, map[string]any{"data": map[string]any{"id": id, "name": "Smith kitchen remodel", "value": "18500.0", "status": "won"}})
	case app == "rapport" && r.Method == "POST" && path == "/api/v1/contacts/upsert":
		match, _ := c.Body["match_by"].(string)
		key, _ := c.Body[match].(string)
		if key == "" {
			reply(w, 422, map[string]any{"error": "no " + match})
			return
		}
		f.mu.Lock()
		id, found := f.contacts[key]
		if !found {
			id = 100 + len(f.contacts)
			f.contacts[key] = id
		}
		f.mu.Unlock()
		if found {
			reply(w, 200, map[string]any{"action": "updated", "data": map[string]any{"id": id}})
		} else {
			reply(w, 201, map[string]any{"action": "created", "data": map[string]any{"id": id}})
		}
	case app == "rapport" && r.Method == "POST" && path == "/api/v1/tasks":
		reply(w, 201, map[string]any{"data": map[string]any{"id": 7, "title": c.Body["title"]}})
	case app == "techat" && r.Method == "POST" && strings.HasPrefix(path, "/api/rooms/") && strings.HasSuffix(path, "/messages"):
		reply(w, 201, map[string]any{"id": 151, "body": c.Body["body"]})
	case app == "penciled" && r.Method == "GET" && path == "/api/v1/bookings":
		f.mu.Lock()
		list := append([]map[string]any{}, f.bookings...)
		f.mu.Unlock()
		reply(w, 200, map[string]any{"bookings": list})
	case app == "ollama" && r.Method == "POST" && path == "/v1/chat/completions":
		reply(w, 200, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "Overdue: Order cabinets (due 2026-12-15)."}}}})
	default:
		reply(w, 404, map[string]any{"error": "no route " + r.Method + " " + r.URL.Path})
	}
}

// cairnServer is a fake of Cairn's MCP server with the two tools the
// recipes call, and the bearer token each call came with.
func (f *suiteFake) cairnServer() http.Handler {
	s := sdk.NewServer(&sdk.Implementation{Name: "fake-cairn", Version: "1"}, nil)
	obj := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	integer, str := map[string]any{"type": "integer"}, map[string]any{"type": "string"}
	token := func(req *sdk.CallToolRequest) {
		if req.Extra != nil {
			f.mu.Lock()
			f.cairnTok = append(f.cairnTok, req.Extra.Header.Get("Authorization"))
			f.mu.Unlock()
		}
	}
	s.AddTool(&sdk.Tool{Name: "create_card", Description: "Adds a card to a board.",
		InputSchema: obj(map[string]any{"board_id": integer, "column_id": integer, "title": str, "description": str, "due_on": str}, "board_id", "title")},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			token(req)
			var in map[string]any
			json.Unmarshal(req.Params.Arguments, &in)
			f.mu.Lock()
			f.cards = append(f.cards, in)
			n := len(f.cards)
			f.mu.Unlock()
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf("Card %d added.", n)}}}, nil
		})
	s.AddTool(&sdk.Tool{Name: "list_items", Description: "Lists one kind of thing in a project.",
		InputSchema: obj(map[string]any{"project_id": integer, "type": str, "limit": integer, "cursor": str}, "project_id", "type")},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			token(req)
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: `[{"id":1,"title":"Order cabinets","due_on":"2026-12-15"}]`}}}, nil
		})
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil)
}

// whsec is the Standard Webhooks signing secret the fakes sign with.
var whsec = "whsec_" + base64.StdEncoding.EncodeToString([]byte("suite-signing-key-for-tests-0123"))

// suiteData makes a data folder with the example config (the local model
// moved to the fake) and every recipe, and the environment with the
// secrets they name. extra adds workflows by slug.
func suiteData(t *testing.T, extra map[string]string) (*suiteFake, string, map[string]string) {
	t.Helper()
	f := &suiteFake{contacts: map[string]int{}}
	api := httptest.NewServer(f)
	t.Cleanup(api.Close)
	cairn := httptest.NewServer(f.cairnServer())
	t.Cleanup(cairn.Close)

	data := t.TempDir()
	wfDir := filepath.Join(data, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := os.ReadFile(repo("examples", "suite", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const ollama = "http://127.0.0.1:11434/v1"
	if !strings.Contains(string(cfg), ollama) {
		t.Fatalf("examples/suite/config.yaml no longer names %s", ollama)
	}
	cfg = []byte(strings.Replace(string(cfg), ollama, api.URL+"/ollama/v1", 1))
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range suiteRecipes(t) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wfDir, filepath.Base(path)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for slug, body := range extra {
		if err := os.WriteFile(filepath.Join(wfDir, slug+".yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{
		"ONQ_DATA":                          data,
		"ONQ_SECRET_RAPPORT_URL":            api.URL + "/rapport",
		"ONQ_SECRET_RAPPORT_TOKEN":          "rapport-token-for-tests",
		"ONQ_SECRET_TECHAT_URL":             api.URL + "/techat",
		"ONQ_SECRET_TECHAT_TOKEN":           "techat-token-for-tests",
		"ONQ_SECRET_PENCILED_URL":           api.URL + "/penciled",
		"ONQ_SECRET_PENCILED_TOKEN":         "penciled-token-for-tests",
		"ONQ_SECRET_CAIRN_MCP_URL":          cairn.URL,
		"ONQ_SECRET_CAIRN_TOKEN":            "cairn-token-for-tests",
		"ONQ_SECRET_RAPPORT_WEBHOOK_SECRET": whsec,
		"ONQ_SECRET_DATUM_WEBHOOK_SECRET":   whsec,
	}
	return f, data, env
}

// suiteRecipes lists the workflow files in examples/suite/.
func suiteRecipes(t *testing.T) []string {
	t.Helper()
	files, _ := filepath.Glob(repo("examples", "suite", "*.yaml"))
	var out []string
	for _, f := range files {
		if filepath.Base(f) != "config.yaml" {
			out = append(out, f)
		}
	}
	if len(out) < 5 {
		t.Fatalf("want at least 5 suite recipes, have %d", len(out))
	}
	return out
}

func TestSuiteRecipesValidate(t *testing.T) {
	_, data, env := suiteData(t, nil)
	if code, stdout, stderr := runEnv(t, env, "--data", data, "validate"); code != exit.OK {
		t.Fatalf("validate: exit %d\n%s%s", code, stdout, stderr)
	}
	for _, f := range suiteRecipes(t) {
		b, _ := os.ReadFile(f)
		for _, line := range []string{"\n# Needs: ", "\n# Try it: onq run examples/suite/"} {
			if !strings.Contains(string(b), line) {
				t.Errorf("%s has no %q line", filepath.Base(f), strings.TrimSpace(line))
			}
		}
	}
	// Without the Cairn secrets, validate says so before anything runs.
	delete(env, "ONQ_SECRET_CAIRN_TOKEN")
	if code, stdout, _ := runEnv(t, env, "--data", data, "validate"); code != exit.Invalid || !strings.Contains(stdout, `"cairn_token"`) {
		t.Errorf("validate without cairn_token: exit %d\n%s", code, stdout)
	}
}

// Each recipe runs by hand with the command its header gives.
func TestSuiteRecipesRun(t *testing.T) {
	f, data, env := suiteData(t, nil)
	for _, path := range suiteRecipes(t) {
		b, _ := os.ReadFile(path)
		var args []string
		for _, line := range strings.Split(string(b), "\n") {
			if rest, ok := strings.CutPrefix(line, "# Try it: onq "); ok {
				args = strings.Fields(rest)
			}
		}
		for i, a := range args {
			if strings.HasPrefix(a, "examples/") {
				args[i] = repo(strings.Split(a, "/")...)
			}
		}
		t.Run(filepath.Base(path), func(t *testing.T) {
			code, stdout, stderr := runEnv(t, env, append([]string{"--data", data, "--json"}, args...)...)
			if code != exit.OK {
				t.Fatalf("onq %s: exit %d\n%s%s", strings.Join(args, " "), code, stdout, stderr)
			}
			if !strings.Contains(stdout, `"status":"ok"`) {
				t.Errorf("not ok:\n%s", stdout)
			}
			for _, tok := range []string{"rapport-token-for-tests", "techat-token-for-tests", "cairn-token-for-tests", "penciled-token-for-tests"} {
				if strings.Contains(stdout+stderr, tok) {
					t.Errorf("a secret is in the output:\n%s", stdout)
				}
			}
		})
	}

	// What the fakes saw.
	if got := f.find("rapport", "/api/v1/deals/57"); len(got) != 1 {
		t.Errorf("deal fetched %d times", len(got))
	}
	won := f.find("techat", "/api/rooms/general/messages")
	if len(won) != 2 || !strings.Contains(fmt.Sprint(won[0].Body["body"], won[1].Body["body"]), "Deal won: Smith kitchen remodel") {
		t.Errorf("general room: %+v", won)
	}
	if !strings.Contains(fmt.Sprint(won[0].Body["body"], won[1].Body["body"]), "Overdue: Order cabinets") {
		t.Errorf("digest not posted: %+v", won)
	}
	ops := f.find("techat", "/api/rooms/ops/messages")
	if len(ops) != 1 || ops[0].Body["body"] != `OnQ: rapport-deal-won failed (run 412): step "deal": GET returned 502` || ops[0].IdemKey != "onq-run-412" {
		t.Errorf("ops room: %+v", ops)
	}
	tasks := f.find("rapport", "/api/v1/tasks")
	if len(tasks) != 1 || tasks[0].Body["due_on"] != "2027-01-12" || tasks[0].Body["subject_id"] != 101.0 || tasks[0].IdemKey != "penciled-88" {
		t.Errorf("tasks: %+v", tasks)
	}
	ups := f.find("rapport", "/api/v1/contacts/upsert")
	if len(ups) != 2 || ups[0].Body["external_id"] != "datum-row-301" || ups[1].Body["email"] != "grace@example.com" {
		t.Errorf("upserts: %+v", ups)
	}
	cards := f.cardList()
	titles := ""
	for _, c := range cards {
		titles += fmt.Sprint(c["title"], "|", c["due_on"], "\n")
	}
	for _, want := range []string{"Kickoff: Smith kitchen remodel|<nil>", "Triage new lead: Ada Lovelace|<nil>", "intro-call: Grace Hopper|2027-01-12"} {
		if !strings.Contains(titles, want+"\n") {
			t.Errorf("no card %q in\n%s", want, titles)
		}
	}
	for _, tok := range f.cairnTok {
		if tok != "Bearer cairn-token-for-tests" {
			t.Errorf("Cairn saw Authorization %q", tok)
		}
	}

	// The same form row again updates the lead and opens no second card.
	n := len(f.cardList())
	code, stdout, stderr := runEnv(t, env, "--data", data, "run", "datum-form-triage", "--payload", repo("examples", "suite", "payloads", "datum-form-triage.json"))
	if code != exit.OK || len(f.cardList()) != n {
		t.Errorf("rerun of the form: exit %d, cards %d then %d\n%s%s", code, n, len(f.cardList()), stdout, stderr)
	}
}

// signedPost sends body to url signed as Standard Webhooks, with id as the
// webhook-id, and returns the status and the decoded answer.
func signedPost(t *testing.T, url, id, body string) (int, map[string]any) {
	t.Helper()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(whsec, "whsec_"))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "." + body))
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", ts)
	req.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// Under serve: signed deliveries start runs, a redelivery is answered with
// the first run, a bad signature starts none, the poll reads Penciled with
// its token, and a failed run of another workflow reaches the ops room.
func TestSuiteRecipesServe(t *testing.T) {
	failing := "name: Always fails\non:\n  webhook:\n    path: /hooks/fails\nsteps:\n  - name: down\n    http:\n      url: ${secrets.rapport_url}/nope\n"
	f, data, env := suiteData(t, map[string]string{"always-fails": failing})
	f.bookings = []map[string]any{{"id": 1, "event_type": "intro-call", "start": "2027-01-12T14:00:00Z", "name": "Old Booking", "email": "old@example.com"}}
	base, logs, _ := startServe(t, data, env)

	wait := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("waited for %s\n%s", what, logs)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	// The first poll reads Penciled and records what is there: no run.
	wait("the first poll", func() bool { return len(f.find("penciled", "/api/v1/bookings")) > 0 })
	if got := f.find("penciled", "/api/v1/bookings")[0]; got.Auth != "Bearer penciled-token-for-tests" {
		t.Errorf("penciled saw %q", got.Auth)
	}

	deal, _ := os.ReadFile(repo("examples", "suite", "payloads", "rapport-deal-won.json"))
	var p struct{ Body json.RawMessage }
	json.Unmarshal(deal, &p)
	code, first := signedPost(t, base+"/hooks/rapport/deal-won", "msg_1", string(p.Body))
	if code != 202 {
		t.Fatalf("deal won: %d %v", code, first)
	}
	// Rapport retries with the same event id (and a new message id).
	code, again := signedPost(t, base+"/hooks/rapport/deal-won", "msg_2", string(p.Body))
	if code != 202 || again["duplicate"] != true || again["run_id"] != first["run_id"] {
		t.Errorf("redelivery: %d %v, first %v", code, again, first)
	}
	// A forged delivery is refused.
	req, _ := http.NewRequest("POST", base+"/hooks/rapport/deal-won", strings.NewReader(string(p.Body)))
	req.Header.Set("Content-Type", "application/json")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 401 {
		t.Errorf("unsigned delivery: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}

	form, _ := os.ReadFile(repo("examples", "suite", "payloads", "datum-form-triage.json"))
	json.Unmarshal(form, &p)
	if code, out := signedPost(t, base+"/hooks/datum/form", "msg_2f9a1c", string(p.Body)); code != 202 {
		t.Fatalf("form: %d %v", code, out)
	}
	if code, out := signedPost(t, base+"/hooks/datum/form", "msg_2f9a1c", string(p.Body)); code != 202 || out["duplicate"] != true {
		t.Errorf("form redelivery: %d %v", code, out)
	}
	wait("two cards", func() bool { return len(f.cardList()) == 2 })
	if n := len(f.find("rapport", "/api/v1/contacts/upsert")); n != 1 {
		t.Errorf("%d upserts, want 1", n)
	}

	req, _ = http.NewRequest("POST", base+"/hooks/fails", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	wait("the ops alert", func() bool { return len(f.find("techat", "/api/rooms/ops/messages")) == 1 })
	body := fmt.Sprint(f.find("techat", "/api/rooms/ops/messages")[0].Body["body"])
	if !strings.HasPrefix(body, "OnQ: always-fails failed (run ") || !strings.Contains(body, `step "down": status 401`) {
		t.Errorf("alert: %q", body)
	}
	if strings.Contains(body, env["ONQ_SECRET_RAPPORT_URL"]) {
		t.Errorf("alert leaks a secret: %q", body)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(f.cardList()); n != 2 {
		t.Errorf("%d cards after the redeliveries, want 2", n)
	}
	if n := len(f.find("rapport", "/api/v1/tasks")); n != 0 {
		t.Errorf("the first poll started %d runs", n)
	}
}
