package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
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
	for _, name := range []string{"workflows", "workflow", "editor", "delete", "runs", "run", "settings", "secret-delete", "error", "login", "profile", "users", "user-remove", "tokens"} {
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
	ID          int64
	Workflow    string
	Trigger     string
	RerunOf     int64
	FiredBy     string // the account that fired it by hand; "" otherwise
	Status      string
	Started     string // local time, as the CLI shows it
	StartedISO  string
	Finished    string // local time when ended; "" while running/queued
	FinishedISO string
	Took        string      // how long it took, or has taken while running
	Chain       []chainStep // the small chain of a table row; nil elsewhere
}

// chainStep is one marker in a step chain.
type chainStep struct {
	Name, Kind, Status string // Status "" for a step not reached
	OnFailure          bool
}

func (s *server) runRow(r store.Run) runRow {
	end := r.Finished
	if end.IsZero() {
		end = s.Now()
	}
	row := runRow{
		ID: r.ID, Workflow: s.clean(r.Workflow), Trigger: s.clean(r.Trigger), RerunOf: r.RerunOf, FiredBy: s.clean(r.FiredBy),
		Status: status(r.Status), Started: out.Time(r.Started), StartedISO: r.Started.UTC().Format(time.RFC3339),
		Took: out.Duration(max(end.Sub(r.Started), 0)),
	}
	if !r.Finished.IsZero() {
		row.Finished = out.Time(r.Finished)
		row.FinishedISO = r.Finished.UTC().Format(time.RFC3339)
	}
	return row
}

// tableRow is a run as a table row shows it, with the small chain of its
// steps; a run that cannot be read shows without one. When wf is non-nil,
// not-reached main steps are appended as outlined markers.
func (s *server) tableRow(r store.Run, wf *workflow.Workflow) runRow {
	row := s.runRow(r)
	chain, err := s.History.Chain(r.ID)
	if err != nil {
		return row
	}
	var reached []chainStep
	stopped := false
	for _, st := range chain {
		stStatus := status(st.Status)
		if st.Kind == "stop" && stStatus == out.OK {
			stStatus = out.Skipped
			stopped = true
		}
		reached = append(reached, chainStep{Name: s.clean(st.Name), Kind: s.clean(st.Kind), Status: stStatus})
	}
	names := make([]string, len(reached))
	for i, cs := range reached {
		names[i] = cs.Name
	}
	n, notReached, ok := s.splitReached(wf, names)
	if !ok || !(row.Status == out.Failed || row.Status == out.Cancelled || row.Status == out.Running || row.Status == out.Queued || stopped || n < len(reached)) {
		row.Chain = reached
		return row
	}
	row.Chain = append(row.Chain, reached[:n]...)
	row.Chain = append(row.Chain, notReached...)
	for _, cs := range reached[n:] {
		cs.OnFailure = true
		row.Chain = append(row.Chain, cs)
	}
	return row
}

// splitReached matches the names of the steps a run reached against wf: the
// first n are its steps in order, the rest must be on_failure steps, and
// notReached are wf's steps after the first n. ok is false when the run does
// not fit the file (it was edited since), and then nothing is split.
func (s *server) splitReached(wf *workflow.Workflow, reached []string) (n int, notReached []chainStep, ok bool) {
	if wf == nil || len(wf.Steps) == 0 {
		return 0, nil, false
	}
	for n < len(reached) && n < len(wf.Steps) && s.clean(wf.Steps[n].Name) == reached[n] {
		n++
	}
	onFailure := map[string]bool{}
	for _, st := range wf.OnFailure {
		onFailure[s.clean(st.Name)] = true
	}
	for _, name := range reached[n:] {
		if !onFailure[name] {
			return 0, nil, false
		}
	}
	for _, st := range wf.Steps[n:] {
		notReached = append(notReached, chainStep{Name: s.clean(st.Name), Kind: st.Kind})
	}
	return n, notReached, true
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
		Slug: s.clean(f.Workflow.Slug), Name: s.line(f.Workflow.Name),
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
		return segments(s.text(fmt.Sprint(v)))
	}
	return segments(s.text(strings.TrimSuffix(b.String(), "\n")))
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
	redactedRE   = regexp.MustCompile(`•••• (?:\$\{secrets\.[a-z0-9_]+\}|\(not stored\))`)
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
	Dir       string
	Summary   string
	CanEdit   bool
	Git       gitNotice
	Workflows []wfRow
}

