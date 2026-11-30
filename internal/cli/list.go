package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() { Register("list", runList) }

// listEntry is one workflow in list's --json output.
type listEntry struct {
	Slug    string `json:"slug"`
	File    string `json:"file"`
	Name    string `json:"name"`
	Trigger string `json:"trigger"` // schedule, webhook or poll; "" when invalid
	Detail  string `json:"detail"`  // the cron line, the path or the URL
	Steps   int    `json:"steps"`
	Valid   bool   `json:"valid"`
}

// runList lists the workflows in the data folder and their triggers.
func runList(c *Context) int {
	args, err := c.Parse("list", nil)
	if err != nil || len(args) > 0 {
		return usage(c, "list [--json]")
	}
	files, code := c.workflowFiles()
	if code != exit.OK {
		return code
	}
	store, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	entries := []listEntry{}
	for _, f := range files {
		wf, errs := workflow.LoadFile(f, store)
		entries = append(entries, listEntry{
			Slug: wf.Slug, File: wf.File, Name: wf.Name,
			Trigger: wf.Trigger.Kind, Detail: triggerDetail(wf.Trigger),
			Steps: len(wf.Steps), Valid: len(errs) == 0,
		})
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
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", e.Slug, trigger, e.Steps, e.Name)
	}
	tw.Flush()
	return exit.OK
}

// triggerDetail is the one-line summary of a trigger.
func triggerDetail(t workflow.Trigger) string {
	switch t.Kind {
	case workflow.Schedule:
		if t.Timezone != "" {
			return t.Cron + " (" + t.Timezone + ")"
		}
		return t.Cron
	case workflow.Webhook:
		return t.Path
	case workflow.Poll:
		url := ""
		if t.URL != nil {
			if s, ok := t.URL.Value.(string); ok {
				url = s
			}
		}
		if t.Every > 0 {
			return url + " every " + shortInterval(t.Every)
		}
		return url
	}
	return ""
}

// shortInterval prints 5m0s as 5m and 1h0m0s as 1h.
func shortInterval(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}
