package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

const vectorKey = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"

// Standard Webhooks Go reference implementation, TestWebhookSign.
func TestStandardVector(t *testing.T) {
	key, err := signingKey(vectorKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := sign(key, "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232314}`)); got != "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=" {
		t.Fatal(got)
	}
}

func TestNotifications(t *testing.T) {
	sec := secrets.Map{"key": vectorKey, "token": "sensitive-string"}
	var calls atomic.Int32
	var first atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		id, ts := r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp")
		key, _ := base64.StdEncoding.DecodeString(vectorKey[6:])
		mac := hmac.New(sha256.New, key)
		io.WriteString(mac, id+"."+ts+"."+string(b))
		if !strings.HasPrefix(id, "msg_") || ts == "" || r.Header.Get("webhook-signature") != "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
			t.Error("bad signature")
		}
		if strings.Contains(string(b), "sensitive-string") || strings.Contains(string(b), vectorKey) || !strings.Contains(string(b), "run.failed") {
			t.Errorf("bad event %s", b)
		}
		if calls.Add(1) == 1 {
			first.Store(id)
			w.WriteHeader(503)
			return
		}
		if first.Load() != id {
			t.Error("retry changed id")
		}
	}))
	defer srv.Close()
	cfg := config.Config{Notifications: []config.Notification{{URL: srv.URL, SecretRef: "key"}}}
	ctx, err := With(context.Background(), cfg, sec)
	if err != nil {
		t.Fatal(err)
	}
	e := Event{RunID: 1, Type: "run.succeeded", Started: time.Now()}
	Publish(ctx, sec, e)
	e.Type, e.Error = "run.failed", "sensitive-string "+vectorKey
	Publish(ctx, sec, e)
	Wait(ctx)
	if calls.Load() != 2 {
		t.Fatalf("got %d deliveries", calls.Load())
	}
	cfg.Network.DenyCIDRs = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	cfg.Notifications[0].Events = []string{"run.succeeded"}
	ctx, err = With(context.Background(), cfg, sec)
	if err != nil {
		t.Fatal(err)
	}
	e.Type = "run.succeeded"
	Publish(ctx, sec, e)
	Wait(ctx)
	if calls.Load() != 2 {
		t.Fatal("denied target reached")
	}
}

// Timestamps go out in UTC with Z, like the API, whatever the local zone.
func TestNotificationTimesUTC(t *testing.T) {
	sec := secrets.Map{"key": vectorKey}
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- string(b)
	}))
	defer srv.Close()
	ctx, err := With(context.Background(), config.Config{Notifications: []config.Notification{{URL: srv.URL, SecretRef: "key"}}}, sec)
	if err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("EST", -5*3600)
	start := time.Date(2026, 12, 21, 17, 29, 45, 0, zone)
	end := start.Add(time.Second)
	Publish(ctx, sec, Event{RunID: 1, Type: "run.failed", Started: start, Finished: &end})
	Wait(ctx)
	body := <-got
	if !strings.Contains(body, `"started":"2026-12-21T22:29:45Z"`) || !strings.Contains(body, `"finished":"2026-12-21T22:29:46Z"`) {
		t.Errorf("times not in UTC: %s", body)
	}
}
