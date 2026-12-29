# OnQ — Build Plan

Status: **draft**; M0 to M6 are built (2026-11-30), so v1 is complete and released as v0.1.0 (2026-12-03):
the workflow format, run history, retries, secrets, triggers and `serve` are fixed in `docs/FORMAT.md`. M5's web UI
is mounted on `serve`. Written from the research in
`docs/RESEARCH.md`, which says what was checked and what was not. The decisions in §9
are made.
`docs/DESIGN.md` sets how the web UI, the CLI output and the docs look and read.

## 1. Goal

One Go binary that runs workflows on your own machine or server. A workflow is a
file with one trigger and a list of steps; OnQ fires it, runs the steps in order,
passes values between them, retries what fails and keeps a history of every run.
It is for a person or small team who wants Zapier's "when this happens, do that"
without the subscription, and without n8n's learning curve: the file format is
simple enough that an agent can write a working workflow from a sentence. It stands
alone and needs no other project. v1 is done when every row marked **v1** in
§3 works on Linux and macOS and `scripts/accept.sh` passes from a clean clone.

## 2. Inspirations and what to skip

From `docs/RESEARCH.md`. One maintainer used n8n for about a year and found it difficult.
n8n's own licence file confirms it is under the Sustainable Use License, which is
source-available and not open source. Other licences below are unchecked.

| Source | Copy | Skip |
|---|---|---|
| n8n | An MCP tool as an ordinary step, with no model involved | The visual canvas as the source of truth; "items" passed between nodes; its licence |
| Activepieces | The same plain "call tool" step on an MCP server | Visual builder; split open and enterprise code |
| Kestra | YAML flows with explicit, named step outputs | Nested templating and filters; a JVM and Postgres to run |
| GitHub Actions | A format people and agents already know how to read | Values that exist in some places and not others; silent type coercion; shell and expression syntax mixed in one string |
| Home Assistant | Trigger, condition, action as the three ideas | Singular and plural spellings of the same key; templates allowed in some fields only |
| Huginn, Node-RED, Windmill, Automatisch | Nothing specific yet | Visual-first or code-first; none is file-first |

Rules this gives the format (M1):
- One expression language, usable in every field that takes a value, with the same
  names available everywhere.
- A step's output is referred to by the step's name; nothing is passed implicitly.
- No silent type changes: comparing text to a number is a validation error.
- One spelling for each key.

## 3. Feature matrix

**v1** = in scope now; **v1, done** = built and passing `scripts/accept.sh` (all of them, as of M6). **v0.2** = in scope for the second version (§11). **Later** = after that. **Drop** = deliberately never.

| # | Feature | Decision | Milestone | Notes |
|---|---|---|---|---|
| 1 | Workflow files: one trigger, ordered steps, inputs taken from the trigger and earlier steps | v1, done | M1 | One file per workflow in the data folder |
| 2 | `validate`: every error named with file, step and field | v1, done | M1 | What lets an agent fix its own workflow. Error shape in DESIGN §2 |
| 3 | Steps: HTTP request, shell command | v1, done | M1 | |
| 4 | Conditions: skip a step or stop the run on an expression | v1, done | M1 | |
| 5 | `run`: fire a workflow by hand with a sample payload | v1, done | M1 | |
| 6 | Run history in SQLite: each step's input, output, duration and error | v1, done | M2 | |
| 7 | Retries with backoff, per-step timeout, re-run a failed run | v1, done | M2 | |
| 8 | Secrets by name, from a file or the environment; redacted in history and logs | v1, done | M2 | |
| 9 | Triggers: schedule (cron), webhook, HTTP poll for new items | v1, done | M3 | `serve` runs them |
| 10 | No overlapping runs of one workflow unless it asks for them | v1, done | M3 | `overlap: skip \| queue \| allow`. A schedule skips by default; a webhook or a poll queues, so no event is lost |
| 11 | Step: call a tool on an MCP server (stdio or HTTP) | v1, done | M4 | The connector story. Servers in `config.yaml`; `onq mcp list` |
| 12 | Web UI: workflows, runs, a run's steps, re-run | v1, done | M5 | Read-mostly; editing stays in files. Looks as DESIGN sets; stylesheet and fonts embedded, no outside requests. Differs from the draft: a workflow can also be fired by hand from its page, and beyond loopback a login is required (§9.10) |
| 13 | Release binaries, Dockerfile, systemd unit, install docs, example workflows | v1, done | M6 | Built (2026-11-30). Differs from the draft: archives are `.tar.gz` for Linux and macOS only, built by `scripts/build-release.sh`; the Docker image has no shell, so `command` steps need `--build-arg RUNTIME=alpine:3.22`; the systemd unit leaves out `ProtectSystem=strict` and `MemoryDenyWriteExecute`, which break command steps |
| 14 | Agent step: hand a prompt and the run's data to a model or an agent CLI the user already has | v0.2, done | M10 | Optional, never required; see §9 and §11.5 |
| 15 | Own MCP server so an agent can list, validate, write, run and read runs | v0.2, done | M9 | Over stdio and on `serve`; §11.4 |
| 16 | Loops over a list | v0.3, done | | `for_each` on one step with bounded `max_parallel`; a failed loop keeps the finished items. Parallel branches stay Later |
| 17 | Triggers: new mail (IMAP), file change, RSS | Later | | Poll covers RSS crudely in v1 |
| 18 | Visual editor | Later | | The thing that made n8n hard; files first. v0.2 edits the file's text (row 24) |
| 19 | Several users and permissions | v0.2, done | M11 | Accounts in `users.yaml`, three roles; §11.6 |
| 20 | Hand-built integration per service | Drop | | MCP servers and HTTP cover it |
| 21 | OAuth broker for third-party services | Drop | | Needs registered apps per service |
| 22 | Hosted service, billing, marketplace | Later | | Not part of the first version |
| 23 | Web UI shell: choose light or dark, a link to the docs, a settings page | v0.2, done | M7 | §11.2 |
| 24 | Create, edit, check and delete a workflow in the browser, as text | v0.2, done | M8 | §11.3 |

