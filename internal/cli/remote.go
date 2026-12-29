package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	yaml "go.yaml.in/yaml/v4"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/workflow"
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

// checkTargetConflict refuses --data combined with --url or --profile.
func (c *Context) checkTargetConflict(args []string) (int, bool) {
	hasData := strings.TrimSpace(c.DataFlag) != "" || argsHaveFlag(args, "data")
	hasRemoteFlag := strings.TrimSpace(c.URLFlag) != "" || argsHaveFlag(args, "url") ||
		strings.TrimSpace(c.ProfileFlag) != "" || argsHaveFlag(args, "profile")
	if hasData && hasRemoteFlag {
		c.writeCLIError(0, "USAGE", "cannot use --data together with --url or --profile; pick local (--data) or remote (--url/--profile)")
		return exit.Usage, true
	}
	return exit.OK, false
}

// refuseRemote refuses a local-only command when a remote target (--url,
// --profile, or ONQ_URL without --data) is in effect. default_profile never
// blocks local-only commands.
func (c *Context) refuseRemote(cmd string) (int, bool) {
	return c.refuseRemoteForArgs(cmd, nil)
}

func (c *Context) refuseRemoteForArgs(cmd string, args []string) (int, bool) {
	if code, bad := c.checkTargetConflict(args); bad {
		return code, true
	}
	hasData := strings.TrimSpace(c.DataFlag) != "" || argsHaveFlag(args, "data")
	var msg string
	switch {
	case strings.TrimSpace(c.URLFlag) != "" || argsHaveFlag(args, "url"):
		msg = fmt.Sprintf("`onq %s` works only on the machine OnQ runs on; omit --url or run it there", cmd)
	case strings.TrimSpace(c.ProfileFlag) != "" || argsHaveFlag(args, "profile"):
		msg = fmt.Sprintf("`onq %s` works only on the machine OnQ runs on; omit --profile or run it there", cmd)
	case !hasData && strings.TrimSpace(c.Env.Getenv("ONQ_URL")) != "":
		msg = fmt.Sprintf("`onq %s` works only on the machine OnQ runs on; pass `--data <dir>` to work on this machine, or unset ONQ_URL", cmd)
	default:
		return exit.OK, false
	}
	c.writeCLIError(0, "LOCAL_ONLY", msg)
	return exit.Usage, true
}

func argsHaveFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-"+name || a == "--"+name ||
			strings.HasPrefix(a, "-"+name+"=") || strings.HasPrefix(a, "--"+name+"=") {
			return true
		}
	}
	return false
}

type cliErrorJSON struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Status int    `json:"status,omitempty"`
}

// errorText is an error's detail for the terminal: it may run over several
// lines, as validation errors do, and may hold what a server sent. The lines
// after the first are indented, so none can pass for a message of its own.
func errorText(s string) string {
	return strings.NewReplacer("\r", `\u000d`, "\n", "\n  ").Replace(out.Text(s))
}

func (c *Context) writeCLIError(httpStatus int, code, detail string) {
	if c.JSON {
		obj := cliErrorJSON{
			Code:   code,
			Detail: detail,
		}
		if httpStatus >= 100 {
			obj.Status = httpStatus
		}
		b, err := json.Marshal(obj)
		if err == nil {
			fmt.Fprintln(c.Env.Stderr, string(b))
			return
		}
	}
	fmt.Fprintf(c.Env.Stderr, "onq: %s\n", errorText(detail))
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid URL>"
	}
	return u.Redacted()
}

func redactErrURL(err error, rawURL string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	u, parseErr := url.Parse(rawURL)
	if parseErr == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			msg = strings.ReplaceAll(msg, pw, "xxxxx")
		}
	}
	return msg
}

func (c *Context) loadDefaultProfile() (cliProfile, bool, error) {
	p := c.profileConfigPath()
	if p == "" {
		return cliProfile{}, false, nil
	}
	fh, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cliProfile{}, false, nil
		}
		return cliProfile{}, false, fmt.Errorf("profile config %s: %v", p, err)
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return cliProfile{}, false, err
	}
	b, err := io.ReadAll(fh)
	if err != nil {
		return cliProfile{}, false, err
	}
	var cfg cliConfig
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return cliProfile{}, false, fmt.Errorf("profile config %s: %v", p, err)
	}
	name := strings.TrimSpace(cfg.DefaultProfile)
	if name == "" {
		return cliProfile{}, false, nil
	}
	prof, ok := cfg.Profiles[name]
	if !ok {
		return cliProfile{}, false, fmt.Errorf("default_profile %q not found in %s", name, p)
	}
	if prof.Token != "" {
		if err := secrets.CheckAccess(fh, fi); err != nil {
			return cliProfile{}, false, err
		}
	}
	return prof, true, nil
}

