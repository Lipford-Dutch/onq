package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

//go:embed templates/*.html templates/onq-mark.svg
var templateFiles embed.FS

// funcs are what the templates may call besides the built-ins.
var funcs = template.FuncMap{
	"icon":        icon,
	"mark":        func() template.HTML { return markSVG },
	"triggerIcon": func(kind string) string { return iconFor(triggerIcons, kind, "play") },
	"kindIcon":    func(kind string) string { return iconFor(kindIcons, kind, "list") },
	"statusIcon":  func(status string) string { return iconFor(statusIcons, status, "circle-x") },
}

// parsePages parses each page with the layout. It panics, failing the
// build's tests, on a template error or an icon name no file has.
func parsePages() map[string]*template.Template {
	for _, m := range []map[string]string{triggerIcons, kindIcons, statusIcons} {
		for _, n := range m {
			if _, ok := icons[n]; !ok {
				panic(fmt.Sprintf("no icon %q in static/icons", n))
			}
		}
	}
	pages := map[string]*template.Template{}
	for _, name := range []string{"workflows", "workflow", "editor", "delete", "runs", "run", "settings", "error", "login", "profile", "users", "user-remove", "tokens"} {
		files := []string{"templates/layout.html", "templates/" + name + ".html"}
		for _, f := range files {
			b, err := templateFiles.ReadFile(f)
			if err != nil {
				panic(err)
			}
			checkIcons(f, string(b))
		}
		pages[name] = template.Must(template.New(name).Funcs(funcs).ParseFS(templateFiles, files...))
	}
	return pages
}

// Page sizes.
const (
	runsPerPage   = 50
	recentRuns    = 10
	maxPayload    = 1 << 20 // a pasted payload, in bytes
	runningReload = 5       // seconds between reloads of a running/queued run's page
)

// statuses are the run statuses in the order the filter offers them.
var statuses = []string{out.Queued, out.Running, out.OK, out.Failed, out.Cancelled, out.Skipped}

// runRow is one run as a table row or a run's header shows it.
type runRow struct {
	ID         int64
	Workflow   string
	Trigger    string
	RerunOf    int64
	FiredBy    string // the account that fired it by hand; "" otherwise
	Status     string
	Started    string // local time, as the CLI shows it
	StartedISO string
	Took       string      // how long it took, or has taken while running
	Chain      []chainStep // the small chain of a table row; nil elsewhere
}

// chainStep is one marker in a step chain.
type chainStep struct {
	Name, Kind, Status string // Status "" for a step not reached
}

func (s *server) runRow(r store.Run) runRow {
	end := r.Finished
	if end.IsZero() {
		end = s.Now()
	}
	return runRow{
		ID: r.ID, Workflow: s.clean(r.Workflow), Trigger: s.clean(r.Trigger), RerunOf: r.RerunOf, FiredBy: s.clean(r.FiredBy),
		Status: status(r.Status), Started: out.Time(r.Started), StartedISO: r.Started.UTC().Format(time.RFC3339),
		Took: out.Duration(max(end.Sub(r.Started), 0)),
	}
}

// tableRow is a run as a table row shows it, with the small chain of its
// steps; a run that cannot be read shows without one.
func (s *server) tableRow(r store.Run) runRow {
	row := s.runRow(r)
	if chain, err := s.History.Chain(r.ID); err == nil {
		for _, st := range chain {
			stStatus := status(st.Status)
			if st.Kind == "stop" && stStatus == out.OK {
				stStatus = out.Skipped
			}
			row.Chain = append(row.Chain, chainStep{Name: s.clean(st.Name), Kind: s.clean(st.Kind), Status: stStatus})
		}
	}
	return row
}

// status keeps the word to a known run or step status, so the pill's class
// and word always agree.
func status(word string) string {
	if word == out.Reused {
		return word
	}
	for _, s := range statuses {
		if word == s {
			return s
		}
	}
	return out.Failed
}

// wfRow is one workflow file as the list and its page show it.
type wfRow struct {
	Slug, Name, Trigger, Path, File string
	Kind                            string // the trigger's kind, for its icon
	TriggerKind, TriggerDetail      string
	Valid                           bool // the file as it is now
	Active                          bool // a version of it runs (Valid, or an earlier one)
	Paused                          bool // enabled: false in YAML
	LastPoll                        string
	LastPollErr                     string
	NextFire                        string
	Errors                          []string
	Last                            *runRow
}

