package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	yaml "go.yaml.in/yaml/v4"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

type cliConfig struct {
	DefaultProfile string                `yaml:"default_profile"`
	Profiles       map[string]cliProfile `yaml:"profiles"`
}

type cliProfile struct {
	URL      string `yaml:"url"`
	TokenEnv string `yaml:"token_env"`
	Token    string `yaml:"token"`
}

type remoteClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func (c *Context) profileConfigPath() string {
	if xdg := c.Env.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "onq", "config.yaml")
	}
	home := c.Env.Getenv("HOME")
	if home == "" && runtime.GOOS == "windows" {
		home = c.Env.Getenv("USERPROFILE")
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "onq", "config.yaml")
}

func (c *Context) loadProfile(name string) (cliProfile, error) {
	p := c.profileConfigPath()
	if p == "" {
		return cliProfile{}, errors.New("cannot determine config directory for --profile")
	}
	fh, err := os.Open(p)
	if err != nil {
		return cliProfile{}, fmt.Errorf("profile config %s: %v", p, err)
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return cliProfile{}, err
	}
	b, err := io.ReadAll(fh)
	if err != nil {
		return cliProfile{}, err
	}
	var cfg cliConfig
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return cliProfile{}, fmt.Errorf("profile config %s: %v", p, err)
	}
	if name == "" {
		name = cfg.DefaultProfile
	}
	prof, ok := cfg.Profiles[name]
	if !ok {
		return cliProfile{}, fmt.Errorf("profile %q not found in %s", name, p)
	}
	if prof.Token != "" {
		if err := secrets.CheckAccess(fh, fi); err != nil {
			return cliProfile{}, err
		}
	}
	return prof, nil
}

// remoteClient returns a configured remote API client when --url, ONQ_URL, or
// --profile is set. Otherwise it returns (nil, false, exit.OK) for local mode.
func (c *Context) remoteClient() (*remoteClient, bool, int) {
	baseURL := strings.TrimSpace(c.URLFlag)
	tokenEnv := strings.TrimSpace(c.TokenEnvFlag)
	var inlineToken string

	if c.ProfileFlag != "" {
		prof, err := c.loadProfile(c.ProfileFlag)
		if err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return nil, true, exit.Error
		}
		if baseURL == "" {
			baseURL = strings.TrimSpace(prof.URL)
		}
		if tokenEnv == "" {
			tokenEnv = strings.TrimSpace(prof.TokenEnv)
		}
		inlineToken = strings.TrimSpace(prof.Token)
	}
	if baseURL == "" {
		baseURL = strings.TrimSpace(c.Env.Getenv("ONQ_URL"))
	}
	if baseURL == "" {
		return nil, false, exit.OK
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		fmt.Fprintf(c.Env.Stderr, "onq: invalid remote URL %q\n", baseURL)
		return nil, true, exit.Usage
	}
	if tokenEnv == "" {
		tokenEnv = "ONQ_TOKEN"
	}
	tok := strings.TrimSpace(c.Env.Getenv(tokenEnv))
	if tok == "" {
		tok = inlineToken
	}
	return &remoteClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   tok,
		http:    &http.Client{Timeout: 60 * time.Second},
	}, true, exit.OK
}

type apiProblem struct {
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
	Code   string `json:"code"`
}

func (rc *remoteClient) do(ctx context.Context, method, path string, body any, headers map[string]string) (*http.Response, []byte, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rc.baseURL+path, r)
	if err != nil {
		return nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if rc.token != "" {
		req.Header.Set("Authorization", "Bearer "+rc.token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := rc.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return resp, nil, err
	}
	return resp, data, nil
}

func (c *Context) remoteErr(resp *http.Response, data []byte, err error) int {
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: remote: %v\n", err)
		return exit.Error
	}
	var prob apiProblem
	if json.Unmarshal(data, &prob) == nil && (prob.Detail != "" || prob.Title != "") {
		msg := prob.Detail
		if msg == "" {
			msg = prob.Title
		}
		fmt.Fprintf(c.Env.Stderr, "onq: %s\n", msg)
	} else {
		fmt.Fprintf(c.Env.Stderr, "onq: remote returned %s: %s\n", resp.Status, strings.TrimSpace(string(data)))
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		return exit.NotFound
	case http.StatusUnprocessableEntity:
		return exit.Invalid
	default:
		return exit.Error
	}
}

