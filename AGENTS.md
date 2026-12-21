# OnQ

Self-hosted workflow automation in one Go binary. A workflow is a file: a
trigger (schedule, webhook, poll) and a list of steps (HTTP request, shell
command, MCP tool call) with values passed between them. For people who would
otherwise pay for Zapier or wrestle with n8n, and for agents, which can write a
workflow file from a sentence. "Done" for v1 is every row marked v1 in
`docs/PLAN.md` §3 passing `scripts/accept.sh` on Linux and macOS.

## Status
M1 built: the workflow format (`docs/FORMAT.md`), `onq validate`, `list`,
`run` and `init`, the engine, and the `http`, `command` and `stop` steps.
M2 built: run history in SQLite (`internal/store`), retries and timeouts,
the secrets file and redaction, and `runs`, `show`, `rerun` and `secrets`.
M4 built: the `mcp` step, `mcp_servers` in `config.yaml`, `onq mcp list`
and `validate --online`.
M3 built: `internal/triggers` (schedule, webhook, poll, overlap, reload) and
`onq serve` with `/hooks/` and `/healthz` on one `http.ServeMux` (`newMux` in
`internal/cli/serve.go`).
M5 built: the web UI as a handler in `internal/web` (pages,
`onq.css` on the maintainers' delivered components, embedded Geist fonts and
Lucide icons, CSRF and security headers; assets indexed in
`docs/assets/README.md`), mounted on `serve` (`web.Served` adapts serve's
loaded workflows and runner), with a login when serve listens beyond
loopback (the secret `web_password`; `trust_proxy` in `config.yaml`). To
look at the UI without serve: `go run ./internal/web/devserver -data <dir>`.
M6 built: `scripts/build-release.sh`, `.github/workflows/release.yml`, the
`Dockerfile`, `deploy/` (compose and systemd), `examples/`, `docs/INSTALL.md`,
`docs/AGENTS-GUIDE.md`, `CHANGELOG.md` and a README for visitors; `accept.sh`
checks the examples, the yaml and links in the docs and a host release build.
**v0.1.0 is released** (tagged 2026-12-03). A release is a tag by the
maintainers from a clean `main` whose CI is green: the release workflow runs
`accept.sh` on Linux and macOS, builds the four archives, and publishes them
with `checksums.txt`. Date the version's entry in `CHANGELOG.md` first.
v0.2 is M7 to M11 in `docs/PLAN.md` §11 (the web UI shell,
workflows edited in the browser, OnQ as an MCP server, the agent step, accounts
and roles). Issues #23 to #27 are M7 to M11.
M7 built: the theme choice (`POST /theme`, the `onq_theme` cookie,
`data-theme`), `docs_url` and the `Docs` link, and the read-only
`GET /settings` page fed by `web.Settings`.
M10 built: the `agent` step (`internal/steps/agent.go`) and `agents` in
`config.yaml` (`internal/config/agent.go`), found in the run's context
(`steps.WithAgents`) like the MCP manager. The engine puts the run's secrets
in the context (`secrets.WithStore`), and a kind may set its own default
timeout (`steps.DefaultTimeouter`). `onq agents list`.
M9 built: `internal/wfiles` (the one place that writes workflow files:
validated, atomic), `internal/lockout` (the wrong-password policy, shared),
and `internal/mcpserver`: OnQ's own MCP server over stdio (`onq mcp serve`)
and on serve (`POST /mcp`, bearer `mcp_token`, outside the login).
M8 built: the browser editor (`internal/web/editor.go`, `GET /new`,
`/workflows/<slug>/edit` and `/delete`) over `internal/wfiles` through
`web.Editor`, sharing serve's one store and reloading before the redirect.
M11 built: accounts in `users.yaml` (`internal/users`: PBKDF2 hashes, three
roles, at least one admin), `onq users`, the login by name, `/profile` and
`/users`, and ONE permission table (`internal/web/routes.go`) that states
the least role for every route; a route added without one panics. A run
fired by hand records `fired_by`.
**v0.2.0 is released** (tagged 2026-12-05). `main` requires the `accept` check before a merge.
Skeptic round 1 (2026-12-05): fixed B1–B8 (#34–#41) and bounded webhook overlap, MCP child env test, docs/CLI messages; left CI macOS gating, Pdeathsig, read-only history, and archive README links for maintainers.
Issue #44 (2026-12-09): the pre-release sweep. Open loopback refuses proxied
requests (`localOnly` in `internal/web/auth.go`), poll `key`, MCP sessions that
drain (`internal/mcp`), `retention` and `onq runs prune` (`internal/store/prune.go`).
**v0.3.0 is released** (tagged 2026-12-15): scoped tokens, REST `/api/v1`, 18-tool MCP parity, synchronous webhook responses (`respond: {mode: sync}`), `for_each` with `max_parallel`, and Tauri v2 desktop builds.
Since v0.3.0: Windows runtime hardening and `.zip` release archives (`scripts/build-release.sh`), webhook `dedupe_key`, poll `cursor`, HTTP MCP 401 recovery, `examples/suite/`, `onq healthcheck`, desktop local/remote profile switcher, `steps.<id>.ran`, per-run YAML snapshots, `outbound_policy` and `/metrics`, run search and `--dry-run`, `onq resume` and signed lifecycle notifications, HTTP query/raw/multipart inputs, Settings secrets management, and `git_commit_on_save`.
Last touched 2026-12-21.
`docs/PLAN.md` is a draft: the decisions in its §9 are the maintainers' and are
all made. Issues #1 to #7 are M0 to M6.

## Commands
```bash
CGO_ENABLED=0 go build -o onq ./cmd/onq   # build (pure Go; no cgo)
go test -race ./...                       # tests (the race detector needs cgo, the build does not)
staticcheck ./...                         # lint: go install honnef.co/go/tools/cmd/staticcheck@v0.8.2
bash scripts/accept.sh                    # the acceptance: tests, gofmt, vet, staticcheck, build, goldens, live checks, examples, docs
scripts/build-release.sh 0.1.0            # release archives and checksums.txt into dist/ (what the release workflow runs)
pip install -r docs/requirements.txt && mkdocs build --strict   # the docs site (mkdocs.yml, docs/); the Docs workflow runs this on pull requests
go test ./internal/cli -update            # rewrite testdata/golden/ after a deliberate change to validate, list, runs, show or mcp list output
```

## Pointers
- `docs/PLAN.md` — goal, feature matrix, architecture, contract, milestones, open decisions.
- `docs/FORMAT.md` — the workflow file format, for people and agents. Its
  examples are fixtures; `accept.sh` fails if they drift.
- `docs/DESIGN.md` — how the web UI, the CLI output and the docs look and read:
  words, statuses, colors, type. Read it before anything a user sees.
- `docs/INSTALL.md` and `docs/AGENTS-GUIDE.md` — the install guide and the guide for
  agents that write workflows; `examples/` holds the example workflows. Their
  yaml is checked by `accept.sh`, so change them with the code they describe.
- `mkdocs.yml` — the documentation site built from `docs/` (MkDocs Material). A new
  page needs a `nav` entry; link to files outside `docs/` by their GitHub address.
- `docs/RESEARCH.md` — background, with a list of what was and was not checked.

## Conventions & Gotchas
- Stands alone: it must install and run without any other project.
- Nothing in the build or at runtime may need a paid service.
- Connectors are MCP servers the user already has, plus plain HTTP and shell.
  Do not hand-build a per-service integration.
- No model is required to install or run OnQ. Nothing in v1 calls one; a
  later agent step must be optional and work with whatever the user has.
- Secrets never appear in a workflow file, the run history or a log line. A
  workflow refers to a secret by name.
- Pure Go only (`modernc.org/sqlite`, no CGO) so cross-compiles stay one command.
- A step kind is added by registering it in `internal/steps`; the engine and
  the validator know no kind by name. A new error message changes a golden:
  rerun the `-update` command above and read the diff.
- One milestone = one issue = one branch = one PR = one worker thread in its own worktree.
- The Go module path is `github.com/Lipford-Dutch/onq`; the binary and command
  are `onq`, and the product name in prose is OnQ.
- Commits: `<type>: <description>`. The author is the person who ran the
  session; no tool credits and no co-author trailers.

## Not yet
None of these is ruled out for good.
- A hosted service or billing.
- A connector marketplace or an OAuth broker for third-party services.
