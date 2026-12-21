package triggers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// SecretHeader carries a webhook's shared secret.
const SecretHeader = "X-OnQ-Secret"

// retryAfter is the Retry-After, in seconds, of a 429 for a full queue.
const retryAfter = "5"

// MaxBody is the largest webhook body accepted; a larger one is 413.
const MaxBody = 1 << 20

// dropHeaders carry credentials and are left out of the trigger payload.
var dropHeaders = map[string]bool{"authorization": true, "proxy-authorization": true, "cookie": true, "x-onq-secret": true}

// maskedHeaderValue replaces credential-like webhook header values in stored
// run history while keeping the real value available to steps during the run.
const maskedHeaderValue = secrets.Mask + " (not stored)"

// maskStoredHeader reports whether a lower-cased webhook header name holds a
// credential whose value is replaced by maskedHeaderValue before storing the
// trigger payload in run history.
func maskStoredHeader(name string) bool {
	switch name {
	case "x-api-key", "x-auth-token", "x-amz-security-token", "x-csrf-token":
		return true
	}
	if strings.Contains(name, "authorization") || strings.Contains(name, "api-key") || strings.Contains(name, "apikey") {
		return true
	}
	if strings.HasSuffix(name, "-signature") && len(name) > len("-signature") {
		return true
	}
	if strings.Contains(name, "-signature-") && !strings.HasPrefix(name, "-signature-") && !strings.HasSuffix(name, "-signature-") {
		return true
	}
	if strings.HasPrefix(name, "x-") && strings.HasSuffix(name, "-secret") && len(name) > len("x--secret") {
		return true
	}
	if strings.HasPrefix(name, "x-") && strings.HasSuffix(name, "-token") && len(name) > len("x--token") {
		return true
	}
	return false
}

// maskStoredQuery reports whether a lower-cased webhook query parameter name
// holds a credential whose value is replaced by maskedHeaderValue in history.
func maskStoredQuery(name string) bool {
	switch name {
	case "token", "access_token", "api_key", "apikey", "secret", "signature", "sig":
		return true
	}
	return false
}

// storedWebhookPayload returns a shallow copy of a webhook trigger payload
// with credential-like header and query values replaced by maskedHeaderValue,
// along with the masked values so the run's redactor can also hide them in
// step input, output and errors. The original payload is untouched so steps
// see the real values at run time.
func storedWebhookPayload(kind string, payload any) (any, []string) {
	if kind != workflow.Webhook {
		return payload, nil
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return payload, nil
	}
	var values []string
	maskMap := func(src map[string]any, match func(string) bool) map[string]any {
		if len(src) == 0 {
			return nil
		}
		var masked map[string]any
		for k, v := range src {
			if !match(strings.ToLower(k)) {
				continue
			}
			if masked == nil {
				masked = make(map[string]any, len(src))
				for hk, hv := range src {
					masked[hk] = hv
				}
			}
			if s, ok := v.(string); ok && s != "" {
				values = append(values, s)
			}
			masked[k] = maskedHeaderValue
		}
		return masked
	}
	hdrs, _ := m["headers"].(map[string]any)
	query, _ := m["query"].(map[string]any)
	maskedHdrs := maskMap(hdrs, maskStoredHeader)
	maskedQuery := maskMap(query, maskStoredQuery)
	if maskedHdrs == nil && maskedQuery == nil {
		return payload, nil
	}
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}
	if maskedHdrs != nil {
		cp["headers"] = maskedHdrs
	}
	if maskedQuery != nil {
		cp["query"] = maskedQuery
	}
	return cp, values
}

// Hooks returns the handler for POST /hooks/<path>.
func (s *Service) Hooks() http.Handler { return http.HandlerFunc(s.hook) }

