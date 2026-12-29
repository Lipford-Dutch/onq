package cli

import (
	"fmt"
	"github.com/Lipford-Dutch/onq/internal/out"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() { Register("list", runList) }

// listEntry is one workflow in list's --json output.
type listEntry struct {
	Slug        string `json:"slug"`
	File        string `json:"file"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	Trigger     string `json:"trigger"` // schedule, webhook, poll or run; "" when invalid
	Detail      string `json:"detail"`  // the cron line, the path or the URL
	Steps       int    `json:"steps"`
	Valid       bool   `json:"valid"`
	LastPoll    string `json:"last_poll,omitempty"`
	LastPollErr string `json:"last_poll_error,omitempty"`
	NextFire    string `json:"next_fire,omitempty"`
}

// runList lists the workflows in the data folder and their triggers.
func runList(c *Context) int {
	args, err := c.Parse("list", nil)
	if err != nil || len(args) > 0 {
		return usage(c, "list [--json]")
	}
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		return c.remoteList(rc)
	}
	files, code := c.workflowFiles()
	if code != exit.OK {
		return code
	}
	sec, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	var healths map[string]store.TriggerHealth
	if _, err := os.Stat(filepath.Join(c.DataDir(), store.FileName)); err == nil {
		if db, err := store.Open(c.DataDir()); err == nil {
			healths, _ = db.TriggerHealths()
			db.Close()
		}
	}
	entries := []listEntry{}
	for _, f := range files {
		wf, errs := workflow.LoadFile(f, sec)
		e := listEntry{
			Slug: wf.Slug, File: wf.File, Name: wf.Name,
			Enabled: wf.Enabled(),
			Trigger: wf.Trigger.Kind, Detail: wf.Trigger.Detail(),
			Steps: len(wf.Steps), Valid: len(errs) == 0,
		}
		if h, ok := healths[wf.Slug]; ok {
			if !h.LastPoll.IsZero() {
				e.LastPoll = h.LastPoll.UTC().Format(time.RFC3339)
			}
			e.LastPollErr = h.LastPollErr
			if !h.NextFire.IsZero() {
				e.NextFire = h.NextFire.UTC().Format(time.RFC3339)
			}
		}
		entries = append(entries, e)
	}
	return c.printWorkflows(entries, out.Line)
}

func (c *Context) printWorkflows(entries []listEntry, cell func(string) string) int {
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
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", cell(e.Slug), cell(trigger), e.Steps, out.Line(e.Name))
	}
	tw.Flush()
	return exit.OK
}
