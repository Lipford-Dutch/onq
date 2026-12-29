package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/fsutil"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() {
	Register("push", runPush)
	Register("pull", runPull)
	Register("cancel", runCancel)
	Register("pause", runPause)
	Register("resume", runResume)
	Register("logs", runLogs)
}

type syncSidecar struct {
	Slug string `json:"slug"`
	Hash string `json:"hash"`
}

func sidecarPath(filePath string) string {
	return filepath.Join(filepath.Dir(filePath), "."+filepath.Base(filePath)+".onq-sync")
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func readSidecar(filePath string) (syncSidecar, bool) {
	b, err := os.ReadFile(sidecarPath(filePath))
	if err != nil {
		return syncSidecar{}, false
	}
	var sc syncSidecar
	if err := json.Unmarshal(b, &sc); err != nil || sc.Hash == "" {
		return syncSidecar{}, false
	}
	return sc, true
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, ".onq-tmp-*", data, nil, perm)
}

func writeSidecar(filePath, slug, hash string) error {
	b, err := json.Marshal(syncSidecar{Slug: slug, Hash: hash})
	if err != nil {
		return err
	}
	return writeFileAtomic(sidecarPath(filePath), append(b, '\n'), 0o644)
}

func runPush(c *Context) int {
	var slug string
	var force bool
	args, err := c.Parse("push", func(fs *flag.FlagSet) {
		fs.StringVar(&slug, "slug", "", "target workflow slug on remote (default: file basename without .yaml)")
		fs.BoolVar(&force, "force", false, "overwrite remote workflow even if it changed since pull or already exists without a pull record")
	})
	if err != nil || len(args) != 1 {
		return usage(c, "push <file-or-slug> [--slug <slug>] [--force]")
	}
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	if !isRemote {
		c.writeCLIError(0, "REMOTE_REQUIRED", "push requires a remote server (--url, ONQ_URL, --profile, or default_profile)")
		return exit.Usage
	}
	src := args[0]
	srcPath := src
	var data []byte
	fromFile := false
	if b, err := os.ReadFile(src); err == nil {
		data = b
		fromFile = true
	} else {
		p := filepath.Join(c.DataDir(), workflowsDir, src+".yaml")
		b, err2 := os.ReadFile(p)
		if err2 != nil {
			c.writeCLIError(0, "NOT_FOUND", err.Error())
			return exit.NotFound
		}
		srcPath = p
		data = b
	}

	sc, hasSidecar := readSidecar(srcPath)
	if slug == "" {
		if hasSidecar && sc.Slug != "" {
			slug = sc.Slug
		} else if fromFile {
			slug = strings.TrimSuffix(filepath.Base(src), ".yaml")
		} else {
			slug = src
		}
	}
	useIfMatch := !force && hasSidecar && sc.Slug == slug && sc.Hash != ""

	var resp *http.Response
	var respData []byte
	switch {
	case force:
		body := map[string]any{"text": string(data)}
		resp, respData, err = rc.do(context.Background(), http.MethodPut, "/api/v1/workflows/"+url.PathEscape(slug), body, nil)
	case useIfMatch:
		body := map[string]any{"text": string(data)}
		headers := map[string]string{"If-Match": fmt.Sprintf("%q", sc.Hash)}
		resp, respData, err = rc.do(context.Background(), http.MethodPut, "/api/v1/workflows/"+url.PathEscape(slug), body, headers)
		if err == nil && resp.StatusCode == http.StatusPreconditionFailed {
			c.writeCLIError(http.StatusPreconditionFailed, "CONFLICT",
				fmt.Sprintf("remote workflow %q changed since the last pull; pull first or pass --force to overwrite", slug))
			return exit.Error
		}
	default:
		// No sidecar for this slug: create if it does not exist, refuse without --force if it does.
		body := map[string]any{"slug": slug, "text": string(data)}
		resp, respData, err = rc.do(context.Background(), http.MethodPost, "/api/v1/workflows", body, nil)
		if err == nil && resp.StatusCode == http.StatusConflict {
			c.writeCLIError(http.StatusConflict, "ALREADY_EXISTS",
				fmt.Sprintf("remote workflow %q already exists and has no local pull record; pull first or pass --force to overwrite", slug))
			return exit.Error
		}
	}
	if err != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated) {
		return c.remoteErr(resp, respData, err)
	}
	var wf struct {
		Slug    string `json:"slug"`
		File    string `json:"file"`
		Text    string `json:"text"`
		Hash    string `json:"hash"`
		Created bool   `json:"created"`
	}
	if err := json.Unmarshal(respData, &wf); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	wf.Created = resp.StatusCode == http.StatusCreated
	newHash := wf.Hash
	if newHash == "" {
		newHash = sha256Hex(data)
	}
	// Do not move a sidecar off the slug the file was originally pulled from when
	// pushing to a different --slug.
	if !hasSidecar || sc.Slug == slug {
		_ = writeSidecar(srcPath, slug, newHash)
	}
	if c.JSON {
		c.writeJSON(wf)
		return exit.OK
	}
	if wf.Created {
		fmt.Fprintf(c.Env.Stdout, "Created workflow %s (new on the server).\n", slug)
	} else {
		fmt.Fprintf(c.Env.Stdout, "Updated workflow %s.\n", slug)
	}
	return exit.OK
}