func (s *Service) hook(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	wf := s.hooks[r.URL.Path]
	s.mu.RUnlock()
	if wf == nil && s.ctx.Err() != nil {
		// serve is stopping and has let go of its webhook paths: a sender
		// should try again, not drop the delivery.
		w.Header().Set("Retry-After", retryAfter)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "onq is stopping; try again later"})
		return
	}
	if wf == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no workflow listens on " + r.URL.Path})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "a webhook takes POST"})
		return
	}
	if !wf.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "this workflow is paused"})
		return
	}
	// Static shared-secret check (when no signature block is configured) runs
	// before reading the body or consuming rate-limit tokens.
	if name := wf.Trigger.Secret; name != "" && wf.Trigger.Signature == nil {
		want, ok := s.secrets().Get(name)
		if !ok || !sameSecret(r.Header.Get(SecretHeader), want) {
			s.log.Log("refused", "workflow", wf.Slug, "path", r.URL.Path, "reason", "wrong or missing "+SecretHeader)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "this webhook needs its secret in the " + SecretHeader + " header"})
			return
		}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "the body is over 1 MiB"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reading the body: " + err.Error()})
		return
	}
	// Signed webhook verification runs on the exact raw body bytes, failing closed.
	if sig := wf.Trigger.Signature; sig != nil {
		want, ok := s.secrets().Get(wf.Trigger.Secret)
		if !ok || want == "" {
			s.log.Log("refused", "workflow", wf.Slug, "path", r.URL.Path, "reason", "signing secret is not defined")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
			return
		}
		if reason := verifySignature(sig, r.Header, body, want, s.clock.Now()); reason != "" {
			s.log.Log("refused", "workflow", wf.Slug, "path", r.URL.Path, "reason", reason)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
			return
		}
	}
	// After auth/signature verification, so only valid senders consume rate-limit tokens.
	if wait, first := s.hookLimit.take(wf.Trigger.Path, s.clock.Now()); wait > 0 {
		if first {
			s.log.Log("not-fired", "workflow", wf.Slug, "trigger", workflow.Webhook, "reason", "too many requests to "+wf.Trigger.Path)
		}
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests to this webhook; try again later"})
		return
	}
	payload, err := hookPayload(r, body, wf.Trigger.Signature)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var dedupeHash string
	if wf.Trigger.Dedupe != nil && s.opts.DB != nil {
		var ok bool
		dedupeHash, ok = s.webhookDedupeKey(r.Context(), wf, payload)
		if ok {
			s.dedupeMu.Lock()
			rec, err := s.opts.DB.GetWebhookDedupe(wf.Slug, dedupeHash, s.clock.Now())
			if err != nil {
				s.dedupeMu.Unlock()
				s.log.Log("dedupe-failed", "workflow", wf.Slug, "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the run could not be stored"})
				return
			}
			if rec != nil {
				s.dedupeMu.Unlock()
				if wf.Trigger.Respond.IsSync() {
					w.Header().Set("X-OnQ-Run-Id", strconv.FormatInt(rec.RunID, 10))
				}
				// The run's status now, not the one it had when it fired.
				status := rec.Status
				if run, err := s.opts.DB.Get(rec.RunID); err == nil {
					status = run.Status
				}
				writeJSON(w, http.StatusAccepted, Fired{ID: rec.RunID, Status: status, Duplicate: true})
				return
			}
		}
	}
	releaseDedupe := func(fired Fired, fireErr error) {
		if dedupeHash == "" {
			return
		}
		if fireErr == nil && (fired.Status == out.Running || fired.Status == Queued) {
			if err := s.opts.DB.PutWebhookDedupe(store.WebhookDedupeRecord{
				Workflow:  wf.Slug,
				Key:       dedupeHash,
				RunID:     fired.ID,
				Status:    fired.Status,
				CreatedAt: s.clock.Now(),
			}); err != nil {
				s.log.Log("dedupe-store-failed", "workflow", wf.Slug, "error", err)
			}
		}
		s.dedupeMu.Unlock()
	}
	if !wf.Trigger.Respond.IsSync() {
		fired, err := s.runner.Fire(wf, workflow.Webhook, payload)
		releaseDedupe(fired, err)
		if errors.Is(err, ErrQueueFull) {
			w.Header().Set("Retry-After", retryAfter)
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error() + "; try again later"})
			return
		}
		if errors.Is(err, ErrStopping) {
			w.Header().Set("Retry-After", retryAfter)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		if err != nil {
			s.log.Log("fire-failed", "workflow", wf.Slug, "trigger", workflow.Webhook, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the run could not be stored"})
			return
		}
		writeJSON(w, http.StatusAccepted, fired)
		return
	}

	sr := newSyncResponder()
	defer sr.Close()
	fired, err := s.runner.fireWithResponder(wf, store.Meta{Trigger: workflow.Webhook}, payload, sr)
	releaseDedupe(fired, err)
	if errors.Is(err, ErrQueueFull) {
		w.Header().Set("Retry-After", retryAfter)
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error() + "; try again later"})
		return
	}
	if errors.Is(err, ErrStopping) {
		w.Header().Set("Retry-After", retryAfter)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		s.log.Log("fire-failed", "workflow", wf.Slug, "trigger", workflow.Webhook, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the run could not be stored"})
		return
	}
	if fired.Status == out.Skipped {
		writeJSON(w, http.StatusAccepted, fired)
		return
	}
	timeout := wf.Trigger.Respond.Timeout
	if timeout <= 0 {
		timeout = workflow.DefaultRespondTimeout
	}
	// Extend the server's write deadline while waiting so sync timeouts can exceed WriteTimeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout + 5*time.Second))
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case resp := <-sr.ch:
		writeWebhookResponse(w, fired.ID, resp)
	case res := <-sr.done:
		// Prefer a respond step's reply if it arrived right as the run ended.
		if sr.Close() {
			writeWebhookResponse(w, fired.ID, <-sr.ch)
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
		w.Header().Set("X-OnQ-Run-Id", strconv.FormatInt(fired.ID, 10))
		if res.Status == out.Failed || res.Status == out.Cancelled {
			body := map[string]any{
				"run_id": fired.ID,
				"status": res.Status,
			}
			if step := failedStepName(res); step != "" {
				body["failed_step"] = step
			}
			writeJSON(w, http.StatusInternalServerError, body)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"run_id": fired.ID,
			"status": res.Status,
		})
	case <-timer.C:
		if sr.Close() {
			writeWebhookResponse(w, fired.ID, <-sr.ch)
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
		w.Header().Set("X-OnQ-Run-Id", strconv.FormatInt(fired.ID, 10))
		writeJSON(w, http.StatusGatewayTimeout, map[string]any{
			"run_id": fired.ID,
			"status": out.Running,
			"error":  "timed out waiting for webhook response",
		})
	case <-r.Context().Done():
		// Client disconnected; background steps continue running.
	}
}