// workflows is GET /: every workflow, its trigger and its last run.
func (s *server) workflows(w http.ResponseWriter, r *http.Request) {
	files, err := s.Workflows.Workflows()
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	p := workflowsPage{base: s.base(w, r, "workflows"), Dir: s.clean(s.Workflows.Dir()), CanEdit: s.mayEdit(r), Git: s.takeNotice(r.URL.Query().Get("notice"))}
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
			var wf *workflow.Workflow
			if f.Active {
				wf = f.Workflow
			}
			lr := s.tableRow(last[0], wf)
			row.Last = &lr
			if lr.Status == out.Failed {
				failing++
			}
		}
		p.Workflows = append(p.Workflows, row)
	}
	sort.Slice(p.Workflows, func(i, j int) bool {
		ni := p.Workflows[i].Name
		if ni == "" {
			ni = p.Workflows[i].Slug
		}
		nj := p.Workflows[j].Name
		if nj == "" {
			nj = p.Workflows[j].Slug
		}
		li, lj := sortKey(ni), sortKey(nj)
		if li != lj {
			return li < lj
		}
		return p.Workflows[i].Slug < p.Workflows[j].Slug
	})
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

// foldAccents maps common accented Latin letters to their base letter, so
// "émile" sorts beside "Emma" and not after "Zeta".
var foldAccents = strings.NewReplacer(
	"à", "a", "á", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "æ", "ae",
	"ç", "c", "è", "e", "é", "e", "ê", "e", "ë", "e",
	"ì", "i", "í", "i", "î", "i", "ï", "i", "ñ", "n",
	"ò", "o", "ó", "o", "ô", "o", "õ", "o", "ö", "o", "ø", "o", "œ", "oe",
	"ù", "u", "ú", "u", "û", "u", "ü", "u", "ý", "y", "ÿ", "y", "ß", "ss",
)

// sortKey is how Workflows orders names: case and common accents ignored.
func sortKey(name string) string { return foldAccents.Replace(strings.ToLower(name)) }

type stepRow struct {
	Name    string
	Kind    string
	Summary string
	If      string
	Timeout string
	Retry   string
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
	WF            wfRow
	CanEdit       bool
	Git           gitNotice
	MissingSecret []string // secrets the file names that nobody has set
	Steps         []stepRow
	OnFailure     []stepRow
	Source        []seg
	Runs          []runRow
	RunsTable     runsTable
	Payload       string
	PayloadError  string
	WebhookURL    string
	WebhookCurl   string
	DryRun        *dryRunView
}

var missingSecretRE = regexp.MustCompile(`secret "([a-z][a-z0-9_]*)" is not defined`)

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

// workflow is GET /workflows/<slug>. When ?dry_run=1 is set by an editor or
// admin, it evaluates the dry-run preview from ?payload= (default {}).
func (s *server) workflow(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("dry_run") == "1" && s.who(r).level() >= editor {
		s.previewDryRun(w, r, r.PathValue("slug"), r.URL.Query().Get("payload"))
		return
	}
	s.workflowPage(w, r, http.StatusOK, "", "", nil)
}