func (s *server) wfRow(f File) wfRow {
	row := wfRow{
		Slug: s.clean(f.Workflow.Slug), Name: s.clean(f.Workflow.Name),
		Path: s.clean(f.Path), File: s.clean(filepath.Base(f.Path)),
		Valid: len(f.Errors) == 0, Active: f.Active,
		Paused: f.Workflow != nil && !f.Workflow.Enabled(),
	}
	if row.Active {
		row.Kind = f.Workflow.Trigger.Kind
		row.TriggerKind = s.clean(f.Workflow.Trigger.Kind)
		row.TriggerDetail = s.clean(f.Workflow.Trigger.Detail())
		row.Trigger = s.clean(strings.TrimSpace(f.Workflow.Trigger.Kind + " " + f.Workflow.Trigger.Detail()))
	}
	if !f.Health.LastPoll.IsZero() {
		row.LastPoll = out.Time(f.Health.LastPoll)
	}
	row.LastPollErr = s.clean(f.Health.LastPollErr)
	if !f.Health.NextFire.IsZero() && !row.Paused {
		row.NextFire = out.Time(f.Health.NextFire)
	}
	for _, e := range f.Errors {
		row.Errors = append(row.Errors, s.clean(e))
	}
	return row
}

// pretty is v as indented JSON, redacted, in pieces for the payload viewer.
func (s *server) pretty(v any) []seg {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s.Redactor.Value(v)); err != nil {
		return segments(s.clean(fmt.Sprint(v)))
	}
	return segments(s.clean(strings.TrimSuffix(b.String(), "\n")))
}

// seg is a piece of a payload: plain text, a key (k), string (s), number (n),
// boolean/null (b), comment (c) or a redacted value.
type seg struct{ Class, Text string }

var (
	keyRE        = regexp.MustCompile(`^(\s*)("(?:[^"\\]|\\.)*")(: )`)
	yamlKeyRE    = regexp.MustCompile(`^(\s*(?:-\s+)?)([A-Za-z0-9_.-]+)(:(?:\s+|$))`)
	yamlComment  = regexp.MustCompile(`^(\s*)(#.*)$`)
	jsonStringRE = regexp.MustCompile(`^("(?:[^"\\]|\\.)*")(,?)$`)
	jsonNumberRE = regexp.MustCompile(`^(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)(,?)$`)
	jsonBoolRE   = regexp.MustCompile(`^(true|false|null)(,?)$`)
	jsonItemRE   = regexp.MustCompile(`^(\s*)("(?:[^"\\]|\\.)*"|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null)(,?)$`)
	redactedRE   = regexp.MustCompile(`•••• \$\{secrets\.[a-z0-9_]+\}`)
)

// appendRedacted splits text on redaction marks, giving non-redacted spans cls.
func appendRedacted(out []seg, text, cls string) []seg {
	at := 0
	for _, r := range redactedRE.FindAllStringIndex(text, -1) {
		if r[0] > at {
			out = append(out, seg{Class: cls, Text: text[at:r[0]]})
		}
		out = append(out, seg{Class: "redacted", Text: text[r[0]:r[1]]})
		at = r[1]
	}
	if at < len(text) {
		out = append(out, seg{Class: cls, Text: text[at:]})
	}
	return out
}

// appendValue highlights a JSON or YAML scalar value while preserving redaction marks.
func appendValue(out []seg, val string) []seg {
	if m := jsonStringRE.FindStringSubmatch(val); m != nil {
		out = appendRedacted(out, m[1], "s")
		if m[2] != "" {
			out = append(out, seg{Text: m[2]})
		}
		return out
	}
	if m := jsonNumberRE.FindStringSubmatch(val); m != nil {
		out = append(out, seg{Class: "n", Text: m[1]})
		if m[2] != "" {
			out = append(out, seg{Text: m[2]})
		}
		return out
	}
	if m := jsonBoolRE.FindStringSubmatch(val); m != nil {
		out = append(out, seg{Class: "b", Text: m[1]})
		if m[2] != "" {
			out = append(out, seg{Text: m[2]})
		}
		return out
	}
	return appendRedacted(out, val, "")
}

// segments splits redacted JSON or YAML text into pieces: keys, strings,
// numbers, booleans, comments, and every redaction mark.
func segments(text string) []seg {
	var out []seg
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			out = append(out, seg{Text: "\n"})
		}
		if m := yamlComment.FindStringSubmatch(line); m != nil {
			if m[1] != "" {
				out = append(out, seg{Text: m[1]})
			}
			out = appendRedacted(out, m[2], "c")
			continue
		}
		if m := keyRE.FindStringSubmatch(line); m != nil {
			out = append(out, seg{Text: m[1]}, seg{Class: "k", Text: m[2]}, seg{Text: m[3]})
			out = appendValue(out, line[len(m[0]):])
			continue
		}
		if m := jsonItemRE.FindStringSubmatch(line); m != nil {
			if m[1] != "" {
				out = append(out, seg{Text: m[1]})
			}
			out = appendValue(out, m[2]+m[3])
			continue
		}
		if m := yamlKeyRE.FindStringSubmatch(line); m != nil {
			if m[1] != "" {
				out = append(out, seg{Text: m[1]})
			}
			out = append(out, seg{Class: "k", Text: m[2]}, seg{Text: m[3]})
			rest := line[len(m[0]):]
			if rest != "" {
				if idx := strings.Index(rest, " #"); idx >= 0 && !strings.HasPrefix(rest, `"`) && !strings.HasPrefix(rest, `'`) {
					out = appendValue(out, rest[:idx])
					out = append(out, seg{Text: " "})
					out = appendRedacted(out, rest[idx+1:], "c")
				} else {
					out = appendValue(out, rest)
				}
			}
			continue
		}
		out = appendRedacted(out, line, "")
	}
	return out
}

