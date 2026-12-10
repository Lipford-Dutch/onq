package triggers

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// SecretHeader carries a webhook's shared secret.
const SecretHeader = "X-OnQ-Secret"

// retryAfter is the Retry-After, in seconds, of a 429 for a full queue.
const retryAfter = "5"

// MaxBody is the largest webhook body accepted; a larger one is 413.
const MaxBody = 1 << 20

// dropHeaders carry credentials and are left out of the stored payload.
var dropHeaders = map[string]bool{"authorization": true, "proxy-authorization": true, "cookie": true, "x-onq-secret": true}

// Hooks returns the handler for POST /hooks/<path>.
func (s *Service) Hooks() http.Handler { return http.HandlerFunc(s.hook) }

func (s *Service) hook(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	wf := s.hooks[r.URL.Path]
	s.mu.RUnlock()
	if wf == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no workflow listens on " + r.URL.Path})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "a webhook takes POST"})
		return
	}
	if name := wf.Trigger.Secret; name != "" {
		want, ok := s.secrets().Get(name)
		if !ok || !sameSecret(r.Header.Get(SecretHeader), want) {
			s.log.Log("refused", "workflow", wf.Slug, "path", r.URL.Path, "reason", "wrong or missing "+SecretHeader)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "this webhook needs its secret in the " + SecretHeader + " header"})
			return
		}
	}
	// After the secret, so only senders that know it use up the limit.
	if wait, first := s.hookLimit.take(wf.Trigger.Path, s.clock.Now()); wait > 0 {
		if first {
			s.log.Log("not-fired", "workflow", wf.Slug, "trigger", workflow.Webhook, "reason", "too many requests to "+wf.Trigger.Path)
		}
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests to this webhook; try again later"})
		return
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
	payload, err := hookPayload(r, body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	fired, err := s.runner.Fire(wf, workflow.Webhook, payload)
	if errors.Is(err, ErrQueueFull) {
		w.Header().Set("Retry-After", retryAfter)
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error() + "; try again later"})
		return
	}
	if errors.Is(err, ErrStopping) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		s.log.Log("fire-failed", "workflow", wf.Slug, "trigger", workflow.Webhook, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the run could not be stored"})
		return
	}
	writeJSON(w, http.StatusAccepted, fired)
}

// sameSecret compares in constant time; hashing first hides the length too.
func sameSecret(got, want string) bool {
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return got != "" && subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// hookPayload is a webhook's trigger: {body, headers, query}.
func hookPayload(r *http.Request, raw []byte) (map[string]any, error) {
	var body any = string(raw)
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt == "application/json" || strings.HasSuffix(mt, "+json") {
		body = nil
		if len(strings.TrimSpace(string(raw))) > 0 {
			v, err := steps.DecodeJSON(strings.NewReader(string(raw)))
			if err != nil {
				return nil, fmt.Errorf("the body says it is JSON but is not: %v", err)
			}
			body = v
		}
	}
	return map[string]any{"body": body, "headers": joined(r.Header, true), "query": joined(r.URL.Query(), false)}, nil
}

// joined maps each name to its values joined with ", "; header names are
// lower-cased and those carrying credentials dropped.
func joined(m map[string][]string, header bool) map[string]any {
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
			if dropHeaders[name] {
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
