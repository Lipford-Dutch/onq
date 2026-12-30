# Changelog

Versions follow [Semantic Versioning](https://semver.org). Each entry says what
a person running OnQ can now do.

## Unreleased

## 0.7.1 (2026-12-30)

- The install and update guides now use the latest published release and tell
  you when your checkout is too new to switch. You can try a webhook in the
  default Docker image and see the result in Runs. The guide also explains when
  a local workspace asks you to sign in, what viewers can do and how long OnQ
  keeps run history.
- The desktop app accepts only its own launcher address for this system. Any
  other address on the launcher's host name is not opened, in the window or in
  the browser.
- The desktop app takes a server address only written out in full, such as
  `https://onq.example.org` or `https://onq.example.org:8443`. A saved
  server whose address it no longer accepts stays in the list, marked to edit
  or remove, and is not opened. If it was the one in use, the app opens on the
  list and waits for you to choose. Every other saved server works as before.
  An address typed with another full stop, such as `。`, gets a hint to use a
  period.
- When the desktop app cannot read its list of saved servers, it keeps a copy
  as `server-profiles.json.bad`, beside the list, before it starts a new one.
  Before, the next change to the list wrote over it. The copy is of the last
  list it could not read.

## 0.7.0 (2026-12-29)

Upgrading from 0.6.0. Do this:

- Back up, replace the binary, restart OnQ and run `onq validate`, as for any
  upgrade. The history database and `config.yaml` need no change.
- Upgrade every machine that pushes workflows. Then pull each workflow again
  before you edit it, so that OnQ records whether it is on at the server. Until
  you do, a push can turn a workflow on or off there: an older `onq` sends your
  copy's own state, and so does the first push from a sync file it wrote.
- Add `--enable` to scripts that pull a workflow and expect it to run.
- If an HTTP MCP server's `url` redirects to another host, scheme or port, put
  the final URL in `config.yaml`. The redirect is refused now.
- If an MCP tool must never run twice, make it safe to repeat or give it an
  idempotency key. Add `retry` to its step only when a repeat is safe.
- Take the same care with every step that must not run twice, such as a charge.
  OnQ does not promise exactly-once. Re-running an interrupted run reuses the
  results that were saved, unless you use `--all`, but the step that was running
  when OnQ was killed starts again. The items of a `for_each` step are saved
  only when the step ends, so items that finished during that run are done again.
- If a re-run was interrupted under 0.6.0 or older before its first step, do not
  re-run it: that starts at the beginning. Re-run the original run instead.

What you will notice:

- A workflow you pull arrives paused, and turning your copy on or off no longer
  changes the server when you push.
- A step that calls an HTTP MCP server can fail where OnQ used to send the call
  again by itself. The error then says the call is not sent again.
- Large ids keep every digit. One that an older version stored rounded stays
  rounded in the history.
- `onq rerun` and `--check` refuse a re-run that has not started yet. Wait for it,
  cancel it, or use `--all`.
- On Linux and macOS, a small `__mcp-guard` process shows beside each stdio MCP
  server.

Changed:

- `onq pull` pauses new and changed workflows locally and prints how to turn
  them on. Unchanged workflows keep their local state. Use `--enable` to turn
  one on immediately.
- `onq push` to the same slug restores the server state recorded at the last
  pull or push. Use remote `onq pause` or `onq resume` to change it. `--force`
  can undo a later server switch. Another slug gets your copy's state.
- Without `--out`, `onq pull` rejects names containing `< > " | ? *` on every
  platform and refuses to replace another workflow's tracked file unless you
  pass `--force`.
- HTTP MCP connections reject redirects that change origin or method and limit
  each server-sent event to 16 MiB. Configure the final URL.

Fixed:

- Case and Unicode filename collisions no longer silently overwrite another
  workflow and its sync record.
- The desktop app accepts bracketed IPv6 addresses over HTTPS and plain HTTP on
  `[::1]`.
- On macOS and Linux, a helper stops stdio MCP servers and children in their
  process group if OnQ is killed. This requires the helper to start and the
  processes to stay in the group.
- Whole numbers in the signed 64-bit range keep their digits across REST, MCP,
  webhooks, polls, reruns, payload files, step output and history, including
  decimal and exponent spellings.
- A broken HTTP MCP answer no longer causes an automatic second tool execution.
  OnQ still sends a call again, once, after 401 or 404, or when an HTTP/1.1
  connection closes with no answer at all. When a connection is reset, or an
  HTTP/2 connection breaks after the call went out, the step fails instead and
  says the call is not sent again: OnQ cannot see whether an answer had begun.
  Step retries can repeat calls too. Use an idempotency key for tools with side
  effects.
- Cancelling a run just after it starts always stops it. The cancel could be
  missed, and the run carried on.
- A run cancelled before its first step runs nothing, its `on_failure` steps
  included, even when OnQ shuts down right after the cancel.
- A re-run that was cancelled, stopped or killed before its first step began
  keeps its place: re-running it starts where it was going to start. It used to
  start at the beginning and do finished steps again. One interrupted under
  0.6.0 or older still starts at the beginning. An older `onq` that opens this
  history shows a waiting re-run's first step as `running`.
- A re-run killed while it resumed a `for_each` step keeps the items that had
  finished before it. They used to run again.
- Re-running or checking a re-run that has not started yet is refused, with the
  step it will start at. It used to start another run at the beginning. `--all`
  still does.

## 0.6.0 (2026-12-29)

Changed:

- `onq pull` refuses a workflow name that is not a safe file name on Linux,
  macOS and Windows, such as `con`, `a:b` or one with `..` or a dot at the
  end, before it contacts the server. Such a name used to be accepted, so a
  workflow that has one can no longer be pulled.
- `onq pull` checks the workflow before it writes anything, and refuses
  malformed YAML or an invalid structure with exit code 4. It used to write
  the file and exit 0. A secret, agent or MCP server that this machine lacks
  is a warning, so a workflow that runs on the server can still be edited here.

Security:

- The answer to a run that was waited for, over REST and MCP, gets the same
  secret checks as reading the run, and MCP answers with an error alone when
  the secrets cannot be loaded.

Fixed:

- `onq pull` no longer leaves a new workflow file beside an old sync file when
  one of the two cannot be written. If the old sync file cannot be put back,
  the error names the folder that holds it.

## 0.5.0 (2026-12-29)

Changed:

- JSON must end where its value ends. `{"a":1}}` used to be read as
  `{"a":1}` and is now refused, so a workflow that relied on it can stop
  working: a webhook whose sender adds a stray `}` or `]` to a JSON body is
  answered 400 and does not fire, and an HTTP step fails when the response
  says it is JSON (`application/json` or `+json`) and ends that way. The same
  holds for a payload and for an agent's JSON answer. A body sent as plain
  text is not affected.
- A token's expiry is read whole: `1.5d` or `7xd` is refused instead of
  taken as 1 or 7 days. The most is `36500d` (100 years), so a larger number
  of days that used to work is refused too; the largest ones made a token
  that had already expired. This holds for `onq tokens create` and for the
  Tokens page. For a later date give the date itself.
- `GET /api/v1/runs` and `/api/v1/events` answer 400 to a `limit` that is
  empty, repeated or not a positive number, and to a query they cannot
  decode, instead of leaving that part out.

Security:

- The desktop app accepts a server address only as it will be saved: one that
  hides a path, a sign-in or a numeric address behind URL shorthand is
  refused, and so is the app's own reserved name. The server list is written
  to a new, owner-only file each time.
- Text that comes from a server, or from an MCP server's tool list, prints
  with its control and bidirectional characters escaped in every command, so
  it cannot recolor, retitle or rewrite the terminal. An error of several
  lines is indented after the first, so no line of it looks like a message of
  its own, and one very long value no longer widens a whole table.

Fixed:

- The desktop app opens the local workspace when it has an account or a web
  password. It took the answer that leads to the login page for a server that
  had not started, and gave up.
- In the desktop app, a server that could not be removed says why, and `Copy
  path` says `Copied` only when the path was copied.
- A change to the desktop app's servers that could not be saved is not made,
  so it can be tried again.
- `onq mcp serve` stops the MCP servers that an online `validate_workflow`
  started once the check is done. They used to stay running, a new set for
  each check, until `mcp serve` itself ended.
- Against a server, `show`, `run`, `rerun`, `logs` and `run --dry-run` keep
  whole numbers past 2^53 digit for digit.
- `show` against a server lists the items of a `for_each` step that failed,
  as it does on the machine itself.
- `cancel --json` with no server answers with an error object.
- `logs --follow` stops with the reason when the run history cannot be read
  any more.

## 0.4.1 (2026-12-24)

Fixed:

- After a hard stop (a kill, a crash, a power cut), the runs OnQ left behind
  are marked `failed` at the next start even when another program has since
  been given the old process id. They used to stay `running` and `queued`
  for as long as that program lived. Each run now stores when its process
  started, beside the process id. Runs stored by an older version, or
  by another container that shares the data folder, are still judged by the
  id alone.
- A run that was still queued at a hard stop now says `onq stopped before the
  run started`, not `before the run finished`.

## 0.4.0 (2026-12-21)

Security:

- Wrong passwords are counted for each account as well as for each address
  (5 for an account from one address, 20 for an address), and one account's
  right password no longer clears another's count. A right API token no
  longer clears the wrong tokens counted from its address; a valid scoped
  token is never slowed by them.
- After login, OnQ redirects only to a path on its own site.
- A token limited to some workflows gets full pages of its own runs and
  events, and a run or workflow outside its list is answered as not found.
  It can no longer save an `on.run` trigger that watches other workflows.
  An `admin` token can no longer be given a workflow list.
- Revoking a token ends its open event stream.
- Webhook history replaces credential-like header and query values
  (`x-api-key`, `*-signature`, `x-*-token`, `?token=` and the like) with
  `•••• (not stored)`, in the stored payload, step inputs and outputs, the
  log and notifications. Steps still see them while the run runs.
- `block_metadata` blocks all of link-local, including the ECS credentials
  address, and checks the IPv4 address inside NAT64 and 6to4 addresses.
- `git_commit_on_save` never commits into an enclosing repository, and
  `serve` warns when the data folder is the repository and the secrets file
  is not ignored.
- A workflow `name` may not hold control characters, bidirectional
  controls or invisible characters; the CLI and the web pages print any
  that an older file has escaped, never raw.
- A re-run never hands a step a value the history did not keep (a masked
  credential header, a redacted secret), however an expression transforms
  it: the re-run is refused and names the field.

Changed:

- A run you cancel ends `cancelled`, not `failed`, and says who stopped it.
  It runs no `on_failure` steps, sends `run.cancelled` instead of
  `run.failed`, and does not fire `on.run: {status: failed}`; watch for it
  with `on.run: {status: cancelled}`.
- Listing an MCP server's tools and validating with `online: true` start the
  configured servers, so they need the `run` scope; a `read` token is
  refused with the reason.
- An `Idempotency-Key` belongs to the token that sent it. A key stored
  before the upgrade does not match after it (keys last 24 hours).
- With `--url`, `ONQ_URL` or `--profile`, commands that only work on the
  machine OnQ runs on (`secrets set|rm`, `users`, `runs prune`, `init`,
  `serve`, `mcp serve`, `rerun --check`) refuse with exit 2 instead of
  changing local files. An explicit `--data <dir>` always means local.
- Remote `run` and `rerun` print the run id at once, exit 6 when `--timeout`
  ends while the run is still going, and exit 130 on Ctrl-C without
  cancelling the run.
- `onq logs` shows the newest 50 events, not the oldest.
- The desktop app keeps running in the tray (the menu bar on macOS) when its
  window closes, so local schedules keep firing; Quit stops it. A second
  launch focuses the running window.
- A workflow whose `name` holds a tab, a line break inside it, or an
  invisible character is now invalid and stops until it is renamed.
  Surrounding space is ignored, and the joiners Persian and Indic words
  need are allowed.
- The login wait starts on the sixth try after five wrong passwords for an
  account (the twenty-first from one address), as Settings says.
- A re-run from a stored payload is refused when a step it would run reads
  a masked value; re-run with a payload that has it. A masked header no
  step reads re-runs as before.
- In a parallel `for_each`, an item cut off by another item's failure is
  `cancelled`, and one that never started is `not reached`.
- REST and MCP share one idempotency keyspace per token and workflow.
- `If-Match` with a weak tag (`W/"..."`) no longer matches.
- Quitting the desktop app from the Dock or at logout ends it at once; the
  local server finishes its own shutdown within `shutdown_grace`.

Fixed:

- Re-running a failed run no longer passes on a stored output that history
  redacted or cut: it refuses and names the step. MCP `rerun` resumes from
  the failed step, as REST and `onq rerun` do, so finished steps do not
  repeat.
- A failed `for_each` step keeps the results of the items that finished,
  and a resume runs only the rest.
- Two requests with one `Idempotency-Key` start one run, also while the
  first is waiting, over REST and MCP.
- A poll with a response-only cursor no longer fires the same item again
  when `overlap` or a full queue cuts a page short.
- `dedupe` remembers only deliveries that became a run, so a skipped one
  can be retried.
- `parse_json` keeps large whole numbers exact.
- An HTTP step's `query` leaves the URL's other parameters as written.
- `/api/v1/skill.md` and the MCP resource `onq://format` teach the real
  workflow keys, checked by a test against the validator. `openapi.json`
  is valid OpenAPI 3.1 and matches every route.
- `--json` output has the same shape with and without `--url`. A server
  that does not answer as an OnQ API is refused instead of printed.
- `push` sends `If-Match` and says whether it created or updated; `pull`
  writes atomically and does not overwrite local edits without `--force`.
- Saving a workflow whose webhook path another workflow uses is refused by
  the API and MCP as it is by the editor. `If-Match: *` works.
- Stopping `serve` ends open event streams and run waits at once; a webhook
  on a connection that is already open gets 503 with `Retry-After`.
- Concurrent `onq secrets set` and browser secret changes no longer lose
  one another's writes.
- A git commit that fails after a save is reported, in the browser and in
  REST and MCP answers, with git's reason; the save stands.
- Desktop builds carry the version of their tag.
- The desktop app's local server uses the app's own data folder even when
  the app is started from a shell that sets `ONQ_URL` or `ONQ_PROFILE`;
  a failed first-run setup shows its reason and is retried; reopening the
  app while the previous one finishes its runs waits for it.
- `onq mcp serve` answers a malformed line, an id of the wrong type and a
  line over 4 MiB with a JSON-RPC error and keeps the session.
- `onq rerun --check` lists only what a re-run would really reuse.
- Long words wrap on the workflow and run pages.
- A refused `onq secrets set` creates nothing. On Windows, `secrets set`,
  `tokens create` and `users add` retry a file replace a scanner blocks.
- `If-Match` accepts a list of ETags. A deduplicated webhook delivery
  answers with the run's current status. Notification times are UTC.
- Web UI: a failed run lists every step in order, with the ones it never
  reached marked and `on_failure` steps in their own section; the re-run
  controls are one group; a `for_each` step shows a row for each item; a
  running step shows its elapsed time.
- Web UI: a new token and its setup snippets fit a phone screen, the
  Workflows table no longer runs wider than its frame and sorts by name
  (its File column is gone; the path is on the workflow's page), and the
  Runs filter has visible date labels.
- A webhook `secret` written as `${secrets.x}` gets a message asking for
  the secret's name, not its value.

Added:

- Webhook `dedupe` and poll `cursor`, for senders that retry and feeds that
  page. An HTTP MCP server that answers 401 is reconnected.
- `steps.<name>.ran`, so a later step can tell whether an earlier one ran.
- Each run keeps the workflow file as it was when it ran.
- Resume a failed or cancelled run from the step that stopped it
  (`onq rerun <id>`, `--from <step>`, `--all`), and `onq rerun <id> --check`
  to see what would be reused.
- Dry run: `onq run --dry-run`, the Dry run button, `POST
  /api/v1/workflows/<slug>/dry-run` and the MCP tool `dry_run_workflow`
  show what a run would do without doing it.
- Run search and date filters on the Runs page.
- `network` in `config.yaml` limits where HTTP steps may connect, and
  `GET /metrics` serves Prometheus metrics.
- Signed outbound notifications (`notifications` in `config.yaml`) for run
  started, succeeded, failed and cancelled.
- HTTP steps accept `query` parameters, raw text and multipart uploads.
- Editors can look up secret, MCP server and agent names in Settings.
  Admins can add, replace and delete file secrets without displaying values.
  Settings also shows retention, the network policy, notifications and the
  login lockout as the running server loaded them, each secret's source and
  what uses it, and the secrets that workflows name and nobody has set.
  Deleting a secret asks first.
- The workflow editor numbers its lines and lists the names you can use.
- `git_commit_on_save: true` commits workflow file changes locally.
- `GET /api/v1/events?tail=50` returns the newest events in one request.
- `onq healthcheck`, used by the Docker image's health check.
- Windows archives (`windows_amd64.zip`, `windows_arm64.zip`) and a remote
  CLI guide (`docs/REMOTE.md`).
- The desktop app switches between its local workspace and remote servers,
  and shows where its data folder is.
- Recipes for the Lipford-Dutch suite in `examples/suite/`, and a guide for
  moving from Pipedream.

## 0.3.0 (2026-12-15)

Security:

- The web UI without a login answers only its own machine. A request that
  came through a proxy or a tunnel, or under another host name, is refused
  with 403: before, a proxy in front of it made every visitor an admin.
- A `shell` line that holds any `${...}` is refused; a `}` in the
  expression hid it from the check before.
- An `https` MCP server's headers are not sent when it redirects to `http`
  on the same host.
- OnQ's MCP tools fail when the secrets cannot be read, rather than answer
  without hiding them.
- `onq serve` drops connections that stall, a webhook path takes at most 300
  requests at once and 10 a second after that (then 429), and at most four
  passwords are checked at a time.

Fixed:

- Renaming a webhook's file keeps the webhook working, and a workflow
  refused because another had its path starts once the path is free.
- A call to an HTTP MCP server that restarted connects again by itself.
- Changing a secret that an MCP server uses no longer stops the calls in
  progress on it.
- Following a link to OnQ no longer breaks the forms open in other tabs.

Added:

- `key` on a poll says what makes an item the same one, like `${item.id}`,
  so a counter that changes inside it does not start a run again.
- `onq runs prune` deletes old runs, and `retention` in `config.yaml` has
  `onq serve` do it. New `onq init` data folders default to `max_age: 90d`;
  existing installs without `retention` keep every run as before.
- `enabled: false` pauses a workflow (schedules and polls stop, webhooks
  return `503 Service Unavailable`, manual runs still work), with a Pause /
  Resume button in the web UI. `/new` starts drafts with `enabled: false`.
- Cancel running or queued runs from the web UI (`POST /runs/{id}/cancel`),
  with live `queued` run status and `running` active step status.
- Failure handling: per-workflow `on_failure:` step lists and a global
  `on: { run: { status: failed } }` trigger (non-recursive).
- Scoped API and agent bearer tokens (`tokens.yaml`, `onq tokens create|list|revoke`,
  Web UI `/tokens` with copy-paste onboarding snippets, live-reloaded alongside
  legacy `mcp_token`), with `token:<name>` attribution in `fired_by`.
- REST/JSON HTTP API (`/api/v1`): workflows CRUD (`ETag`/`If-Match`), validate,
  pause/resume, run/rerun (`wait`, `Idempotency-Key`), cancel, pull/SSE `/events`,
  `/secrets` (names only), `/mcp-servers`, `/agents`, `/tokens`, embedded
  `/api/v1/openapi.json`, dynamic `/api/v1/skill.md`, and public zero-PII
  `/llms.txt` and `/.well-known/onq.json`.
- MCP server parity (18 tools, 5 resources/templates, 2 prompts) shared across
  stdio and Streamable HTTP with token scope enforcement, plus lockout fix so
  valid concurrent bursts never trigger 429.
- Remote-capable `onq` CLI (`--url`/`ONQ_URL`, `ONQ_TOKEN`/`--token-env`,
  `--profile`) and new `push`, `pull`, `cancel`, `pause`, `resume`, `logs`, and
  `tokens` commands.
- `agent` step upgrades (`schema:` JSON Schema validation, `protocol: openai |
  anthropic | responses`, per-step `model`/`temperature`/`max_tokens`, `usage`
  output) and `mcp` step upgrades (`allow_failure: true`, `start_timeout`).
- Signed inbound webhooks (`hmac-sha256` and `standard-webhooks`),
  `trigger.raw_body`, and `application/x-www-form-urlencoded` body parsing
  into `trigger.body`.
- CEL helpers: `cel-go/ext` strings, base64 encoders and math helpers,
  `parse_json`, `to_json`, `now()`, and `run.id` / `run.workflow` /
  `run.error` / `run.failed_step`.
- Trigger health tracking (last poll time, last poll error, next fire) in
  the web UI, `onq list --json`, and `/healthz`.
- Web UI accessibility, contrast, mobile layout, editor work preservation on
  expired sessions, and webhook test UX (full URL, `curl` example, prefilled
  payload).
- Synchronous webhook responses: `respond: {mode: sync}` on a webhook trigger and the
  `respond` step let a workflow return a custom status, headers, and body
  directly to the HTTP caller.
- Single-step `for_each` iteration with bounded `max_parallel`, exposing `item`
  and `index` to the repeated step and collecting its outputs in order.
- Desktop app (Tauri v2) bundling `onq` as a signed and notarized macOS arm64
  DMG, an Azure-signed Windows x64 installer, and Linux x64 `.deb` and
  `.AppImage` packages.

The history database updates itself; an older `onq` does not open it after.

## 0.2.0 (2026-12-05)

- Choose light, dark or the system's theme from the header of the web UI.
  The choice is remembered, and it holds on the login page too.
- `Docs` in the web UI's navigation opens the documentation; `docs_url` in
  `config.yaml` sets where.
- A settings page in the web UI shows how this OnQ is set up: the version,
  the data folder, the limits, the MCP servers and the names of the secrets,
  never a value.
- A workflow step can ask an agent or a model you already have:
  `agent: {use, prompt, input, system, json}` hands it a prompt and data, and
  later steps read its `text`, or its parsed `json` with `json: true`. OnQ
  still needs no model and ships none.
- `agents` in `config.yaml` names the agents a step may ask: a program that
  reads the prompt on standard input (such as `claude -p` or `codex exec -`),
  or an OpenAI-compatible API with `url`, `model` and an optional `api_key`
  secret. `onq agents list` shows them, and `onq validate` refuses a step
  whose agent is not configured.
- An agent step times out after five minutes unless it sets its own
  `timeout`.
- A redirect to another host or scheme no longer carries an `http` or `agent`
  step's headers or `Referer`.
- OnQ is an MCP server, so an agent can list, read, check, write, delete
  and run workflows and read runs. `onq mcp serve` speaks it over standard
  input and output for an agent on the same machine; `POST /mcp` on
  `onq serve` speaks it over HTTP once the secret `mcp_token` is set, with
  that token as the bearer. Behind a proxy or a tunnel it needs
  `trust_proxy`.
- A run started through MCP is recorded with the trigger `mcp`.
- Create, edit, check and delete a workflow in the web UI, as text. Check
  shows what `onq validate` would say, with the lines; Save writes the file
  only when it is valid, and `onq serve` runs the new version at once. If
  the file changed on disk while you were editing, nothing is written and
  the page shows both.
- The settings page lists the agents in `config.yaml`.
- Accounts: more than one person can log in, each with a role. A viewer
  reads workflows and runs; an editor also fires, re-runs, creates, edits
  and deletes workflows; an admin also sees the settings and manages
  accounts. `onq users add|list|rm|passwd|role` manages them on the machine
  and the Users page does it in the browser. Each person has a profile page
  for their display name and password.
- With no account OnQ behaves as before: `web_password` is one shared login.
  Creating the first account retires the shared password.
- A run fired by hand in the web UI records who fired it.
- Concurrent wrong-password or wrong-token requests are held to the same
  lockout as sequential ones, and `/mcp` requests without an `Authorization`
  header no longer count toward lockout.
- `onq serve` marks runs from killed processes as failed without needing a
  restart.
- Once an account has existed, `web_password` stays retired even if
  `users.yaml` is later emptied.
- The browser editor redacts literal secret values in the text box, refuses
  to save over a symlinked workflow file, and fits narrow phone screens
  without horizontal scrolling.
- `onq mcp serve` answers requests already read from stdin before exiting on
  EOF or a malformed line.
- Webhook `overlap: allow` and skipped webhook history rows are bounded by
  `max_queue`, answering 429 past the limit.

## 0.1.0 (2026-12-03)

The first version.

- Workflows are YAML files with one trigger and ordered steps; values pass
  between steps by name with one expression language. The format is in
  `docs/FORMAT.md`.
- Triggers: a cron schedule with a time zone, a webhook with an optional
  secret, and an HTTP poll that fires once for each new item.
- Steps: an HTTP request, a shell command, a tool call on an MCP server (stdio
  or HTTP), and `stop`. `if` skips a step; `retry` and `timeout` apply to each.
- `onq validate` names the file, step, field and line of every mistake, with
  `--json` for agents and `--online` to check MCP tools and arguments.
- Every run is kept in SQLite with each attempt of each step; `onq runs`,
  `show` and `rerun` read and repeat them.
- Secrets by name, from a file or the environment, redacted in history,
  output and logs.
- `onq serve` runs the triggers, takes webhooks, reloads edited workflows,
  keeps workflows from overlapping themselves, and serves the web UI.
- A web UI for workflows and runs, with the fonts and styles embedded. It is
  behind a login whenever `web_password` is set, on any address; open only
  on a loopback address with no password; and `serve` refuses to start on
  another address, or with `trust_proxy`, without one.
- The run list filters by status and by workflow, each run shows its steps
  as a chain, and a workflow can be fired by hand from its page.
- `onq validate` refuses a `shell` line that holds a value from the trigger,
  an earlier step or a secret; pass it through `env` instead.
- A request that is redirected to another host is followed without the
  step's headers, so a secret header never reaches a host it was not
  written for.
- Release archives for Linux and macOS on amd64 and arm64 with checksums, a
  Dockerfile and Compose file, a systemd unit, an install guide, a guide for
  agents and eight example workflows.