type workflowsPage struct {
	base
	Dir        string
	Summary    string
	CanEdit    bool
	GitProblem string
	Workflows  []wfRow
}

// workflows is GET /: every workflow, its trigger and its last run.
func (s *server) workflows(w http.ResponseWriter, r *http.Request) {
	files, err := s.Workflows.Workflows()
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	p := workflowsPage{base: s.base(w, r, "workflows"), Dir: s.clean(s.Workflows.Dir()), CanEdit: s.mayEdit(r), GitProblem: s.takeNotice(r.URL.Query().Get("notice"))}
	failing, invalid := 0, 0
	for _, f := range files {
		row := s.wfRow(f)
		if !row.Valid {
			invalid++
		}
		last, err := s.History.List(store.Filter{Workflow: f.Workflow.Slug, Limit: 1})
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if len(last) == 1 {
			lr := s.tableRow(last[0])
			row.Last = &lr
			if lr.Status == out.Failed {
				failing++
			}
		}
		p.Workflows = append(p.Workflows, row)
	}
	if n := len(p.Workflows); n > 0 {
		label := "workflows"
		if n == 1 {
			label = "workflow"
		}
		parts := []string{fmt.Sprintf("%d %s", n, label)}
		if failing > 0 {
			parts = append(parts, fmt.Sprintf("%d failing", failing))
		}
		if invalid > 0 {
			parts = append(parts, fmt.Sprintf("%d invalid", invalid))
		}
		p.Summary = strings.Join(parts, " · ")
	}
	s.page(w, http.StatusOK, "workflows", p)
}

type runsTable struct {
	Runs         []runRow
	HideWorkflow bool
}

type stepRow struct {
	Name    string
	Kind    string
	Summary string
	If      string
}

func (s *server) stepSummary(st *workflow.Step) (summary, cond string) {
	if st.If != nil {
		if str, ok := st.If.Value.(string); ok {
			cond = s.clean(strings.TrimSpace(str))
		}
	}
	cfg := st.Config
	if cfg == nil {
		return "", cond
	}
	var raw string
	switch st.Kind {
	case "http":
		if cfg.Kind == steps.MapNode {
			method := "GET"
			if m, ok := cfg.Map["method"]; ok {
				if str, ok := m.Value.(string); ok && strings.TrimSpace(str) != "" {
					method = strings.TrimSpace(str)
				}
			}
			if u, ok := cfg.Map["url"]; ok {
				if str, ok := u.Value.(string); ok && strings.TrimSpace(str) != "" {
					raw = method + " " + strings.TrimSpace(str)
				}
			}
		}
	case "command":
		if cfg.Kind == steps.MapNode {
			if sh, ok := cfg.Map["shell"]; ok {
				if str, ok := sh.Value.(string); ok {
					line, _, _ := strings.Cut(strings.TrimSpace(str), "\n")
					raw = strings.TrimSpace(line)
				}
			} else if argv, ok := cfg.Map["argv"]; ok && argv.Kind == steps.ListNode {
				var parts []string
				for _, item := range argv.List {
					if str, ok := item.Value.(string); ok {
						parts = append(parts, str)
					}
				}
				raw = strings.Join(parts, " ")
			}
		}
	case "mcp":
		if cfg.Kind == steps.MapNode {
			var srv, tool string
			if n, ok := cfg.Map["server"]; ok {
				if str, ok := n.Value.(string); ok {
					srv = strings.TrimSpace(str)
				}
			}
			if n, ok := cfg.Map["tool"]; ok {
				if str, ok := n.Value.(string); ok {
					tool = strings.TrimSpace(str)
				}
			}
			if srv != "" && tool != "" {
				raw = srv + " / " + tool
			} else if srv != "" {
				raw = srv
			} else {
				raw = tool
			}
		}
	case "agent":
		if cfg.Kind == steps.MapNode {
			var use, prompt string
			if n, ok := cfg.Map["use"]; ok {
				if str, ok := n.Value.(string); ok {
					use = strings.TrimSpace(str)
				}
			}
			if n, ok := cfg.Map["prompt"]; ok {
				if str, ok := n.Value.(string); ok {
					line, _, _ := strings.Cut(strings.TrimSpace(str), "\n")
					prompt = strings.TrimSpace(line)
				}
			}
			if use != "" && prompt != "" {
				raw = use + " — " + prompt
			} else if use != "" {
				raw = use
			} else {
				raw = prompt
			}
		}
	case "stop":
		if cfg.Kind == steps.ScalarNode {
			if str, ok := cfg.Value.(string); ok {
				raw = strings.TrimSpace(str)
			}
		}
	}
	if runes := []rune(raw); len(runes) > 100 {
		raw = string(runes[:99]) + "…"
	}
	return s.clean(raw), cond
}

