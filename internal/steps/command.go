package steps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

func init() { Register("command", &Command{MaxOutput: 1 << 20}) }

// Command is the command step kind: run a program, capture what it prints.
type Command struct {
	MaxOutput int // more than this on stdout or stderr fails the step
}

var commandFields = map[string]Field{
	"argv":          {Type: TextList},
	"shell":         {Type: Text},
	"dir":           {Type: Text},
	"env":           {Type: TextMap},
	"allow_failure": {Type: Bool},
}

// secretEnvPrefix marks the variables secrets come from; a command does not
// inherit them, it gets a secret only through env.
const secretEnvPrefix = "ONQ_SECRET_"

// Check validates a command step's config.
func (c *Command) Check(cfg *Node) []FieldError {
	errs := CheckMap(cfg, commandFields)
	if cfg.Kind != MapNode {
		return errs
	}
	argv, hasArgv := cfg.Map["argv"]
	shell, hasShell := cfg.Map["shell"]
	switch {
	case hasArgv && hasShell:
		errs = append(errs, errorf("shell", shell.Line, "a command is argv or shell, not both"))
	case !hasArgv && !hasShell:
		errs = append(errs, errorf("argv", cfg.Line, "is required: a list like [echo, hello], or use shell for a shell line"))
	case hasArgv && argv.Kind == ListNode && len(argv.List) == 0:
		errs = append(errs, errorf("argv", argv.Line, "must name a program to run"))
	}
	if hasShell && hasExpression(shell) {
		errs = append(errs, errorf("shell", shell.Line, "a shell line takes no ${...} value: the shell would run it as code. Put the value in env (env: {NAME: ${...}}) and read \"$NAME\" in the line; a shell variable in braces is written $${NAME}"))
	}
	if env, ok := cfg.Map["env"]; ok && env.Kind == MapNode {
		for _, k := range env.Keys {
			if !validEnvName(k) {
				errs = append(errs, errorf("env."+k, env.Map[k].Line, "%q is not a variable name; use letters, digits and _", k))
			}
		}
	}
	return errs
}

// runValue finds a ${...} that reads a run's values: the trigger, a step's
// output, a response or a secret.
var runValue = regexp.MustCompile(`\$\{[^}]*\b(trigger|steps|response|secrets)\b`)

// hasExpression reports whether a scalar as written holds such a ${...};
// $${ is a literal ${, which the shell reads itself.
func hasExpression(n *Node) bool {
	text, ok := n.Value.(string)
	return ok && n.Kind == ScalarNode && runValue.MatchString(strings.ReplaceAll(text, "$${", ""))
}

func validEnvName(s string) bool {
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		return false
	}
	for _, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// Outputs declares what a command step gives.
func (c *Command) Outputs() map[string]Type {
	return map[string]Type{"exit_code": Int, "stdout": Text, "stderr": Text}
}

// Run starts the program, waits for it and returns its exit code and output.
// A cancelled context kills it.
func (c *Command) Run(ctx context.Context, raw any) (any, error) {
	in, err := asInput(raw)
	if err != nil {
		return nil, err
	}
	argv, err := in.textList("argv")
	if err != nil {
		return nil, err
	}
	shell, err := in.text("shell")
	if err != nil {
		return nil, err
	}
	if in.has("shell") {
		argv = shellArgv(shell)
	}
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("argv: must name a program to run")
	}
	dir, err := in.text("dir")
	if err != nil {
		return nil, err
	}
	env, envKeys, err := in.textMap("env")
	if err != nil {
		return nil, err
	}
	allow, err := in.boolean("allow_failure")
	if err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second // then close its output even if a grandchild holds it
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, secretEnvPrefix) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	for _, k := range envKeys {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	stdout, stderr := &capped{max: c.MaxOutput}, &capped{max: c.MaxOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr

	inGroup(cmd)
	err = cmd.Run()
	killGroup(cmd)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("stopped: %v", context.Cause(ctx))
	}
	// ErrWaitDelay: the program exited but something it started held its
	// output open; that something has just been killed.
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) && !errors.Is(err, exec.ErrWaitDelay) {
		return nil, err
	}
	out := map[string]any{
		"exit_code": int64(cmd.ProcessState.ExitCode()),
		"stdout":    stdout.buf.String(),
		"stderr":    stderr.buf.String(),
	}
	for name, w := range map[string]*capped{"stdout": stdout, "stderr": stderr} {
		if w.over {
			return out, fmt.Errorf("%s is over the %s limit", name, byteSize(int64(c.MaxOutput)))
		}
	}
	if code := out["exit_code"].(int64); code != 0 && !allow {
		return out, fmt.Errorf("exit code %d%s", code, lastLine(stderr.buf.String()))
	}
	return out, nil
}

// shellArgv runs line with the system shell.
func shellArgv(line string) []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/C", line}
	}
	return []string{"/bin/sh", "-c", line}
}

// lastLine returns ": <last non-empty line of s>", or "".
func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if last == "" {
		return ""
	}
	return ": " + last
}
