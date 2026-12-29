package cli

import (
	"bytes"
	"flag"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

// run calls Run with fake streams and the given environment.
func run(t *testing.T, env map[string]string, terminal bool, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var o, e bytes.Buffer
	code = Run(args, Env{
		Stdout: &o, Stderr: &e,
		Getenv:   func(k string) string { return env[k] },
		Version:  "1.2.3",
		Terminal: terminal,
	})
	return code, o.String(), e.String()
}

func TestRunExitCodes(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		code   int
		stdout string // substring
		stderr string // substring
	}{
		{"version", []string{"version"}, exit.OK, "onq 1.2.3\n", ""},
		{"no arguments", nil, exit.OK, "Usage: onq", ""},
		{"help", []string{"help"}, exit.OK, "Usage: onq", ""},
		{"help flag", []string{"--help"}, exit.OK, "Usage: onq", ""},
		{"unknown command", []string{"nope"}, exit.Usage, "", `unknown command "nope"`},
		{"unknown global flag", []string{"--nope", "version"}, exit.Usage, "", "not defined"},
		{"global flag before command", []string{"--json", "--data", "d", "version"}, exit.OK, "onq 1.2.3", ""},
		{"global flag after command", []string{"version", "--json"}, exit.OK, "onq 1.2.3", ""},
		{"bad flag after command", []string{"version", "--nope"}, exit.Usage, "", "not defined"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := run(t, nil, false, c.args...)
			if code != c.code {
				t.Errorf("exit %d, want %d (stderr %q)", code, c.code, stderr)
			}
			if !strings.Contains(stdout, c.stdout) {
				t.Errorf("stdout %q lacks %q", stdout, c.stdout)
			}
			if !strings.Contains(stderr, c.stderr) {
				t.Errorf("stderr %q lacks %q", stderr, c.stderr)
			}
		})
	}
}

func TestHelpListsEveryCommand(t *testing.T) {
	_, stdout, _ := run(t, nil, false, "help")
	for _, s := range specs {
		if !strings.Contains(stdout, s.usage) {
			t.Errorf("help does not list %q", s.usage)
		}
	}
	want := []string{"serve", "init", "validate", "list", "run", "runs", "show", "rerun", "secrets", "version"}
	for _, name := range want {
		if !isCommand(name) {
			t.Errorf("%q is in PLAN §6 but not in specs", name)
		}
	}
}

func TestNoEscapeCodesInHelp(t *testing.T) {
	cases := []struct {
		name     string
		env      map[string]string
		terminal bool
		args     []string
	}{
		{"piped", nil, false, []string{"help"}},
		{"NO_COLOR on a terminal", map[string]string{"NO_COLOR": "1"}, true, []string{"help"}},
		{"json on a terminal", nil, true, []string{"--json", "help"}},
		{"no arguments piped", nil, false, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, stdout, stderr := run(t, c.env, c.terminal, c.args...)
			if strings.Contains(stdout+stderr, "\x1b") {
				t.Errorf("escape code in output: %q", stdout+stderr)
			}
		})
	}
}

func TestContextOutColor(t *testing.T) {
	cases := []struct {
		name     string
		env      map[string]string
		terminal bool
		json     bool
		want     bool
	}{
		{"terminal", nil, true, false, true},
		{"piped", nil, false, false, false},
		{"NO_COLOR", map[string]string{"NO_COLOR": "x"}, true, false, false},
		{"empty NO_COLOR", map[string]string{"NO_COLOR": ""}, true, false, true},
		{"json", nil, true, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := &Context{JSON: c.json, Env: Env{
				Getenv: func(k string) string { return c.env[k] }, Terminal: c.terminal,
			}}
			if got := strings.Contains(ctx.Out().Status("ok"), "\x1b"); got != c.want {
				t.Errorf("colored status = %v, want %v", got, c.want)
			}
		})
	}
}