// remoteClient returns a configured remote API client according to target
// precedence: flags beat environment, environment beats default_profile.
// An explicit --data flag means local (and conflicts with --url/--profile).
// default_profile applies only when no --url, --profile, --data, ONQ_URL, or
// ONQ_DATA is given.
func (c *Context) remoteClient() (*remoteClient, bool, int) {
	if code, bad := c.checkTargetConflict(nil); bad {
		return nil, true, code
	}
	if strings.TrimSpace(c.DataFlag) != "" {
		return nil, false, exit.OK
	}
	baseURL := strings.TrimSpace(c.URLFlag)
	tokenEnv := strings.TrimSpace(c.TokenEnvFlag)
	var inlineToken string

	if c.ProfileFlag != "" {
		prof, err := c.loadProfile(c.ProfileFlag)
		if err != nil {
			c.writeCLIError(0, "PROFILE_ERROR", err.Error())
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
	if baseURL == "" && c.ProfileFlag == "" && strings.TrimSpace(c.Env.Getenv("ONQ_DATA")) == "" {
		prof, ok, err := c.loadDefaultProfile()
		if err != nil {
			c.writeCLIError(0, "PROFILE_ERROR", err.Error())
			return nil, true, exit.Error
		}
		if ok {
			baseURL = strings.TrimSpace(prof.URL)
			if tokenEnv == "" {
				tokenEnv = strings.TrimSpace(prof.TokenEnv)
			}
			inlineToken = strings.TrimSpace(prof.Token)
		}
	}
	if baseURL == "" {
		return nil, false, exit.OK
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		c.writeCLIError(0, "INVALID_URL", fmt.Sprintf("invalid remote URL %q", redactURL(baseURL)))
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
		http:    noRedirectClient(60 * time.Second),
	}, true, exit.OK
}

func noRedirectClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type nonAPIError struct {
	url         string
	contentType string
	status      int
}

func (e *nonAPIError) Error() string {
	return fmt.Sprintf("%s did not answer as an OnQ 0.3 or later API (got %s, status %d)", e.url, e.contentType, e.status)
}

type apiProblem struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title,omitempty"`
	Status int    `json:"status,omitempty"`
	Detail string `json:"detail,omitempty"`
	Code   string `json:"code,omitempty"`
	Errors any    `json:"errors,omitempty"`
}

func (rc *remoteClient) do(ctx context.Context, method, path string, body any, headers map[string]string) (*http.Response, []byte, error) {
	return rc.doWithClient(ctx, rc.http, method, path, body, headers)
}

func (rc *remoteClient) doWithClient(ctx context.Context, client *http.Client, method, path string, body any, headers map[string]string) (*http.Response, []byte, error) {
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
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, errors.New(redactErrURL(err, rc.baseURL))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return resp, nil, err
	}
	ct := parseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if ct == "" {
			ct = "redirect"
		}
		return resp, nil, &nonAPIError{url: redactURL(rc.baseURL), contentType: ct, status: resp.StatusCode}
	}
	if ct != "application/json" && ct != "application/problem+json" {
		if ct == "" {
			ct = "no Content-Type"
		}
		return resp, nil, &nonAPIError{url: redactURL(rc.baseURL), contentType: ct, status: resp.StatusCode}
	}
	if !json.Valid(data) {
		return resp, nil, &nonAPIError{url: redactURL(rc.baseURL), contentType: ct + " (invalid JSON)", status: resp.StatusCode}
	}
	return resp, data, nil
}

// decodeRemote reads a JSON answer into v. Numbers in fields of any type,
// such as a payload or a step's output, stay as the server wrote them: a
// float64 would round a whole number past 2^53.
func decodeRemote(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("more follows the JSON value")
	}
	return nil
}

func parseMediaType(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	mt, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return raw
	}
	return strings.ToLower(mt)
}