func (c *Context) remoteList(rc *remoteClient) int {
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/workflows", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		var parsed struct {
			Workflows []json.RawMessage `json:"workflows"`
		}
		if json.Unmarshal(data, &parsed) == nil {
			c.writeJSON(parsed.Workflows)
			return exit.OK
		}
		fmt.Fprintln(c.Env.Stdout, string(data))
		return exit.OK
	}
	var parsed struct {
		Workflows []listEntry `json:"workflows"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if len(parsed.Workflows) == 0 {
		fmt.Fprintln(c.Env.Stdout, "No workflows.")
		return exit.OK
	}
	tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKFLOW\tTRIGGER\tSTEPS\tSTATUS")
	for _, w := range parsed.Workflows {
		st := "valid"
		if !w.Valid {
			st = "invalid"
		} else if !w.Enabled {
			st = "paused"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", w.Slug, w.Trigger, w.Steps, st)
	}
	tw.Flush()
	return exit.OK
}

func (c *Context) remoteValidate(rc *remoteClient, target string, online bool) int {
	reqBody := map[string]any{"online": online}
	endpoint := "/api/v1/workflows/validate"
	if target != "" {
		if b, err := os.ReadFile(target); err == nil {
			reqBody["slug"] = strings.TrimSuffix(filepath.Base(target), ".yaml")
			reqBody["text"] = string(b)
		} else {
			endpoint = "/api/v1/workflows/" + url.PathEscape(target) + "/validate"
		}
	} else {
		// Validate all remote workflows
		resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/workflows", nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			return c.remoteErr(resp, data, err)
		}
		var list struct {
			Workflows []struct {
				Slug string `json:"slug"`
			} `json:"workflows"`
		}
		if err := json.Unmarshal(data, &list); err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return exit.Error
		}
		allOK := true
		for _, w := range list.Workflows {
			code := c.remoteValidate(rc, w.Slug, online)
			if code != exit.OK {
				allOK = false
			}
		}
		if !allOK {
			return exit.Invalid
		}
		return exit.OK
	}
	resp, data, err := rc.do(context.Background(), http.MethodPost, endpoint, reqBody, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
	}
	var v struct {
		OK       bool     `json:"ok"`
		File     string   `json:"file"`
		Messages []string `json:"messages"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if !c.JSON {
		if v.OK {
			fmt.Fprintf(c.Env.Stdout, "%s: valid\n", v.File)
		} else {
			for _, m := range v.Messages {
				fmt.Fprintln(c.Env.Stdout, m)
			}
		}
	}
	if !v.OK {
		return exit.Invalid
	}
	return exit.OK
}

func (c *Context) remoteRun(rc *remoteClient, slug string, payload any, wait bool) int {
	reqBody := map[string]any{
		"payload":         payload,
		"wait":            wait,
		"wait_timeout_ms": 300000,
	}
	resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/workflows/"+url.PathEscape(slug)+"/run", reqBody, nil)
	if err != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted) {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
	}
	var outRes struct {
		RunID  int64  `json:"run_id"`
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	_ = json.Unmarshal(data, &outRes)
	if !c.JSON {
		if outRes.Error != "" {
			fmt.Fprintf(c.Env.Stdout, "run %s #%d: %s (%s)\n", slug, outRes.RunID, outRes.Status, outRes.Error)
		} else {
			fmt.Fprintf(c.Env.Stdout, "run %s #%d: %s\n", slug, outRes.RunID, outRes.Status)
		}
	}
	if outRes.Status == "failed" || outRes.Status == "cancelled" {
		return exit.RunFailed
	}
	return exit.OK
}

func (c *Context) remoteDryRun(rc *remoteClient, slug string, payload any) int {
	reqBody := map[string]any{"payload": payload}
	resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/workflows/"+url.PathEscape(slug)+"/dry-run", reqBody, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	var res engine.DryRunResult
	if err := json.Unmarshal(data, &res); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	printDryRun(c, &res)
	if len(res.Errors) > 0 {
		return exit.RunFailed
	}
	return exit.OK
}

