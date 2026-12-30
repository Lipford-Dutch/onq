package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The bash of macOS (3.2) ends with 0 when a script stops on a variable that
// is not set and has a trap on EXIT, so a check could stop part way and pass.
// Each script runs here as it stands up to its trap, with /bin/bash, and then
// one line more.
func TestScriptsPassOnlyAtTheirLastLine(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("no /bin/bash")
	}
	upToTrap := regexp.MustCompile(`(?ms)\A.*?^trap [^\n]*EXIT\n`)
	for name, args := range map[string][]string{
		"accept.sh":        nil,
		"build-release.sh": {"1.0.0", "linux/amd64"},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("..", "..", "scripts", name))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(string(b), "\nfinished=yes\n") {
				t.Error("its last line is not finished=yes")
			}
			head := upToTrap.FindString(string(b))
			if head == "" {
				t.Fatal("no trap on EXIT")
			}
			run := func(line string) (int, string) {
				t.Helper()
				dir := t.TempDir()
				script := filepath.Join(dir, "scripts", name)
				for path, text := range map[string]string{
					script: head + line + "\n",
					// What build-release.sh looks for before it starts.
					filepath.Join(dir, "LICENSE"):                           "",
					filepath.Join(dir, "README.md"):                         "",
					filepath.Join(dir, "internal/web/static/fonts/OFL.txt"): "",
					filepath.Join(dir, "internal/web/static/icons/LICENSE"): "",
				} {
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				cmd := exec.Command("/bin/bash", append([]string{script}, args...)...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "TMPDIR="+dir)
				out, err := cmd.CombinedOutput()
				if cmd.ProcessState == nil {
					t.Fatal(err)
				}
				return cmd.ProcessState.ExitCode(), string(out)
			}
			if code, out := run(`: "$never_set"`); code == 0 || !strings.Contains(out, "never_set: unbound variable") {
				t.Errorf("stopped on a variable that is not set: exit %d, %s", code, out)
			}
			if code, out := run("exit 3"); code != 3 {
				t.Errorf("stopped with exit 3: exit %d, %s", code, out)
			}
			if code, out := run("finished=yes"); code != 0 {
				t.Errorf("got to its last line: exit %d, %s", code, out)
			}
		})
	}
}