type dryRunStepView struct {
	Name         string
	Kind         string
	Phase        string
	If           string
	IfStatus     string
	IfError      string
	WouldRun     string
	BadgeClass   string
	BadgeLabel   string
	Config       []seg
	HasConfig    bool
	ConfigErrors []string
	Unresolved   []string
	ForEachCount *int
	ForEachError string
}

type dryRunView struct {
	Steps  []dryRunStepView
	Errors []string
}

type secretNamer interface {
	SecretNames() []string
}

func (s *server) secretNames() []string {
	if sn, ok := s.Workflows.(secretNamer); ok {
		return sn.SecretNames()
	}
	if s.Settings.SecretNames != nil {
		return s.Settings.SecretNames()
	}
	return nil
}

type workflowPage struct {
	base
	WF           wfRow
	CanEdit      bool
	GitProblem   string
	Steps        []stepRow
	OnFailure    []stepRow
	Source       []seg
	Runs         []runRow
	RunsTable    runsTable
	Payload      string
	PayloadError string
	WebhookURL   string
	WebhookCurl  string
	DryRun       *dryRunView
}

// findWorkflow returns the file with this slug, or false.
func (s *server) findWorkflow(slug string) (File, bool, error) {
	files, err := s.Workflows.Workflows()
	if err != nil {
		return File{}, false, err
	}
	for _, f := range files {
		if f.Workflow.Slug == slug {
			return f, true, nil
		}
	}
	return File{}, false, nil
}

// workflow is GET /workflows/<slug>.
func (s *server) workflow(w http.ResponseWriter, r *http.Request) {
	s.workflowPage(w, r, http.StatusOK, "", "", nil)
}

// webhookURL builds the full external URL for a webhook path, respecting
// Host and X-Forwarded-Proto when trust_proxy is enabled.
func (s *server) webhookURL(r *http.Request, path string) string {
	scheme := "http"
	if s.secure(r) {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1:8377"
	}
	return scheme + "://" + host + path
}

func (s *server) webhookCurl(fullURL string, t workflow.Trigger) string {
	var b strings.Builder
	b.WriteString("curl -X POST ")
	b.WriteString(fullURL)
	if t.Secret != "" {
		if t.Signature == nil {
			b.WriteString(" \\\n  -H \"X-OnQ-Secret: $HOOK_SECRET\"")
		} else if t.Signature.Scheme == workflow.SigHMACSHA256 {
			b.WriteString(" \\\n  -H \"")
			b.WriteString(t.Signature.Header)
			b.WriteString(": ")
			b.WriteString(t.Signature.Prefix)
			b.WriteString("$SIGNATURE\"")
		} else if t.Signature.Scheme == workflow.SigStandardWebhook {
			b.WriteString(" \\\n  -H \"webhook-id: msg_1\" -H \"webhook-timestamp: $(date +%s)\" -H \"webhook-signature: v1,$SIGNATURE\"")
		}
	}
	b.WriteString(" \\\n  -H 'Content-Type: application/json' \\\n  -d '{\"hello\": \"world\"}'")
	return b.String()
}