## 4. Architecture

```
cmd/onq/           main: wires the process to internal/cli
internal/cli/         command dispatch, global flags, usage text; one file per command
internal/exit/        the exit codes of §6, as named constants
internal/out/         CLI output: status words and color rules (DESIGN §7)
internal/config/      config.yaml in the data folder, loaded strictly
internal/workflow/    file format, parsing, validation, expressions
internal/engine/      runs one workflow: steps, conditions, retries, timeouts
internal/steps/       the step kind registry: http, command, stop, mcp
internal/mcp/         MCP client: the Manager that starts, reuses and stops servers
internal/mcp/mcpfake/ a fake MCP server for tests (fakemcp serves it over stdio)
internal/triggers/    schedule, webhook, poll, overlap and reload: what `serve` runs
internal/store/       SQLite: runs, step results, poll cursors
internal/secrets/     named secrets (a Store interface) and redaction
internal/web/         HTTP handlers and templates
internal/wfiles/      reads and writes workflow files: validated, atomic (v0.2)
internal/mcpserver/   OnQ's own MCP server: the tools, stdio and HTTP (v0.2)
internal/users/        accounts in users.yaml: hashes, roles, the live reload (v0.2)
internal/lockout/     the wrong-password policy, shared by the login and /mcp (v0.2)
internal/web/static/  onq.css and fonts, embedded with embed.FS
testdata/             fixture workflows and goldens
examples/             example workflows, each checked by scripts/accept.sh
deploy/               the systemd unit and the Compose file (the Dockerfile is at the root)
scripts/              accept.sh, and build-release.sh that the release workflow runs
```

Rules:
- Workflow files are the source of truth for what runs. The database holds history
  and cursors only; deleting it loses the past, never a workflow.
- `internal/engine` knows nothing about triggers. A trigger produces a payload and
  asks the engine to run; `run` from the CLI does the same thing.
- `internal/store` alone imports `database/sql`.
- Step kinds are a registry in `internal/steps`: each checks its own config,
  declares its outputs and runs. The engine and the validator know no kind by
  name; M4 adds `mcp` by registering it. A kind that must also check a step
  against what lies outside the file implements `steps.Linker`, which
  `workflow.Link` calls; `mcp` uses it to check its server against
  `config.yaml` and, with `validate --online`, against the live server.
- What a kind needs at run time from outside the file travels in the run's
  context: the `mcp` kind finds the `mcp.Manager` there, so the engine
  passes it along without knowing it exists.
- The engine reports through a `Recorder` interface (run started, step attempt
  finished, run finished) and reads time through a `Clock`; `internal/store`
  stores history by implementing the recorder. M2 added `Sleep` to `Clock`
  so the wait between retries goes through it and tests spend no real time.
- Every value written to history or a log passes through redaction first.

### Dependencies and why

Pinned in M0 (2026-11-30): each module marked "pinned" is in `go.mod`, and a test
imports it and builds with `CGO_ENABLED=0`, so `go mod tidy` keeps it. The rest are
still proposals. Only the tests need cgo, for `-race`.

