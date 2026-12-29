package cli

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// run --payload keeps the digits of a whole number however the file writes
// it, here and on a server.
func TestRunPayloadNumbers(t *testing.T) {
	skipWithoutShell(t)
	const wf = "name: ID\non: {webhook: {path: /hooks/id}}\nsteps:\n  - name: say\n    command: {argv: [echo, \"ID ${trigger.body.list[0].id}.\"]}\n"
	local, server := t.TempDir(), t.TempDir()
	for _, dir := range []string{local, server} {
		if err := os.MkdirAll(filepath.Join(dir, "workflows"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "workflows", "id.yaml"), []byte(wf), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	baseURL, tok, stop := startTestAPIServer(t, server, secrets.Map{}, nil, nil)
	defer stop()
	file := filepath.Join(t.TempDir(), "p.json")
	for name, env := range map[string]map[string]string{
		"local":  {"ONQ_DATA": local},
		"remote": {"ONQ_DATA": local, "ONQ_URL": baseURL, "ONQ_TOKEN": tok},
	} {
		dir := local
		if name == "remote" {
			dir = server
		}
		raw, err := sql.Open("sqlite", filepath.Join(dir, store.FileName))
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		for i, c := range [][2]string{
			{"9007199254740993", "9007199254740993"},
			{"9007199254740993.0", "9007199254740993"},
			{"9.007199254740993e15", "9007199254740993"},
			{"1000000000000000128.0", "1000000000000000128"},
			{"1.000000000000000128e18", "1000000000000000128"},
			{"-9223372036854775808.0", "-9223372036854775808"},
		} {
			id, want := c[0], c[1]
			if err := os.WriteFile(file, []byte(`{"body":{"list":[{"id":`+id+`}]}}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if code, _, stderr := runEnv(t, env, "run", "id", "--payload", file); code != exit.OK {
				t.Fatalf("%s %s: exit %d: %s", name, id, code, stderr)
			}
			_, stdout, _ := runEnv(t, env, "show", string(rune('1'+i)), "--json")
			flat := strings.Join(strings.Fields(stdout), "")
			var stored string
			if err := raw.QueryRow("SELECT payload FROM runs WHERE id = ?", i+1).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(flat, `{"id":`+want+`}`) || !strings.Contains(stdout, "ID "+want+".") || !strings.Contains(stored, `{"id":`+want+`}`) {
				t.Errorf("%s %s: stored %s, shown %s", name, id, stored, stdout)
			}
		}
	}
}