// workflowPage renders a workflow's page, with the firing form holding
// payload and, after a bad one, why it was refused.
func (s *server) workflowPage(w http.ResponseWriter, r *http.Request, code int, payload, payloadErr string, preview *dryRunView) {
	slug := r.PathValue("slug")
	f, ok, err := s.findWorkflow(slug)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
		return
	}
	runs, err := s.History.List(store.Filter{Workflow: slug, Limit: recentRuns})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if payload == "" {
		payload = "{}"
		if len(runs) > 0 && !isEmptyPayload(runs[0].Payload) {
			if b, err := json.MarshalIndent(s.Redactor.Value(runs[0].Payload), "", "  "); err == nil {
				payload = string(b)
			}
		}
	}
	p := workflowPage{
		base: s.base(w, r, "workflows"), WF: s.wfRow(f), CanEdit: s.mayEdit(r), GitProblem: s.takeNotice(r.URL.Query().Get("notice")), Source: segments(s.clean(string(f.Source))),
		Payload: s.clean(payload), PayloadError: s.clean(payloadErr), DryRun: preview,
	}
	if f.Active && f.Workflow.Trigger.Kind == workflow.Webhook && f.Workflow.Trigger.Path != "" {
		p.WebhookURL = s.clean(s.webhookURL(r, f.Workflow.Trigger.Path))
		p.WebhookCurl = s.clean(s.webhookCurl(p.WebhookURL, f.Workflow.Trigger))
	}
	for _, st := range f.Workflow.Steps {
		sum, cond := s.stepSummary(st)
		p.Steps = append(p.Steps, stepRow{Name: s.clean(st.Name), Kind: s.clean(st.Kind), Summary: sum, If: cond})
	}
	for _, st := range f.Workflow.OnFailure {
		sum, cond := s.stepSummary(st)
		p.OnFailure = append(p.OnFailure, stepRow{Name: s.clean(st.Name), Kind: s.clean(st.Kind), Summary: sum, If: cond})
	}
	for _, run := range runs {
		p.Runs = append(p.Runs, s.tableRow(run))
	}
	p.RunsTable = runsTable{Runs: p.Runs, HideWorkflow: true}
	s.page(w, code, "workflow", p)
}

// fire is POST /workflows/<slug>/run: start a run with a pasted payload.
func (s *server) fire(w http.ResponseWriter, r *http.Request) {
	text := strings.TrimSpace(r.PostFormValue("payload"))
	var payload any = map[string]any{}
	if text != "" {
		v, err := steps.DecodeJSON(strings.NewReader(text))
		if err != nil {
			s.workflowPage(w, r, http.StatusBadRequest, text, "The payload is not valid JSON: "+err.Error(), nil)
			return
		}
		payload = v
	}
	s.start(w, r, r.PathValue("slug"), payload, store.Meta{})
}

// dryRun is POST /workflows/<slug>/dry-run: preview expressions and step
// conditions inline without executing any step or recording a run.
func (s *server) dryRun(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	text := strings.TrimSpace(r.PostFormValue("payload"))
	var payload any = map[string]any{}
	if text != "" {
		v, err := steps.DecodeJSON(strings.NewReader(text))
		if err != nil {
			s.workflowPage(w, r, http.StatusBadRequest, text, "The payload is not valid JSON: "+err.Error(), nil)
			return
		}
		payload = v
	}
	f, ok, err := s.findWorkflow(slug)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
		return
	}
	if !f.Active || f.Workflow == nil {
		var errs []string
		for _, e := range f.Errors {
			errs = append(errs, s.clean(e))
		}
		s.fail(w, r, http.StatusConflict, "Not previewed", fmt.Sprintf("The workflow %s does not validate, so it could not be previewed. Fix the file and try again:", slug), errs)
		return
	}
	res := engine.DryRun(r.Context(), f.Workflow, payload, engine.DryRunOptions{
		SecretNames: s.secretNames(),
		Redactor:    s.Redactor,
	})
	view := &dryRunView{
		Steps:  make([]dryRunStepView, 0, len(res.Steps)),
		Errors: make([]string, 0, len(res.Errors)),
	}
	for _, e := range res.Errors {
		view.Errors = append(view.Errors, s.clean(e))
	}
	for _, st := range res.Steps {
		sv := dryRunStepView{
			Name:         s.clean(st.Name),
			Kind:         s.clean(st.Kind),
			Phase:        s.clean(st.Phase),
			If:           s.clean(st.If),
			IfStatus:     st.IfStatus,
			IfError:      s.clean(st.IfError),
			WouldRun:     st.WouldRun,
			BadgeClass:   out.OK,
			BadgeLabel:   "would run",
			ForEachCount: st.ForEachCount,
			ForEachError: s.clean(st.ForEachError),
		}
		switch {
		case st.IfStatus == engine.IfError || st.ForEachError != "" || len(st.ConfigErrors) > 0:
			sv.BadgeClass = out.Failed
			sv.BadgeLabel = "error"
		case st.WouldRun == "no":
			sv.BadgeClass = out.Skipped
			sv.BadgeLabel = "skipped"
		case st.WouldRun == "maybe":
			sv.BadgeClass = out.Queued
			sv.BadgeLabel = "maybe"
		}
		if st.Config != nil {
			sv.HasConfig = true
			sv.Config = s.pretty(st.Config)
		}
		for _, e := range st.ConfigErrors {
			sv.ConfigErrors = append(sv.ConfigErrors, s.clean(e))
		}
		for _, u := range st.Unresolved {
			sv.Unresolved = append(sv.Unresolved, s.clean(u))
		}
		view.Steps = append(view.Steps, sv)
	}
	if text == "" {
		text = "{}"
	}
	s.workflowPage(w, r, http.StatusOK, text, "", view)
}