| Module | Why |
|---|---|
| `modernc.org/sqlite` (pinned v1.63.0) | SQLite without CGO, so one command cross-compiles |
| `go.yaml.in/yaml/v4` (pinned v4.0.0) | Workflow files. `gopkg.in/yaml.v3` was the first choice but its repository is archived |
| `github.com/modelcontextprotocol/go-sdk` (pinned v1.8.0) | MCP client for tool steps. The official SDK, import path `github.com/modelcontextprotocol/go-sdk/mcp`. Checked in M4 (2026-11-30): see below |
| No cron module, decided on 2026-11-30 (M3) | `internal/workflow/cron.go` parses the five fields into bit sets and finds the next time in a zone with the standard library, in about 150 lines. `robfig/cron` has had no commits since 2024 and `netresearch/go-cron` is small; the format needs only numbers, ranges, lists and steps, and the daylight-saving rules OnQ wants (skip a time that does not exist, fire once for one that happens twice) are easier to state and test in code we own |
| `cel.dev/cel-go` (pinned v0.33.4) | Expressions and conditions. CEL is built to evaluate input it does not trust and always terminates. The import path is `cel.dev/cel-go`, not `github.com/google/cel-go`: that path stops at v0.32.0 and its `go.mod` declares the new one, so `go get` refuses it |

The MCP SDK, checked in M4 (2026-11-30) at v1.8.0, the current release:

- It works as a client over stdio and over streamable HTTP, and builds with
  `CGO_ENABLED=0`. The tests run both against a fake server built from the
  same SDK (`internal/mcp/mcpfake`).
- It adds about 3 MB to the binary and these modules to the build:
  `google/jsonschema-go`, `segmentio/encoding` and `segmentio/asm`,
  `yosida95/uritemplate/v3`, `golang.org/x/oauth2`, `golang.org/x/time` and
  `golang.org/x/sync`. All are pure Go.
- Its `CommandTransport` starts a stdio server but signals only that one
  process and waits 5 seconds before SIGTERM. OnQ starts the process itself,
  in its own process group, and gives the SDK the pipes (`IOTransport`), so a
  server and anything it started are stopped together, as `command` steps are.
  On Unix the server leads the group and a guard joins it, a copy of onq that
  kills the group when onq ends in any way and is replaced when it is lost
  itself; on Windows a job object does that. The guard reaches only its group:
  a program that moves to another group or session outlives onq, and so does a
  server while it has no guard.
- v1.8.0 speaks the 2026-07-28 protocol first: a client opens with
  `server/discover` and falls back to `initialize` for older servers. Over
  streamable HTTP it sends both to a v1.8.0 server. The fake counts
  `server/discover` to count connections.
- `ClientSession.Close` waits for calls in flight, so OnQ bounds it and kills
  a stdio server that does not stop.

HTTP, templates and process execution use the standard library. The binary
embeds `time/tzdata` (standard library, about 450 KB) so a schedule's time
zone resolves on a machine with no zoneinfo database, such as a scratch
container.

Two bundled assets that are not Go modules, both embedded in M5:
- The Geist and Geist Mono fonts (SIL Open Font License), from v1.9.2,
  variable weight, Latin subset, in `internal/web/static/fonts/`.
- A subset of the Lucide icons, 0.460.0 (ISC), in
  `internal/web/static/icons/`, rendered inline in the pages.

Each licence text ships beside its files and in the release archives. The web UI uses the standard library only: `html/template`,
`embed` and `http.CrossOriginProtection`.

## 5. Data model

- **Workflow**: identified by its file name slug (`new-lead-to-crm.yaml`).
- **Run**: integer id, workflow slug, trigger kind (`schedule`, `webhook`,
  `poll` or `manual`), started, finished, status (`running`, `ok`, `failed`,
  `skipped`), the redacted trigger payload, the error, the run it re-ran if
  any, and the id of the process running it.
- **Step result**: one row per attempt: run id, step name and kind, status,
  attempt number and the most attempts allowed, whether it stopped the run,
  started, duration, redacted input and output, error.
- **Cursor**: per workflow slug, when its first poll happened, and the
  hashes of the items its polls have seen (the newest 1,000, or every item
  of the latest response when it held more).

The workflow file format is fixed in `docs/FORMAT.md` (M1).

## 6. CLI and HTTP contract