func (c *Context) remoteErr(resp *http.Response, data []byte, err error) int {
	if err != nil {
		var na *nonAPIError
		if errors.As(err, &na) {
			c.writeCLIError(na.status, "NOT_ONQ_API", na.Error())
			return exit.Error
		}
		c.writeCLIError(0, "REMOTE_ERROR", fmt.Sprintf("remote: %v", err))
		return exit.Error
	}
	var prob apiProblem
	hasProb := json.Unmarshal(data, &prob) == nil && (prob.Detail != "" || prob.Title != "")
	msg := prob.Detail
	if msg == "" {
		msg = prob.Title
	}
	if msg == "" {
		msg = fmt.Sprintf("remote returned %s", resp.Status)
	}
	code := "REMOTE_ERROR"
	if hasProb && prob.Code != "" {
		code = prob.Code
	}
	c.writeCLIError(resp.StatusCode, code, msg)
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
	var parsed struct {
		Workflows []struct {
			Slug    string `json:"slug"`
			File    string `json:"file"`
			Name    string `json:"name"`
			Enabled bool   `json:"enabled"`
			Trigger string `json:"trigger"`
			Detail  string `json:"detail"`
			Steps   int    `json:"steps"`
			Valid   bool   `json:"valid"`
			Health  *struct {
				LastPoll    time.Time `json:"last_poll"`
				LastPollErr string    `json:"last_poll_error"`
				NextFire    time.Time `json:"next_fire"`
			} `json:"health"`
		} `json:"workflows"`
	}
	if err := decodeRemote(data, &parsed); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	entries := make([]listEntry, 0, len(parsed.Workflows))
	for _, w := range parsed.Workflows {
		e := listEntry{
			Slug:    w.Slug,
			File:    w.File,
			Name:    w.Name,
			Enabled: w.Enabled,
			Trigger: w.Trigger,
			Detail:  w.Detail,
			Steps:   w.Steps,
			Valid:   w.Valid,
		}
		if w.Health != nil {
			if !w.Health.LastPoll.IsZero() {
				e.LastPoll = w.Health.LastPoll.UTC().Format(time.RFC3339)
			}
			e.LastPollErr = w.Health.LastPollErr
			if !w.Health.NextFire.IsZero() {
				e.NextFire = w.Health.NextFire.UTC().Format(time.RFC3339)
			}
		}
		entries = append(entries, e)
	}
	if c.JSON {
		c.writeJSON(map[string]any{"workflows": entries})
		return exit.OK
	}
	if len(entries) == 0 {
		fmt.Fprintln(c.Env.Stdout, "No workflows yet. Add a .yaml file to the workflows folder.")
		return exit.OK
	}
	tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKFLOW\tTRIGGER\tSTEPS\tNAME")
	for _, e := range entries {
		trigger := e.Trigger + " " + e.Detail
		if !e.Valid {
			trigger = "invalid: onq validate " + e.Slug
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", column(e.Slug), column(trigger), e.Steps, out.Line(e.Name))
	}
	tw.Flush()
	return exit.OK
}

func (c *Context) remoteValidate(rc *remoteClient, target string, online bool) int {
	var targets []string
	if target != "" {
		targets = []string{target}
	} else {
		resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/workflows", nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			return c.remoteErr(resp, data, err)
		}
		var list struct {
			Workflows []struct {
				Slug string `json:"slug"`
			} `json:"workflows"`
		}
		if err := decodeRemote(data, &list); err != nil {
			c.writeCLIError(0, "DECODE_ERROR", err.Error())
			return exit.Error
		}
		for _, w := range list.Workflows {
			targets = append(targets, w.Slug)
		}
	}

	report := validateReport{OK: true, Workflows: []string{}, Errors: []workflow.Error{}}
	p := c.Out()
	for _, tgt := range targets {
		reqBody := map[string]any{"online": online}
		endpoint := "/api/v1/workflows/validate"
		if b, err := os.ReadFile(tgt); err == nil {
			reqBody["slug"] = strings.TrimSuffix(filepath.Base(tgt), ".yaml")
			reqBody["text"] = string(b)
		} else {
			endpoint = "/api/v1/workflows/" + url.PathEscape(tgt) + "/validate"
		}
		resp, data, err := rc.do(context.Background(), http.MethodPost, endpoint, reqBody, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			return c.remoteErr(resp, data, err)
		}
		var v struct {
			OK       bool             `json:"ok"`
			File     string           `json:"file"`
			Errors   []workflow.Error `json:"errors"`
			Messages []string         `json:"messages"`
		}
		if err := decodeRemote(data, &v); err != nil {
			c.writeCLIError(0, "DECODE_ERROR", err.Error())
			return exit.Error
		}
		report.Workflows = append(report.Workflows, v.File)
		report.Errors = append(report.Errors, v.Errors...)
		if !c.JSON {
			if len(v.Errors) > 0 {
				for _, e := range v.Errors {
					fmt.Fprintln(p.Writer(), out.Line(e.String()))
				}
			} else if !v.OK {
				for _, m := range v.Messages {
					fmt.Fprintln(p.Writer(), out.Line(m))
				}
			} else {
				fmt.Fprintf(p.Writer(), "%s: %s\n", out.Line(v.File), p.Status(out.OK))
			}
		}
	}
	report.OK = len(report.Errors) == 0
	if c.JSON {
		c.writeJSON(report)
	} else if !report.OK {
		fmt.Fprintf(p.Writer(), "%s: %d %s\n", p.Status(out.Failed), len(report.Errors), plural(len(report.Errors), "error", "errors"))
	}
	if !report.OK {
		return exit.Invalid
	}
	return exit.OK
}