// start starts a run and sends the browser to it.
func (s *server) start(w http.ResponseWriter, r *http.Request, slug string, payload any, meta store.Meta) {
	meta.Trigger, meta.FiredBy = "manual", s.who(r).account
	id, err := s.Runner.Start(slug, payload, meta)
	var invalid *InvalidError
	switch {
	case errors.As(err, &invalid):
		var errs []string
		for _, e := range invalid.Errors {
			errs = append(errs, s.clean(e))
		}
		s.fail(w, r, http.StatusConflict, "Not started", fmt.Sprintf("The workflow %s does not validate, so it was not run. Fix the file and try again:", slug), errs)
	case errors.Is(err, ErrNoWorkflow):
		s.fail(w, r, http.StatusNotFound, "Not started", fmt.Sprintf("There is no workflow %q any more. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
	case err != nil:
		s.serverError(w, r, err)
	default:
		http.Redirect(w, r, "/runs/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
	}
}

type filterLink struct {
	Label  string
	Href   string
	Active bool
}

type runsPage struct {
	base
	Statuses         []string
	StatusLinks      []filterLink
	Slugs            []string
	Status, Workflow string
	Query, From, To  string
	ClearHref        string
	Runs             []runRow
	RunsTable        runsTable
	Newest, Older    string // links; empty when there is no such page
}

var statusLabels = map[string]string{
	"":            "All",
	out.Queued:    "Queued",
	out.Running:   "Running",
	out.OK:        "OK",
	out.Failed:    "Failed",
	out.Skipped:   "Skipped",
	out.Cancelled: "Cancelled",
}

// runs is GET /runs: newest first, filtered by ?status=, ?workflow=, ?q=,
// ?from=, ?to=, paged by ?before=<id>.
func (s *server) runs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	fromRaw := strings.TrimSpace(q.Get("from"))
	toRaw := strings.TrimSpace(q.Get("to"))
	f := store.Filter{Workflow: q.Get("workflow"), Status: q.Get("status"), Query: query, Limit: runsPerPage + 1}
	if f.Status != "" && status(f.Status) != f.Status {
		s.fail(w, r, http.StatusBadRequest, "Bad filter", fmt.Sprintf("%q is not a run status; a run is queued, running, ok, failed, cancelled or skipped.", f.Status), nil)
		return
	}
	if fromRaw != "" {
		from, err := store.ParseFrom(fromRaw)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "Bad filter", err.Error(), nil)
			return
		}
		f.From = from
	}
	if toRaw != "" {
		to, toExclusive, err := store.ParseTo(toRaw)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "Bad filter", err.Error(), nil)
			return
		}
		f.To, f.ToExclusive = to, toExclusive
	}
	if b := q.Get("before"); b != "" {
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n < 1 {
			s.fail(w, r, http.StatusBadRequest, "Bad page", fmt.Sprintf("%q is not a run id.", b), nil)
			return
		}
		f.Before = n
	}
	runs, err := s.History.List(f)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	files, err := s.Workflows.Workflows()
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	p := runsPage{
		base:     s.base(w, r, "runs"),
		Statuses: statuses,
		Status:   f.Status,
		Workflow: s.clean(f.Workflow),
		Query:    s.clean(query),
		From:     s.clean(fromRaw),
		To:       s.clean(toRaw),
	}
	known := false
	for _, file := range files {
		p.Slugs = append(p.Slugs, s.clean(file.Workflow.Slug))
		known = known || file.Workflow.Slug == f.Workflow
	}
	if f.Workflow != "" && !known {
		p.Slugs = append(p.Slugs, p.Workflow) // a workflow whose file is gone still has history
	}
	baseValues := func(st string) url.Values {
		v := url.Values{}
		if st != "" {
			v.Set("status", st)
		}
		if p.Workflow != "" {
			v.Set("workflow", p.Workflow)
		}
		if query != "" {
			v.Set("q", query)
		}
		if fromRaw != "" {
			v.Set("from", fromRaw)
		}
		if toRaw != "" {
			v.Set("to", toRaw)
		}
		return v
	}
	link := func(before int64) string {
		v := baseValues(f.Status)
		if before > 0 {
			v.Set("before", strconv.FormatInt(before, 10))
		}
		if len(v) == 0 {
			return "/runs"
		}
		return "/runs?" + v.Encode()
	}
	statusHref := func(st string) string {
		v := baseValues(st)
		if len(v) == 0 {
			return "/runs"
		}
		return "/runs?" + v.Encode()
	}
	p.StatusLinks = append(p.StatusLinks, filterLink{Label: statusLabels[""], Href: statusHref(""), Active: f.Status == ""})
	for _, st := range statuses {
		p.StatusLinks = append(p.StatusLinks, filterLink{Label: statusLabels[st], Href: statusHref(st), Active: f.Status == st})
	}
	if f.Status != "" || f.Workflow != "" || query != "" || fromRaw != "" || toRaw != "" {
		p.ClearHref = "/runs"
	}
	if len(runs) > runsPerPage {
		runs = runs[:runsPerPage]
		p.Older = link(runs[len(runs)-1].ID)
	}
	if f.Before > 0 {
		p.Newest = link(0)
	}
	for _, run := range runs {
		p.Runs = append(p.Runs, s.tableRow(run))
	}
	p.RunsTable = runsTable{Runs: p.Runs, HideWorkflow: false}
	s.page(w, http.StatusOK, "runs", p)
}

