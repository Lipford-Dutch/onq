package mcpserver

import (
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/store/storetest"
)

// A rerun that has not started yet is not resumed over MCP, not even from its
// first step by name; all runs it from the beginning.
func TestMCPRerunNotStarted(t *testing.T) {
	for name, mk := range rerunBackends(t, secrets.Map{}, storetest.Send) {
		t.Run(name, func(t *testing.T) {
			b, data := mk()
			db, err := store.Open(data)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			id := storetest.WaitingSend(t, db, "twostep")
			cs := connectInMemory(t, b)
			for _, args := range []map[string]any{{"id": id}, {"id": id, "from_step": "send"}} {
				res := callTool(t, cs, "rerun", args)
				if msg := toolText(res); !res.IsError || !strings.Contains(msg, storetest.NotStarted+"all: true re-runs every step") {
					t.Errorf("rerun %v: %s", args, msg)
				}
			}
			if n := storetest.Count(t, db); n != "1 runs" {
				t.Errorf("%s after the refusals", n)
			}
			var all RunResult
			decodeResult(t, callTool(t, cs, "rerun", map[string]any{"id": id, "all": true, "wait": true}), &all)
			if all.Status != "ok" {
				t.Errorf("rerun all: %+v", all)
			}
		})
	}
}