type apiRunResponse struct {
	RunID     int64     `json:"run_id"`
	Workflow  string    `json:"workflow"`
	Status    string    `json:"status"`
	Error     string    `json:"error"`
	RerunOf   *int64    `json:"rerun_of"`
	Completed bool      `json:"completed"`
	Run       *showJSON `json:"run"`
}

func (c *Context) formatRemoteRunResult(slug string, res apiRunResponse) int {
	j := runJSON{
		ID:       res.RunID,
		RerunOf:  res.RerunOf,
		Workflow: res.Workflow,
		Status:   res.Status,
		Error:    res.Error,
		Payload:  map[string]any{},
		Steps:    []stepJSON{},
	}
	if j.Workflow == "" {
		j.Workflow = slug
	}
	if res.Run != nil {
		j.ID = res.Run.ID
		j.RerunOf = res.Run.RerunOf
		j.Workflow = res.Run.Workflow
		j.Status = res.Run.Status
		j.Error = res.Run.Error
		j.Started = res.Run.Started
		if res.Run.DurationMS != nil {
			j.DurationMS = *res.Run.DurationMS
		}
		j.Payload = res.Run.Payload
		for _, s := range res.Run.Steps {
			j.Steps = append(j.Steps, stepJSON{
				Name:       s.Name,
				Kind:       s.Kind,
				Status:     s.Status,
				Attempt:    s.Attempt,
				Attempts:   s.Attempts,
				Stopped:    s.Stopped,
				DurationMS: s.DurationMS,
				Input:      s.Input,
				Output:     s.Output,
				Error:      s.Error,
			})
		}
	}
	if c.JSON {
		c.writeJSON(j)
	} else if res.Completed && res.Run != nil {
		p := c.Out()
		lines := make([]stepLine, len(res.Run.Steps))
		width := 0
		for i, s := range res.Run.Steps {
			lines[i] = stepLine{
				name:     s.Name,
				status:   s.Status,
				attempt:  s.Attempt,
				attempts: s.Attempts,
				duration: time.Duration(s.DurationMS) * time.Millisecond,
				err:      s.Error,
			}
			if m, ok := s.Output.(map[string]any); ok && s.Stopped {
				lines[i].stopped = fmt.Sprint(m["reason"])
			}
			width = max(width, len(s.Name))
		}
		printSteps(p, lines, nil, width, statusWidth(lines))
		dur := time.Duration(j.DurationMS) * time.Millisecond
		fmt.Fprintf(p.Writer(), "run %s: %s in %s (onq show %d)\n", out.Line(j.Workflow), p.Status(j.Status), out.Duration(dur), j.ID)
	} else {
		fmt.Fprintf(c.Env.Stdout, "run %d is still running: onq show %d\n", j.ID, j.ID)
	}
	if j.Status == out.Failed || j.Status == out.Cancelled {
		return exit.RunFailed
	}
	return exit.OK
}

func (c *Context) remoteRun(rc *remoteClient, slug string, payload any, wait bool, timeout time.Duration) int {
	reqBody := map[string]any{
		"payload": payload,
		"wait":    false,
	}
	resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/workflows/"+url.PathEscape(slug)+"/run", reqBody, nil)
	if err != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted) {
		return c.remoteErr(resp, data, err)
	}
	var outRes apiRunResponse
	if err := decodeRemote(data, &outRes); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	return c.finishRemoteRun(rc, slug, outRes, wait, timeout)
}

var notifySignalContext = signal.NotifyContext