```
onq serve [--listen <addr>]     run triggers and the web UI
onq init <dir>                  create a data folder with a sample workflow
onq validate [<workflow>] [--online]   check one or every workflow; --online asks MCP servers
onq list [--json]               list workflows and their triggers
onq run <workflow> [--payload <file>]   fire by hand
onq runs [<workflow>] [--json]  list runs
onq runs prune [--older-than <age>] [--keep <n>]   delete old runs
onq show <run-id> [--json]      one run and its steps
onq rerun <run-id>
onq secrets set|list|rm <name>
onq users add|list|rm|passwd|role   accounts for the web UI (v0.2)
onq mcp list [<server>] [--json]   MCP servers in config.yaml, or one server's tools
onq agents list [--json]        the agents in config.yaml (v0.2)
onq mcp serve                   OnQ as an MCP server over stdio (v0.2)
onq healthcheck [--listen <addr> | --url <server-url>]   exit 0 when serve's /healthz answers ok (the Docker HEALTHCHECK)
onq version

POST /hooks/<path>                 webhook trigger (outside the login and the form checks)
GET  /healthz                      (outside the login)
POST /mcp                          OnQ as an MCP server; bearer mcp_token, outside the login (v0.2)
GET  /                             workflows, their triggers and last runs
GET  /workflows/<slug>             one workflow, its recent runs, the form to fire it
POST /workflows/<slug>/run         fire by hand with a pasted JSON payload
GET  /new, POST /workflows         create a workflow from text (v0.2)
GET, POST /workflows/<slug>/edit   check or save a workflow's text (v0.2)
GET, POST /workflows/<slug>/delete ask, then remove the file; its runs stay (v0.2)
GET  /runs                         runs, newest first; ?status=, ?workflow=, ?before=<id>
GET  /runs/<id>                    one run and its steps
POST /runs/<id>/rerun              a new run with the stored payload
GET  /settings                      read-only: how this OnQ is set up (v0.2)
POST /theme                        choose light, dark or system, then back to the page (v0.2)
GET  /static/<hash>/<file>         the stylesheet, fonts and icons, cached for a year
GET  /login, POST /login           the login form, when web_password is set
POST /logout
GET, POST /profile; POST /profile/password   your display name and password (v0.2)
GET, POST /users and /users/<name>/role|password|remove   accounts, admin only (v0.2)
```

Every POST but `/hooks/` needs the form's token and a same-origin request.

Exit codes: 0 ok, 1 error, 2 usage, 3 not found, 4 validation failed, 5 run failed or cancelled,
6 a remote run still going when `--timeout` ended, 130 interrupted while waiting (the run continues).
Global flags: `--data <dir>`, `--json`. Every time in `--json` output is RFC 3339
in UTC (`2026-11-30T09:01:02Z`); text output shows local time as DESIGN §2 does. Config precedence: flag > env > file > default.
Output follows DESIGN §2 and §7: the four status words, absolute times, short
durations, and color only on a terminal, never with `NO_COLOR` or `--json`.

## 7. Milestones

Each milestone is one GitHub issue, one branch, one PR, one worker thread in its own
worktree. `Depends on` tells the orchestrator which milestones can run in parallel.

| M | Deliverable | Depends on | Done when |
|---|---|---|---|
| M0 | Scaffold, CI on Linux and macOS, fixture workflows, `scripts/accept.sh` passing | – | `accept.sh` passes with `onq version` |
| M1 | Workflow format, validation, engine, HTTP and command steps, `run` | M0 | §3 rows 1–5 |
| M2 | Run history, retries, secrets | M1 | §3 rows 6–8 |
| M3 | Triggers and `serve` | M2 | §3 rows 9–10 |
| M4 | MCP tool step | M1 | §3 row 11 |
| M5 | Web UI, built to `docs/DESIGN.md` | M2 | §3 row 12 |
| M6 | Packaging, docs, example workflows | M3, M4, M5 | §3 row 13 |

M4 can run beside M2 and M3; M5 beside M3. Each milestone is a GitHub issue: M0 is
#1 through M6 is #7.

## 8. Acceptance

`scripts/accept.sh` is the acceptance. It runs the gate (tests with the race
detector, gofmt, vet, staticcheck), builds, seeds a scratch data folder from
`testdata/`, diffs each read command's `--json` against `testdata/golden/`, then the
live checks goldens cannot express: an invalid workflow exits 4 and names the step,
a failing step retries the set number of times and the run exits 5, a secret never
appears in `show` output, and a webhook posted to a running `serve` produces a run.
HTTP and MCP steps are tested against local fakes started by the script; no test
reaches the internet.

## 9. Decisions

The maintainers' decisions. None is open.

1. **File format: YAML, decided on 2026-11-30.** YAML as drafted, because nested steps read naturally and it is
   what people expect from workflow tools. TOML matches `penciled` but handles
   nested lists of steps badly. Research supports YAML with a deliberately small
   schema; the rules in §2 are what keep it from becoming the thing people
   complain about in the others.
2. **Agent step: decided on 2026-11-28.** OnQ must never force anyone
   to run a local model. v1 has no model in it at all. If an agent step is added
   later it is optional, and it points at whatever the user already has: any
   OpenAI-compatible endpoint or an installed agent CLI.
3. **Trust model: one trusted owner writes every workflow in v1, decided on
   2026-11-30.** Command steps run anything, as the user OnQ runs as.
   Sandboxing is Later.
4. **Licence: MIT, decided on 2026-11-28.** Nothing is restricted that does not
   have to be.
5. **Visibility: public, decided on 2026-11-30.** The repo lives at
   `github.com/Lipford-Dutch/onq`, which is also the Go module path.

