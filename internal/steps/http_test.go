package steps

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
)

// echoServer answers with what it received, as JSON, or as the test asks.
func echoServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/text":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			io.WriteString(w, "plain words")
		case "/missing":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":"no such thing"}`)
		case "/big":
			io.WriteString(w, strings.Repeat("x", 2048))
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		case "/notjson":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, "{nope")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Add("X-Twice", "a")
			w.Header().Add("X-Twice", "b")
			resp, _ := MarshalJSON(map[string]any{
				"method": r.Method, "type": r.Header.Get("Content-Type"),
				"auth": r.Header.Get("Authorization"), "body": string(body), "count": 3, "ratio": 0.5,
			})
			w.Write(resp)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPRun(t *testing.T) {
	srv := echoServer(t)
	h := &HTTP{MaxBody: 1024}
	cases := []struct {
		name    string
		in      map[string]any
		wantErr string
		check   func(t *testing.T, out map[string]any)
	}{
		{"json body and json response", map[string]any{
			"method": "POST", "url": srv.URL + "/echo",
			"headers": map[string]any{"Authorization": "Bearer t"},
			"json":    map[string]any{"text": "hi <b>", "n": int64(2)},
		}, "", func(t *testing.T, out map[string]any) {
			body := out["body"].(map[string]any)
			want := map[string]any{"method": "POST", "type": "application/json", "auth": "Bearer t",
				"body": `{"n":2,"text":"hi <b>"}`, "count": int64(3), "ratio": 0.5}
			if !reflect.DeepEqual(body, want) {
				t.Errorf("body = %#v", body)
			}
			if out["status"] != int64(200) || out["ok"] != true {
				t.Errorf("status %v ok %v", out["status"], out["ok"])
			}
			if out["headers"].(map[string]any)["x-twice"] != "a, b" {
				t.Errorf("headers = %v", out["headers"])
			}
		}},
		{"form body", map[string]any{
			"method": "POST", "url": srv.URL + "/echo",
			"form": map[string]any{"email": "a@b.c", "list": "news & views"},
		}, "", func(t *testing.T, out map[string]any) {
			body := out["body"].(map[string]any)
			if body["type"] != "application/x-www-form-urlencoded" || body["body"] != "email=a%40b.c&list=news+%26+views" {
				t.Errorf("body = %#v", body)
			}
		}},
		{"text response", map[string]any{"url": srv.URL + "/text"}, "", func(t *testing.T, out map[string]any) {
			if out["body"] != "plain words" {
				t.Errorf("body = %#v", out["body"])
			}
		}},
		{"non-2xx fails", map[string]any{"url": srv.URL + "/missing"}, "status 404 Not Found", func(t *testing.T, out map[string]any) {
			if out["status"] != int64(404) || out["ok"] != false {
				t.Errorf("out = %v", out)
			}
		}},
		{"non-2xx allowed", map[string]any{"url": srv.URL + "/missing", "allow_failure": true}, "", func(t *testing.T, out map[string]any) {
			if out["body"].(map[string]any)["error"] != "no such thing" {
				t.Errorf("out = %v", out)
			}
		}},
		{"over the cap", map[string]any{"url": srv.URL + "/big"}, "over the 1 KiB limit", nil},
		{"says json but is not", map[string]any{"url": srv.URL + "/notjson"}, "says it is JSON but is not", nil},
		{"url is not text", map[string]any{"url": int64(5)}, "url: must be text", nil},
		{"not an http url", map[string]any{"url": "ftp://x"}, "is not an http or https URL", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := h.Run(context.Background(), c.in)
			if c.wantErr == "" && err != nil {
				t.Fatalf("error: %v", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Fatalf("error %v, want %q", err, c.wantErr)
			}
			if c.check != nil {
				c.check(t, out.(map[string]any))
			}
		})
	}
}

func TestHTTPCancelled(t *testing.T) {
	srv := echoServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := (&HTTP{MaxBody: 1024}).Run(ctx, map[string]any{"url": srv.URL + "/slow"})
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("error %v, want a deadline error", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("the request was not cancelled")
	}
}

func TestRegistry(t *testing.T) {
	for _, name := range []string{"http", "command", "stop"} {
		if _, ok := Lookup(name); !ok {
			t.Errorf("%s is not registered", name)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("registering http twice did not panic")
		}
	}()
	Register("http", &HTTP{})
}