// Windows device names also apply before an extension. Check them on every
// platform so a pulled workflow can move between machines.
var pullDeviceName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|conin\$|conout\$|(com|lpt)[1-9¹²³]) *(\.|$)`)

func safePullSlug(slug string) bool {
	return wfiles.SafeSlug(slug) == nil && out.FirstRefusedInName(slug) == "" &&
		!strings.Contains(slug, "..") && !strings.Contains(slug, ":") &&
		!strings.HasSuffix(slug, ".") && !strings.HasSuffix(slug, " ") &&
		!pullDeviceName.MatchString(slug)
}

func runPull(c *Context) int {
	var outPath string
	var force bool
	args, err := c.Parse("pull", func(fs *flag.FlagSet) {
		fs.StringVar(&outPath, "out", "", "destination file path (default: <data>/workflows/<slug>.yaml)")
		fs.BoolVar(&force, "force", false, "overwrite local file even if it has changes not pulled from the server")
	})
	if err != nil || len(args) != 1 {
		return usage(c, "pull <slug> [--out <file>] [--force]")
	}
	slug := args[0]
	if !safePullSlug(slug) {
		c.writeCLIError(0, "INVALID_SLUG", fmt.Sprintf("%q is not a safe workflow slug", slug))
		return exit.Usage
	}
	if outPath == "" && strings.ContainsAny(slug, `<>"|?*`) {
		c.writeCLIError(0, "INVALID_SLUG", fmt.Sprintf("%q is not a file name on Windows; name the file with --out", slug))
		return exit.Usage
	}
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	if !isRemote {
		c.writeCLIError(0, "REMOTE_REQUIRED", "pull requires a remote server (--url, ONQ_URL, --profile, or default_profile)")
		return exit.Usage
	}
	if outPath == "" {
		outPath = filepath.Join(c.DataDir(), workflowsDir, slug+".yaml")
		// Another workflow may own this file: a disk that ignores case or
		// Unicode form gives hello and Hello one file.
		sc, _ := readSidecar(outPath)
		if _, err := os.Stat(outPath); err == nil && !force && sc.Slug != "" && sc.Slug != slug {
			c.writeCLIError(0, "OTHER_WORKFLOW",
				fmt.Sprintf("local file %s holds the workflow %q; name another file with --out, or pass --force to replace it", outPath, sc.Slug))
			return exit.Error
		}
	}
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/workflows/"+url.PathEscape(slug), nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	var wf struct {
		Slug string `json:"slug"`
		Text string `json:"text"`
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal(data, &wf); err != nil {
		c.writeCLIError(0, "DECODE_ERROR", err.Error())
		return exit.Error
	}
	if wf.Hash == "" {
		wf.Hash = sha256Hex([]byte(wf.Text))
	}
	if !force {
		if existing, err := os.ReadFile(outPath); err == nil {
			localHash := sha256Hex(existing)
			sc, hasSidecar := readSidecar(outPath)
			if localHash != wf.Hash && (!hasSidecar || localHash != sc.Hash) {
				c.writeCLIError(0, "LOCAL_MODIFIED",
					fmt.Sprintf("local file %s differs from what was last pulled; pass --force to overwrite", outPath))
				return exit.Error
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			c.writeCLIError(0, "IO_ERROR", err.Error())
			return exit.Error
		}
	}
	src := []byte(wf.Text)
	if code := c.validatePull(outPath, src); code != exit.OK {
		return code
	}
	if err := writePull(outPath, src, slug, wf.Hash); err != nil {
		c.writeCLIError(0, "IO_ERROR", err.Error())
		return exit.Error
	}
	if c.JSON {
		c.writeJSON(map[string]any{"slug": wf.Slug, "path": outPath, "hash": wf.Hash})
		return exit.OK
	}
	fmt.Fprintf(c.Env.Stdout, "Pulled workflow %s to %s.\n", slug, outPath)
	return exit.OK
}

