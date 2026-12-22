---
name: skeptic-env
description: "How a skeptical reviewer builds, runs, seeds and attacks OnQ. Read by the skeptic-review skill; not a workflow on its own."
---

# skeptic-env — onq

Self-hosted workflow automation in one Go binary: a workflow is a YAML file
with a trigger (schedule, webhook, poll) and steps (HTTP, shell command, MCP
tool, agent), run by `onq serve` with a web UI, accounts and its own MCP
server. "Done" is every row marked done in `docs/PLAN.md` §3 working, with
`scripts/accept.sh` passing.

## Stack and commands

```bash
CGO_ENABLED=0 go build -o "$SCRATCH/onq" ./cmd/onq    # pure Go; build outside the worktree's tracked files
go test -race ./...
test -z "$(gofmt -l .)" && go vet ./... && staticcheck ./...   # staticcheck v0.8.2, in $(go env GOPATH)/bin
bash scripts/accept.sh                                # tests, lint, build, goldens, live checks, examples, docs
DIST="$SCRATCH/dist" scripts/build-release.sh 0.0.0-review   # six archives (linux, darwin, windows; amd64, arm64) and checksums.txt
docker build -t skeptic-onq .                          # the image; deploy/ has compose and the systemd unit
uvx --with-requirements docs/requirements.txt mkdocs build --strict -d "$(mktemp -d)"
```

Run it by hand on a scratch data folder, never on real data:

```bash
export ONQ_DATA="$(mktemp -d "${TMPDIR:-/tmp}/onq-review.XXXXXX")"
onq init "$ONQ_DATA"                 # a sample workflow
onq validate && onq list && onq run hello
onq serve --listen 127.0.0.1:<a free port>    # triggers, /hooks/, /healthz, the web UI, /mcp
printf '%s' 'a-long-scratch-password' | onq secrets set web_password
onq users add <name>                 # the first account retires the shared password
printf '%s' 'a-token' | onq secrets set mcp_token   # turns POST /mcp on
```

Scratch data: `ONQ_DATA` or `--data <dir>` moves workflows, `config.yaml`,
`secrets`, `users.yaml` and the run history. Unset, `onq` uses
`~/.local/share/onq`: never run it without one of them. Check each flag with
`onq help <command>` rather than trusting this file.

## Platforms

| Platform | Ships | Review on | Notes |
|---|---|---|---|
| Linux | yes (amd64, arm64 archives; Docker; systemd unit) | a Linux machine | |
| macOS | yes (amd64, arm64 archives; the desktop app as a signed, notarized DMG) | a Mac | Build the bundle (`release-desktop.yml` shows the steps; `npx --yes @tauri-apps/cli@2.13.1 build`) and launch THE BUNDLE with `open --env HOME=<scratch>`. Without Screen Recording and Accessibility permission a reviewer cannot screenshot the app or click its menus: verify from the process list, ports, logs and CGWindowList, and list the rest as not run. |
| Windows | yes (amd64, arm64 `.zip`; the desktop installer, signed) | read for it | CI runs a subset of packages; `desktop-ci.yml` runs `cargo test` there |

## What to attack

- **Secrets.** A secret never appears in a workflow file, the run history, a
  log line, an error, the web UI, an MCP answer or a child's environment
  (`ONQ_SECRET_*` is not passed to `command` steps or MCP servers). Try a
  secret echoed by a step, split across output chunks, encoded, in a URL, in a
  redirect, in a failed request's error, and in the agent step's prompt and
  answer.
- **The login and the roles.** One permission table (`internal/web/routes.go`)
  states the least role for every route. Every route as signed out, viewer,
  editor and admin; CSRF on every state change; the lockout policy; the last
  admin; the shared `web_password` before and after the first account; a
  session after its account is removed or demoted; `trust_proxy` and forwarded
  headers; serve beyond loopback with no password.
