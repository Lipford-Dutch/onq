package cli

import (
	"fmt"
	"runtime/debug"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

func init() { Register("version", runVersion) }

func runVersion(c *Context) int {
	if _, err := c.Parse("version", nil); err != nil {
		return exit.Usage
	}
	fmt.Fprintf(c.Env.Stdout, "onq %s\n", c.Env.Version)
	return exit.OK
}

// ResolveVersion returns the version set at link time, or "dev" plus the
// short VCS revision from the build info when there is one.
func ResolveVersion(linked string, info *debug.BuildInfo) string {
	if linked != "" {
		return linked
	}
	if info == nil {
		return "dev"
	}
	rev, dirty := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		rev += "-dirty"
	}
	return "dev+" + rev
}
