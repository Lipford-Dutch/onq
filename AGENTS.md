# on-cue

Self-hosted workflow automation in one Go binary. A workflow is a file: a
trigger (schedule, webhook, poll) and a list of steps (HTTP request, shell
command, MCP tool call) with values passed between them. For people who would
otherwise pay for Zapier or wrestle with n8n, and for agents, which can write a
workflow file from a sentence. "Done" for v1 is every row marked v1 in
`docs/PLAN.md` §3 passing `scripts/accept.sh` on Linux and macOS.

## Status
planned, no code yet. Last touched 2026-11-28. `docs/PLAN.md` is a draft: the
decisions in its §9 are Keith's and are not settled.

## Commands
```bash
bash scripts/accept.sh   # the acceptance; passes once M0 lands (needs go.mod and cmd/on-cue)
```

## Pointers
- `docs/PLAN.md` — goal, feature matrix, architecture, contract, milestones, open decisions.
- Origin of the idea: `~/Projects/project-ideas/ideas/workflow-automation/`.
- Session logs: `~/Projects/worklog/projects/on-cue.md` (not in this repo).

## Conventions & Gotchas
- Stands alone. It must install and run with no other repo of Keith's: not
  `hoist`, not `keelhaul`, not `agentcron`. Do not import from them or name
  them in user-facing docs as requirements.
- Nothing in the build or at runtime may need a paid service.
- Connectors are MCP servers the user already has, plus plain HTTP and shell.
  Do not hand-build a per-service integration.
- No model is required to install or run on-cue. Nothing in v1 calls one; a
  later agent step must be optional and work with whatever the user has.
- Secrets never appear in a workflow file, the run history or a log line. A
  workflow refers to a secret by name.
- Pure Go only (`modernc.org/sqlite`, no CGO) so cross-compiles stay one command.
- One milestone = one issue = one branch = one PR = one worker thread in its own worktree.
- Commits: `<type>: <description>`, author @ContractorKeith only.

## Out of Scope
- A hosted service, accounts or billing.
- A connector marketplace or an OAuth broker for third-party services.