// TestHTTPRedirectKeepsHeadersOnTheSameHostOnly checks a redirect to another
// host does not carry the step's headers, which may hold a secret.
func TestHTTPRedirectKeepsHeadersOnTheSameHostOnly(t *testing.T) {
	seen := map[string]string{}
	record := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { seen[name] = r.Header.Get("X-Api-Key") }
	}
	other := httptest.NewServer(record("other"))
	defer other.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })
	mux.HandleFunc("/near", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/here", http.StatusFound) })
	mux.HandleFunc("/here", record("same"))
	first := httptest.NewServer(mux)
	defer first.Close()
	h := &HTTP{MaxBody: 1024}
	for _, path := range []string{"/away", "/near"} {
		in := map[string]any{"url": first.URL + path, "headers": map[string]any{"X-Api-Key": "k-123"}}
		if _, err := h.Run(context.Background(), in); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	if seen["other"] != "" {
		t.Errorf("another host was sent the header: %q", seen["other"])
	}
	if seen["same"] != "k-123" {
		t.Errorf("the same host lost the header: %q", seen["same"])
	}
}

// downgrade is a transport with no network: https://api.test/start answers
// 307 to http://api.test/end on the same host, and every request is kept.
type downgrade struct{ got []*http.Request }

func (d *downgrade) RoundTrip(r *http.Request) (*http.Response, error) {
	d.got = append(d.got, r)
	resp := &http.Response{Request: r, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"}}]}`))}
	resp.Header.Set("Content-Type", "application/json")
	resp.StatusCode = 200
	if r.URL.Scheme == "https" {
		resp.StatusCode = http.StatusTemporaryRedirect
		resp.Header.Set("Location", "http://api.test/end")
	}
	return resp, nil
}

// A redirect from https to http on the same host would send the headers in
// clear text: they are dropped, as for another host.
func TestHTTPRedirectToHTTPDropsHeaders(t *testing.T) {
	d := &downgrade{}
	h := &HTTP{Client: &http.Client{Transport: d}, MaxBody: 1024}
	_, err := h.Run(context.Background(), map[string]any{
		"url": "https://api.test/start", "headers": map[string]any{"Authorization": "Bearer k", "X-Api-Key": "k"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.got) != 2 || d.got[1].URL.Scheme != "http" {
		t.Fatalf("%d requests", len(d.got))
	}
	if h := d.got[1].Header; h.Get("Authorization") != "" || h.Get("X-Api-Key") != "" {
		t.Errorf("the http request got %v", h)
	}
}

// A redirect to another host or scheme must not send a Referer header, which
// would carry any secret in the previous URL's query string.
func TestHTTPRedirectDropsRefererAcrossHostOrScheme(t *testing.T) {
	var gotOtherRef, gotSameRef string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOtherRef = r.Header.Get("Referer")
	}))
	defer other.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/dest", http.StatusFound)
	})
	mux.HandleFunc("/near", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/here", http.StatusFound)
	})
	mux.HandleFunc("/here", func(w http.ResponseWriter, r *http.Request) {
		gotSameRef = r.Header.Get("Referer")
	})
	first := httptest.NewServer(mux)
	defer first.Close()

	h := &HTTP{MaxBody: 1024}
	if _, err := h.Run(context.Background(), map[string]any{"url": first.URL + "/away?api_key=sec-123"}); err != nil {
		t.Fatal(err)
	}
	if gotOtherRef != "" {
		t.Errorf("cross-host redirect sent Referer %q", gotOtherRef)
	}
	if _, err := h.Run(context.Background(), map[string]any{"url": first.URL + "/near?api_key=sec-123"}); err != nil {
		t.Fatal(err)
	}
	if gotSameRef == "" {
		t.Errorf("same-host redirect lost Referer")
	}

	// Scheme change (http -> https) on the same host also drops Referer.
	var schemeGot []*http.Request
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		schemeGot = append(schemeGot, r)
		resp := &http.Response{Request: r, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok"))}
		resp.StatusCode = http.StatusOK
		if r.URL.Scheme == "http" {
			resp.StatusCode = http.StatusFound
			resp.Header.Set("Location", "https://api.test/end")
		}
		return resp, nil
	})
	if _, err := (&HTTP{Client: &http.Client{Transport: tr}, MaxBody: 1024}).Run(context.Background(), map[string]any{"url": "http://api.test/start?api_key=sec-123"}); err != nil {
		t.Fatal(err)
	}
	if len(schemeGot) != 2 {
		t.Fatalf("got %d requests, want 2", len(schemeGot))
	}
	if ref := schemeGot[1].Header.Get("Referer"); ref != "" {
		t.Errorf("cross-scheme redirect sent Referer %q", ref)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPPayloads(t *testing.T) {
	dir := t.TempDir()
	ctx := WithUploadDir(t.Context(), dir)
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "a=one%26two+%2B&keep=x&keep=y" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			f, h, err := r.FormFile("attachment")
			if err != nil {
				t.Error(err)
				return
			}
			defer f.Close()
			b, _ := io.ReadAll(f)
			if string(b) != "data" || h.Filename != "file.txt" || r.FormValue("title") != "caption" {
				t.Error("bad multipart")
			}
		} else if b, _ := io.ReadAll(r.Body); string(b) != "a=+\n" {
			t.Errorf("raw %q", b)
		}
	}))
	defer srv.Close()
	step := HTTP{MaxBody: 1024}
	in := map[string]any{"url": srv.URL + "?a=old&keep=x&keep=y", "method": "POST", "query": map[string]any{"a": "one&two +"}, "raw_body": "a=+\n"}
	if _, err := step.Run(ctx, in); err != nil {
		t.Fatal(err)
	}
	delete(in, "raw_body")
	files := map[string]any{"attachment": "file.txt"}
	in["multipart"] = map[string]any{"fields": map[string]any{"title": "caption"}, "files": files}
	if _, err := step.Run(ctx, in); err != nil {
		t.Fatal(err)
	}
	blocked := (config.Config{Network: config.Network{AllowPrivate: new(false)}}).WithNetwork(ctx)
	if _, err := step.Run(blocked, in); err == nil || !strings.Contains(err.Error(), "network policy blocked") {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "file.txt"), maxMultipart); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink("file.txt", filepath.Join(dir, "link"))
	for _, name := range []string{"file.txt", "link", "../secrets", "/etc/passwd", "a\\b", "a\r\nb", "."} {
		files["attachment"] = name
		if _, err := step.Run(ctx, in); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}