// attemptView is one attempt of a step.
type attemptView struct {
	Status, Took, Attempt string
	Input, Output         []seg
	Error                 string
	HasInput, HasOutput   bool
}

// stepView is one step of a run: its last attempt, and the ones before.
type stepView struct {
	Name, Kind, Status, Took, Attempt string
	Stopped                           string // the reason a stop step gave
	Last                              attemptView
	Earlier                           []attemptView
}

type runPage struct {
	FailedStep, EditPayload string
	ResumeRefused           string // why a resume from FailedStep would be refused; "" when it would start
	Cancelled               string // "cancelled by keith" for a cancelled run
	base
	Run            runRow
	Error          string
	Payload        []seg
	EmptyPayload   bool
	WorkflowHash   string
	ShortHash      string
	Snapshot       []seg
	HasSnapshot    bool
	Steps          []stepView
	NotReached     []chainStep
	Waiting        bool   // the run is running/queued: steps not reached yet are waiting
	IsActive       bool   // run is currently running or queued
	CanCancel      bool   // runner supports Cancel and user can run
	LivePaused     bool   // ?live=0 paused the meta refresh
	LiveToggleHref string // link to pause or resume meta refresh
}

func isEmptyPayload(v any) bool {
	if v == nil {
		return true
	}
	if m, ok := v.(map[string]any); ok {
		return len(m) == 0
	}
	return false
}

func (s *server) attempt(a store.Attempt) attemptView {
	v := attemptView{Status: status(a.Status), Error: s.clean(a.Error), HasInput: a.Input != nil, HasOutput: a.Output != nil}
	if a.Status != out.Skipped && a.Status != out.Reused {
		v.Took = out.Duration(a.Duration)
	}
	if a.Attempts > 1 {
		v.Attempt = fmt.Sprintf("attempt %d of %d", a.Attempt, a.Attempts)
	}
	if v.HasInput {
		v.Input = s.pretty(a.Input)
	}
	if v.HasOutput {
		v.Output = s.pretty(a.Output)
	}
	return v
}

// stepViews groups a run's attempts into steps, in order.
func (s *server) stepViews(attempts []store.Attempt) []stepView {
	var views []stepView
	for i, a := range attempts {
		v := s.attempt(a)
		if i > 0 && attempts[i-1].Name == a.Name && a.Attempt > 1 {
			last := &views[len(views)-1]
			last.Earlier = append(last.Earlier, last.Last)
			last.Last, last.Status, last.Took, last.Attempt = v, v.Status, v.Took, v.Attempt
		} else {
			views = append(views, stepView{Name: s.clean(a.Name), Kind: s.clean(a.Kind), Status: v.Status, Took: v.Took, Attempt: v.Attempt, Last: v})
		}
		if m, ok := a.Output.(map[string]any); ok && a.Stopped {
			last := &views[len(views)-1]
			last.Stopped = s.clean(fmt.Sprint(m["reason"]))
			last.Last.HasOutput = false
		}
	}
	return views
}

// notReached names the steps of the workflow that come after the ones the
// run reached. It prefers the workflow YAML snapshot stored with the run so
// audits stay accurate after edits or deletion, falling back to the live
// workflow file for older runs without a snapshot.
func (s *server) notReached(run *store.Run, reached []stepView) []chainStep {
	var wfSteps []*workflow.Step
	if run.WorkflowYAML != "" {
		wf, _ := workflow.Parse(run.Workflow+".yaml", []byte(run.WorkflowYAML), nil)
		if wf != nil && len(wf.Steps) > 0 {
			wfSteps = wf.Steps
		}
	}
	if wfSteps == nil {
		f, ok, err := s.findWorkflow(run.Workflow)
		if err != nil || !ok || !f.Active {
			return nil
		}
		wfSteps = f.Workflow.Steps
	}
	if len(wfSteps) < len(reached) {
		return nil
	}
	for i, v := range reached {
		if s.clean(wfSteps[i].Name) != v.Name {
			return nil
		}
	}
	var rest []chainStep
	for _, st := range wfSteps[len(reached):] {
		rest = append(rest, chainStep{Name: s.clean(st.Name), Kind: st.Kind})
	}
	return rest
}

