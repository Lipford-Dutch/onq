package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/lockout"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/users"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// History reads stored runs. *store.DB satisfies it.
type History interface {
	List(store.Filter) ([]store.Run, error)
	Get(id int64) (*store.Run, error)           // store.ErrNotFound when there is none
	Chain(id int64) ([]store.StepStatus, error) // the steps a run reached, without their input and output
}

// Workflows lists the workflow files in the data folder.
type Workflows interface {
	Workflows() ([]File, error) // sorted by slug
	Dir() string                // the folder that holds them
}

// Editor reads, validates, creates, saves and deletes workflow files.
// *Served and *Folder satisfy it over internal/wfiles.
type Editor interface {
	Read(slug string) (wfiles.File, error)
	Validate(ctx context.Context, name, text string) (wfiles.Validation, error)
	WebhookConflict(file string, wf *workflow.Workflow) string
	Create(ctx context.Context, slug, text string) (wfiles.File, error)
	Save(ctx context.Context, slug, text, expectedHash string) (wfiles.File, error)
	DeleteResult(ctx context.Context, slug string) (wfiles.GitResult, error)
}

// File is one workflow file and its validation state.
type File struct {
	Path     string                 // where the file is; shown where an edit button would be
	Source   []byte                 // the file as written
	Workflow *workflow.Workflow     // the version that runs, or as far as the file parsed; Slug is always set
	Errors   []string               // the file's errors, as onq validate says them; empty when it is valid
	Active   bool                   // Workflow runs: the file is valid, or an earlier valid version still runs
	Health   triggers.TriggerHealth // live trigger health from serve (zero outside serve)
}

// Runner starts runs.
type Runner interface {
	// Start starts a run of the workflow with this slug and returns its id
	// once the run is stored; the run goes on in the background. Meta identifies the source run and account. It returns *InvalidError for an invalid workflow and
	// ErrNoWorkflow for one that does not exist.
	Start(slug string, payload any, meta store.Meta) (int64, error)
}

// Canceller is an optional interface a Runner may implement to cancel a
// running or queued run by id.
type Canceller interface {
	Cancel(runID int64, by string) bool
}

// Accounts are the logins in users.yaml. *users.Live satisfies it.
type Accounts interface {
	Current() *users.Set // the accounts now; never changed once returned
	Update(change func(*users.Set) error) (*users.Set, error)
	Retired() bool // true once an account has ever existed, retiring web_password
}

// Redactor hides secret values. *secrets.Redactor satisfies it.
type Redactor interface {
	String(string) string
	Value(any) any
}

// ErrNoWorkflow is returned by Start for a slug with no workflow file.
var ErrNoWorkflow = errors.New("no such workflow")

// InvalidError is returned by Start for a workflow file that does not validate.
type InvalidError struct{ Errors []string }

func (e *InvalidError) Error() string {
	return fmt.Sprintf("the workflow has %d validation errors", len(e.Errors))
}

// Options are what the UI needs. History, Workflows, Runner and Redactor
// are required.
type Options struct {
	History   History
	Workflows Workflows
	Editor    Editor // optional; falls back to Workflows if it implements Editor
	Runner    Runner
	Redactor  Redactor
	Now       func() time.Time // nil: time.Now; how long a running run has taken, sessions, lockouts
	Log       *log.Logger      // nil: the standard logger; gets server errors only

	// Users, when it holds an account, puts every page behind a login by
	// name and password, and each account's role says what it may do. With
	// no account the UI behaves as it did before accounts: Password, or
	// open. Nil means no accounts and no Users page to make one.
	Users Accounts
	// Tokens, when set, enables managing scoped API/agent tokens on /tokens.
	Tokens *tokens.Live
	// Password, when set and there is no account, puts every page behind
	// one shared login with the admin role. serve sets it from the secret
	// web_password.
	Password string
	// NeedLogin refuses the open UI: with no account and no Password,
	// nobody gets in. serve sets it when it listens beyond loopback or
	// trusts a proxy, so removing every account by hand never opens it.
	NeedLogin bool
	// TrustProxy takes X-Forwarded-Proto and X-Forwarded-For from a proxy
	// in front: the cookies get Secure over https, and wrong passwords are
	// counted by the client's address. Set only when a proxy sets them.
	TrustProxy bool

	// Settings holds the read-only facts shown on GET /settings and the
	// Docs link address in the navigation.
	Settings Settings
}

// Settings is what GET /settings shows. Secret values are never stored here;
// MCPServer holds its raw config values with ${secrets.<name>} unexpanded.
type Settings struct {
	SecretPath        string
	AfterSecretChange func()
	Version           string
	DataDir           string
	Listen            string
	MaxRuns           int
	MaxQueue          int
	ShutdownGrace     time.Duration
	TrustProxy        bool
	Access            string // how the UI is protected
	DocsURL           string // empty: config.DefaultDocsURL
	MCPServers        map[string]config.MCPServer
	Agents            map[string]config.Agent
	// What serve loaded from config.yaml at start; Settings shows these, never
	// a re-read of the file, which may have changed since.
	Retention       config.Retention
	Network         config.Network
	Notifications   []config.Notification
	GitCommitOnSave bool
	SecretNames     func() []string // names only; values are never read
}

type server struct {
	secretMu  sync.Mutex
	noticesMu sync.Mutex
	notices   map[string]gitNotice
	Options
	pages    map[string]*template.Template
	csrf     *http.CrossOriginProtection
	sessions sessions
	lockout  *lockout.Limiter
	checks   chan struct{} // one slot per password check in progress
	wait     time.Duration // how long a login waits for a slot
}

