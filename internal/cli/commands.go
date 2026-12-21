package cli

// remoteMode classifies how a command treats --url, ONQ_URL and --profile.
type remoteMode int

const (
	modeUnset       remoteMode = iota
	modeRemote                 // honours --url, ONQ_URL, --profile (specific subcommands may be local-only)
	modeLocalOnly              // refuses when --url, ONQ_URL, or --profile is in effect
	modeIndifferent            // ignores remote settings (version, help)
)

// spec describes one command in the CLI contract (docs/PLAN.md §6).
type spec struct {
	name, usage, summary string
	remote               remoteMode
}

// specs is every command, in the order help lists them. A command that has
// no registered implementation says "not implemented yet".
var specs = []spec{
	{"serve", "serve", "run triggers and the web UI", modeLocalOnly},
	{"init", "init <dir>", "create a data folder with a sample workflow", modeLocalOnly},
	{"validate", "validate [<workflow>] [--online]", "check one or every workflow", modeRemote},
	{"list", "list [--json]", "list workflows and their triggers", modeRemote},
	{"run", "run <workflow> [--payload <file>]", "fire a workflow by hand", modeRemote},
	{"runs", "runs [<workflow>] [--limit <n>] | prune", "list runs, newest first, or delete old ones", modeRemote},
	{"show", "show <run-id> [--json]", "show one run and its steps", modeRemote},
	{"rerun", "rerun <run-id> [--from <step> | --all] [--payload <file>] [--check]", "resume a failed or cancelled run, or run again", modeRemote},
	{"cancel", "cancel <run-id>", "cancel a running or queued run (remote)", modeRemote},
	{"pause", "pause <workflow>", "pause a workflow (enabled: false)", modeRemote},
	{"resume", "resume <workflow>", "resume a paused workflow (enabled: true)", modeRemote},
	{"push", "push <file-or-slug> [--slug <slug>] [--force]", "upload a workflow to a remote OnQ server (guards with If-Match)", modeRemote},
	{"pull", "pull <slug> [--out <file>] [--force]", "download a workflow from a remote OnQ server (guards local edits)", modeRemote},
	{"logs", "logs [--workflow <slug>] [--follow]", "list or stream run events", modeRemote},
	{"tokens", "tokens create|list|revoke", "manage scoped API and agent tokens", modeRemote},
	{"secrets", "secrets set|list|rm <name>", "manage named secrets", modeRemote},
	{"users", "users add|list|rm|passwd|role <name>", "manage the web UI's accounts and roles", modeLocalOnly},
	{"mcp", "mcp list [<server>] | serve", "list MCP servers/tools, or serve OnQ over stdio (safe beside serve)", modeRemote},
	{"agents", "agents list [--json]", "list the agents agent steps may ask", modeRemote},
	{"healthcheck", "healthcheck [--listen <addr> | --url <server-url>]", "ask a running serve on this machine whether it is healthy", modeRemote},
	{"version", "version", "print the version", modeIndifferent},
	{"help", "help [<command>]", "print this text, or one command's usage", modeIndifferent},
}

func commandSpec(name string) (spec, bool) {
	for _, s := range specs {
		if s.name == name {
			return s, true
		}
	}
	return spec{}, false
}

// implemented maps command names to their code; commands add themselves.
var implemented = map[string]func(*Context) int{}

// Register adds a command's implementation. It panics on a name that is not
// in specs or is registered twice, so a typo fails at startup.
func Register(name string, run func(*Context) int) {
	if !isCommand(name) {
		panic("cli: register unknown command " + name)
	}
	if _, dup := implemented[name]; dup {
		panic("cli: register twice: " + name)
	}
	implemented[name] = run
}

func isCommand(name string) bool {
	for _, s := range specs {
		if s.name == name {
			return true
		}
	}
	return false
}