// sameSecret compares in constant time; hashing first hides the length too.
func sameSecret(got, want string) bool {
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return got != "" && subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// webhookDedupeKey evaluates wf.Trigger.Dedupe against payload and returns
// its SHA-256 hex digest. When the expression fails to evaluate or yields
// null or an empty string, it returns ("", false) so the webhook proceeds
// without deduplication.
func (s *Service) webhookDedupeKey(ctx context.Context, wf *workflow.Workflow, payload map[string]any) (string, bool) {
	v, err := workflow.Resolve(ctx, wf.Trigger.Dedupe, workflow.Vars{Trigger: payload})
	if err != nil {
		s.log.Log("dedupe-skipped", "workflow", wf.Slug, "error", err)
		return "", false
	}
	var key string
	switch t := v.(type) {
	case string:
		key = t
	case int64:
		key = strconv.FormatInt(t, 10)
	case float64:
		key = strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		key = strconv.FormatBool(t)
	default:
		return "", false
	}
	if key == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]), true
}

// verifySignature verifies an inbound webhook signature on raw body bytes.
// It returns "" on success, or a short reason string on failure.
func verifySignature(sig *workflow.WebhookSignature, h http.Header, body []byte, secret string, now time.Time) string {
	switch sig.Scheme {
	case workflow.SigHMACSHA256:
		got := strings.TrimSpace(h.Get(sig.Header))
		if got == "" {
			return "missing " + sig.Header
		}
		if sig.Prefix != "" {
			if !strings.HasPrefix(got, sig.Prefix) {
				return "missing prefix on " + sig.Header
			}
			got = strings.TrimPrefix(got, sig.Prefix)
		}
		var gotBytes []byte
		var err error
		if sig.Encoding == "base64" {
			gotBytes, err = base64.StdEncoding.DecodeString(got)
		} else {
			gotBytes, err = hex.DecodeString(got)
		}
		if err != nil || len(gotBytes) == 0 {
			return "malformed " + sig.Header
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		if !hmac.Equal(gotBytes, mac.Sum(nil)) {
			return "wrong " + sig.Header
		}
		return ""
	case workflow.SigStandardWebhook:
		msgID := strings.TrimSpace(h.Get("webhook-id"))
		tsStr := strings.TrimSpace(h.Get("webhook-timestamp"))
		sigHdr := strings.TrimSpace(h.Get("webhook-signature"))
		if msgID == "" || tsStr == "" || sigHdr == "" {
			return "missing standard-webhooks headers"
		}
		tsSec, err := strconv.ParseInt(tsStr, 10, 64)
		if err != nil {
			return "invalid webhook-timestamp"
		}
		tol := sig.Tolerance
		if tol <= 0 {
			tol = workflow.DefaultSignatureTolerance
		}
		diff := now.Sub(time.Unix(tsSec, 0))
		if diff < 0 {
			diff = -diff
		}
		if diff > tol {
			return "webhook-timestamp outside tolerance"
		}
		keyStr := strings.TrimPrefix(secret, "whsec_")
		keyBytes, err := base64.StdEncoding.DecodeString(keyStr)
		if err != nil || len(keyBytes) == 0 {
			return "invalid standard-webhooks secret"
		}
		mac := hmac.New(sha256.New, keyBytes)
		mac.Write([]byte(msgID))
		mac.Write([]byte("."))
		mac.Write([]byte(tsStr))
		mac.Write([]byte("."))
		mac.Write(body)
		want := mac.Sum(nil)
		for _, tok := range strings.Fields(sigHdr) {
			if !strings.HasPrefix(tok, "v1,") {
				continue
			}
			gotBytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(tok, "v1,"))
			if err == nil && hmac.Equal(gotBytes, want) {
				return ""
			}
		}
		return "wrong webhook-signature"
	default:
		return "unknown signature scheme"
	}
}

