// Package workflow holds the workflow file format: parsing, validation and
// expressions. Load turns a file into a Workflow and every problem in it
// into an Error, in file order.
package workflow

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/steps"
)

// Workflow is one workflow file.
type Workflow struct {
	File      string // file name, e.g. new-lead.yaml
	Slug      string // file name without .yaml
	Name      string
	Disabled  bool // true when enabled: false in YAML
	Trigger   Trigger
	Steps     []*Step
	OnFailure []*Step // optional steps run when main steps fail, time out, or are cancelled
	Overlap   string  // OverlapSkip, OverlapQueue or OverlapAllow; see DefaultOverlap
	CatchUp   bool    // schedule only: one run on start for times missed while stopped
	YAML      string  // raw workflow YAML source as parsed (template with ${secrets.*} placeholders)
	Hash      string  // SHA-256 hex digest of YAML
}

// Enabled reports whether the workflow's triggers are active.
func (w *Workflow) Enabled() bool { return !w.Disabled }

// What a workflow does when it fires while a run of it is still going.
const (
	OverlapSkip  = "skip"  // do not run the new firing
	OverlapQueue = "queue" // run it after the ones before it, up to a bound
	OverlapAllow = "allow" // run it at once, beside the other
)

// DefaultOverlap is the overlap of a workflow that does not set one: a
// schedule skips, since its next tick comes anyway; a webhook or a poll
// queues, since a skipped event would be lost.
func DefaultOverlap(trigger string) string {
	if trigger == Schedule {
		return OverlapSkip
	}
	return OverlapQueue
}

// Trigger kinds.
const (
	Schedule = "schedule"
	Webhook  = "webhook"
	Poll     = "poll"
	Run      = "run"
)

// Webhook signature schemes and defaults.
const (
	SigHMACSHA256             = "hmac-sha256"
	SigStandardWebhook        = "standard-webhooks"
	DefaultSignatureTolerance = 5 * time.Minute
)

// Webhook response modes and bounds.
const (
	RespondAsync          = "async"
	RespondSync           = "sync"
	DefaultRespondTimeout = 10 * time.Second
	MaxRespondTimeout     = 60 * time.Second
)

// WebhookRespond describes how a webhook answers its HTTP caller.
type WebhookRespond struct {
	Mode    string        // RespondAsync (default) or RespondSync
	Timeout time.Duration // sync wait bound; default DefaultRespondTimeout
}

// IsSync reports whether the webhook waits for a respond step or run completion.
func (r *WebhookRespond) IsSync() bool {
	return r != nil && r.Mode == RespondSync
}

// WebhookSignature describes how an inbound webhook request is signed.
type WebhookSignature struct {
	Scheme    string        // SigHMACSHA256 or SigStandardWebhook
	Header    string        // hmac-sha256: header holding the signature
	Prefix    string        // hmac-sha256: optional prefix such as "sha256="
	Encoding  string        // hmac-sha256: "hex" (default) or "base64"
	Tolerance time.Duration // standard-webhooks: replay window (default 5m)
}

// PollCursor describes cursor-based pagination for a poll trigger.
type PollCursor struct {
	Start        *steps.Node // optional: initial cursor value (default "")
	Next         *steps.Node // required: expression over item and/or response giving the next cursor
	More         *steps.Node // optional: boolean expression over response reporting whether another page follows
	NextUsesItem bool        // true when Next references item (advance after each fired item)
}

// Trigger is the one trigger under on:. Only the fields of its Kind are set.
type Trigger struct {
	Kind string

	Cron     string         // schedule
	Timezone string         // schedule, optional
	Schedule *Cron          // schedule: Cron parsed
	Location *time.Location // schedule: Timezone loaded; time.Local when not given

	Path      string            // webhook
	Secret    string            // webhook, optional: the name of a secret
	Signature *WebhookSignature // webhook, optional: signed payload verification
	Respond   *WebhookRespond   // webhook, optional: synchronous response settings
	Dedupe    *steps.Node       // webhook, optional: expression over trigger identifying a delivery

	URL     *steps.Node   // poll; may use secrets (and cursor when Cursor is set)
	Headers *steps.Node   // poll, optional; may use secrets (and cursor when Cursor is set)
	Every   time.Duration // poll
	Items   *steps.Node   // poll: an expression over response
	Key     *steps.Node   // poll, optional: an expression over item that names it; nil to know an item by all of it
	Cursor  *PollCursor   // poll, optional: persistent cursor-based pagination

	RunStatus    string   // run: status to match (e.g. "failed")
	RunWorkflows []string // run, optional: workflow slugs to match; empty matches all
}