// Parsing a remote workflow records the secret names it references. Their
// availability on the editing machine is checked separately.
type pullSecretNames map[string]struct{}

func (names pullSecretNames) Get(name string) (string, bool) {
	names[name] = struct{}{}
	return "", true
}

func (names pullSecretNames) Names() []string { return slices.Sorted(maps.Keys(names)) }

func (c *Context) validatePull(path string, src []byte) int {
	refs := pullSecretNames{}
	wf, errs := workflow.Parse(filepath.Base(path), src, refs)
	if len(errs) > 0 {
		messages := make([]string, len(errs))
		for i, e := range errs {
			messages[i] = e.String()
		}
		c.writeCLIError(0, "VALIDATION_FAILED", strings.Join(messages, "\n"))
		return exit.Invalid
	}

	sec, err := c.loadSecrets()
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: warning: cannot check local secrets: %s\n", out.Line(err.Error()))
		sec = secrets.Map{}
	} else {
		for _, name := range refs.Names() {
			if _, ok := sec.Get(name); !ok {
				fmt.Fprintf(c.Env.Stderr, "onq: warning: secret %q is not defined locally\n", name)
			}
		}
	}
	ctx, m, err := c.loadStepContext(context.Background(), sec)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: warning: cannot check local configuration: %s\n", out.Line(err.Error()))
		return exit.OK
	}
	defer m.Close()
	for _, e := range workflow.Link(ctx, wf, false) {
		fmt.Fprintf(c.Env.Stderr, "onq: warning: %s\n", out.Line(e.String()))
	}
	return exit.OK
}

// Stage both files beside their destination. Publish the workflow last so
// serve never sees it if the sidecar cannot be installed.
func writePull(path string, src []byte, slug, hash string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".onq-pull-*")
	if err != nil {
		return err
	}
	defer os.Remove(stage)
	file := filepath.Join(stage, "workflow")
	if err := writeFileAtomic(file, src, 0o644); err != nil {
		return err
	}
	defer os.Remove(file)
	if err := writeSidecar(file, slug, hash); err != nil {
		return err
	}
	defer os.Remove(sidecarPath(file))

	sidecar := sidecarPath(path)
	backup := filepath.Join(stage, "previous")
	info, err := os.Lstat(sidecar)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil {
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("cannot replace %s: not a file", sidecar)
		}
		if err := fsutil.Rename(sidecar, backup); err != nil {
			return err
		}
	}
	err = fsutil.Rename(sidecarPath(file), sidecar)
	if err == nil {
		err = fsutil.Rename(file, path)
		if err == nil {
			if info != nil {
				os.Remove(backup)
			}
			return nil
		}
		if info == nil {
			return errors.Join(err, os.Remove(sidecar))
		}
	}
	if info != nil {
		return errors.Join(err, restorePullSidecar(backup, sidecar))
	}
	return err
}