// D9: query replaces the named parameters and leaves the rest of the
// query string byte for byte.
func TestHTTPQueryKeepsOtherParameters(t *testing.T) {
	got := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got <- r.URL.RawQuery }))
	defer srv.Close()
	for _, tc := range []struct{ url, want string }{
		{"?flag&sig=a%20b&keep=1", "flag&sig=a%20b&keep=2&y=a%26b%3Dc+d%2F%C3%A9%23%3F"},
		{"?a;b=1&keep=1&keep=3&z", "a;b=1&keep=2&z&y=a%26b%3Dc+d%2F%C3%A9%23%3F"},
		{"", "keep=2&y=a%26b%3Dc+d%2F%C3%A9%23%3F"},
	} {
		in := map[string]any{"url": srv.URL + "/q" + tc.url, "query": map[string]any{"y": "a&b=c d/é#?", "keep": "2"}}
		if _, err := (&HTTP{MaxBody: 1024}).Run(t.Context(), in); err != nil {
			t.Fatalf("%s: %v", tc.url, err)
		}
		if q := <-got; q != tc.want {
			t.Errorf("%s: server saw %q, want %q", tc.url, q, tc.want)
		}
	}
}

// A JSON response keeps the digits of a large id, however it is written.
func TestHTTPOutputNumbers(t *testing.T) {
	for _, in := range []string{"9007199254740993", "9007199254740993.0", "9.007199254740993e15"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"list":[{"id":`+in+`}]}`)
		}))
		step := HTTP{MaxBody: 1024}
		got, err := step.Run(t.Context(), map[string]any{"url": srv.URL, "method": "GET"})
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"list": []any{map[string]any{"id": int64(9007199254740993)}}}
		if body := got.(map[string]any)["body"]; !reflect.DeepEqual(body, want) {
			t.Errorf("%s: body %#v, want %#v", in, body, want)
		}
	}
}
