package cli

// spec describes one command in the CLI contract (docs/PLAN.md §6).
type spec struct{ name, usage, summary string }

// specs is every command, in the order help lists them. A command that has
// no registered implementation says "not implemented yet".
var specs = []spec{
	{"serve", "serve", "run triggers and the web UI"},
	{"init", "init <dir>", "create a data folder with a sample workflow"},
	{"validate", "validate [<workflow>] [--online]", "check one or every workflow"},
	{"list", "list [--json]", "list workflows and their triggers"},
	{"run", "run <workflow> [--payload <file>]", "fire a workflow by hand"},
	{"runs", "runs [<workflow>] [--limit <n>] | prune", "list runs, newest first, or delete old ones"},
	{"show", "show <run-id> [--json]", "show one run and its steps"},
	{"rerun", "rerun <run-id>", "run a run again with its stored payload"},
	{"secrets", "secrets set|list|rm <name>", "manage named secrets"},
	{"users", "users add|list|rm|passwd|role <name>", "manage the web UI's accounts and roles"},
	{"mcp", "mcp list [<server>] | serve", "list MCP servers/tools, or serve OnQ over stdio (safe beside serve)"},
	{"agents", "agents list [--json]", "list the agents agent steps may ask"},
	{"version", "version", "print the version"},
	{"help", "help", "print this text"},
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