func restorePullSidecar(backup, sidecar string) error {
	if err := fsutil.Rename(backup, sidecar); err != nil {
		return fmt.Errorf("could not restore the sync sidecar. The original is at %s: %w", backup, err)
	}
	return nil
}

func runCancel(c *Context) int {
	args, err := c.Parse("cancel", nil)
	if err != nil || len(args) != 1 {
		return usage(c, "cancel <run-id>")
	}
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	if !isRemote {
		c.writeCLIError(0, "REMOTE_REQUIRED", "cancel requires a remote server (--url, ONQ_URL, or --profile)")
		return exit.Usage
	}
	resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/runs/"+url.PathEscape(args[0])+"/cancel", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
		return exit.OK
	}
	var res struct {
		RunID     int64 `json:"run_id"`
		Cancelled bool  `json:"cancelled"`
	}
	_ = json.Unmarshal(data, &res)
	if res.Cancelled {
		fmt.Fprintf(c.Env.Stdout, "Cancelled run #%d.\n", res.RunID)
	} else {
		fmt.Fprintf(c.Env.Stdout, "Run #%d is not active.\n", res.RunID)
	}
	return exit.OK
}

func runPause(c *Context) int  { return runToggleWorkflow(c, false) }
func runResume(c *Context) int { return runToggleWorkflow(c, true) }

func runToggleWorkflow(c *Context, enable bool) int {
	verb := "pause"
	if enable {
		verb = "resume"
	}
	args, err := c.Parse(verb, nil)
	if err != nil || len(args) != 1 {
		return usage(c, verb+" <workflow>")
	}
	slug := args[0]
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	if isRemote {
		resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/workflows/"+url.PathEscape(slug)+"/"+verb, nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			return c.remoteErr(resp, data, err)
		}
		if c.JSON {
			fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
			return exit.OK
		}
		fmt.Fprintf(c.Env.Stdout, "%sd workflow %s.\n", strings.ToUpper(verb[:1])+verb[1:], slug)
		return exit.OK
	}
	sec, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	s := wfiles.New(wfiles.Options{
		Dir:     filepath.Join(c.DataDir(), workflowsDir),
		Secrets: func() (secrets.Store, error) { return sec, nil },
	})
	if cfg, err := config.Load(c.DataDir()); err == nil && cfg.GitCommitOnSave {
		s.EnableGit(c.Env.Stderr)
	}
	f, err := s.Read(slug)
	if errors.Is(err, wfiles.ErrNotFound) {
		fmt.Fprintf(c.Env.Stderr, "onq: no workflow %q\n", slug)
		return exit.NotFound
	}
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	saved, err := s.Save(context.Background(), slug, wfiles.SetEnabled(f.Text, enable), f.Hash)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Invalid
	}
	if c.JSON {
		c.writeJSON(map[string]any{"slug": saved.Slug, "enabled": enable, "hash": saved.Hash})
		return exit.OK
	}
	if enable {
		fmt.Fprintf(c.Env.Stdout, "Resumed workflow %s.\n", saved.Slug)
	} else {
		fmt.Fprintf(c.Env.Stdout, "Paused workflow %s.\n", saved.Slug)
	}
	return exit.OK
}

// localFollowMaxFailures is how many reads in a row `logs --follow` lets fail
// before it stops.
const localFollowMaxFailures = 5