// runID reads the {id} in the path; false for anything but a positive number.
func runID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// getRun loads the run in the path, or shows why it cannot.
func (s *server) getRun(w http.ResponseWriter, r *http.Request) (*store.Run, bool) {
	id, ok := runID(r)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("%q is not a run id; run ids are numbers, as the run list shows them.", r.PathValue("id")), nil)
		return nil, false
	}
	run, err := s.History.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no run %d.", id), nil)
		return nil, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return nil, false
	}
	return run, true
}

// run is GET /runs/<id>: the header, the payload and the step chain.
func (s *server) run(w http.ResponseWriter, r *http.Request) {
	run, ok := s.getRun(w, r)
	if !ok {
		return
	}
	p := runPage{
		base: s.base(w, r, "runs"), Run: s.runRow(*run), Error: s.clean(run.Error),
		Payload: s.pretty(run.Payload), EmptyPayload: isEmptyPayload(run.Payload),
	}
	if run.Status == out.Failed || run.Status == out.Cancelled {
		m := run.Rerun("", false)
		p.FailedStep = m.FromStep
		if err := engine.CheckReuse(m.FromStep, m.Prior); err != nil {
			p.ResumeRefused = s.clean(strings.TrimPrefix(engine.ForRun(err.Error(), run.ID), "cannot resume: "))
		}
		b, _ := json.MarshalIndent(s.Redactor.Value(run.Payload), "", "  ")
		p.EditPayload = string(b)
	}
	if run.Status == out.Cancelled {
		// Not a problem to show in red: someone chose to stop it.
		p.Error = ""
		p.Cancelled = s.clean(engine.Cancelled{By: run.CancelledBy}.Error())
	}
	if run.WorkflowHash != "" {
		p.WorkflowHash = s.clean(run.WorkflowHash)
		p.ShortHash = p.WorkflowHash
		if len(p.ShortHash) > 12 {
			p.ShortHash = p.ShortHash[:12]
		}
	}
	if run.WorkflowYAML != "" {
		p.HasSnapshot = true
		p.Snapshot = segments(s.clean(strings.TrimRight(run.WorkflowYAML, "\n")))
	}
	p.Steps = s.stepViews(run.Steps)
	stopped := len(p.Steps) > 0 && p.Steps[len(p.Steps)-1].Stopped != ""
	p.IsActive = p.Run.Status == out.Running || p.Run.Status == out.Queued
	if p.IsActive || p.Run.Status == out.Failed || p.Run.Status == out.Cancelled || stopped {
		p.NotReached = s.notReached(run, p.Steps)
	}
	if p.IsActive {
		p.Waiting = true
		_, canCancel := s.Runner.(Canceller)
		p.CanCancel = p.CanRun && canCancel
		if r.URL.Query().Get("live") == "0" {
			p.LivePaused = true
			p.LiveToggleHref = fmt.Sprintf("/runs/%d", run.ID)
		} else {
			p.Refresh = runningReload
			p.LiveToggleHref = fmt.Sprintf("/runs/%d?live=0", run.ID)
		}
	}
	s.page(w, http.StatusOK, "run", p)
}

// cancelRun is POST /runs/<id>/cancel: cancel a running or queued run.
func (s *server) cancelRun(w http.ResponseWriter, r *http.Request) {
	id, ok := runID(r)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("%q is not a run id.", r.PathValue("id")), nil)
		return
	}
	if c, ok := s.Runner.(Canceller); ok {
		c.Cancel(id, s.who(r).account)
	}
	http.Redirect(w, r, "/runs/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// rerun starts a new run using stored or edited trigger JSON.
func (s *server) rerun(w http.ResponseWriter, r *http.Request) {
	run, ok := s.getRun(w, r)
	if !ok {
		return
	}
	if text := strings.TrimSpace(r.PostFormValue("payload")); text != "" {
		v, err := steps.DecodeJSON(strings.NewReader(text))
		if err != nil || !json.Valid([]byte(text)) {
			s.fail(w, r, http.StatusBadRequest, "Not started", "The payload is not valid JSON.", nil)
			return
		}
		run.Payload = v
	}
	s.start(w, r, run.Workflow, run.Payload, run.Rerun(r.PostFormValue("from_step"), r.PostFormValue("all") == "true"))
}