- **`/mcp`, `/api/v1` and `onq mcp serve`.** Scoped tokens (`onq tokens create`,
  scopes read, run, edit, admin, an optional workflow list) and the legacy
  `mcp_token`, outside the login: every scope against every route and tool, a
  token limited to one workflow against another's runs and events,
  no token, a wrong one, the web password as token, Origin checks, malformed
  JSON-RPC, huge frames, a write of an invalid or hostile workflow file, a
  slug with `..`, running and reading runs.
- **Workflow files.** `internal/wfiles` is the one writer (validated, atomic):
  the browser editor and MCP against a file edited on disk at the same time,
  the stale-file check, delete with runs queued, slugs with odd characters,
  case-only differences, a symlink in the workflows folder, a reload mid-run.
- **The engine and triggers.** Retries, timeouts, `overlap: skip|queue|allow`,
  a full queue (429), a burst of webhooks, cron edges and the clock, a poll
  that returns the same item twice, `serve` killed mid-run and started again
  (left-over running rows), two `serve` on one data folder (the lock).
- **Steps.** `http`: redirects across hosts (followed without the step's
  headers), huge and slow responses, private addresses. `command`: quoting,
  values from a webhook reaching a shell string, output size, a child that
  outlives its timeout. `mcp` and `agent`: a server or CLI that hangs, dies,
  floods output or answers malformed.
- **Webhooks.** `/hooks/` with a bad or missing signature or token, oversized
  and malformed bodies, replay, an unknown slug.
- **The web UI.** No script runs (the CSP forbids it): check the headers; both
  themes; phone width; a workflow or run with hostile text (HTML, long words,
  control characters) rendered escaped.
- **Install and release.** Every command in `README.md`, `docs/INSTALL.md` and
  `docs/AGENTS-GUIDE.md` as typed, in order, from a fresh shell; the archive
  from `build-release.sh` run as the artifact; the Docker image and compose
  file; the systemd unit by reading; `CHANGELOG.md` against what is there;
  every example in `examples/`.
- Standing list for anything that writes files: two processes writing the same
  file at once; a symlink swapped in; names with `..`, a leading dot, a
  trailing space, NFC against NFD; the store deleted or corrupted; a history
  written by v0.1.0 opened by this build.

## Traps

- One trusted owner writes every workflow by design: a `command` step running
  what the file says is the product, not an injection. Values from a trigger
  reaching a shell unquoted without the author asking for it is a bug.
- `web_password` is read at start, not hot-reloaded, and documented so.
- With no `mcp_token` set, `/mcp` answers 404 on purpose.
- Deleting a workflow leaves its queued runs to finish; the page says so.
- `ONQ_TEST_CLOCK` is honored only by a binary built with `-tags onq_test_clock`; a release build ignores it.
- The Docker image has a health check (`onq healthcheck`). No Homebrew formula and
  no image in a registry, by design.
- A re-run from a stored payload is refused when a step would read a value the
  history did not keep (a masked header, a redacted secret); that is the rule,
  not a bug. A masked header no step reads must still re-run.
- A cancelled run is `cancelled`, runs no `on_failure` and is not a failure.
- The desktop app's local server listens on a new loopback port at each launch
  with no login, by design; a system quit ends the app at once and the server
  drains on its own.
- `default_profile` applies only to commands that can work remotely; `--data`
  always means local.
- Editing is a text box, not a visual editor; Save refuses invalid text.

## Earlier rounds

- 2026-12-03, a three-model read of main before v0.1.0 (not a run of the
  app); its fixes are on main. No skeptic round has run on v0.1 or v0.2.
- 2026-12-05, main at 75f2dc9, worklog/reports/onq-review-2026-12-05.md, issues #34 to #41.
- 2026-12-21, main at 1e8c527, a whole-app review (worklog/reports/onq-review-2026-12-21.md) and its fix round, issues #67 to #74.
- 2026-12-21, main at ba2f3ff, round 2 on Linux and macOS (the desktop bundle launched for the first time), worklog/reports/onq-review-2026-12-21-r2.md, issues #85 to #95.
