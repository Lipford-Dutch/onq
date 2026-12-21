package cli

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
)

// pruneEvery is how often serve deletes the runs past retention.
const pruneEvery = time.Hour

// limits turns an age and a count, 0 for no limit, into what Prune takes.
func limits(now time.Time, age time.Duration, keep int) store.Limits {
	l := store.Limits{Keep: keep}
	if age > 0 {
		l.Before = now.Add(-age)
	}
	return l
}

// runPrune is onq runs prune: it deletes old runs. With no flags the
// limits are retention's in config.yaml.
func runPrune(c *Context) int {
	const line = "runs prune [--older-than <age>] [--keep <n>] [--json]"
	older, keep := "", -1
	args, err := c.Parse("runs prune", func(fs *flag.FlagSet) {
		fs.StringVar(&older, "older-than", "", "delete runs that started longer ago than this, like 30d or 12h")
		fs.IntVar(&keep, "keep", -1, "keep only this many of each workflow's newest runs")
	})
	if err != nil || len(args) != 0 {
		return usage(c, line)
	}
	if code, refused := c.refuseRemote("runs prune"); refused {
		return code
	}
	if keep == 0 || keep < -1 {
		fmt.Fprintln(c.Env.Stderr, "onq: --keep: must be 1 or more")
		return exit.Usage
	}
	var age time.Duration
	if older != "" {
		if age, err = config.ParseAge(older); err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: --older-than: %v\n", err)
			return exit.Usage
		}
	}
	if older == "" && keep == -1 {
		cfg, err := config.Load(c.DataDir())
		if err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return exit.Invalid
		}
		if !cfg.Retention.On() {
			fmt.Fprintln(c.Env.Stderr, "onq: nothing says which runs to delete; give --older-than or --keep, or set retention in config.yaml")
			return usage(c, line)
		}
		age, keep = cfg.Retention.Age(), cfg.Retention.MaxRuns
	}
	db, code := c.openHistory()
	if code != exit.OK {
		return code
	}
	defer db.Close()
	now := time.Now()
	if clock := c.clock(); clock != nil {
		now = clock.Now()
	}
	n, err := db.Prune(context.Background(), limits(now, age, max(keep, 0)))
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: history: %v\n", err)
		return exit.Error
	}
	if c.JSON {
		c.writeJSON(map[string]any{"deleted": n})
		return exit.OK
	}
	runs := "runs"
	if n == 1 {
		runs = "run"
	}
	fmt.Fprintf(c.Env.Stdout, "Deleted %d %s.\n", n, runs)
	return exit.OK
}

// keepPruned deletes the runs past r now and every pruneEvery until ctx is
// done; for serve.
func keepPruned(ctx context.Context, db *store.DB, r config.Retention, log *triggers.Logger) {
	if !r.On() {
		return
	}
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		n, err := db.Prune(ctx, limits(time.Now(), r.Age(), r.MaxRuns))
		if err != nil && ctx.Err() == nil {
			log.Log("prune-failed", "error", err)
		}
		if n > 0 {
			log.Log("pruned", "runs", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