// Step is one step.
type Step struct {
	Name        string
	Line        int
	Kind        string        // the registered kind key: http, command, stop, ...
	Config      *steps.Node   // what is written under the kind key
	If          *steps.Node   // nil when the step has no if
	ForEach     *steps.Node   // nil when the step does not iterate over a list
	MaxParallel int           // 0 when unset (defaults to DefaultMaxParallel when ForEach != nil)
	Retry       *Retry        // nil: one attempt
	Timeout     time.Duration // 0: DefaultTimeout
}

// Single-step for_each bounds.
const (
	MaxForEachItems    = 100
	DefaultMaxParallel = 1
	MaxForEachParallel = 20
)

// Retry defaults, and the default time one attempt of a step may take.
const (
	DefaultDelay    = time.Second
	DefaultMaxDelay = 5 * time.Minute
	DefaultTimeout  = 10 * time.Minute
)

// Backoff spellings.
const (
	Fixed       = "fixed"       // wait Delay before every retry
	Exponential = "exponential" // wait Delay, then twice as long each time, up to MaxDelay
)

// Retry is a step's retry policy.
type Retry struct {
	Attempts int           // total tries, first one included
	Delay    time.Duration // before the second try
	Backoff  string        // Fixed or Exponential
	MaxDelay time.Duration // the longest wait with Exponential
}

// Wait is how long to wait after attempt n fails, before attempt n+1.
func (r *Retry) Wait(n int) time.Duration {
	if r.Backoff != Exponential {
		return r.Delay
	}
	d := r.Delay
	for i := 1; i < n && d < r.MaxDelay; i++ {
		d *= 2
	}
	return min(d, r.MaxDelay)
}

// Error is one problem in a workflow file. Its JSON keys are stable.
type Error struct {
	File    string `json:"file"`
	Step    string `json:"step"`
	Field   string `json:"field"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// String prints the error as DESIGN §2 sets:
// new-lead.yaml: step "post": http.url: secret "chat" is not defined (line 9)
func (e Error) String() string {
	var b strings.Builder
	b.WriteString(e.File + ": ")
	if e.Step != "" {
		fmt.Fprintf(&b, "step %q: ", e.Step)
	}
	if e.Field != "" {
		b.WriteString(e.Field + ": ")
	}
	b.WriteString(e.Message)
	if e.Line > 0 {
		fmt.Fprintf(&b, " (line %d)", e.Line)
	}
	return b.String()
}

// Slug returns the workflow slug for a file path.
func Slug(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}

// sortErrors puts errors in file order; errors on one line keep the order
// they were found in.
func sortErrors(errs []Error) {
	sort.SliceStable(errs, func(i, j int) bool { return errs[i].Line < errs[j].Line })
}

// Detail is the one-line summary of a trigger: the cron line, the path or
// the URL and interval.
func (t Trigger) Detail() string {
	switch t.Kind {
	case Schedule:
		if t.Timezone != "" {
			return t.Cron + " (" + t.Timezone + ")"
		}
		return t.Cron
	case Webhook:
		if t.Respond.IsSync() {
			return t.Path + " (sync)"
		}
		return t.Path
	case Poll:
		url := ""
		if t.URL != nil {
			if s, ok := t.URL.Value.(string); ok {
				url = s
			}
		}
		if t.Every > 0 {
			return strings.TrimSpace(url + " every " + out.Interval(t.Every))
		}
		return url
	case Run:
		if len(t.RunWorkflows) > 0 {
			return "run " + t.RunStatus + " (" + strings.Join(t.RunWorkflows, ", ") + ")"
		}
		return "run " + t.RunStatus
	}
	return ""
}