6. **Workflow format details, decided on 2026-11-30** (M1, within the rules of §2):
   - Each trigger is a map, never a shorthand string: `webhook: {path, secret}`,
     `schedule: {cron, timezone}`, `poll: {url, headers, every, items, key}`. In
     `on`, only `poll.url` and `poll.headers` may use an expression (secrets
     only), `poll.items` (the name `response` only) and `poll.key` (`item` only).
   - Stopping a run early is a step kind, `stop: <reason>`, combined with `if`.
     It sits in the registry like any kind; the engine sees only the
     `steps.ErrStop` it returns.
   - A run is `skipped` when no step did any work: every step was skipped by
     its `if`, or a `stop` step ended the run before any other step ran.
   - Accepting a failure is one key in both kinds: `allow_failure: true` (an
     `http` status outside 2xx, a `command` exit code other than 0).
   - `command` takes `argv` (a list, no shell) or `shell` (one line for
     `/bin/sh -c`), never both. It does not inherit `ONQ_SECRET_*` variables.
   - Response and output caps: 10 MiB for an `http` body, 1 MiB for each of
     `stdout` and `stderr`; going over fails the step rather than truncating.
   - Validation errors print as DESIGN §2 with the line added at the end:
     `file: step "x": field: message (line N)`. The field is the full path in
     the step (`http.url`, `command.argv[1]`), not the last key alone.
   - A redacted value prints as `•••• ${secrets.<name>}`.
   - Expressions are limited by CEL's cost limit (1,000,000) and a size limit
     of 4096 characters, so none can hang a run.

7. **History, retries and secrets, decided on 2026-11-30** (M2):
   - Backoff is one key, `retry.backoff: fixed | exponential`, with
     `retry.max_delay` (default 5m) capping exponential waits. A step's
     `timeout` applies to each attempt and defaults to 10m.
   - Only a failure of the step itself is retried; an `if` or an expression
     that fails is not, since it would fail the same way again.
   - Secrets come from `<data>/secrets` (JSON, mode 0600, owned by the user,
     else refused) and from `ONQ_SECRET_*`; the environment wins, as in the
     config precedence of §6. Secrets shorter than 8 characters are refused
     by `secrets set` and ignored with a warning from the environment.
   - Redaction finds a value as written, URL-escaped, JSON-escaped and
     inside base64 at any alignment; FORMAT.md lists what it does not find.
   - History cuts each text at 64 KiB and each value at 1 MiB of JSON,
     after redaction, with a note of the original size.
   - A run left `running` by a process that no longer exists is marked
     `failed` when the history is next opened; each run stores its pid.
   - `rerun` uses the stored, redacted payload and the workflow file as it
     is now; the new run records the run it re-ran.
   - History goldens use a fixed test clock, set by a variable that only
     the tests and `scripts/accept.sh` set, so goldens need no normalising
     and retry waits take no real time.

8. **MCP step details, decided on 2026-11-30** (M4, the simpler reading where
   the issue left a choice):
   - Servers live in `config.yaml` under `mcp_servers`, each with `command`
     (plus optional `env` and `dir`) for stdio or `url` (plus optional
     `headers`) for streamable HTTP. Values may use `${secrets.<name>}` and
     nothing else. Unknown keys are errors.
   - An `mcp` step's `server` and `tool` are written out, never expressions,
     so `validate` can check them. `arguments` may hold any expressions.
   - Outputs: `content` (as returned), `text` (text items joined with
     newlines), `structured` (null when absent) and `is_error`. A result
     marked as an error fails the step with the tool's text.
   - A server must finish starting within 30 seconds. One that exits is
     started again on the next call. When a step is stopped while it waits
     on a stdio server, that server is stopped too, and started again by the
     next step that needs it.
   - A stdio server does not inherit the `ONQ_SECRET_*` variables, as a
     `command` step does not.
   - `validate` checks the server is configured and its secrets defined;
     `--online` also checks the tool and the top-level arguments: required,
     unknown when the schema sets `additionalProperties: false`, and types
     known before a run.