func (c *Context) remoteRuns(rc *remoteClient, wf string, limit int, query, from, to, status string, before int64) int {
	q := url.Values{}
	if wf != "" {
		q.Set("workflow", wf)
	}
	if limit > 0 {
		q.Set("limit", fmt.Sprint(limit))
	}
	if query != "" {
		q.Set("q", query)
	}
	if from != "" {
		q.Set("from", from)
	}
	if to != "" {
		q.Set("to", to)
	}
	if status != "" {
		q.Set("status", status)
	}
	if before > 0 {
		q.Set("before", fmt.Sprint(before))
	}
	path := "/api/v1/runs"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	resp, data, err := rc.do(context.Background(), http.MethodGet, path, nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		var parsed struct {
			Runs []json.RawMessage `json:"runs"`
		}
		if json.Unmarshal(data, &parsed) == nil {
			c.writeJSON(parsed.Runs)
			return exit.OK
		}
		fmt.Fprintln(c.Env.Stdout, string(data))
		return exit.OK
	}
	var parsed struct {
		Runs []runSummary `json:"runs"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if len(parsed.Runs) == 0 {
		fmt.Fprintln(c.Env.Stdout, "No runs.")
		return exit.OK
	}
	tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tWORKFLOW\tSTATUS\tSTARTED\tTRIGGER")
	for _, r := range parsed.Runs {
		trig := r.Trigger
		if r.FiredBy != "" {
			trig += ", by " + r.FiredBy
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", r.ID, r.Workflow, r.Status, r.Started, trig)
	}
	tw.Flush()
	return exit.OK
}

func (c *Context) remoteShow(rc *remoteClient, id string) int {
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/runs/"+url.PathEscape(id), nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
		return exit.OK
	}
	var d struct {
		ID       int64  `json:"id"`
		Workflow string `json:"workflow"`
		Status   string `json:"status"`
		Trigger  string `json:"trigger"`
		FiredBy  string `json:"fired_by"`
		Started  string `json:"started"`
		Error    string `json:"error"`
		Steps    []struct {
			Name       string `json:"name"`
			Kind       string `json:"kind"`
			Status     string `json:"status"`
			DurationMS int64  `json:"duration_ms"`
			Error      string `json:"error"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	fmt.Fprintf(c.Env.Stdout, "run #%d  %s  %s  started %s\n", d.ID, d.Workflow, d.Status, d.Started)
	if d.Error != "" {
		fmt.Fprintf(c.Env.Stdout, "error: %s\n", d.Error)
	}
	for _, s := range d.Steps {
		line := fmt.Sprintf("  %s (%s): %s (%dms)", s.Name, s.Kind, s.Status, s.DurationMS)
		if s.Error != "" {
			line += " — " + s.Error
		}
		fmt.Fprintln(c.Env.Stdout, line)
	}
	return exit.OK
}

func (c *Context) remoteRerun(rc *remoteClient, id string, body map[string]any) int {
	body["wait"], body["wait_timeout_ms"] = true, 300000
	resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/runs/"+url.PathEscape(id)+"/rerun", body, nil)
	if err != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted) {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
	}
	var outRes struct {
		RunID    int64  `json:"run_id"`
		Workflow string `json:"workflow"`
		Status   string `json:"status"`
	}
	_ = json.Unmarshal(data, &outRes)
	if !c.JSON {
		fmt.Fprintf(c.Env.Stdout, "rerun %s #%d: %s\n", outRes.Workflow, outRes.RunID, outRes.Status)
	}
	if outRes.Status == "failed" || outRes.Status == "cancelled" {
		return exit.RunFailed
	}
	return exit.OK
}

func (c *Context) remoteSecretsList(rc *remoteClient) int {
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/secrets", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
		return exit.OK
	}
	var parsed struct {
		Secrets []string `json:"secrets"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	for _, n := range parsed.Secrets {
		fmt.Fprintln(c.Env.Stdout, n)
	}
	return exit.OK
}

func (c *Context) remoteMCPList(rc *remoteClient, server string) int {
	path := "/api/v1/mcp-servers"
	if server != "" {
		path = "/api/v1/mcp-servers/" + url.PathEscape(server) + "/tools"
	}
	resp, data, err := rc.do(context.Background(), http.MethodGet, path, nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
		return exit.OK
	}
	if server == "" {
		var parsed struct {
			Servers []mcpServerJSON `json:"servers"`
		}
		_ = json.Unmarshal(data, &parsed)
		tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVER\tTRANSPORT\tSTARTS")
		for _, s := range parsed.Servers {
			target := s.URL
			if s.Transport == "stdio" {
				target = strings.Join(s.Command, " ")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Name, s.Transport, target)
		}
		tw.Flush()
		return exit.OK
	}
	var parsed struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(data, &parsed)
	for _, t := range parsed.Tools {
		fmt.Fprintf(c.Env.Stdout, "%s  %s\n", t.Name, oneLine(t.Description))
	}
	return exit.OK
}

func (c *Context) remoteAgentsList(rc *remoteClient) int {
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/agents", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
		return exit.OK
	}
	var parsed struct {
		Agents []agentJSON `json:"agents"`
	}
	_ = json.Unmarshal(data, &parsed)
	tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tKIND\tTARGET")
	for _, a := range parsed.Agents {
		target := a.URL
		if a.Kind == "command" {
			target = strings.Join(a.Command, " ")
		} else if a.Model != "" {
			target += " (" + a.Model + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", a.Name, a.Kind, target)
	}
	tw.Flush()
	return exit.OK
}

func (rc *remoteClient) streamSSE(ctx context.Context, path string, onData func(eventType, data string)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rc.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if rc.token != "" {
		req.Header.Set("Authorization", "Bearer "+rc.token)
	}
	client := &http.Client{} // no timeout for SSE stream
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("remote returned %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 2<<20)
	var evType string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event:") {
			evType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			onData(evType, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return sc.Err()
}
