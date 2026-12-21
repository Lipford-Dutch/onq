package steps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/config"
)

func init() { Register("http", &HTTP{MaxBody: 10 << 20}) }

// HTTP is the http step kind: one request, its response as the output.
type HTTP struct {
	Client  *http.Client // nil: use the configured network policy
	MaxBody int64        // a larger response body fails the step
}

var httpFields = map[string]Field{
	"method":        {Type: Text},
	"url":           {Type: Text, Required: true},
	"headers":       {Type: TextMap},
	"query":         {Type: TextMap},
	"raw_body":      {Type: Text},
	"multipart":     {Type: Map},
	"json":          {Type: Any},
	"form":          {Type: TextMap},
	"allow_failure": {Type: Bool},
}

var httpMethods = []string{"DELETE", "GET", "HEAD", "OPTIONS", "PATCH", "POST", "PUT"}

// Check validates an http step's config.
func (h *HTTP) Check(cfg *Node) []FieldError {
	errs := CheckMap(cfg, httpFields)
	if cfg.Kind != MapNode {
		return errs
	}
	if m, ok := cfg.Map["method"]; ok {
		if s, lit := m.Literal(); lit && !contains(httpMethods, s) {
			errs = append(errs, errorf("method", m.Line, "%q is not a method; use %s", s, JoinWords(httpMethods, "or")))
		}
	}
	if u, ok := cfg.Map["url"]; ok {
		if s, lit := u.Literal(); lit {
			if msg := checkURL(s); msg != "" {
				errs = append(errs, errorf("url", u.Line, "%s", msg))
			}
		}
	}
	var first string
	for _, k := range []string{"json", "form", "raw_body", "multipart"} {
		if n := cfg.Map[k]; n != nil {
			if first != "" {
				errs = append(errs, errorf(k, n.Line, "a request has one body: %s or %s, not both", first, k))
			} else {
				first = k
			}
		}
	}
	if m := cfg.Map["multipart"]; m != nil {
		for _, e := range CheckMap(m, map[string]Field{"fields": {Type: TextMap}, "files": {Type: TextMap}}) {
			e.Field = "multipart." + e.Field
			errs = append(errs, e)
		}
		if files := m.Map["files"]; files != nil {
			for _, k := range files.Keys {
				n := files.Map[k]
				if name, ok := n.Literal(); ok && !safeUpload(name) {
					errs = append(errs, errorf("multipart.files."+k, n.Line, "must be a file name inside uploads"))
				}
			}
		}
	}
	return errs
}

// checkURL returns a message when s is not an absolute http or https URL.
func checkURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Sprintf("%q is not an http or https URL", s)
	}
	return ""
}

// Outputs declares what an http step gives.
func (h *HTTP) Outputs() map[string]Type {
	return map[string]Type{"status": Int, "headers": Map, "body": Any, "ok": Bool}
}