func TestDataDirPrecedence(t *testing.T) {
	env := map[string]string{"HOME": "/h", "ONQ_DATA": "/from-env"}
	cases := []struct {
		name string
		env  map[string]string
		flag string
		want string
	}{
		{"flag wins", env, "/from-flag", "/from-flag"},
		{"env next", env, "", "/from-env"},
		{"default last", map[string]string{"HOME": "/h"}, "", DefaultDataDir(runtime.GOOS, func(k string) string { return map[string]string{"HOME": "/h"}[k] })},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := &Context{DataFlag: c.flag, Env: Env{Getenv: func(k string) string { return c.env[k] }}}
			if got := ctx.DataDir(); got != c.want {
				t.Errorf("DataDir() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestEveryCommandRegistered(t *testing.T) {
	for _, s := range specs {
		if implemented[s.name] == nil {
			t.Errorf("no implementation for %s", s.name)
		}
	}
}

func TestDataFlagParsedFromArguments(t *testing.T) {
	for _, args := range [][]string{{"--data", "/x", "probe"}, {"probe", "--data", "/x"}} {
		var got string
		implemented["probe"] = func(c *Context) int {
			c.Parse("probe", nil)
			got = c.DataDir()
			return exit.OK
		}
		specs = append(specs, spec{name: "probe"})
		run(t, map[string]string{"ONQ_DATA": "/env"}, false, args...)
		specs = specs[:len(specs)-1]
		delete(implemented, "probe")
		if got != "/x" {
			t.Errorf("args %v: DataDir() = %q, want /x", args, got)
		}
	}
}

func TestParseMixesFlagsAndPositionals(t *testing.T) {
	ctx := &Context{Args: []string{"wf", "--payload", "p.json", "--json", "extra"}, Env: Env{Stderr: &bytes.Buffer{}}}
	var payload string
	pos, err := ctx.Parse("run", func(fs *flag.FlagSet) { fs.StringVar(&payload, "payload", "", "") })
	if err != nil {
		t.Fatal(err)
	}
	if payload != "p.json" || !ctx.JSON || strings.Join(pos, ",") != "wf,extra" {
		t.Errorf("payload %q json %v positionals %v", payload, ctx.JSON, pos)
	}
}

func TestDefaultDataDir(t *testing.T) {
	cases := []struct {
		goos string
		env  map[string]string
		want string
	}{
		{"linux", map[string]string{"HOME": "/h"}, "/h/.local/share/onq"},
		{"linux", map[string]string{"HOME": "/h", "XDG_DATA_HOME": "/x"}, "/x/onq"},
		{"darwin", map[string]string{"HOME": "/Users/u"}, "/Users/u/Library/Application Support/onq"},
	}
	for _, c := range cases {
		got := DefaultDataDir(c.goos, func(k string) string { return c.env[k] })
		if got != c.want {
			t.Errorf("%s %v: %q, want %q", c.goos, c.env, got, c.want)
		}
	}
}

func TestResolveVersion(t *testing.T) {
	info := func(kv ...string) *debug.BuildInfo {
		b := &debug.BuildInfo{}
		for i := 0; i < len(kv); i += 2 {
			b.Settings = append(b.Settings, debug.BuildSetting{Key: kv[i], Value: kv[i+1]})
		}
		return b
	}
	cases := []struct {
		name   string
		linked string
		info   *debug.BuildInfo
		want   string
	}{
		{"linked wins", "1.0.0", info("vcs.revision", "abcdef0123"), "1.0.0"},
		{"revision", "", info("vcs.revision", "abcdef0123456"), "dev+abcdef0"},
		{"dirty", "", info("vcs.revision", "abcdef0123456", "vcs.modified", "true"), "dev+abcdef0-dirty"},
		{"no revision", "", info(), "dev"},
		{"go install at a tag", "", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}}, "0.1.0"},
		{"devel module", "", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "dev"},
		{"revision beats module", "", &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-x"}, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdef0123"}}}, "dev+abcdef0"},
		{"no build info", "", nil, "dev"},
	}
	for _, c := range cases {
		if got := ResolveVersion(c.linked, c.info); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRegisterPanics(t *testing.T) {
	for name, fn := range map[string]func(){
		"unknown":   func() { Register("nope", nil) },
		"duplicate": func() { Register("version", nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}