func (c *Context) finishRemoteRun(rc *remoteClient, slug string, startRes apiRunResponse, wait bool, timeout time.Duration) int {
	if !wait || (startRes.Completed && startRes.Run != nil) {
		return c.formatRemoteRunResult(slug, startRes)
	}
	if !c.JSON {
		fmt.Fprintf(c.Env.Stderr, "run %d started\n", startRes.RunID)
	}
	sigCtx, stop := notifySignalContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	waitCtx := sigCtx
	var cancel context.CancelFunc
	if timeout > 0 {
		waitCtx, cancel = context.WithTimeout(sigCtx, timeout)
		defer cancel()
	}
	var lastPolled *showJSON
	onDone := func() int {
		if lastPolled != nil {
			startRes.Status = lastPolled.Status
			startRes.Error = lastPolled.Error
			startRes.Run = lastPolled
		}
		if sigCtx.Err() != nil {
			if c.JSON {
				c.writeCLIError(0, "INTERRUPTED", fmt.Sprintf("stopped waiting; run %d continues on the server: onq show %d", startRes.RunID, startRes.RunID))
			} else {
				fmt.Fprintf(c.Env.Stdout, "stopped waiting; run %d continues on the server: onq show %d\n", startRes.RunID, startRes.RunID)
			}
			return exit.Interrupted
		}
		_ = c.formatRemoteRunResult(slug, startRes)
		return exit.TimedOut
	}
	pollClient := noRedirectClient(0)
	pollPath := "/api/v1/runs/" + strconv.FormatInt(startRes.RunID, 10)
	delay := 100 * time.Millisecond
	pollFailures := 0
	errDelay := sseReconnectInitial
	for {
		resp, data, err := rc.doWithClient(waitCtx, pollClient, http.MethodGet, pollPath, nil, nil)
		if waitCtx.Err() != nil {
			return onDone()
		}
		if err != nil {
			var na *nonAPIError
			if !errors.As(err, &na) && pollFailures < sseReconnectMaxAttempts {
				pollFailures++
				t := time.NewTimer(errDelay)
				select {
				case <-waitCtx.Done():
					t.Stop()
					return onDone()
				case <-t.C:
				}
				errDelay *= 2
				if errDelay > sseReconnectMaxDelay {
					errDelay = sseReconnectMaxDelay
				}
				continue
			}
			msg := fmt.Sprintf("run %d was started, but checking its status failed: %v; check it with: onq show %d", startRes.RunID, err, startRes.RunID)
			c.writeCLIError(0, "REMOTE_ERROR", msg)
			return exit.Error
		}
		if resp.StatusCode != http.StatusOK {
			if resp.StatusCode >= 500 && pollFailures < sseReconnectMaxAttempts {
				pollFailures++
				t := time.NewTimer(errDelay)
				select {
				case <-waitCtx.Done():
					t.Stop()
					return onDone()
				case <-t.C:
				}
				errDelay *= 2
				if errDelay > sseReconnectMaxDelay {
					errDelay = sseReconnectMaxDelay
				}
				continue
			}
			msg := fmt.Sprintf("run %d was started, but checking its status returned %s; check it with: onq show %d", startRes.RunID, resp.Status, startRes.RunID)
			c.writeCLIError(resp.StatusCode, "REMOTE_ERROR", msg)
			return exit.Error
		}
		pollFailures = 0
		errDelay = sseReconnectInitial
		var d showJSON
		if err := decodeRemote(data, &d); err != nil {
			msg := fmt.Sprintf("run %d was started, but decoding its status failed: %v; check it with: onq show %d", startRes.RunID, err, startRes.RunID)
			c.writeCLIError(0, "DECODE_ERROR", msg)
			return exit.Error
		}
		if d.Steps == nil {
			d.Steps = []attemptJSON{}
		}
		cp := d
		lastPolled = &cp
		startRes.Status = d.Status
		startRes.Error = d.Error
		if d.Workflow != "" {
			startRes.Workflow = d.Workflow
		}
		if d.Status != out.Running && d.Status != out.Queued {
			startRes.Completed = true
			startRes.Run = &d
			return c.formatRemoteRunResult(slug, startRes)
		}
		timer := time.NewTimer(delay)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return onDone()
		case <-timer.C:
		}
		if delay < time.Second {
			delay *= 2
			if delay > time.Second {
				delay = time.Second
			}
		}
	}
}

