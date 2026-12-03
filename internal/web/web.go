package web

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/store"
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

// File is one workflow file and its validation state.
type File struct {
	Path     string             // where the file is; shown where an edit button would be
	Source   []byte             // the file as written
	Workflow *workflow.Workflow // the version that runs, or as far as the file parsed; Slug is always set
	Errors   []string           // the file's errors, as onq validate says them; empty when it is valid
	Active   bool               // Workflow runs: the file is valid, or an earlier valid version still runs
}

// Runner starts runs.
type Runner interface {
	// Start starts a run of the workflow with this slug and returns its id
	// once the run is stored; the run goes on in the background. rerunOf is
	// the run it re-runs, or 0. It returns *InvalidError for an invalid
	// workflow and ErrNoWorkflow for one that does not exist.
	Start(slug string, payload any, rerunOf int64) (int64, error)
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
	Runner    Runner
	Redactor  Redactor
	Now       func() time.Time // nil: time.Now; how long a running run has taken, sessions, lockouts
	Log       *log.Logger      // nil: the standard logger; gets server errors only

	// Password, when set, puts every page behind a login form. serve sets it
	// from the secret web_password when it listens beyond loopback.
	Password string
	// TrustProxy takes X-Forwarded-Proto and X-Forwarded-For from a proxy
	// in front: the cookies get Secure over https, and wrong passwords are
	// counted by the client's address. Set only when a proxy sets them.
	TrustProxy bool
}

type server struct {
	Options
	pages    map[string]*template.Template
	csrf     *http.CrossOriginProtection
	sessions sessions
	lockout  lockout
}

// New returns the web UI as one handler. It answers every path it is given;
// mount it at / and put other routes (/hooks/, /healthz) beside it.
func New(o Options) http.Handler {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = log.Default()
	}
	s := &server{Options: o, pages: parsePages(), csrf: http.NewCrossOriginProtection(),
		sessions: sessions{expires: map[string]time.Time{}}, lockout: lockout{byIP: map[string]*tries{}}}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", staticHandler())
	mux.HandleFunc("GET /{$}", s.workflows)
	mux.HandleFunc("GET /workflows/{slug}", s.workflow)
	mux.HandleFunc("POST /workflows/{slug}/run", s.fire)
	mux.HandleFunc("GET /runs", s.runs)
	mux.HandleFunc("GET /runs/{id}", s.run)
	mux.HandleFunc("POST /runs/{id}/rerun", s.rerun)
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.logIn)
	mux.HandleFunc("POST /logout", s.logOut)
	mux.HandleFunc("/", s.notFound)
	return headers(s.checkPost(s.requireLogin(mux)))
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
	Title   string
	Message string
	Errors  []string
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
	Nav      string // workflows or runs: the current section
	CSS      string // the stylesheet's URL, which changes with its content
	CSRF     string // the token every form posts
	Refresh  int    // seconds; 0 for none
	Icon     string // the favicon's URL
	Data     string // the data folder, shown in the header
	Bare     bool   // no navigation and no data folder: not logged in
	LoggedIn bool   // show the log out button
}

func (s *server) base(w http.ResponseWriter, r *http.Request, nav string) base {
	b := base{Nav: nav, CSS: assetURL("onq.css"), Icon: assetURL("icon.svg"), CSRF: s.token(w, r)}
	if s.Password != "" && !s.loggedIn(r) {
		b.Bare = true
		return b
	}
	b.LoggedIn = s.Password != ""
	b.Data = s.clean(filepath.Dir(s.Workflows.Dir()))
	return b
}

// clean turns a value from a file or the history into display text with
// every secret hidden.
func (s *server) clean(text string) string {
	return strings.ToValidUTF8(s.Redactor.String(text), "�")
}