func runLogs(c *Context) int {
	var wf string
	var after int64
	var limit int
	var follow bool
	args, err := c.Parse("logs", func(fs *flag.FlagSet) {
		fs.StringVar(&wf, "workflow", "", "filter by workflow slug")
		fs.Int64Var(&after, "after", 0, "only show events with seq > after (default: newest events)")
		fs.IntVar(&limit, "limit", 50, "maximum events to show")
		fs.BoolVar(&follow, "follow", false, "stream new events as they arrive")
	})
	if err != nil || len(args) > 0 || limit < 1 || after < 0 {
		return usage(c, "logs [--workflow <slug>] [--after <seq>] [--limit <n>] [--follow]")
	}
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	if isRemote {
		return c.runRemoteLogs(rc, wf, after, limit, follow)
	}

	db, code := c.openHistory()
	if code != exit.OK {
		return code
	}
	defer db.Close()

	var events []store.Event
	var hasOlder, hasMore bool
	if after == 0 {
		events, hasOlder, err = fetchNewestLocalEvents(db, wf, limit)
	} else {
		events, err = db.ListEvents(store.EventFilter{After: after, Workflow: wf, Limit: limit + 1})
		if err == nil && len(events) > limit {
			hasMore = true
			events = events[:limit]
		}
	}
	if err != nil {
		c.writeCLIError(0, "HISTORY_ERROR", fmt.Sprintf("history: %v", err))
		return exit.Error
	}
	if events == nil {
		events = []store.Event{}
	}
	if c.JSON && !follow {
		c.writeJSON(map[string]any{"events": events})
		c.printLogsHint(len(events), hasOlder, hasMore, lastEventSeq(events))
		return exit.OK
	}
	if !follow && len(events) == 0 {
		fmt.Fprintln(c.Env.Stdout, "No events yet.")
		return exit.OK
	}
	cursor := after
	for _, ev := range events {
		cursor = ev.Seq
		if c.JSON {
			c.writeJSON(ev)
		} else {
			printEventLine(c, ev)
		}
	}
	if !follow {
		c.printLogsHint(len(events), hasOlder, hasMore, cursor)
		return exit.OK
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return exit.OK
		case <-t.C:
			more, err := db.ListEvents(store.EventFilter{After: cursor, Workflow: wf, Limit: 100})
			if err != nil {
				// A busy database passes; one that stays unreadable must not
				// look like a quiet log.
				if failures++; failures > localFollowMaxFailures {
					c.writeCLIError(0, "HISTORY_ERROR", fmt.Sprintf("history: %v", err))
					return exit.Error
				}
				continue
			}
			failures = 0
			for _, ev := range more {
				cursor = ev.Seq
				if c.JSON {
					c.writeJSON(ev)
				} else {
					printEventLine(c, ev)
				}
			}
		}
	}
}