func (c *Context) remoteDryRun(rc *remoteClient, slug string, payload any) int {
	reqBody := map[string]any{"payload": payload}
	resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/workflows/"+url.PathEscape(slug)+"/dry-run", reqBody, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	var res engine.DryRunResult
	if err := decodeRemote(data, &res); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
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
	var parsed struct {
		Runs []runSummary `json:"runs"`
	}
	if err := decodeRemote(data, &parsed); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	if parsed.Runs == nil {
		parsed.Runs = []runSummary{}
	}
	for i := range parsed.Runs {
		parsed.Runs[i].CancelledBy = nil
	}
	if c.JSON {
		c.writeJSON(map[string]any{"runs": parsed.Runs})
		return exit.OK
	}
	if len(parsed.Runs) == 0 {
		if query != "" || from != "" || to != "" || status != "" || before > 0 {
			fmt.Fprintln(c.Env.Stdout, "No matching runs.")
		} else if wf != "" {
			fmt.Fprintf(c.Env.Stdout, "No runs of %s yet. Start one with: onq run %s\n", wf, wf)
		} else {
			fmt.Fprintln(c.Env.Stdout, "No runs yet. Start one with: onq run <workflow>")
		}
		return exit.OK
	}
	p := c.Out()
	idw, wfw, sw := len("RUN"), len("WORKFLOW"), len(out.Skipped)
	for _, r := range parsed.Runs {
		idw = max(idw, len(strconv.FormatInt(r.ID, 10)))
		wfw = max(wfw, len(out.Line(r.Workflow)))
		sw = max(sw, len(r.Status))
	}
	wfw, sw = min(wfw, maxColumn), min(sw, maxColumn)
	head := fmt.Sprintf("%-*s  %*s  %-*s  %-19s  %6s  %s", sw, "STATUS", idw, "RUN", wfw, "WORKFLOW", "STARTED", "TOOK", "TRIGGER")
	fmt.Fprintln(p.Writer(), head)
	for _, r := range parsed.Runs {
		took := ""
		if r.DurationMS != nil {
			took = out.Duration(time.Duration(*r.DurationMS) * time.Millisecond)
		}
		started := r.Started
		if t, err := time.Parse(time.RFC3339, r.Started); err == nil {
			started = out.Time(t)
		}
		trigger := r.Trigger
		if r.FiredBy != "" {
			trigger += ", by " + r.FiredBy
		}
		if r.RerunOf != nil && *r.RerunOf != 0 {
			trigger += fmt.Sprintf(", rerun of %d", *r.RerunOf)
		}
		pad := strings.Repeat(" ", max(sw-len(r.Status), 0))
		fmt.Fprintf(p.Writer(), "%s%s  %*d  %-*s  %s  %6s  %s\n", p.Status(r.Status), pad, idw, r.ID, wfw, out.Line(r.Workflow), out.Line(started), took, out.Line(trigger))
	}
	return exit.OK
}

func (c *Context) remoteShow(rc *remoteClient, id string) int {
	if _, ok := runID(id); !ok {
		c.writeCLIError(0, "USAGE", fmt.Sprintf("%q is not a run id; run ids are numbers, as onq runs lists them", id))
		return exit.Usage
	}
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/runs/"+url.PathEscape(id), nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	var d showJSON
	if err := decodeRemote(data, &d); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	if d.Steps == nil {
		d.Steps = []attemptJSON{}
	}
	if d.Status == out.Cancelled && len(d.CancelledBy) == 0 {
		d.CancelledBy = json.RawMessage("null")
	}
	if c.JSON {
		c.writeJSON(d)
		return exit.OK
	}
	p := c.Out()
	w := p.Writer()
	by := ""
	if d.Status == out.Cancelled && len(d.CancelledBy) > 0 {
		var who string
		if json.Unmarshal(d.CancelledBy, &who) == nil && who != "" {
			by = " by " + who
		}
	}
	fmt.Fprintf(w, "run %d  %s  %s%s\n", d.ID, out.Line(d.Workflow), p.Status(d.Status), out.Line(by))
	trigger := d.Trigger
	if d.FiredBy != "" {
		trigger += ", by " + d.FiredBy
	}
	if d.RerunOf != nil && *d.RerunOf != 0 {
		trigger += fmt.Sprintf(", rerun of run %d", *d.RerunOf)
	}
	fmt.Fprintf(w, "trigger  %s\n", out.Line(trigger))
	if d.WorkflowHash != "" {
		short := d.WorkflowHash
		if len(short) > 12 {
			short = short[:12]
		}
		fmt.Fprintf(w, "hash     %s\n", out.Line(short))
	}
	started := d.Started
	if t, err := time.Parse(time.RFC3339, d.Started); err == nil {
		started = out.Time(t)
	}
	fmt.Fprintf(w, "started  %s\n", out.Line(started))
	if d.DurationMS != nil {
		fmt.Fprintf(w, "took     %s\n", out.Duration(time.Duration(*d.DurationMS)*time.Millisecond))
	}
	if d.Error != "" && d.Status != out.Cancelled {
		fmt.Fprintf(w, "error    %s\n", oneLine(d.Error))
	}
	fmt.Fprintf(w, "payload  %s\n", brief(d.Payload))
	if len(d.Steps) > 0 {
		fmt.Fprintln(w)
	}
	width := 0
	lines := make([]stepLine, len(d.Steps))
	for i, a := range d.Steps {
		width = max(width, len(a.Name))
		lines[i] = stepLine{
			name:     a.Name,
			status:   a.Status,
			attempt:  a.Attempt,
			attempts: a.Attempts,
			duration: time.Duration(a.DurationMS) * time.Millisecond,
			err:      a.Error,
		}
		if m, ok := a.Output.(map[string]any); ok && a.Stopped {
			lines[i].stopped = fmt.Sprint(m["reason"])
		}
	}
	sw := statusWidth(lines)
	indent := strings.Repeat(" ", sw+2)
	for i, a := range d.Steps {
		printSteps(p, lines[i:i+1], nil, width, sw)
		if a.Input != nil {
			fmt.Fprintf(w, "%sinput   %s\n", indent, brief(a.Input))
		}
		if a.Output != nil && !a.Stopped {
			fmt.Fprintf(w, "%soutput  %s\n", indent, brief(a.Output))
		}
		printItems(p, indent, a.Status, a.Output)
	}
	return exit.OK
}

