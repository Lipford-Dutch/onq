package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// Killed as soon as it has stored its run, onq rerun and the rerun tool of
// onq mcp serve leave a run that a rerun resumes at the step that failed. The
// many skipped steps give the kill time to land before that step.
func TestKilledRerunProcess(t *testing.T) {
	skipWithoutShell(t)
	for name, start := range map[string]func(t *testing.T, data string) *exec.Cmd{
		"onq rerun": func(t *testing.T, data string) *exec.Cmd {
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), "ONQ_TEST_RERUN="+data)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			return cmd
		},
		"onq mcp serve": func(t *testing.T, data string) *exec.Cmd {
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), "ONQ_TEST_MCP_SERVE="+data)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
			fmt.Fprintln(stdin, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
			fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"rerun","arguments":{"id":1,"wait":true}}}`)
			return cmd
		},
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			log, ready := filepath.Join(work, "log"), filepath.Join(work, "ready")
			src := "name: Job\non: {webhook: {path: /hooks/job}}\nsteps:\n" +
				"  - name: charge\n    command: {argv: [sh, -c, 'echo charged >> \"$0\"', '" + log + "']}\n"
			for i := range 500 {
				src += fmt.Sprintf("  - name: never%d\n    if: ${false}\n    command: {argv: [echo, never]}\n", i)
			}
			src += "  - name: send\n    command: {argv: [sh, -c, 'test -e \"$1\" && echo sent >> \"$0\"', '" + log + "', '" + ready + "']}\n"
			data := mcpData(t, "", map[string]string{"job": src})
			if code, o, e := runEnv(t, nil, "--data", data, "run", "job"); code != exit.RunFailed {
				t.Fatalf("run: %d %s%s", code, o, e)
			}
			db, err := store.Open(data)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			cmd := start(t, data)
			t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
				if runs, err := db.List(store.Filter{}); err == nil && len(runs) == 2 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the rerun stored no run")
				}
			}
			cmd.Process.Kill()
			cmd.Wait()

			if code, o, e := runEnv(t, nil, "--data", data, "rerun", "2", "--check"); code != exit.OK || !strings.Contains(o, "rerun of run 2 starts at step send") {
				t.Errorf("rerun --check: %d %s%s", code, o, e)
			}
			if err := os.WriteFile(ready, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if code, o, e := runEnv(t, nil, "--data", data, "rerun", "2"); code != exit.OK {
				t.Errorf("rerun: %d %s%s", code, o, e)
			}
			if b, err := os.ReadFile(log); err != nil || strings.Join(strings.Fields(string(b)), " ") != "charged sent" {
				t.Errorf("the steps did %q, %v; want each once", b, err)
			}
		})
	}
}