// previewDryRun shows the workflow page with the dry-run preview of text.
func (s *server) previewDryRun(w http.ResponseWriter, r *http.Request, slug, text string) {
	text = strings.TrimSpace(text)
	var payload any = map[string]any{}
	if text != "" {
		v, err := steps.DecodeJSON(strings.NewReader(text))
		if err != nil {
			s.workflowPage(w, r, http.StatusBadRequest, text, "The payload is not valid JSON: "+err.Error(), nil)
			return
		}
		payload = v
	} else {
		text = "{}"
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
	s.workflowPage(w, r, http.StatusOK, text, "", s.buildDryRun(r, f.Workflow, payload))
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
		base: s.base(w, r, "workflows"), WF: s.wfRow(f), CanEdit: s.mayEdit(r), Git: s.takeNotice(r.URL.Query().Get("notice")), Source: segments(s.clean(string(f.Source))),
		Payload: s.clean(payload), PayloadError: s.clean(payloadErr), DryRun: preview,
	}
	for _, e := range f.Errors {
		if m := missingSecretRE.FindStringSubmatch(e); m != nil && !slices.Contains(p.MissingSecret, m[1]) {
			p.MissingSecret = append(p.MissingSecret, s.clean(m[1]))
		}
	}
	if f.Active && f.Workflow.Trigger.Kind == workflow.Webhook && f.Workflow.Trigger.Path != "" {
		p.WebhookURL = s.clean(s.webhookURL(r, f.Workflow.Trigger.Path))
		p.WebhookCurl = s.clean(s.webhookCurl(p.WebhookURL, f.Workflow.Trigger))
	}
	for _, st := range f.Workflow.Steps {
		p.Steps = append(p.Steps, s.buildStepRow(st))
	}
	for _, st := range f.Workflow.OnFailure {
		p.OnFailure = append(p.OnFailure, s.buildStepRow(st))
	}
	var activeWF *workflow.Workflow
	if f.Active {
		activeWF = f.Workflow
	}
	for _, run := range runs {
		p.Runs = append(p.Runs, s.tableRow(run, activeWF))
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

func (s *server) buildStepRow(st *workflow.Step) stepRow {
	sum, cond := s.stepSummary(st)
	row := stepRow{Name: s.clean(st.Name), Kind: s.clean(st.Kind), Summary: sum, If: cond}
	if st.Timeout > 0 {
		row.Timeout = "timeout " + st.Timeout.String()
	}
	if st.Retry != nil && st.Retry.Attempts > 1 {
		row.Retry = fmt.Sprintf("retry %d", st.Retry.Attempts)
		if st.Retry.Delay > 0 {
			row.Retry += ", delay " + st.Retry.Delay.String()
		}
	}
	return row
}

func (s *server) buildDryRun(r *http.Request, wf *workflow.Workflow, payload any) *dryRunView {
	res := engine.DryRun(r.Context(), wf, payload, engine.DryRunOptions{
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
			BadgeLabel:   "Would run",
			ForEachCount: st.ForEachCount,
			ForEachError: s.clean(st.ForEachError),
		}
		switch {
		case st.IfStatus == engine.IfError || st.ForEachError != "" || len(st.ConfigErrors) > 0:
			sv.BadgeClass = out.Failed
			sv.BadgeLabel = "Error"
		case st.Phase == "on_failure":
			sv.BadgeClass = out.Skipped
			sv.BadgeLabel = "Runs only if a step fails"
		case st.WouldRun == "no":
			sv.BadgeClass = out.Skipped
			sv.BadgeLabel = "Would skip"
		case st.WouldRun == "maybe":
			sv.BadgeClass = out.Queued
			sv.BadgeLabel = "Maybe"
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
	return view
}

// dryRunURLMax is the largest payload a dry-run preview carries in its GET
// address; a larger one is previewed straight from the POST, so it stays out
// of URLs, browser history and proxies' header limits.
const dryRunURLMax = 2 << 10

// dryRun is POST /workflows/<slug>/dry-run. A small payload redirects to a GET
// preview address, so reloading the result never re-submits the form.
func (s *server) dryRun(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	text := strings.TrimSpace(r.PostFormValue("payload"))
	if len(text) > dryRunURLMax {
		s.previewDryRun(w, r, slug, text)
		return
	}
	if text != "" {
		if _, err := steps.DecodeJSON(strings.NewReader(text)); err != nil {
			s.workflowPage(w, r, http.StatusBadRequest, text, "The payload is not valid JSON: "+err.Error(), nil)
			return
		}
	}
	if _, ok, err := s.findWorkflow(slug); err != nil || !ok {
		s.previewDryRun(w, r, slug, text) // answers the error
		return
	}
	v := url.Values{"dry_run": {"1"}}
	if text != "" && text != "{}" {
		v.Set("payload", text)
	}
	http.Redirect(w, r, "/workflows/"+url.PathEscape(slug)+"?"+v.Encode()+"#dry-run-preview", http.StatusSeeOther)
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
	Statuses             []string
	StatusLinks          []filterLink
	Slugs                []string
	Status, Workflow     string
	Query, From, To      string
	ClearHref            string
	Runs                 []runRow
	RunsTable            runsTable
	Newest, Newer, Older string // links; empty when there is no such page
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
	var prev []int64
	if rawPrev := q.Get("prev"); rawPrev != "" {
		for _, part := range strings.Split(rawPrev, ",") {
			if n, err := strconv.ParseInt(part, 10, 64); err == nil && n > 0 {
				prev = append(prev, n)
			}
		}
		if len(prev) > 32 {
			prev = prev[len(prev)-32:]
		}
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
	wfBySlug := make(map[string]*workflow.Workflow, len(files))
	for _, file := range files {
		p.Slugs = append(p.Slugs, s.clean(file.Workflow.Slug))
		if file.Active && file.Workflow != nil {
			wfBySlug[file.Workflow.Slug] = file.Workflow
		}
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
	link := func(before int64, stack []int64) string {
		v := baseValues(f.Status)
		if before > 0 {
			v.Set("before", strconv.FormatInt(before, 10))
		}
		if len(stack) > 0 {
			parts := make([]string, len(stack))
			for i, id := range stack {
				parts[i] = strconv.FormatInt(id, 10)
			}
			v.Set("prev", strings.Join(parts, ","))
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
		nextStack := append([]int64(nil), prev...)
		if f.Before > 0 {
			nextStack = append(nextStack, f.Before)
			if len(nextStack) > 32 {
				nextStack = nextStack[len(nextStack)-32:]
			}
		}
		p.Older = link(runs[len(runs)-1].ID, nextStack)
	}
	if f.Before > 0 {
		p.Newest = link(0, nil)
		if len(prev) > 0 {
			p.Newer = link(prev[len(prev)-1], prev[:len(prev)-1])
		} else {
			p.Newer = link(0, nil)
		}
	}
	for _, run := range runs {
		p.Runs = append(p.Runs, s.tableRow(run, wfBySlug[run.Workflow]))
	}
	p.RunsTable = runsTable{Runs: p.Runs, HideWorkflow: false}
	s.page(w, http.StatusOK, "runs", p)
}

// forEachItemView is one item row of a for_each step.
type forEachItemView struct {
	Index     int
	Status    string // ok, failed, cancelled, or "" for not reached
	Attempt   string
	Error     string
	Output    []seg
	HasOutput bool
}

// attemptView is one attempt of a step.
type attemptView struct {
	Status, Took, Attempt string
	Input, Output         []seg
	Error                 string
	HasInput, HasOutput   bool
	ForEachItems          []forEachItemView
	ForEachAttempts       bool
}

// stepView is one step of a run: its last attempt, and the ones before.
type stepView struct {
	Name, Kind, Status, Took, Attempt string
	Stopped                           string // the reason a stop step gave
	OnFailure                         bool
	Last                              attemptView
	Earlier                           []attemptView
}

type runPage struct {
	FailedStep, EditPayload string
	ResumeRefused           string // why a resume from FailedStep would be refused; "" when it would start
	// MaskedResume and MaskedAll say why a resume, or a re-run of every
	// step, with the stored payload would be refused because a step reads
	// a value history did not keep; "" when it would start.
	MaskedResume, MaskedAll string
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
	OnFailure      []stepView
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

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	}
	return 0, false
}

func (s *server) parseForEach(output any, stepStatus, stepErr string) ([]forEachItemView, bool) {
	m, ok := output.(map[string]any)
	if !ok {
		return nil, false
	}
	results, ok := m["results"].([]any)
	if !ok {
		return nil, false
	}
	if _, hasCount := m["count"]; !hasCount || len(results) == 0 {
		return nil, false
	}
	statuses, _ := m["statuses"].([]any)
	attempts, _ := m["attempts"].([]any)
	failedIdx := -1
	if fi, ok := asInt(m["failed_index"]); ok {
		failedIdx = fi
	}
	items := make([]forEachItemView, 0, len(results))
	hasAttempts := false
	for i, res := range results {
		st := ""
		if i < len(statuses) {
			if raw, ok := statuses[i].(string); ok {
				if raw != "not reached" {
					st = status(raw)
				}
			}
		} else if res != nil || stepStatus == out.OK {
			st = out.OK
		}
		att := ""
		if i < len(attempts) {
			if n, ok := asInt(attempts[i]); ok && n > 0 {
				att = strconv.Itoa(n)
				hasAttempts = true
			}
		}
		errStr := ""
		if i == failedIdx && stepErr != "" {
			errStr = s.text(stepErr)
		}
		iv := forEachItemView{
			Index:     i,
			Status:    st,
			Attempt:   att,
			Error:     errStr,
			HasOutput: res != nil,
		}
		if res != nil {
			iv.Output = s.pretty(res)
		}
		items = append(items, iv)
	}
	return items, hasAttempts
}

func (s *server) attempt(a store.Attempt) attemptView {
	v := attemptView{Status: status(a.Status), Error: s.text(a.Error), HasInput: a.Input != nil, HasOutput: a.Output != nil}
	if a.Status == out.Running && a.Duration == 0 && !a.Started.IsZero() {
		v.Took = out.Duration(max(s.Now().Sub(a.Started), 0))
	} else if a.Status != out.Skipped && a.Status != out.Reused {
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
		v.ForEachItems, v.ForEachAttempts = s.parseForEach(a.Output, v.Status, a.Error)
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

// workflowForRun returns the workflow definition for run, preferring the
// stored YAML snapshot and falling back to the live workflow file.
func (s *server) workflowForRun(run *store.Run) *workflow.Workflow {
	if run.WorkflowYAML != "" {
		wf, _ := workflow.Parse(run.Workflow+".yaml", []byte(run.WorkflowYAML), nil)
		if wf != nil && len(wf.Steps) > 0 {
			return wf
		}
	}
	f, ok, err := s.findWorkflow(run.Workflow)
	if err != nil || !ok || !f.Active {
		return nil
	}
	return f.Workflow
}

// splitSteps separates reached main steps from on_failure steps and computes
// the main steps that were not reached by comparing against wf.Steps only.
func (s *server) splitSteps(run *store.Run, reached []stepView) (mainSteps, onFailure []stepView, notReached []chainStep) {
	names := make([]string, len(reached))
	for i, v := range reached {
		names[i] = v.Name
	}
	n, notReached, ok := s.splitReached(s.workflowForRun(run), names)
	if !ok {
		return reached, nil, nil
	}
	for _, v := range reached[n:] {
		v.OnFailure = true
		onFailure = append(onFailure, v)
	}
	return reached[:n], onFailure, notReached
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
		base: s.base(w, r, "runs"), Run: s.runRow(*run), Error: s.text(run.Error),
		Payload: s.pretty(run.Payload), EmptyPayload: isEmptyPayload(run.Payload),
	}
	if run.Status == out.Failed || run.Status == out.Cancelled {
		m := run.Rerun("", false)
		p.FailedStep = m.FromStep
		if err := engine.CheckReuse(m.FromStep, m.Prior); err != nil {
			p.ResumeRefused = s.clean(strings.TrimPrefix(engine.ForWeb(err.Error()), "cannot resume: "))
		}
	}
	// The plain buttons use the stored payload: say now if a step would
	// read a value it did not keep, rather than after a click.
	if run.Status != out.Running && run.Status != out.Queued {
		if wf := s.liveWorkflow(run.Workflow); wf != nil {
			if p.FailedStep != "" {
				p.MaskedResume = s.maskedReason(api.PlanFor(s.secretsCtx(r), run, wf, "", false, run.Payload))
			}
			p.MaskedAll = s.maskedReason(api.PlanFor(s.secretsCtx(r), run, wf, "", true, run.Payload))
		}
	}
	if run.Status != out.Running && run.Status != out.Queued {
		b, _ := json.MarshalIndent(s.Redactor.Value(run.Payload), "", "  ")
		p.EditPayload = s.clean(string(b))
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
	allSteps := s.stepViews(run.Steps)
	mainSteps, onFailure, notReached := s.splitSteps(run, allSteps)
	p.Steps = mainSteps
	p.OnFailure = onFailure
	stopped := len(p.Steps) > 0 && p.Steps[len(p.Steps)-1].Stopped != ""
	p.IsActive = p.Run.Status == out.Running || p.Run.Status == out.Queued
	if p.IsActive || p.Run.Status == out.Failed || p.Run.Status == out.Cancelled || stopped || len(p.OnFailure) > 0 {
		p.NotReached = notReached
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

// rerun starts a new run using stored or edited trigger JSON, planned as
// the CLI, REST and MCP plan a rerun: a rerun that would be refused starts
// nothing and records no run.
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
	from, all := r.PostFormValue("from_step"), r.PostFormValue("all") == "true"
	meta := run.Rerun(from, all)
	if wf := s.liveWorkflow(run.Workflow); wf != nil {
		plan := api.PlanFor(s.secretsCtx(r), run, wf, from, all, run.Payload)
		if why := s.maskedReason(plan); why != "" {
			s.fail(w, r, http.StatusUnprocessableEntity, "Not started", why, nil)
			return
		}
		if why := plan.Refusal(false); why != "" {
			s.fail(w, r, http.StatusUnprocessableEntity, "Not started", s.clean(engine.ForWeb(plan.Refused())), nil)
			return
		}
		meta = plan.Meta
	}
	s.start(w, r, run.Workflow, run.Payload, meta)
}

// secretsCtx is r's context with the names of the secrets serve has, so a
// plan tells a redacted secret from text that only looks like one. Without
// the names, every such text counts as redacted.
func (s *server) secretsCtx(r *http.Request) context.Context {
	if s.Settings.SecretNames == nil {
		return r.Context()
	}
	names := secrets.Map{}
	for _, n := range s.Settings.SecretNames() {
		names[n] = "-"
	}
	return secrets.WithStore(r.Context(), names)
}

// liveWorkflow is the workflow a rerun of slug would run, or nil.
func (s *server) liveWorkflow(slug string) *workflow.Workflow {
	f, ok, err := s.findWorkflow(slug)
	if err != nil || !ok || !f.Active {
		return nil
	}
	return f.Workflow
}

// maskedReason is the run page's words for a plan refused because a step
// would read a value history did not keep, or "".
func (s *server) maskedReason(plan *api.RerunPlan) string {
	m := plan.Masked
	if m == nil {
		return ""
	}
	what := "a value that was not stored"
	if len(m.Fields) > 0 {
		what = strings.Join(m.Fields, ", ") + ", which was not stored"
	}
	part := ""
	if m.Part != "input" {
		part = "'s " + m.Part
	}
	return s.clean(fmt.Sprintf("Edit the trigger payload before re-running: step %q%s reads %s.", m.Step, part, what))
}