func (c *Context) remoteRerun(rc *remoteClient, id string, body map[string]any, wait bool, timeout time.Duration) int {
	if _, ok := runID(id); !ok {
		c.writeCLIError(0, "USAGE", fmt.Sprintf("%q is not a run id; run ids are numbers, as onq runs lists them", id))
		return exit.Usage
	}
	body["wait"] = false
	resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/runs/"+url.PathEscape(id)+"/rerun", body, nil)
	if err != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted) {
		return c.remoteErr(resp, data, err)
	}
	var outRes apiRunResponse
	if err := decodeRemote(data, &outRes); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	return c.finishRemoteRun(rc, outRes.Workflow, outRes, wait, timeout)
}

func (c *Context) remoteSecretsList(rc *remoteClient) int {
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/secrets", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	var parsed struct {
		Secrets []string `json:"secrets"`
	}
	if err := decodeRemote(data, &parsed); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	if parsed.Secrets == nil {
		parsed.Secrets = []string{}
	}
	if c.JSON {
		c.writeJSON(map[string]any{"secrets": parsed.Secrets})
		return exit.OK
	}
	if len(parsed.Secrets) == 0 {
		fmt.Fprintln(c.Env.Stdout, "No secrets yet. Set them on the server with: onq secrets set <name>")
		return exit.OK
	}
	for _, n := range parsed.Secrets {
		fmt.Fprintln(c.Env.Stdout, out.Line(n))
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
	if server == "" {
		var parsed struct {
			Servers []mcpServerJSON `json:"servers"`
		}
		if err := decodeRemote(data, &parsed); err != nil {
			c.writeCLIError(0, "DECODE_ERROR", err.Error())
			return exit.Error
		}
		if parsed.Servers == nil {
			parsed.Servers = []mcpServerJSON{}
		}
		for i := range parsed.Servers {
			if parsed.Servers[i].Command == nil {
				parsed.Servers[i].Command = []string{}
			}
		}
		if c.JSON {
			c.writeJSON(map[string]any{"servers": parsed.Servers})
			return exit.OK
		}
		if len(parsed.Servers) == 0 {
			fmt.Fprintf(c.Env.Stdout, "No MCP servers yet. Add them under mcp_servers in %s.\n", config.FileName)
			return exit.OK
		}
		tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVER\tTRANSPORT\tSTARTS")
		for _, s := range parsed.Servers {
			target := s.URL
			if s.Transport == "stdio" {
				target = strings.Join(s.Command, " ")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", column(s.Name), column(s.Transport), out.Line(target))
		}
		tw.Flush()
		return exit.OK
	}
	var parsed struct {
		Server string `json:"server"`
		Tools  []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"input_schema"`
		} `json:"tools"`
	}
	if err := decodeRemote(data, &parsed); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	list := make([]mcpToolJSON, 0, len(parsed.Tools))
	for _, t := range parsed.Tools {
		list = append(list, mcpToolJSON{
			Name:        t.Name,
			Description: t.Description,
			Arguments:   arguments(t.InputSchema),
		})
	}
	if c.JSON {
		c.writeJSON(map[string]any{"server": server, "tools": list})
		return exit.OK
	}
	if len(list) == 0 {
		fmt.Fprintf(c.Env.Stdout, "MCP server %q offers no tools.\n", server)
		return exit.OK
	}
	w := c.Env.Stdout
	for i, t := range list {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, out.Line(t.Name))
		if t.Description != "" {
			fmt.Fprintf(w, "  %s\n", oneLine(t.Description))
		}
		if len(t.Arguments) == 0 {
			fmt.Fprintln(w, "  no arguments")
			continue
		}
		var b strings.Builder
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, a := range t.Arguments {
			req := "optional"
			if a.Required {
				req = "required"
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", column(a.Name), column(a.Type), req, oneLine(a.Description))
		}
		tw.Flush()
		for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
			fmt.Fprintln(w, strings.TrimRight(line, " "))
		}
	}
	return exit.OK
}

func (c *Context) remoteAgentsList(rc *remoteClient) int {
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/agents", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	var parsed struct {
		Agents []agentJSON `json:"agents"`
	}
	if err := decodeRemote(data, &parsed); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	if parsed.Agents == nil {
		parsed.Agents = []agentJSON{}
	}
	for i := range parsed.Agents {
		if parsed.Agents[i].Command == nil {
			parsed.Agents[i].Command = []string{}
		}
	}
	if c.JSON {
		c.writeJSON(map[string]any{"agents": parsed.Agents})
		return exit.OK
	}
	if len(parsed.Agents) == 0 {
		fmt.Fprintf(c.Env.Stdout, "No agents yet. OnQ needs none; to use one in an agent step, add it under agents in %s.\n", config.FileName)
		return exit.OK
	}
	tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tKIND\tRUNS\tMODEL")
	for _, a := range parsed.Agents {
		target, model := a.URL, a.Model
		if a.Kind == "command" {
			target, model = strings.Join(a.Command, " "), "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", column(a.Name), column(a.Kind), column(target), out.Line(model))
	}
	tw.Flush()
	return exit.OK
}

var (
	sseReconnectInitial     = 500 * time.Millisecond
	sseReconnectMaxDelay    = 8 * time.Second
	sseReconnectMaxAttempts = 5
)

type sseFatalError struct {
	status int
	code   string
	detail string
}

func (e *sseFatalError) Error() string { return e.detail }

func (rc *remoteClient) streamSSE(ctx context.Context, path string, lastID int64, onConnect func(), onEvent func(id int64, eventType, data string)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rc.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if rc.token != "" {
		req.Header.Set("Authorization", "Bearer "+rc.token)
	}
	if lastID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(lastID, 10))
	}
	client := noRedirectClient(0) // no timeout for SSE stream, never follow redirects
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return errors.New(redactErrURL(err, rc.baseURL))
	}
	defer resp.Body.Close()
	ct := parseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if ct == "" {
			ct = "redirect"
		}
		return &nonAPIError{url: redactURL(rc.baseURL), contentType: ct, status: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		msg := fmt.Sprintf("remote returned %s", resp.Status)
		code := "REMOTE_ERROR"
		var prob apiProblem
		if (ct == "application/problem+json" || ct == "application/json") && json.Unmarshal(b, &prob) == nil {
			if prob.Detail != "" {
				msg = prob.Detail
			} else if prob.Title != "" {
				msg = prob.Title
			}
			if prob.Code != "" {
				code = prob.Code
			}
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusBadRequest, http.StatusNotFound:
			return &sseFatalError{status: resp.StatusCode, code: code, detail: msg}
		default:
			return errors.New(msg)
		}
	}
	if ct != "text/event-stream" {
		if ct == "" {
			ct = "no Content-Type"
		}
		return &nonAPIError{url: redactURL(rc.baseURL), contentType: ct, status: resp.StatusCode}
	}
	if onConnect != nil {
		onConnect()
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 2<<20)
	var evType string
	var evID int64
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "id:"):
			if n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "id:")), 10, 64); err == nil {
				evID = n
			}
		case strings.HasPrefix(line, "event:"):
			evType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			onEvent(evID, evType, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