func (c *Context) runRemoteLogs(rc *remoteClient, wf string, after int64, limit int, follow bool) int {
	if !follow {
		if after == 0 {
			events, hasOlder, code := c.fetchNewestRemoteEvents(rc, wf, limit)
			if code != exit.OK {
				return code
			}
			if c.JSON {
				c.writeJSON(map[string]any{"events": events})
			} else if len(events) == 0 {
				fmt.Fprintln(c.Env.Stdout, "No events yet.")
			} else {
				for _, ev := range events {
					printEventLine(c, ev)
				}
			}
			c.printLogsHint(len(events), hasOlder, false, lastEventSeq(events))
			return exit.OK
		}
		q := url.Values{}
		q.Set("after", fmt.Sprint(after))
		q.Set("limit", fmt.Sprint(limit))
		if wf != "" {
			q.Set("workflow", wf)
		}
		resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/events?"+q.Encode(), nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			return c.remoteErr(resp, data, err)
		}
		var parsed struct {
			Events  []store.Event `json:"events"`
			HasMore bool          `json:"has_more"`
		}
		if err := decodeRemote(data, &parsed); err != nil {
			c.writeCLIError(0, "DECODE_ERROR", err.Error())
			return exit.Error
		}
		if parsed.Events == nil {
			parsed.Events = []store.Event{}
		}
		if c.JSON {
			c.writeJSON(map[string]any{"events": parsed.Events})
		} else if len(parsed.Events) == 0 {
			fmt.Fprintln(c.Env.Stdout, "No events yet.")
		} else {
			for _, ev := range parsed.Events {
				printEventLine(c, ev)
			}
		}
		c.printLogsHint(len(parsed.Events), false, parsed.HasMore, lastEventSeq(parsed.Events))
		return exit.OK
	}

	// Follow mode.
	lastSeq := after
	if after == 0 {
		events, _, code := c.fetchNewestRemoteEvents(rc, wf, limit)
		if code != exit.OK {
			return code
		}
		for _, ev := range events {
			lastSeq = ev.Seq
			if c.JSON {
				c.writeJSON(ev)
			} else {
				printEventLine(c, ev)
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	disconnected := false
	attempts := 0
	delay := sseReconnectInitial
	for {
		q := url.Values{}
		if lastSeq > 0 {
			q.Set("after", fmt.Sprint(lastSeq))
		}
		if wf != "" {
			q.Set("workflow", wf)
		}
		path := "/api/v1/events"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		gotEvent := false
		connectedAt := time.Time{}
		err := rc.streamSSE(ctx, path, lastSeq, func() {
			connectedAt = time.Now()
			if disconnected {
				fmt.Fprintln(c.Env.Stderr, "onq: event stream reconnected")
				disconnected = false
			}
		}, func(id int64, _ string, raw string) {
			gotEvent = true
			attempts = 0
			delay = sseReconnectInitial
			if id > lastSeq {
				lastSeq = id
			}
			var ev store.Event
			if decodeRemote([]byte(raw), &ev) == nil {
				if ev.Seq > lastSeq {
					lastSeq = ev.Seq
				}
				if c.JSON {
					c.writeJSON(ev)
				} else {
					printEventLine(c, ev)
				}
			}
		})
		if err == nil || ctx.Err() != nil {
			return exit.OK
		}
		if !gotEvent && !connectedAt.IsZero() && time.Since(connectedAt) >= time.Second {
			attempts = 0
			delay = sseReconnectInitial
		}
		var fatal *sseFatalError
		if errors.As(err, &fatal) {
			c.writeCLIError(fatal.status, fatal.code, fatal.detail)
			return exit.Error
		}
		var nonAPI *nonAPIError
		if errors.As(err, &nonAPI) {
			c.writeCLIError(nonAPI.status, "NOT_ONQ_API", nonAPI.Error())
			return exit.Error
		}
		if !disconnected {
			fmt.Fprintln(c.Env.Stderr, "onq: event stream disconnected; reconnecting...")
			disconnected = true
		}
		attempts++
		if attempts > sseReconnectMaxAttempts {
			c.writeCLIError(0, "STREAM_CLOSED", fmt.Sprintf("event stream closed and could not reconnect after %d attempts", sseReconnectMaxAttempts))
			return exit.Error
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return exit.OK
		case <-timer.C:
		}
		delay *= 2
		if delay > sseReconnectMaxDelay {
			delay = sseReconnectMaxDelay
		}
	}
}

func fetchNewestLocalEvents(db *store.DB, wf string, limit int) ([]store.Event, bool, error) {
	const pageSize = 500
	cursor, err := db.TailCursor(store.EventFilter{Workflow: wf}, limit)
	if err != nil {
		return nil, false, err
	}
	var tail []store.Event
	hasOlder := cursor != 0
	for {
		batch, err := db.ListEvents(store.EventFilter{After: cursor, Workflow: wf, Limit: pageSize})
		if err != nil {
			return nil, false, err
		}
		if len(batch) == 0 {
			break
		}
		cursor = batch[len(batch)-1].Seq
		tail = append(tail, batch...)
		if len(tail) > limit {
			hasOlder = true
			tail = tail[len(tail)-limit:]
		}
		if len(batch) < pageSize {
			break
		}
	}
	if tail == nil {
		tail = []store.Event{}
	}
	return tail, hasOlder, nil
}

func (c *Context) fetchNewestRemoteEvents(rc *remoteClient, wf string, limit int) ([]store.Event, bool, int) {
	// Prefer ?tail=<n> (1..500) when the server supports it (answer carries
	// "tail": true). Fall back to forward paging on older servers or limit > 500.
	if limit <= 500 {
		q := url.Values{}
		q.Set("tail", fmt.Sprint(limit))
		if wf != "" {
			q.Set("workflow", wf)
		}
		resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/events?"+q.Encode(), nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			return nil, false, c.remoteErr(resp, data, err)
		}
		var parsed struct {
			Events  []store.Event `json:"events"`
			HasMore bool          `json:"has_more"`
			Tail    bool          `json:"tail"`
		}
		if err := decodeRemote(data, &parsed); err != nil {
			c.writeCLIError(0, "DECODE_ERROR", err.Error())
			return nil, false, exit.Error
		}
		if parsed.Tail {
			if parsed.Events == nil {
				parsed.Events = []store.Event{}
			}
			return parsed.Events, parsed.HasMore, exit.OK
		}
	}

	// Fallback: ask for pages of 200 (below the server's 500 cap) and page
	// until a short or empty page arrives. Refuse if the page cap is hit so we
	// never present older events as the newest.
	const pageSize = 200
	const maxPages = 500
	var cursor int64
	var tail []store.Event
	hasOlder := false
	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		q.Set("limit", fmt.Sprint(pageSize))
		if cursor > 0 {
			q.Set("after", fmt.Sprint(cursor))
		}
		if wf != "" {
			q.Set("workflow", wf)
		}
		resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/events?"+q.Encode(), nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			return nil, false, c.remoteErr(resp, data, err)
		}
		var parsed struct {
			Events []store.Event `json:"events"`
		}
		if err := decodeRemote(data, &parsed); err != nil {
			c.writeCLIError(0, "DECODE_ERROR", err.Error())
			return nil, false, exit.Error
		}
		if len(parsed.Events) == 0 {
			break
		}
		cursor = parsed.Events[len(parsed.Events)-1].Seq
		tail = append(tail, parsed.Events...)
		if len(tail) > limit {
			hasOlder = true
			tail = tail[len(tail)-limit:]
		}
		if len(parsed.Events) < pageSize {
			break
		}
		if page == maxPages-1 {
			c.writeCLIError(0, "LOG_TOO_LONG", fmt.Sprintf("event log is too long to page past %d events; pass --after %d to continue from there", maxPages*pageSize, cursor))
			return nil, false, exit.Error
		}
	}
	if tail == nil {
		tail = []store.Event{}
	}
	return tail, hasOlder, exit.OK
}

func lastEventSeq(events []store.Event) int64 {
	if len(events) == 0 {
		return 0
	}
	return events[len(events)-1].Seq
}

func (c *Context) printLogsHint(n int, hasOlder, hasMore bool, lastSeq int64) {
	if hasOlder {
		fmt.Fprintf(c.Env.Stderr, "showing newest %d events; older events exist (pass --limit <n> for more)\n", n)
	} else if hasMore && lastSeq > 0 {
		fmt.Fprintf(c.Env.Stderr, "more events exist; pass --after %d to continue\n", lastSeq)
	}
}

func printEventLine(c *Context, ev store.Event) {
	fmt.Fprintf(c.Env.Stdout, "#%d  %s  %-14s  workflow=%s  run=%d\n",
		ev.Seq, ev.CreatedAt.UTC().Format(time.RFC3339), out.Line(ev.Type), out.Line(ev.Workflow), ev.RunID)
}
