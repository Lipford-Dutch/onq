// Package exit names the process exit codes the CLI uses (docs/PLAN.md §6).
package exit

const (
	OK          = 0   // finished without error
	Error       = 1   // any other failure
	Usage       = 2   // bad command, flag or argument
	NotFound    = 3   // a named workflow, run or secret does not exist
	Invalid     = 4   // validation failed
	RunFailed   = 5   // a run finished with status failed or cancelled
	TimedOut    = 6   // a remote run was still running when --timeout ended
	Interrupted = 130 // interrupted by a signal while waiting
)
