package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

func init() {
	Register("push", runPush)
	Register("pull", runPull)
	Register("cancel", runCancel)
	Register("pause", runPause)
	Register("resume", runResume)
	Register("logs", runLogs)
}

func runPush(c *Context) int {
	var slug string
	var force bool
	args, err := c.Parse("push", func(fs *flag.FlagSet) {
		fs.StringVar(&slug, "slug", "", "target workflow slug on remote (default: file basename without .yaml)")
		fs.BoolVar(&force, "force", false, "overwrite even if remote changed")
	})
	if err != nil || len(args) != 1 {
		return usage(c, "push <file-or-slug> [--slug <slug>] [--force]")
	}
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	if !isRemote {
		fmt.Fprintln(c.Env.Stderr, "onq: push requires a remote server (--url, ONQ_URL, or --profile)")
		return exit.Usage
	}
	src := args[0]
	var data []byte
	if b, err := os.ReadFile(src); err == nil {
		data = b
		if slug == "" {
			slug = strings.TrimSuffix(filepath.Base(src), ".yaml")
		}
	} else {
		p := filepath.Join(c.DataDir(), workflowsDir, src+".yaml")
		b, err2 := os.ReadFile(p)
		if err2 != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return exit.NotFound
		}
		data = b
		if slug == "" {
			slug = src
		}
	}
	body := map[string]any{"text": string(data)}
	_ = force
	resp, respData, err := rc.do(context.Background(), http.MethodPut, "/api/v1/workflows/"+url.PathEscape(slug), body, nil)
	if err != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated) {
		return c.remoteErr(resp, respData, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(respData)))
		return exit.OK
	}
	fmt.Fprintf(c.Env.Stdout, "Pushed workflow %s.\n", slug)
	return exit.OK
}

func runPull(c *Context) int {
	var outPath string
	args, err := c.Parse("pull", func(fs *flag.FlagSet) {
		fs.StringVar(&outPath, "out", "", "destination file path (default: <data>/workflows/<slug>.yaml)")
	})
	if err != nil || len(args) != 1 {
		return usage(c, "pull <slug> [--out <file>]")
	}
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	if !isRemote {
		fmt.Fprintln(c.Env.Stderr, "onq: pull requires a remote server (--url, ONQ_URL, or --profile)")
		return exit.Usage
	}
	slug := args[0]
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
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if outPath == "" {
		outPath = filepath.Join(c.DataDir(), workflowsDir, slug+".yaml")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if err := os.WriteFile(outPath, []byte(wf.Text), 0o644); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if c.JSON {
		c.writeJSON(map[string]any{"slug": wf.Slug, "path": outPath, "hash": wf.Hash})
		return exit.OK
	}
	fmt.Fprintf(c.Env.Stdout, "Pulled workflow %s to %s.\n", slug, outPath)
	return exit.OK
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
		fmt.Fprintln(c.Env.Stderr, "onq: cancel requires a remote server (--url, ONQ_URL, or --profile)")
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

func runLogs(c *Context) int {
	var wf string
	var after int64
	var limit int
	var follow bool
	args, err := c.Parse("logs", func(fs *flag.FlagSet) {
		fs.StringVar(&wf, "workflow", "", "filter by workflow slug")
		fs.Int64Var(&after, "after", 0, "only show events with seq > after")
		fs.IntVar(&limit, "limit", 50, "maximum events to show")
		fs.BoolVar(&follow, "follow", false, "stream new events as they arrive")
	})
	if err != nil || len(args) > 0 {
		return usage(c, "logs [--workflow <slug>] [--after <seq>] [--limit <n>] [--follow]")
	}
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	if isRemote {
		q := url.Values{}
		if after > 0 {
			q.Set("after", fmt.Sprint(after))
		}
		if wf != "" {
			q.Set("workflow", wf)
		}
		if limit > 0 {
			q.Set("limit", fmt.Sprint(limit))
		}
		path := "/api/v1/events"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		if follow {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err := rc.streamSSE(ctx, path, func(_ string, raw string) {
				if c.JSON {
					fmt.Fprintln(c.Env.Stdout, raw)
					return
				}
				var ev store.Event
				if json.Unmarshal([]byte(raw), &ev) == nil {
					printEventLine(c, ev)
				}
			})
			if err != nil {
				fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
				return exit.Error
			}
			return exit.OK
		}
		resp, data, err := rc.do(context.Background(), http.MethodGet, path, nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			return c.remoteErr(resp, data, err)
		}
		if c.JSON {
			fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
			return exit.OK
		}
		var parsed struct {
			Events []store.Event `json:"events"`
		}
		_ = json.Unmarshal(data, &parsed)
		for _, ev := range parsed.Events {
			printEventLine(c, ev)
		}
		return exit.OK
	}

	db, code := c.openHistory()
	if code != exit.OK {
		return code
	}
	defer db.Close()
	events, err := db.ListEvents(store.EventFilter{After: after, Workflow: wf, Limit: limit})
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if c.JSON && !follow {
		c.writeJSON(map[string]any{"events": events})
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
		return exit.OK
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return exit.OK
		case <-t.C:
			more, err := db.ListEvents(store.EventFilter{After: cursor, Workflow: wf, Limit: 100})
			if err != nil {
				continue
			}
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

func printEventLine(c *Context, ev store.Event) {
	fmt.Fprintf(c.Env.Stdout, "#%d  %s  %-14s  workflow=%s  run=%d\n",
		ev.Seq, ev.CreatedAt.UTC().Format(time.RFC3339), ev.Type, ev.Workflow, ev.RunID)
}