9. **Triggers and serve, decided on 2026-11-30** (M3, the simpler reading
   where the issue left a choice):
   - `serve` listens on `listen` from `config.yaml`, default
     `127.0.0.1:8377`, overridden by `--listen`. One `serve` owns a data
     folder through a locked `serve.lock`; a second refuses and names the
     first's pid. `onq run` beside it is allowed.
   - Overlap is one workflow-level key, `overlap: skip | queue | allow`.
     Changed in review on 2026-11-30: the default depends on the trigger. A
     schedule defaults to `skip` (its next tick comes anyway); a webhook or
     a poll defaults to `queue`, since skipping lost events (two form posts
     in the same second lost one, and a skipped poll item never came back).
     A queue holds `max_queue` (config, default 100) per workflow. When a
     firing cannot run: a schedule's is stored as a `skipped` run with the
     reason; a webhook with `overlap: skip` is stored as `skipped` and
     answered 202 `"skipped"`, and one past a full queue is answered 429
     with `Retry-After` and nothing stored, so no request can fill the
     history; a poll item is neither fired nor marked seen, so the next poll
     offers it again.
   - `catch_up: true` (schedule only) fires one run on start for the first
     time missed since the last scheduled run; by default nothing is replayed.
   - A webhook secret travels as-is in the `X-OnQ-Secret` header by default,
     compared in constant time. **Reversed on 2026-12-09 (issue #45):**
     workflows may also set a `signature:` block on `on.webhook` to verify
     signed payloads (`hmac-sha256` with configurable header/prefix/encoding,
     or `standard-webhooks` with `webhook-id`/`webhook-timestamp`/`webhook-signature`
     and replay tolerance) over the raw request bytes, alongside
     `trigger.raw_body`. `authorization`, `proxy-authorization`, `cookie`,
     `x-onq-secret` and configured signature headers are dropped from the
     stored payload. Bodies are capped at 1 MiB (413). A webhook hitting a
     paused (`enabled: false`) workflow returns `503 Service Unavailable`.
   - A webhook answers 202 with `{"run_id", "status"}` at once, `status`
     being `running`, `queued` or `skipped`: the run is stored as `running`
     when it fires, so a queued firing has its id too.
   - A poll item is "seen" by the SHA-256 of its JSON with sorted keys, or
     since #44 of what the workflow's `key` expression gives for it. The first poll records and fires nothing. An item is
     marked seen only once its run is fired.
   - Schedule days follow cron: when day of month and day of week are both
     set, either matches. A time a daylight-saving change skips does not
     fire; one it repeats fires once, the first time.
   - Reload polls the workflows folder (and the secrets file) every 2
     seconds by size and modification time; no file-watching dependency.
     `config.yaml` is read at start only.
   - `max_runs` (default 8) bounds runs executing at once; `shutdown_grace`
     (default 30s) is how long running steps get on SIGINT or SIGTERM
     before they are cancelled and recorded `failed`.
   - Logs are `time=... event=... key=value` lines on stderr, redacted, with
     no payload body. Runs started by `serve` use the engine and recorder
     `onq run` uses, and one `mcp.Manager` for the whole process.

10. **Web UI, decided on 2026-11-30** (M5):
   - `internal/web` is one constructor, `web.New`, that takes the history,
     the workflow files, a runner, the redactor and a clock through small
     interfaces and returns an `http.Handler`; `serve` mounts it beside
     `/hooks/` and `/healthz`. `web.Folder` implements the interfaces over a
     data folder, starting runs the way `onq run` and `onq rerun` do.
   - Times and durations come from `internal/out` (`out.Time`,
     `out.Duration`), shared with the CLI, so both say the same thing.
   - Every value shown passes through the redactor again, though history is
     stored redacted: a workflow file or an older history may hold a value
     that was not a secret when it was written.
   - State changes are POST forms with a same-origin check
     (`http.CrossOriginProtection`) and a double-submit token cookie
     (`HttpOnly`, `SameSite=Lax`, so a link from another site does not
     replace it under open forms); neither needs JavaScript. Every response
     carries a Content-Security-Policy that allows this origin's stylesheet
     and fonts and nothing else, and no script.
   - Static files are served under a hash of their content, cached for a year.
   - A run fired by hand from the page has the trigger kind `manual`, as
     from the CLI.
   - Under `serve` the UI reads what `serve` has loaded (`web.Served`) and
     fires by hand and re-runs through serve's runner, as trigger kind
     `manual`, so `max_runs`, the overlap rule, shutdown and logging apply.
     A busy workflow with `overlap: skip` stores the firing as a skipped run
     with the reason, as a schedule does. `web.Folder` stays for the
     development server only.
   - Access (changed in M6 review on 2026-11-30): with `web_password` set,
     every page but `/hooks/`, `/healthz`, `/login` and the static files
     wants a login, on any address, loopback included, because a tunnel or a
     same-machine proxy reaches loopback for the whole internet. With no
     password the UI is open only when `serve` is bound to loopback and
     `trust_proxy` is off; bound beyond loopback, or with `trust_proxy`,
     `serve` refuses to start. The `listening` log line says `web=password`
     or `web=open-loopback`. Sessions are in memory (a random 32-byte token, 30 days,
     ended by Log out or a restart). After 5 wrong passwords from one
     address each try waits 1s, doubling, at most 5 minutes, so the right
     password is never locked out for good. `trust_proxy: true` in
     `config.yaml` takes `X-Forwarded-Proto` (for the cookies' `Secure`) and
     `X-Forwarded-For` (for counting wrong passwords; its last entry, the
     one the proxy wrote) from a proxy in front.
   - The pages use the maintainers' delivered components and assets: the
     component stylesheet, the Lucide icons inline, the logo mark in the
     header and the app icon as favicon. Light and dark follow the system;
     no manual switch. Recorded in DESIGN §9.

11. **Packaging, decided on 2026-11-30** (M6, the simpler reading where the
    issue left a choice):
    - A release is built by `scripts/build-release.sh <version>`, which the
      release workflow and `accept.sh` both run. The version is the tag
      without its `v`, so `onq version` prints `onq 0.1.0` and the archive is
      `onq_0.1.0_linux_amd64.tar.gz` holding one folder with the binary,
      `LICENSE`, `README.md` and `licenses/` (the Geist fonts' OFL and the
      Lucide icons' ISC text). `go install ...@v0.1.0` prints the same.
    - The release workflow runs on a `v*` tag, runs `accept.sh` on Linux and
      macOS first, uses only `actions/*` actions pinned by commit and the `gh`
      CLI, and has write permission only in the job that creates the release.
      A tag with a `-` in it is a pre-release. The maintainers tag; nothing
      else does.
    - The Docker image is distroless static with CA certificates and time
      zone data, as a non-root user, and holds only `onq`. So `command` steps
      find no programs in it: the final base is a build argument
      (`--build-arg RUNTIME=alpine:3.22`) for those who need them. It listens
      on `0.0.0.0`, so it needs the web password (§9.10), which Compose reads
      from `deploy/onq.env`, never from the image or the Compose file.
    - The systemd unit runs as a dedicated user with `StateDirectory` and
      leaves out `ProtectSystem=strict` and `MemoryDenyWriteExecute`, which
      break programs that write outside the data folder or use a JIT.
    - Each example opens with `Needs:` and `Try it:` comment lines; the ones
      that need nothing but OnQ are run by `accept.sh` with that exact
      command. Every yaml block in the install guide, the guide for agents
      and the README follows a marker that says which check it gets.
    - The install guide's recipe for the internet is: set `web_password`,
      keep `listen: 127.0.0.1:8377`, set `trust_proxy: true`, point the proxy
      or tunnel at it. Passing only `/hooks/` through stays as the option
      for no web UI on the internet at all.

## 10. Process

- One milestone = one issue = one branch = one draft PR. The reviewer reads the
  full diff and reruns `scripts/accept.sh` before the squash merge.
- Before the tag: a review of main from a fresh session on each platform that
  tries to break it; one labelled issue per confirmed bug.
- Tracking: GitHub issues are the truth.

## 11. v0.2

Asked for by Keith on 2026-12-03 after trying v0.1.0: the web UI should be
somewhere a person can work, an agent should be able to take part, and more
than one person should be able to log in. Five milestones, M7 to M11. The
rules of §4 still hold except where this section says otherwise.

### 11.1 What v0.2 changes in the rules

- The web UI is no longer read-mostly: a workflow can be created, edited and
  deleted in the browser. The file is still the truth; the browser edits the
  file's text and nothing else holds a workflow.
- Light and dark can be chosen, not only followed from the system.
- The page still runs no script. The Content-Security-Policy of v0.1 stays
  exactly as it is; every new control is a link or a form.
- §9.3 becomes: everyone with the editor or admin role is trusted with the
  machine, because a command step runs anything.
- The database still holds history and cursors only. Accounts live in a
  file, `users.yaml`, beside `secrets`.

### 11.2 M7: the shell of the web UI

- **Theme.** Three choices: system, light, dark. The choice is a cookie,
  `onq_theme` (`light` or `dark`; no cookie means system), set by
  `POST /theme` and read by the server, which writes `data-theme` on
  `<html>`. The stylesheet's dark values apply under
  `:root[data-theme="dark"]`, and under the `prefers-color-scheme: dark`
  media query only when `data-theme` is absent. The control is one small
  form in the header and it returns to the page it was on (a same-origin
  path only). The login page honors the cookie.
- **Docs link.** `Docs` in the main navigation opens the documentation in a
  new tab. The address is `docs_url` in `config.yaml`; unset, it is
  `https://lipfordutch.com/onq/docs/`.
- **Settings page.** `GET /settings`, read-only: the version, the data
  folder, the address serve listens on, `max_runs`, `max_queue`,
  `shutdown_grace`, `trust_proxy`, how the UI is protected, the docs
  address, each MCP server (name, transport, and its command or address with
  every secret shown as its name), and the names of the secrets (never a
  value). It says which file to edit to change each thing.
- The header becomes: mark, Workflows, Runs, Settings, Docs, then the theme
  control and Log out. The data folder moves to the settings page.

### 11.3 M8: workflows in the browser

- A plain `<textarea>` over the file's text. No visual editor (row 18).
- `GET /new` and `POST /workflows`: a name (which becomes the
  file name, `<slug>.yaml`, by the slug rules the format already has) and
  the text, starting from the sample `onq init` writes. The form is not at
  `/workflows/new`, so no workflow name is reserved.
- `GET /workflows/<slug>/edit` and `POST /workflows/<slug>/edit`. Two
  buttons: **Check** validates and shows the errors `onq validate` would
  print, with their lines, and keeps the text; **Save** does the same and
  writes the file only when it is valid. A file that is already invalid on
  disk opens for editing like any other.
- A save carries the hash of the text the form was opened with. If the file
  on disk has changed since, nothing is written and the page says so and
  shows the text on disk.
- `GET /workflows/<slug>/delete` asks; `POST /workflows/<slug>/delete`
  removes the file. Its runs stay in the history.
- Files are written through `internal/wfiles` (built in M9): validate,
  write to a temporary file in the same folder, rename. After a save or a
  delete serve loads the change before the next page is shown.
- The settings page gains the agents of M10.

### 11.4 M9: OnQ as an MCP server

- New package `internal/wfiles`: read, create, save and delete workflow
  files by slug, with validation and an atomic write, and a hash of the text
  for the changed-since check. M8 and the MCP server both use it.
- Tools: `list_workflows`, `read_workflow`, `validate_workflow` (text in,
  errors out; nothing written), `write_workflow` (create or replace; refused
  when invalid), `delete_workflow`, `run_workflow` (payload optional;
  returns the run id), `list_runs`, `read_run`, `rerun`. Every result is
  redacted as the CLI's is.
- `onq mcp serve`: the server over stdio against the data folder, for an
  agent on the same machine. It follows the rules `onq run` follows when
  `serve` is also running.
- `POST /mcp` on `serve`: the same tools over streamable HTTP, when the
  secret `mcp_token` is set; without it the path is not found. The request
  carries `Authorization: Bearer <token>`, compared in constant time; wrong
  tokens are slowed by address as wrong passwords are. Like `/hooks/` it is
  outside the login and the form checks. Runs it starts go through serve's
  runner and are stored with the trigger `mcp`.
- Built on `github.com/modelcontextprotocol/go-sdk`, already a dependency
  for the client.

### 11.5 M10: the agent step

- A step kind `agent`, registered like any other. `agents` in `config.yaml`
  names what the user already has; each is one of:
  - `command`: a list, the program and its arguments. The prompt goes to its
    standard input and its standard output is the answer.
  - `url`, `model` and optional `api_key` (a secret by name): an
    OpenAI-compatible chat completions endpoint.
- The step: `agent: {use: <name>, prompt: <text>, input: <any value>,
  json: <bool>}`. `input`, when given, is appended to the prompt as JSON.
  Outputs: `text`, and `json` when `json: true` (the answer must then parse
  as JSON or the step fails).
- `validate` refuses a step whose agent is not in `config.yaml`, naming the
  ones that are. No agent is configured by default and nothing else in OnQ
  needs one.
- `onq agents list [--json]`.
- The step's default timeout is five minutes. Prompts, answers and errors
  pass through redaction like any step's input and output.

### 11.6 M11: accounts and roles

- `users.yaml` in the data folder, refused when other users can read it,
  written atomically, loaded again when it changes. Each account: `name`
  (what is typed at login; lower case letters, digits, `-`, `_`), `display`,
  `role`, `password` (a PBKDF2-HMAC-SHA256 hash from the standard library
  with its own salt and iteration count in the string; no new dependency).
- Roles: **viewer** reads workflows and runs. **editor** also fires and
  re-runs, and creates, edits and deletes workflows. **admin** also sees the
  settings page and manages accounts.
- With no account, v0.1 behavior is unchanged: `web_password` is one shared
  login with the admin role, and an open loopback UI has the admin role.
  Once one account exists, `web_password` no longer logs anyone in, every
  address needs a login, and `serve` starts beyond loopback with either.
- CLI: `onq users add <name> [--role r] [--display d]`, `list [--json]`,
  `rm <name>`, `passwd <name>`, `role <name> <role>`. A password is read
  from the terminal without echo, or from standard input when it is not one.
- Web: the login form asks for a name when accounts exist. `/profile`: the
  display name, and a new password (the current one is asked for).
  `/users` (admin): list, add, change a role, set a new password, remove.
  The last admin can be neither removed nor given a lesser role.
- A session belongs to an account; changing its role or password, or
  removing it, ends its sessions. Sessions stay in memory.
- A run fired by hand records who fired it (`fired_by` on the run, a new
  migration), shown beside the trigger: `manual, by keith`.
- The header shows the account's display name, linking to the profile.

### 11.7 Order

| M | Deliverable | Depends on | Done when |
|---|---|---|---|
| M7 | Theme choice, docs link, settings page | – | §3 row 23 |
| M8 | Create, edit, check and delete workflows in the browser | M7, M9 | §3 row 24 |
| M9 | `internal/wfiles`, `onq mcp serve`, `POST /mcp` | – | §3 row 15 |
| M10 | The `agent` step and `agents` in `config.yaml` | – | §3 row 14 |
| M11 | Accounts, roles, profile, admin | M7; covers M8's routes after M8 merges | §3 row 19 |

M7, M9 and M10 run side by side. Then M8 and M11 side by side; M8 merges
first and M11 puts its permission checks on M8's routes before it merges.