// hookPayload is a webhook's trigger: {body, raw_body, headers, query}.
func hookPayload(r *http.Request, raw []byte, sig *workflow.WebhookSignature) (map[string]any, error) {
	rawStr := string(raw)
	var body any = rawStr
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		body = nil
		if len(strings.TrimSpace(rawStr)) > 0 {
			v, err := steps.DecodeJSON(strings.NewReader(rawStr))
			if err != nil {
				return nil, fmt.Errorf("the body says it is JSON but is not: %v", err)
			}
			body = v
		}
	case mt == "application/x-www-form-urlencoded":
		vals, err := url.ParseQuery(rawStr)
		if err != nil {
			return nil, fmt.Errorf("the body says it is form-encoded but is not: %v", err)
		}
		m := make(map[string]any, len(vals))
		for k, vs := range vals {
			if len(vs) == 1 {
				m[k] = vs[0]
			} else {
				list := make([]any, len(vs))
				for i, s := range vs {
					list[i] = s
				}
				m[k] = list
			}
		}
		body = m
	}
	extraDrop := map[string]bool{}
	if sig != nil {
		if sig.Header != "" {
			extraDrop[strings.ToLower(sig.Header)] = true
		}
		if sig.Scheme == workflow.SigStandardWebhook {
			extraDrop["webhook-signature"] = true
		}
	}
	return map[string]any{
		"body":     body,
		"raw_body": rawStr,
		"headers":  joined(r.Header, true, extraDrop),
		"query":    joined(r.URL.Query(), false, nil),
	}, nil
}

// joined maps each name to its values joined with ", "; header names are
// lower-cased and those carrying credentials or signatures dropped.
func joined(m map[string][]string, header bool, extraDrop map[string]bool) map[string]any {
	out := map[string]any{}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		name := k
		if header {
			name = strings.ToLower(k)
			if dropHeaders[name] || extraDrop[name] {
				continue
			}
		}
		out[name] = strings.Join(m[k], ", ")
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func failedStepName(res *engine.Result) string {
	for _, st := range res.Steps {
		if st.Status == out.Failed {
			return st.Name
		}
	}
	return ""
}

func writeWebhookResponse(w http.ResponseWriter, runID int64, resp steps.WebhookResponse) {
	// Refresh write deadline right before writing so slow clients get a full write window.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
	if resp.ContentType != "" {
		w.Header().Set("Content-Type", resp.ContentType)
	}
	if len(resp.Headers) > 0 {
		keys := make([]string, 0, len(resp.Headers))
		for k := range resp.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			w.Header().Set(k, resp.Headers[k])
		}
	}
	// Always set X-OnQ-Run-Id after user headers so it cannot be spoofed or overridden.
	w.Header().Set("X-OnQ-Run-Id", strconv.FormatInt(runID, 10))
	w.WriteHeader(resp.Status)
	if len(resp.Body) > 0 && resp.Status != http.StatusNoContent && resp.Status != http.StatusNotModified {
		_, _ = w.Write(resp.Body)
	}
}

// syncResponder bridges a respond step in a background run with a waiting
// synchronous webhook HTTP handler.
type syncResponder struct {
	mu     sync.Mutex
	closed bool
	sent   bool
	ch     chan steps.WebhookResponse
	done   chan *engine.Result
}

func newSyncResponder() *syncResponder {
	return &syncResponder{
		ch:   make(chan steps.WebhookResponse, 1),
		done: make(chan *engine.Result, 1),
	}
}

func (sr *syncResponder) Send(resp steps.WebhookResponse) bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if sr.closed || sr.sent {
		return false
	}
	sr.sent = true
	sr.ch <- resp
	return true
}

// Close marks the responder closed so late Send calls return false, and
// reports whether a response was already sent and is waiting on sr.ch.
func (sr *syncResponder) Close() bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sr.closed = true
	return sr.sent
}

func (sr *syncResponder) Finish(res *engine.Result) {
	select {
	case sr.done <- res:
	default:
	}
}
