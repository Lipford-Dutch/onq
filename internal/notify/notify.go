// Package notify sends signed lifecycle events independently of step execution.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

type Event struct {
	Type       string     `json:"type"`
	Workflow   string     `json:"workflow"`
	RunID      int64      `json:"run_id"`
	Status     string     `json:"status"`
	FailedStep string     `json:"failed_step,omitempty"`
	Error      string     `json:"error,omitempty"`
	Started    time.Time  `json:"started"`
	Finished   *time.Time `json:"finished,omitempty"`
}

type contextKey struct{}
type redactorKey struct{}

// WithRedactor attaches a run-specific Redactor to ctx so Publish also hides
// masked trigger values alongside configured secrets.
func WithRedactor(ctx context.Context, red *secrets.Redactor) context.Context {
	if red == nil {
		return ctx
	}
	return context.WithValue(ctx, redactorKey{}, red)
}

type sender struct {
	targets []config.Notification
	client  http.Client
	wg      sync.WaitGroup
}

func signingKey(value string) ([]byte, error) {
	raw, ok := strings.CutPrefix(value, "whsec_")
	key, err := base64.StdEncoding.DecodeString(raw)
	if !ok || err != nil || len(key) == 0 {
		return nil, fmt.Errorf("expected a whsec_ signing key")
	}
	return key, nil
}

// With installs a sender for a service or one standalone run.
func With(ctx context.Context, cfg config.Config, sec secrets.Store) (context.Context, error) {
	ctx = cfg.WithNetwork(ctx)
	if len(cfg.Notifications) == 0 {
		return ctx, nil
	}
	for i, t := range cfg.Notifications {
		value, _ := sec.Get(t.SecretRef)
		if _, err := signingKey(value); err != nil {
			return nil, fmt.Errorf("notifications[%d]: missing or invalid signing secret", i)
		}
	}
	client := *config.HTTPClient(ctx)
	client.Timeout = 3 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return context.WithValue(ctx, contextKey{}, &sender{targets: cfg.Notifications, client: client}), nil
}

// Wait drains outstanding deliveries after all producers have stopped.
func Wait(ctx context.Context) {
	if s, _ := ctx.Value(contextKey{}).(*sender); s != nil {
		s.wg.Wait()
	}
}

// Bound concurrent deliveries across standalone runs as well as serve.
var slots = make(chan struct{}, 32)

func Publish(ctx context.Context, sec secrets.Store, e Event) {
	s, _ := ctx.Value(contextKey{}).(*sender)
	if s == nil || e.RunID == 0 {
		return
	}
	red, _ := ctx.Value(redactorKey{}).(*secrets.Redactor)
	if red == nil {
		red = secrets.NewRedactor(sec)
	}
	e.Workflow, e.FailedStep = red.String(e.Workflow), red.String(e.FailedStep)
	e.Error = red.String(e.Error)
	// UTC with Z, like the API.
	e.Started = e.Started.UTC()
	if e.Finished != nil {
		f := e.Finished.UTC()
		e.Finished = &f
	}
	if r := []rune(e.Error); len(r) > 512 {
		e.Error = string(r[:512]) + "…"
	}
	body, err := json.Marshal(e)
	if err != nil {
		return
	}
	for _, t := range s.targets {
		if len(t.Events) == 0 && e.Type != "run.failed" || len(t.Events) > 0 && !slices.Contains(t.Events, e.Type) {
			continue
		}
		// Resolve against this run's secrets so rotations take effect on reload.
		value, _ := sec.Get(t.SecretRef)
		key, err := signingKey(value)
		if err != nil {
			continue
		}
		select {
		case slots <- struct{}{}:
			s.wg.Go(func() {
				defer func() { <-slots }()
				s.deliver(t.URL, key, body)
			})
		default: // Saturation must never stall a workflow.
		}
	}
}

func sign(key []byte, id, ts string, body []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (s *sender) deliver(url string, key, body []byte) {
	id := "msg_" + rand.Text()
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(200 * time.Millisecond << (attempt - 1))
		}
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return
		}
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("webhook-id", id)
		req.Header.Set("webhook-timestamp", ts)
		req.Header.Set("webhook-signature", sign(key, id, ts, body))
		resp, err := s.client.Do(req)
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode < 500 && resp.StatusCode != 429 && resp.StatusCode != 408 {
			return
		}
	}
}