// New returns the web UI as one handler. It answers every path it is given;
// mount it at / and put other routes (/hooks/, /healthz) beside it.
func New(o Options) http.Handler {
	_, h := newServer(o)
	return h
}

func newServer(o Options) (*server, http.Handler) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = log.Default()
	}
	s := &server{Options: o, notices: map[string]gitNotice{}, pages: parsePages(), csrf: http.NewCrossOriginProtection(),
		sessions: sessions{byToken: map[string]*session{}}, lockout: lockout.New(),
		checks: make(chan struct{}, maxChecks), wait: checkWait}
	mux := http.NewServeMux()
	s.register(mux, s.routes())
	return s, headers(s.localOnly(s.checkPost(mux)))
}

// CSP allows this origin's stylesheet, fonts and forms only: no script at
// all, no other origin, no framing.
const CSP = "default-src 'none'; style-src 'self'; font-src 'self'; img-src 'self'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// headers sets the security headers on every response.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", CSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// page renders one page in the layout with the given status.
func (s *server) page(w http.ResponseWriter, status int, name string, data any) {
	var b bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&b, "layout", data); err != nil {
		s.Log.Printf("web: render %s: %v", name, err)
		http.Error(w, "onq: the page could not be shown; the server log says why", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

// errorPage is the page for anything that went wrong; msg is redacted.
type errorPage struct {
	base
	Title     string
	Message   string
	Errors    []string
	SavedText string // preserved editor YAML when a POST is refused
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, status int, title, msg string, errs []string) {
	s.page(w, status, "error", errorPage{base: s.base(w, r, ""), Title: title, Message: s.Redactor.String(msg), Errors: errs})
}

func (s *server) notFound(w http.ResponseWriter, r *http.Request) {
	s.fail(w, r, http.StatusNotFound, "Not found", "There is no page at "+r.URL.Path+".", nil)
}

// serverError logs err and shows a short page; the log line is redacted too.
func (s *server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	msg := s.Redactor.String(err.Error())
	s.Log.Printf("web: %s %s: %s", r.Method, r.URL.Path, msg)
	s.fail(w, r, http.StatusInternalServerError, "Something went wrong", msg, nil)
}

// base is what the layout needs on every page.
type base struct {
	Nav            string // current section highlighted in the navigation
	CSS            string // the stylesheet's URL, which changes with its content
	CSRF           string // the token every form posts
	Refresh        int    // seconds; 0 for none
	Icon           string // the favicon's URL
	Theme          string // "", "light", or "dark": written to <html data-theme>
	ThemeLabel     string // "System", "Light", or "Dark"
	ThemeIcon      string // "monitor", "sun", or "moon"
	NextTheme      string // "light", "dark", or "system"
	NextThemeLabel string // "Light", "Dark", or "System"
	Return         string // same-origin path for POST /theme to return to
	HideTheme      bool   // hide theme toggle on editor pages so a click cannot discard unsaved YAML
	DocsURL        string // where Docs in the navigation opens
	Bare           bool   // no navigation: not logged in
	LoggedIn       bool   // show the log out button
	Account        string // the account's display name, linking to /profile; "" without accounts
	CanRun         bool   // the role may fire and re-run (editor or admin)
	IsAdmin        bool   // the role may manage secrets and accounts
}

func (s *server) docsURL() string {
	if s.Settings.DocsURL != "" {
		return s.Settings.DocsURL
	}
	return config.DefaultDocsURL
}

func (s *server) formatDocsURL() string {
	return strings.TrimRight(s.docsURL(), "/") + "/FORMAT/"
}

func (s *server) editor() Editor {
	if s.Editor != nil {
		return s.Editor
	}
	if ed, ok := s.Workflows.(Editor); ok {
		return ed
	}
	return nil
}

func (s *server) base(w http.ResponseWriter, r *http.Request, nav string) base {
	tc := themeFor(readTheme(r))
	b := base{
		Nav:            nav,
		CSS:            assetURL("onq.css"),
		Icon:           assetURL("icon.svg"),
		CSRF:           s.token(w, r),
		Theme:          tc.Current,
		ThemeLabel:     tc.Label,
		ThemeIcon:      tc.Icon,
		NextTheme:      tc.Next,
		NextThemeLabel: tc.NextLabel,
		Return:         safeReturnPath(s.clean(r.URL.RequestURI())),
		DocsURL:        s.docsURL(),
	}
	id := s.who(r)
	if !id.in {
		b.Bare = true
		return b
	}
	b.LoggedIn = s.loginNeeded()
	b.Account = s.clean(id.display)
	b.CanRun = id.level() >= editor
	b.IsAdmin = id.level() >= admin
	return b
}

// dataDir returns the data folder path, redacted.
func (s *server) dataDir() string {
	if s.Settings.DataDir != "" {
		return s.clean(s.Settings.DataDir)
	}
	return s.clean(filepath.Dir(s.Workflows.Dir()))
}

// clean turns a value from a file or the history into display text with
// every secret hidden.
func (s *server) clean(text string) string {
	return strings.ToValidUTF8(s.Redactor.String(text), "�")
}

// line is clean text for one line, a name or a heading: control and
// bidirectional characters are written as \uXXXX, never sent raw.
func (s *server) line(text string) string { return out.Line(s.clean(text)) }

// text is clean text of several lines, an error or a message: control and
// bidirectional characters other than tab and line ends are escaped.
func (s *server) text(text string) string { return out.Text(s.clean(text)) }