// Run sends the request and reads the response.
func (h *HTTP) Run(ctx context.Context, raw any) (any, error) {
	in, err := asInput(raw)
	if err != nil {
		return nil, err
	}
	method, err := in.text("method")
	if err != nil {
		return nil, err
	}
	if method == "" {
		method = "GET"
	}
	rawURL, err := in.text("url")
	if err != nil {
		return nil, err
	}
	if msg := checkURL(rawURL); msg != "" {
		return nil, fmt.Errorf("url: %s", msg)
	}
	headers, headerKeys, err := in.textMap("headers")
	if err != nil {
		return nil, err
	}
	allow, err := in.boolean("allow_failure")
	if err != nil {
		return nil, err
	}

	var body io.Reader
	contentType := ""
	switch {
	case in.has("raw_body"):
		text, err := in.text("raw_body")
		if err != nil {
			return nil, err
		}
		body = strings.NewReader(text)
	case in.has("multipart"):
		body, contentType, err = multipartBody(ctx, in.m["multipart"])
		if err != nil {
			return nil, err
		}
	case in.has("json"):
		b, err := MarshalJSON(in.m["json"])
		if err != nil {
			return nil, fmt.Errorf("json: %v", err)
		}
		body, contentType = bytes.NewReader(b), "application/json"
	case in.has("form"):
		form, keys, err := in.textMap("form")
		if err != nil {
			return nil, err
		}
		var parts []string
		for _, k := range keys {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(form[k]))
		}
		body, contentType = strings.NewReader(strings.Join(parts, "&")), "application/x-www-form-urlencoded"
	}

	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if in.has("query") {
		values, _, err := in.textMap("query")
		if err != nil {
			return nil, err
		}
		req.URL.RawQuery = setQuery(req.URL.RawQuery, values)
	}
	for _, k := range headerKeys {
		req.Header.Set(k, headers[k])
	}
	if _, set := req.Header["Content-Type"]; contentType != "" && (in.has("multipart") || !set) {
		req.Header.Set("Content-Type", contentType)
	}
	client := h.Client
	if client == nil {
		client = config.HTTPClient(ctx)
	}
	c := *client
	c.CheckRedirect = redirectPolicy(headerKeys)
	client = &c
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, h.MaxBody+1))
	if err != nil {
		return nil, fmt.Errorf("reading the response: %v", err)
	}
	if int64(len(data)) > h.MaxBody {
		return nil, fmt.Errorf("the response body is over the %s limit", byteSize(h.MaxBody))
	}
	out := map[string]any{
		"status":  int64(resp.StatusCode),
		"headers": responseHeaders(resp.Header),
		"ok":      resp.StatusCode >= 200 && resp.StatusCode < 300,
	}
	out["body"], err = responseBody(resp.Header.Get("Content-Type"), data)
	if err != nil {
		return out, err
	}
	if !out["ok"].(bool) && !allow {
		return out, fmt.Errorf("status %s", resp.Status)
	}
	return out, nil
}

// redirectPolicy follows up to 10 redirects. A redirect to another host or
// another scheme gets none of the headers named in keys (Go drops
// Authorization and Cookie only for another host, an API key in any other
// header is as secret, and a move from https to http would send them in
// clear text) and no Referer header (which can carry a secret from the
// previous URL's query string).
func redirectPolicy(keys []string) func(*http.Request, []*http.Request) error {
	return func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if first := via[0].URL; next.URL.Host != first.Host || next.URL.Scheme != first.Scheme {
			for _, k := range keys {
				next.Header.Del(k)
			}
		}
		if prev := via[len(via)-1].URL; next.URL.Host != prev.Host || next.URL.Scheme != prev.Scheme {
			next.Header.Del("Referer")
		}
		return nil
	}
}

// responseHeaders lower-cases names and joins repeated values with ", ".
func responseHeaders(h http.Header) map[string]any {
	out := make(map[string]any, len(h))
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out[strings.ToLower(k)] = strings.Join(h[k], ", ")
	}
	return out
}

// responseBody parses a JSON response and returns anything else as text.
func responseBody(contentType string, raw []byte) (any, error) {
	mt, _, _ := mime.ParseMediaType(contentType)
	if mt != "application/json" && !strings.HasSuffix(mt, "+json") {
		return string(raw), nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	v, err := DecodeJSON(bytes.NewReader(raw))
	if err != nil {
		return string(raw), fmt.Errorf("the response says it is JSON but is not: %v", err)
	}
	return v, nil
}

func byteSize(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

func contains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

// setQuery puts values into the query string raw: the first pair with a
// matching key takes the new value in its place, later ones go, new keys
// are added at the end in key order, and every other pair is kept as
// written (a bare flag, %20, the order, a ';').
func setQuery(raw string, values map[string]string) string {
	var pairs []string
	done := map[string]bool{}
	if raw != "" {
		for _, pair := range strings.Split(raw, "&") {
			k, _, _ := strings.Cut(pair, "=")
			key, err := url.QueryUnescape(k)
			if v, ok := values[key]; err == nil && ok {
				if !done[key] {
					pairs = append(pairs, url.QueryEscape(key)+"="+url.QueryEscape(v))
					done[key] = true
				}
				continue
			}
			pairs = append(pairs, pair)
		}
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		if !done[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		pairs = append(pairs, url.QueryEscape(k)+"="+url.QueryEscape(values[k]))
	}
	return strings.Join(pairs, "&")
}
