# OnQ workflow format

Everything a workflow file can say, on one page. It is written so that a
person or an agent who has never seen OnQ can write a working workflow from
it, and fix one from what `onq validate` prints.

## A workflow at a glance

A workflow is one YAML file in the `workflows` folder of the data folder.
Its file name without `.yaml` is its slug: `form-to-chat.yaml` is the
workflow `form-to-chat`, run by hand with `onq run form-to-chat`.

<!-- fixture: testdata/workflows/valid/form-to-chat.yaml -->
```yaml
name: New form answer to chat
on:
  webhook:
    path: /hooks/form
steps:
  - name: lookup
    http:
      method: GET
      url: https://api.example.com/people/${trigger.body.id}
      headers:
        Accept: application/json
  - name: post
    if: ${steps.lookup.status == 200}
    http:
      method: POST
      url: ${secrets.chat_webhook}
      json: { text: "New answer from ${steps.lookup.body.name}" }
```

A file has these keys:

| Key | Required | What it is |
|---|---|---|
| `name` | yes | A short title, as text. Space around it is dropped (so `name: \|` with one line is fine); inside it, no control characters (tab and newline included), no bidirectional controls such as U+202E, and no invisible characters: U+200B, U+FEFF, U+2028, U+2029, U+00AD, U+2060 to U+2064, U+180E, U+2800, the Hangul fillers (U+115F, U+1160, U+3164, U+FFA0) and the tags (U+E0000 to U+E007F). The joiners U+200C and U+200D are allowed only between two letters of Arabic or a Brahmic script (`گزارش‌ها`, `क्‍ष`), and U+200D inside an emoji such as 👨‍👩‍👧. A name with nothing visible (only marks or format characters) is refused too. |
| `enabled` | no | `true` (default) or `false`. When `false`, the workflow is paused: schedules, polls and `on.run` do not fire, webhooks return `503 Service Unavailable`, and manual runs still work. |
| `on` | yes | The one trigger that starts a run. |
| `steps` | yes | The steps, run in order, one at a time. At least one. |
| `on_failure` | no | Optional list of steps run once when the main steps fail or time out, or the run is stopped because OnQ is stopping (never recursive). A run a person or a token cancels runs no `on_failure` steps. |
| `overlap` | no | What happens when the workflow fires while a run of it is still going: `skip`, `queue` or `allow`. Default: `skip` for a schedule, `queue` for a webhook, poll or `run`. See Overlap and catch-up. |
| `catch_up` | no | `true` asks a schedule for one run on start for the times it missed while OnQ was stopped. Default `false`. |

Rules that apply everywhere:

- Every key has one spelling. A key the format does not define is an error,
  and so is a key written twice in the same map.
- YAML anchors and aliases (`&name`, `*name`, `<<`) are not supported; write
  values out.
- Any value may hold an expression, written `${ ... }` (see Expressions);
  `on` is the exception, see each trigger.
- Durations are written like `30s`, `5m`, `1h` or `1h30m`.

## Triggers: `on`

`on` holds exactly one of `schedule`, `webhook`, `poll` or `run`. Nothing in `on`
may use an expression except where the table says so. Whatever the trigger,
`onq run <workflow>` fires a workflow by hand.

| Trigger | Key | Required | What it is |
|---|---|---|---|
| `schedule` | `cron` | yes | Five fields: minute, hour, day of month, month, day of week. Numbers, `*`, ranges `1-5`, lists `1,15` and steps `*/10`. Day of week is 0 to 7, Sunday is 0 or 7. No names like `MON`. |
| | `timezone` | no | A time zone name like `Europe/Paris`. Default: the server's. |
| `webhook` | `path` | yes | Starts with `/hooks/`, then letters, digits, `.`, `_`, `~`, `-` and `/`. A POST to this path starts a run. |
| | `secret` | no | The name of a secret. Without `signature`, the sender sends it in `X-OnQ-Secret`; with `signature`, it is the signing secret. A request with a missing or wrong secret/signature is refused with 401 and starts no run. |
| | `signature` | no | Verify signed webhook bodies over the raw bytes: `{scheme: hmac-sha256, header: X-Hub-Signature-256, prefix: "sha256=", encoding: hex\|base64}` or `{scheme: standard-webhooks, tolerance: 5m}`. Requires `secret`. |
| | `respond` | no | `{mode: sync, timeout: 10s}` waits for a `respond` step (or run completion) up to `timeout` (default `10s`, max `60s`) before answering the HTTP caller. `mode` is required, with no default: `sync`, or `async` to answer `202` at once as a webhook without `respond` does. |
| | `dedupe` | no | An expression over `trigger` that identifies a delivery, like `${trigger.headers['webhook-id']}` or `${trigger.body.delivery}`. Repeated deliveries resolving to the same non-empty key within 24 hours return the original `run_id` and that run's status now (`"duplicate": true`) without starting a second run. Only deliveries that start or queue a run are remembered; deliveries answered `skipped` or `429` leave no key so a retry can run. |
| `poll` | `url` | yes | An `http` or `https` URL fetched every `every`. May use `secrets` (and `cursor` when `cursor` is set). |
| | `headers` | no | A map of header name to text. May use `secrets` (and `cursor` when `cursor` is set). |
| | `every` | yes | How often to fetch, a duration of at least `10s`. |
| | `items` | yes | One expression that picks a list out of the response, like `${response.body.items}`. `response` has `status`, `headers`, `body` and `ok`, as an `http` step's output. Each item OnQ has not seen before starts one run. |
| | `key` | no | An expression that tells one item from another, like `${item.id}`; it may use only `item`, and must give text, a number or true or false. Two items with the same key count as one. Default: the whole item, so that any change to it makes it new. See Polls below. |
| | `cursor` | no | `{start, next, more}` for paginated or oldest-first feeds. `start` (optional text, default `""`) is the first cursor; `next` (required expression over `item` and/or `response`) gives the next cursor; `more` (optional boolean expression over `response`) fetches another page while `true` (up to 20 pages per poll). See Polls below. |
| `run` | `status` | yes | Run status to match: `failed`, `ok`, `skipped` or `cancelled`. Fires when another workflow's run finishes with that status; a cancelled run does not match `failed`. A run triggered by `on.run` never triggers `on.run` again. |
| | `workflows` | no | Optional list of workflow slugs to watch; omitted watches all other workflows. |

A schedule fires at each minute its line matches, as a clock in its time
zone reads. When both day of month and day of week are set (neither starts
with `*`), a day that matches either one fires, as in cron: `0 9 13 * 5`
is 09:00 on the 13th and on every Friday. On a daylight-saving change, a
time the clock skips does not fire that day, and a time the clock reads
twice fires once, the first time. A line that matches no date, like
`0 0 30 2 *`, is an error.

What `trigger` holds in a run:

| How the run started | `trigger` |
|---|---|
| `schedule` | `{time}`: when it fired, as text like `2026-11-30T09:00:00Z`. |
| `webhook` | `{body, raw_body, headers, query}`: the request body (parsed when `Content-Type` is JSON or `application/x-www-form-urlencoded`, else text; for form-encoded bodies, single values are strings and repeated keys are lists), `raw_body` (the exact UTF-8 request body string, redacted before history storage), header names in lower case, and query parameters. A header or parameter sent more than once is one text, its values joined with `, `. `authorization`, `proxy-authorization`, `cookie`, `x-onq-secret` and configured signature headers are left out. In stored run history (and reruns from it), headers named `x-api-key`, `x-auth-token`, `x-amz-security-token`, `x-csrf-token`, matching `*-signature`, `*-signature-*`, `x-*-secret` or `x-*-token`, or containing `authorization`, `api-key` or `apikey`, plus query parameters named `token`, `access_token`, `api_key`, `apikey`, `secret`, `signature` or `sig`, remain available to steps during the run, while their stored values are replaced with `•••• (not stored)`. Masked values of at least 8 bytes are also added to the run's redactor so step input, output and errors hide them too (shorter values are ignored by the redactor, like short secrets, so ordinary text is not hidden). |
| `poll` | `{item}`: one item from the list `items` picked. |
| `run` | `{run_id, workflow, status, error, trigger, started_at, finished_at}`: the finished run that triggered this workflow. |
| `onq run --payload p.json` | The JSON in the file, as it is. Without `--payload`, `{}`. |

### Webhooks

`onq serve` takes `POST /hooks/<path>` for each workflow whose `path` is
exactly that. It answers at once, without waiting for the run:

| Status | When |
|---|---|
| `202` | The run is stored. The body is `{"run_id": 12, "status": "running"}`; `"queued"` when it waits for a run of the same workflow to end; `"skipped"` when the workflow has `overlap: skip` and a run of it is going. |
| `400` | The body says it is JSON and is not. |
| `401` | The workflow has a `secret` and the `X-OnQ-Secret` header is missing or wrong. No run is stored. |
| `404` | No workflow listens on the path. |
| `405` | The path is known but the method is not `POST`. |
| `413` | The body is over 1 MiB. |
| `429` | The workflow has as much waiting or going as it may (`max_queue` in `config.yaml`; see Overlap and catch-up), or the path got too many requests: more than 300 at once, or 10 a second after that. Nothing is stored; the `Retry-After` header says how many seconds to wait before sending again. |
| `503` | The workflow is paused (`enabled: false`) or OnQ is stopping; senders should retry later. |
| `504` | Only with `respond.mode: sync`: the run did not answer within `respond.timeout`. The run keeps going in the background and `X-OnQ-Run-Id` names it. |

With `respond: {mode: sync}` on the webhook trigger, OnQ holds the HTTP
connection open for up to `respond.timeout` (default `10s`, max `60s`). The
first `respond` step that runs flushes its status, headers and body to the
caller right away (with `X-OnQ-Run-Id`), while any remaining steps keep running
in the background. If the run finishes without running a `respond` step, OnQ
answers `200` with `{"run_id": ..., "status": "ok"}` (or `"skipped"`), or `500`
with `{"run_id": ..., "status": "failed", "failed_step": "..."}` if the run
failed (full error details stay in run history).

```text
curl -X POST http://127.0.0.1:8377/hooks/new-lead \
  -H "X-OnQ-Secret: $HOOK_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "Ada", "email": "ada@example.com"}'
```

Without `signature`, the secret is compared in constant time against
`X-OnQ-Secret`. With `signature`, OnQ reads the body (up to 1 MiB) and
verifies the signature over the raw bytes before parsing, failing closed on
any missing or invalid signature and dropping the signature header from stored
history:

- `hmac-sha256` signs the raw body with the secret string as written and
  compares against `header` (stripping optional `prefix`, decoding `hex` or
  `base64`).
- `standard-webhooks` verifies `webhook-id`, `webhook-timestamp` (within
  `tolerance`, default `5m`), and `webhook-signature` (`v1,<base64>`),
  stripping an optional `whsec_` prefix from the secret and base64-decoding
  the signing key. A signed request sent again inside the tolerance passes
  the check; set `dedupe: ${trigger.headers['webhook-id']}` to refuse such
  a replay, as the Standard Webhooks spec advises.

Put OnQ behind HTTPS (a proxy or a tunnel) so traffic is not sent in the
clear.

### Polls: what "seen" means

A poll fetches `url` when `onq serve` starts and then every `every`, picks
the list with `items`, and starts one run for each item it has not seen
before, in list order. An item is known by a hash of its JSON with map
keys sorted, so an item that changes in any way counts as new. Where an
item holds something that changes by itself, such as a download count, set
`key` to the part that does not: `key: ${item.id}` starts one run per id,
whatever else changes. The history
keeps the hashes, never the items: the 1,000 most recently seen for each
workflow, or every item of the latest response when it held more.

- The first poll of a workflow records what it sees and starts no run, so
  adding a workflow does not start a run for every item already there.
- A fetch that fails (no answer, a status outside 200 to 299, a body that
  is not what `items` expects) is logged and tried again at the next
  interval; it marks nothing seen.
- An item is marked seen when its run is fired, so it fires once even if
  OnQ stops while the run goes. An item that is not fired, because the
  workflow's queue is full or it has `overlap: skip` and a run is going,
  is not marked seen: the next poll offers it again. Nothing is stored
  for it.
- The record is by workflow slug: editing the file keeps it, renaming the
  file starts again with a first poll. Adding, changing or removing `key`
  does too. An item whose `key` cannot be read, or is null, fails the
  whole poll like a fetch that fails.

With `cursor`, the poll tracks a persistent cursor instead of priming on the
first fetch. On the first poll, `${cursor}` starts at `cursor.start` (default
`""`). When `cursor.next` uses `item` (such as `${item.id}`), OnQ persists
the cursor after each fired item, so a restart or backpressure resumes at the
next unfired item without duplicates. When `cursor.next` uses only `response`
(such as `${response.body.next_cursor}`) and no `key` is set, OnQ remembers
how many items of the current cursor's page have fired so backpressure or
`overlap: skip` skips that many on a refetch and goes on with the rest; once
the whole page has fired, the cursor moves and the count is dropped (nothing
from one cursor value ever filters another). If a page can change between
fetches (for example, an item inserted at the front), set `key` so each
item's identity comes from `key` instead of its position. Adding or removing
`key` partway through a response-cursor page fires that page's earlier items
again. If `cursor.more` is set and evaluates to `true` (and the
cursor advanced), OnQ fetches the next page immediately, up to 20 pages per
poll interval. Changing `cursor.next` resets the stored cursor back to
`cursor.start`.

### Overlap and catch-up

A workflow does not overlap itself unless it asks to. `overlap` says what
happens when it fires while a run of it is still going. The default
depends on the trigger: a schedule skips, because its next time comes
anyway; a webhook or a poll queues, because each firing is an event that
would otherwise be lost. Setting `overlap` always wins.

| `overlap` | What happens to the new firing |
|---|---|
| `skip` | A schedule's or a webhook's firing is stored as a `skipped` run, with the reason as its error. While one run goes, at most `max_queue` webhook firings are stored as `skipped`; past that a webhook is answered `429` with nothing stored. A poll's item is not fired and not marked seen: `skip` on a poll means "try this item again next time", not "drop it". |
| `queue` | It waits, stored as `queued`, and starts when the runs before it have ended, in the order they fired. At most `max_queue` (default 100) wait per workflow. Past that, a schedule's firing is stored as `skipped`, a webhook is answered `429` with nothing stored, and a poll's item is offered again next time. |
| `allow` | It starts at once, beside the other. At most `max_runs` plus `max_queue` runs of one workflow go or wait this way; past that a webhook is answered `429` with nothing stored, a schedule's firing is stored as `skipped`, and a poll's item is offered again next time. |

A schedule does not replay times it missed while OnQ was stopped. With
`catch_up: true`, it fires once on start when its line matched since the
last scheduled run, with `trigger.time` set to the first time it missed.
A workflow that has never had a scheduled run has nothing to catch up.

<!-- fixture: testdata/workflows/valid/schedule-queue.yaml -->
```yaml
name: Hourly report
overlap: queue
catch_up: true
on:
  schedule:
    cron: "0 * * * 1-5"
    timezone: America/New_York
steps:
  - name: report
    command:
      argv: [./make-report, --hour, "${trigger.time}"]
      dir: /srv/reports
```

## Steps

Every step is a map with a `name`, exactly one kind key, and optionally
`if`, `for_each`, `max_parallel`, `retry` and `timeout`.

| Key | Required | What it is |
|---|---|---|
| `name` | yes | Lowercase letters, digits and `_`, starting with a letter: `post_message`. Unique in the file. Later steps read this step's output as `steps.<name>`. |
| `if` | no | One expression that gives true or false, like `${steps.check.exit_code != 0}`. When it is false the step is skipped. `true` and `false` are allowed too. |
| `for_each` | no | A list (at most 100 items) or one expression that gives a list. Runs this step once per item, binding `item` and 0-based `index` inside the step's settings. Cannot be used on `respond` or `stop` steps. |
| `max_parallel` | no | With `for_each` only: how many items may run at once, from 1 to 20. Default `1` (sequential). |
| `retry` | no | `{attempts: 3, delay: 10s}`: try up to `attempts` times in all. See Retries and timeouts. Default: one attempt. |
| `timeout` | no | A duration one attempt may take; past it the attempt is stopped and fails. Default `10m`, and `5m` for an `agent` step. |
| `http`, `command`, `mcp`, `agent`, `respond` or `stop` | one of them | The kind of step and its settings, below. |

### `http`: send one request

| Input | Required | What it is |
|---|---|---|
| `url` | yes | An `http` or `https` URL. |
| `method` | no | `GET` (the default), `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD` or `OPTIONS`. |
| `headers` | no | A map of header name to text. |
| `json` | no | Any value; sent as JSON with `Content-Type: application/json`. |
| `form` | no | A map of field name to text; sent as `application/x-www-form-urlencoded`. |
| `query` | no | A map of names to text. OnQ URL-encodes each value and puts it in place of the first parameter in `url` with that name (dropping later ones); names `url` does not have are added at the end, in name order. Every other parameter is kept as written: a bare `flag`, `%20`, the order, a `;`. |
| `raw_body` | no | Exact text after template expansion. Set `Content-Type` in `headers` if needed. |
| `multipart` | no | A map with optional `fields` (name to text) and `files` (name to file name). OnQ sets the multipart boundary and content type. |
| `allow_failure` | no | `true` keeps a status outside 200 to 299 from failing the step; read `ok` and `status` instead. |

Choose at most one of `json`, `form`, `raw_body` and `multipart`.
For example, to attach `uploads/report.csv` from the data folder, use
`multipart: {fields: {title: "Daily report"}, files: {report: report.csv}}`.
Only regular files directly inside `uploads` are eligible. Paths and symbolic
links are refused. Keep only files suitable for sending in this directory.
The entire encoded multipart request body must fit in 10 MiB.
The same `network` rules apply to every request. Dry runs preview resolved
fields and file names with secrets masked, without reading file contents.

| Output | Type | What it is |
|---|---|---|
| `status` | number | The status code, like `200`. |
| `ok` | true or false | Whether the status is 200 to 299. |
| `headers` | map | Response headers, names in lower case: `steps.get.headers["content-type"]`. |
| `body` | any | Parsed JSON when the response says it is JSON, else text. A response that says it is JSON and is not fails the step. |

Redirects are followed, up to 10. A redirect to another host, or from
`https` to `http`, is sent without the step's `headers`, since they often
hold a key.

A response body over 10 MiB fails the step. A request that cannot be sent
(bad host, refused connection) always fails the step.

### `command`: run a program

| Input | Required | What it is |
|---|---|---|
| `argv` | one of `argv` or `shell` | A list: the program, then its arguments, passed exactly as written. No shell is involved, so spaces, quotes, `$` and `*` reach the program unchanged. |
| `shell` | one of `argv` or `shell` | One line run by `/bin/sh -c`, for pipes, redirects and `$VARIABLES`. |
| `dir` | no | The working directory. Default: the directory OnQ runs in. |
| `env` | no | A map of variable name to text, added to the environment. |
| `allow_failure` | no | `true` keeps a non-zero exit code from failing the step; read `exit_code` instead. |

| Output | Type | What it is |
|---|---|---|
| `exit_code` | number | The program's exit code. |
| `stdout` | text | What it printed, up to 1 MiB. |
| `stderr` | text | What it printed to standard error, up to 1 MiB. |

In a `shell` line, `${...}` is always an OnQ expression, so a shell
variable in braces must be written `$${VAR}`, or `$VAR` without braces:

```text
shell: echo "$${S%%/*} $S"     # the shell sees: echo "${S%%/*} $S"
```

A value in a `shell` line becomes part of the line, so the shell reads it
as code: a webhook body of `"; id; "` would run `id`. So `onq validate`
refuses a `shell` line that holds any `${...}`. Pass the value through `env` and let the shell
read the variable, quoted:

```text
shell: echo "hello $NAME"
env:
  NAME: ${trigger.body.name}
```

`argv` has no such trap: each value is one argument, whatever it holds.

The program inherits OnQ's environment, except the `ONQ_SECRET_*`
variables: pass a secret explicitly through `env`. More than 1 MiB on either
stream fails the step. A program that cannot be started fails the step.

### `mcp`: call a tool on an MCP server

The server is one you already have, named in `config.yaml` (see MCP servers
below). `onq mcp list <server>` shows its tools and their arguments.

| Input | Required | What it is |
|---|---|---|
| `server` | yes | The server's name under `mcp_servers` in `config.yaml`. Written out, not an expression. |
| `tool` | yes | The tool's name, as `onq mcp list <server>` shows it. Written out, not an expression. |
| `arguments` | no | A map of argument name to value, sent to the tool as JSON. Values may be expressions of any type. |
| `allow_failure` | no | `true` lets the step succeed with `is_error: true` when the tool reports an error instead of failing the step. Written out, not an expression. |

| Output | Type | What it is |
|---|---|---|
| `text` | text | Every text item of the result, joined with newlines. |
| `content` | list | The result's content items as the server returned them, like `[{"type": "text", "text": "..."}]`. |
| `structured` | any | The result's structured content, when the tool gives one; else null. |
| `is_error` | true or false | Whether the tool reported an error. |

A result the tool marks as an error fails the step (unless `allow_failure: true`), with the tool's text as
the error. So does a server that will not start, does not finish starting
within 30 seconds (or its configured `start_timeout`), or exits during the call; the error names the server.
A server is started (or connected to) the first time a step needs it and
kept for the rest of the run; one that has died is started again on the next
call. A failed attempt is tried again as the step's `retry` says. When an
attempt is stopped (its `timeout`, or the run being stopped), a server it was
waiting on over stdio is stopped too, and the next attempt starts a fresh one.

### `agent`: ask an agent or a model

Hands a prompt, and data if you give it, to an agent or a model you already
have, named in `config.yaml` (see Agents below), and gives its answer to the
steps after it. OnQ needs no agent and ships none; a workflow without an
`agent` step never calls one.

| Input | Required | What it is |
|---|---|---|
| `use` | yes | The agent's name under `agents` in `config.yaml`. Written out, not an expression. |
| `prompt` | yes | What to ask, as text. Expressions are allowed. |
| `input` | no | Any value, appended to the prompt as JSON: the prompt, a blank line, then the value indented by two spaces. |
| `system` | no | A system prompt, as text. A `command` agent gets it before the prompt, with a blank line between. |
| `json` | no | `true` asks for an answer in JSON and parses it into the `json` output. Written out, not an expression. |
| `schema` | no | A JSON Schema object. Implies `json: true` and validates the parsed JSON answer against the schema; a mismatch fails the step. |
| `model` | no | Override the `url` agent's configured `model` for this step. |
| `temperature` | no | Sampling temperature sent to a `url` agent. |
| `max_tokens` | no | Maximum output tokens sent to a `url` agent. |

| Output | Type | What it is |
|---|---|---|
| `text` | text | The answer, with whitespace at its end trimmed. |
| `json` | any | With `json: true` or `schema`, the answer parsed: `steps.triage.json.urgent`. Otherwise null. |
| `usage` | map | Token usage reported by a `url` agent (`input_tokens`, `output_tokens`, `total_tokens`), or null. |

With `json: true` an answer that is not JSON fails the step, and the error
quotes its first 200 characters. An answer wrapped in one fenced block
(` ```json ` on the first line, ` ``` ` on the last) is read from inside
the fence. A `url` agent is also asked for a JSON object
(`response_format: {"type": "json_object"}`).

A `command` agent runs the way a `command` step's `argv` does: no shell,
the arguments exactly as written. The prompt goes to its standard input,
and what it prints on standard output is the answer. An exit code other
than 0 fails the step, with the end of what it printed on standard error
in the error; an answer over 1 MiB fails it too. A cancelled or timed-out
step kills the program and everything it started.

A `url` agent defaults to `protocol: openai` (`POST <url>/chat/completions`),
and also supports `protocol: anthropic` (`POST <url>/messages` with `x-api-key`)
and `protocol: responses` (`POST <url>/responses`). An answer with
no text there (`null`, as an API gives for a refusal) fails the step, and
so does a status outside 200 to 299, with the status and the start of the
response in the error. Redirects are followed, as an `http` step's are; a
redirect to another host, or from `https` to `http`, is sent without the
key or the agent's `headers`.

The step's default `timeout` is `5m`; set `timeout` on the step for an
agent that thinks longer. `retry` works as for any step. Prompts, answers
and errors are stored in the run history and pass through redaction like
any step's input and output, so a secret an agent echoes back is hidden.

### `respond`: answer a synchronous webhook

Flushes an HTTP response to the caller of a webhook with `respond.mode: sync`
while later steps continue running in the background. When no synchronous
caller is waiting (for example under `onq run`, an async webhook, after a
timeout, or after an earlier `respond` step already answered), the step still
succeeds with `sent: false`.

| Input | Required | What it is |
|---|---|---|
| `status` | no | HTTP status code from `200` to `599`. Default `200`. |
| `headers` | no | A map of header name to text. Framing/hop-by-hop headers (`Content-Length`, `Transfer-Encoding`, `Connection`, `Keep-Alive`, `Upgrade`, `TE`, `Trailer`) and `X-OnQ-Run-Id` cannot be set. |
| `json` | no | Any value; sent as JSON with `Content-Type: application/json` unless `headers` sets `Content-Type`. |
| `body` | no | Plain text body; sent with `Content-Type: text/plain; charset=utf-8` unless `headers` sets `Content-Type`. A response has `json` or `body`, not both. |

| Output | Type | What it is |
|---|---|---|
| `status` | number | The status code. |
| `headers` | map | Response headers, names in lower case. |
| `body` | any | The response body value (`json`, `body`, or `""`). |
| `sent` | true or false | `true` if this step delivered the HTTP response to a waiting caller. |

### `stop`: end the run early, as a success

`stop` takes the reason as text and gives the output `reason`. Put an `if`
on it to stop only sometimes; the steps after it do not run.

### `for_each`: repeat one step over a list

`for_each` runs a single step once for each item in a list (either a YAML
list or one expression that evaluates to a list, up to 100 items) without
nesting. Inside the step's settings, `item` is the current element and
`index` is its 0-based position.

- `if`, when present, is evaluated once before `for_each`; if false, the
  whole step is skipped. Use CEL's `.filter(...)` inside `for_each` to
  filter items.
- `max_parallel` (1 to 20, default `1`) bounds how many items run at once.
  Output order always matches the input list.
- `retry` and `timeout` apply to each item independently. If any item
  fails, the step fails (with `max_parallel > 1`, in-flight items are
  cancelled).
- A step with `for_each` produces two outputs: `results` (list of each
  item's output, in input order) and `count` (number of items). An empty
  list succeeds with `results: []` and `count: 0`. With `retry`, the run
  history also keeps `attempts`: how many tries each item took in this run
  (`0` for an item not reached or kept from an earlier run).
- When an item fails, or the run is cancelled, the step's stored output
  keeps what the items did: `{count, results, failed_index, statuses}` (and
  `attempts` with `retry`). `results` holds each finished item's output and
  `null` for every other item. `failed_index` is the index of the item
  whose error the step reports; in a re-run that ended before any item ran, it
  is still the earlier run's. `statuses` says how each item ended, in
  input order, one of four:
  - `ok`: it finished.
  - `failed`: it ran and failed on its own.
  - `cancelled`: it was running when a person or a token cancelled the run,
    or, with `max_parallel`, it was cut off when another item failed (it
    has no error of its own).
  - `not reached`: it never started.

  A step that was killed while it ran, or still runs, has no `statuses`: only
  the items kept from the earlier run are known.

  `onq show` prints one line per item: index, status, and with
  `retry` the attempts. A resume of the step
  (`onq rerun`) runs only the items whose result is `null` and keeps the
  others, in input order, when the list gives the same items as before;
  otherwise every item runs.

```text
- name: notify
  for_each: ${trigger.body.users.filter(u, u.active)}
  max_parallel: 4
  http:
    url: https://example.com/notify/${item.id}
    method: POST
    json: {index: "${index}", name: "${item.name}"}
```

### Retries and timeouts

| `retry` key | Required | What it is |
|---|---|---|
| `attempts` | yes | Tries in all, the first one included: 1 to 10. |
| `delay` | no | The wait before the second try. Default `1s`. |
| `backoff` | no | `fixed` (the default): wait `delay` before every retry. `exponential`: wait `delay`, then twice as long before each further retry, never longer than `max_delay`. |
| `max_delay` | no | With `backoff: exponential` only: the longest wait. Default `5m`. |

```text
retry: {attempts: 4, delay: 2s, backoff: exponential, max_delay: 1m}
waits 2s, 4s, 8s between the four tries
```

- A try fails when the step fails: an `http` status outside 200 to 299 or
  a `command` exit code other than 0 (unless `allow_failure`), an error, or
  the `timeout`.
- `timeout` applies to each try. When it passes, the step is stopped (a
  `command` or a `command` agent and every process it started are killed)
  and the try counts as
  failed with `timed out after 30s`.
- An `if` that cannot be worked out, or an expression in the step's
  settings that fails, is not retried: it would fail the same way again.
- Every try is kept in the run history: `attempt 2 of 3`. When the last try
  fails, the run is `failed` and `onq run` exits 5.

## Expressions

An expression is [CEL](https://cel.dev) written inside `${ ... }`, in any
value of a step and where the trigger table allows it.

Names, the same in every field of every step:

| Name | What it is |
|---|---|
| `trigger` | What started the run (see Triggers). |
| `steps.<name>.<output>` | An output of an earlier step: `steps.lookup.status`. Only steps above this one; never itself. |
| `steps.<name>.ran` | `true` if the earlier step actually ran and succeeded, `false` if it was skipped by `if` or not reached (such as in `on_failure`). Always readable, even when the step was skipped. |
| `secrets.<name>` | A secret's value, as text. |
| `run.<field>` | Current run metadata: `run.id` (number), `run.workflow` (slug), and in `on_failure` steps `run.error` and `run.failed_step`. |

- A value that is exactly one `${...}` keeps the expression's type:
  `json: ${trigger.body}` sends the whole map, `if: ${steps.a.ok}` is a
  boolean.
- `${...}` inside longer text must give text, a number or true or false:
  `"Hi ${trigger.body.name}, you are number ${steps.count.status}"`.
- A literal `${` is written `$${`.
- Types do not change by themselves. Comparing text with a number is an
  error: write `int(x)` or `string(x)` to convert.
- Useful CEL: `has(trigger.body.email)`, `size(steps.list.body)`,
  `steps.check.stdout.contains("ERROR")`, `x > 3 && y != ""`,
  `a ? "yes" : "no"`, `steps.get.body.items.map(i, i.id)`,
  `list.filter(i, i.open)`, `list.exists(i, i.urgent)`.
- String, encoder, math and JSON helpers: `s.split(",")`, `s.trim()`,
  `s.lowerAscii()`, `s.upperAscii()`, `s.replace("a", "b")`,
  `base64.encode(bytes(s))`, `string(base64.decode(b64))`,
  `math.greatest(a, b)`, `math.floor(x)`, `parse_json(text)`,
  `to_json(val)`, and `now()` (current UTC time in RFC 3339).
  `parse_json` reads numbers as `trigger.body` does: it is exact for whole
  numbers that fit in 64 bits (`1234567890123456789`,
  `-9223372036854775808`); any other number, a larger whole number
  included, is a floating-point number (`18446744073709551615` reads as
  `1.8446744073709552e+19`). So is a whole number written with a point or an
  exponent (`3.0`, `1e2`), unless that would change its digits:
  `9007199254740993.0` is exact.
- Whether `3.0` is a whole number depends on where it comes from:

  | `x` comes from | `3.0` is | `x + 1` |
  |---|---|---|
  | REST run and dry run; the MCP tools; `onq run --payload` against a server; the `structured` output of an `mcp` step | a whole number | `4` |
  | A webhook; the web UI; a REST rerun with a new payload; `onq run --payload` on this machine; a poll; the JSON `body` of an `http` step; the `json` of an `agent` step; `parse_json` | a floating-point number | fails: `no such overload` |

  Where `x` is always whole, write `${int(trigger.body.x) + 1}`: it works in
  both, and for `3` too.
- An expression is stopped if it does too much work, so a mistake cannot
  hang a run.

`onq validate` checks every expression before anything runs: syntax, names,
that a step it reads exists and comes earlier, that the output it reads
exists, that a secret is defined, and types it can know (an `http` step's
`status` is a number; `stdout` is text). What it cannot know: fields inside
`trigger`, and fields under an `http` step's `body` or an `agent` step's
`json`, because they depend on what arrives. A mistake there fails the step when the run gets to it, with
the expression in the message.

A step that was skipped has no output. A later step that reads one of its
outputs directly fails; check `steps.<name>.ran` to rejoin conditional
branches (`if: ${steps.notify_a.ran || steps.notify_b.ran}`), guard a
fallback (`"${steps.notify_a.ran ? steps.notify_a.stdout : 'none'}"`), or
stop early with a `stop` step.

## Secrets

A workflow names a secret, never its value. A secret comes from one of two
places:

- the secrets file, `secrets` in the data folder, written by
  `onq secrets set <name>`;
- the environment: `secrets.chat_webhook` is the variable
  `ONQ_SECRET_CHAT_WEBHOOK`.

When both define a name, the environment wins. A secret set to the empty
string is not defined, and one shorter than 8 characters is ignored with a
warning: hiding a value that short would hide ordinary text.

```text
printf '%s' "$TOKEN" | onq secrets set api_token   # the value comes from standard input
onq secrets list                                   # names only, never values
onq secrets rm api_token
```

`set` reads the value from standard input, never from an argument, so it
stays out of shell history and the process list; one line end at the end is
dropped. The file is JSON (`{"api_token": "..."}`), written whole each time
(a temporary file, then a rename), mode `0600`. OnQ refuses to read it when
other users can read or write it or another user owns it, and says the
command that fixes it (`chmod 600 <path>`).

### Redaction

Wherever OnQ prints or stores a value that holds a secret, in the run
history, `run`, `show` and `runs` output, and error messages, it shows
`•••• ${secrets.chat_webhook}` instead. It finds the value:

- as written, anywhere in a longer text: a URL, a header, a command's output;
- URL-escaped (`%2F`), as in a query string;
- JSON-escaped (`\"`, `\u0026`);
- inside base64, standard or URL-safe, at any position, so an
  `Authorization: Basic` header that holds it is hidden.

It does not find a value that has been changed any other way: hex,
hashed, compressed, encrypted, upper- or lower-cased, split across lines or
cut short, URL-escaped with lowercase hex digits, or written by a command
in some other form of its own.

## MCP servers

`config.yaml` in the data folder names the MCP servers `mcp` steps may call,
under `mcp_servers`. Each has a name (lowercase letters, digits and `_`,
starting with a letter) and is one of two kinds:

| Key | For | What it is |
|---|---|---|
| `command` | stdio | A list: the program that runs the server, then its arguments. OnQ starts it and talks to it over standard input and output. |
| `env` | stdio | A map of variable name to text, added to its environment. Like a `command` step, it does not inherit the `ONQ_SECRET_*` variables. |
| `dir` | stdio | Its working directory. |
| `url` | HTTP | The server's streamable HTTP endpoint. |
| `headers` | HTTP | A map of header name to text, sent with every request. |

A value may use a secret as `${secrets.<name>}`, and nothing else in
`${...}`. Put tokens there, not in the file: a literal value works but is
kept in plain text. The secret's value is never printed.

Give the server's final `url`: a redirect that changes the origin or the
method is refused. One server-sent event may be up to 16 MiB.

OnQ sends a call to an HTTP server again, once, in two cases: the server
refused it with `401` or `404`, or the connection is HTTP/1.1 and closed in the
normal way with no answer at all. It does not send a call again when part of an
answer came, when the connection was reset, or when it is HTTP/2 and broke
after the call went out: OnQ cannot see there whether an answer had begun. An
`https` server often speaks HTTP/2. When a connection breaks like that, the
step fails and says the call is not sent again.

With no answer at all, OnQ cannot tell a server that never got the call from
one that ran the tool and then died. So a tool that must never run twice should
be safe to repeat, or take an idempotency key of its own among its arguments. A
step's `retry` sends the call again too, whatever went wrong.

<!-- config: testdata/config/mcp-servers.yaml -->
```yaml
mcp_servers:
  files:
    command: [npx, -y, "@modelcontextprotocol/server-filesystem", /srv/shared]
  tracker:
    url: https://mcp.example.com/mcp
    headers:
      Authorization: Bearer ${secrets.api_token}
```

`onq mcp list` lists the servers and how OnQ reaches them; `onq mcp list
<server>` starts or connects to one and lists its tools, each with its
arguments, their types and which are required. Both take `--json`.

`onq validate` checks that each `mcp` step's server is in `config.yaml` and
that the secrets it uses are defined. `onq validate --online` also connects
to each server and checks that the tool exists and that the arguments match
its input schema: every required argument is there, none is unknown when the
schema allows no others, and the types it can know before a run agree.

## Agents

`config.yaml` in the data folder names the agents `agent` steps may ask,
under `agents`. None is configured by default. Each has a name (lowercase
letters, digits and `_`, starting with a letter) and is one of two kinds:

| Key | For | What it is |
|---|---|---|
| `command` | command | A list: a program that reads the prompt on standard input and prints the answer, then its arguments, like `[claude, -p]`. |
| `env` | command | A map of variable name to text, added to its environment. Like a `command` step, it does not inherit the `ONQ_SECRET_*` variables. |
| `url` | url | The base address of an OpenAI-compatible API, like `http://127.0.0.1:11434/v1`; the step posts to `<url>/chat/completions`. |
| `model` | url | The model to ask. Required with `url`. |
| `api_key` | url | The name of a secret, sent as `Authorization: Bearer <value>`. Write the secret's name (`openai_key`), never the key. With `api_key`, `headers` may not hold an `Authorization` header too. |
| `headers` | url | A map of header name to text, sent with the request. |

`command`, `env`, `url` and `headers` values may use a secret as
`${secrets.<name>}`, and nothing else in `${...}`.

<!-- config: testdata/config/agents.yaml -->
```yaml
agents:
  claude:
    command: [claude, -p]
  local:
    url: http://127.0.0.1:11434/v1
    model: llama3.2
  hosted:
    url: https://api.openai.com/v1
    model: gpt-4o-mini
    api_key: openai_key
```

`onq agents list` lists the agents with their kind and the program, or the
address and model; with `--json` too. It never shows a secret's value.

`onq validate` checks that each `agent` step's `use` names an agent in
`config.yaml`, and lists the ones that are. Only the name is checked;
nothing is started or contacted.

## Runs

`onq run <workflow> [--payload <file>] [--dry-run]` runs the steps in order. For each
step: if its `if` is false it is `skipped`; otherwise its expressions are
filled in and it runs, and it is `ok` or `failed`. The run stops at the
first failed step, at a `stop` step, or when it is cancelled.

With `--dry-run` (or `POST /api/v1/workflows/<slug>/dry-run`, the MCP tool
`dry_run_workflow`, or the **Dry run** button on a workflow's page in the web
UI), OnQ evaluates `if` conditions,
`for_each` lists and step config expressions against the sample payload without
making HTTP requests, running commands, calling MCP tools or agents, or writing
to run history. Secret references are rendered as redacted placeholders
(`•••• ${secrets.<name>}`) and raw secret values are never expanded. Steps that
depend on an earlier step's runtime output are reported as unresolved rather
than failing.

A run ends with one of these statuses:

| Status | When |
|---|---|
| `ok` | No step failed and at least one step that is not `stop` ran. |
| `failed` | A step failed, or OnQ stopped before the run ended. `onq run` exits 5. |
| `cancelled` | A person or a token cancelled the run (web UI, `POST /api/v1/runs/<id>/cancel`, MCP `cancel_run`, `onq cancel`) while it ran or waited. The step in flight is `cancelled` with the error `cancelled by keith` (or `token:<name>`); later steps are not reached. A run cancelled before its first step records no step; a re-run cancelled that early lists the outputs it was going to reuse and, as `cancelled`, the step it was going to start at, so re-running it starts there. No `on_failure` step runs and `on.run: {status: failed}` does not fire. `onq run` exits 5. |
| `skipped` | Nothing was done: every step was skipped by its `if`, or a `stop` step ended the run before any other step ran. |

While a run waits for its turn it is `queued`, and while it goes
`running`. A step timeout is not a cancel: the step and the run are
`failed`.

### Run history

OnQ records each run in `onq.db` in the data folder (SQLite): the run, its
trigger payload, and each try of each step with its input, output,
duration and error. Values are redacted before they are stored. A text
longer than 64 KiB in a payload, input or output is cut there, and a whole
value longer than 1 MiB as JSON is kept as its first 1 MiB of text; each
ends with a note like `[cut at 64 KiB of 1.2 MiB]`.

```text
onq runs [<workflow>] [--query <text>] [--from <date>] [--to <date>] [--status <status>] [--before <id>] [--limit 20] [--json]   newest first
onq show <run-id> [--json]                    the run and every try of every step
onq rerun <run-id> [--from <step> | --all] [--payload <file>] [--check]
```

`--query` (and `?q=` on `/runs` and `GET /api/v1/runs`) matches the workflow
slug, error text, payload, or step name, kind and error. `--from` and `--to`
(`?from=` / `?to=`) filter by start time using `YYYY-MM-DD` dates (`--to` is
inclusive of the whole day) or RFC 3339 timestamps. All filters compose with
keyset cursor pagination (`--before` / `?before=` / `?cursor=`).

If step `send` failed after `charge` succeeded, `onq rerun 42` starts at
`send`; a cancelled run starts at the step that was cancelled. Use
`onq rerun 42 --from send --payload fixed.json` to choose the
first step and replace the trigger JSON. Earlier successful steps show as
`reused` with their stored outputs and `ran` true. Skipped steps stay skipped.
Only steps from the chosen point see the new payload. The earlier step names,
order and kinds must match and successful outputs must be available.

A resume never passes on a value history did not keep whole. If the stored
output of a step it would reuse holds a redacted secret
(`•••• ${secrets.<name>}`) or a `[cut at ...]` note, the rerun is refused,
naming the step: `onq rerun 42 --all` re-runs every step, and
`--from <step>` re-runs from an earlier one (REST and MCP say `all: true`
and `from_step`). The CLI exits 4, REST answers `422`, the MCP `rerun`
tool answers `VALIDATION_FAILED`, and the run page shows the reason in
place of its resume button.

Nor does any rerun with the stored payload (a resume, `--all`, REST, MCP or
the run page's buttons) hand a step a value the stored payload holds
masked: a credential header or query value (`•••• (not stored)`) or a
secret (`•••• ${secrets.<name>}`). What counts is what a step's
expressions read, not the text they give: a step whose `if`, `for_each`
list or input depends on a masked value, however it transforms it
(`base64.encode(...)`, `.upperAscii()`, `size(...)`, a comparison), does not
run; it fails with `step "send": its input uses a value the history did
not keep (trigger.headers["x-api-key"]): re-run with a payload that has it
(`--payload <file>`)`. When the rerun can tell before it starts (the step
reads only the payload and the outputs it reuses), it is refused up front
and nothing runs: the CLI exits 4, REST answers `422`, MCP answers
`VALIDATION_FAILED`, and the run page says so in place of the buttons that
would be refused, leaving "Re-run with this payload". A step that does not
read a masked value runs as before, so a webhook with a signature header no
step reads re-runs fine, and a workflow or a body field that merely contains
the mask text is not refused, nor one that holds the mark of a secret
there is none of; a rerun given a new payload is not affected. Reading a
whole object that holds a masked value counts as reading it: `size(trigger.headers)`,
`"x" in trigger.query`, `trigger.headers.map(...)` or `to_json(trigger)`
depend on every masked value in that object.
An `on_failure` step that would read one is listed by `--check` as "would
fail if a step fails". The CLI's note "secret values in it were stored
redacted" appears only when the stored payload really holds a masked value.

`onq rerun 42 --check` prints the plan and starts nothing: the step it
starts at, the steps whose stored output it reuses, the `for_each` items it
keeps (`keeps item 0`, `keeps items 0 and 2`; every item runs again when the
new payload's list differs from the run's), or why it is refused (then
only the outputs that could still be reused are listed). It exits 0 when
the rerun would start, 4 when it would be refused. REST and MCP plan a
rerun the same way and answer a refusal in their own terms.

Use `--all` to start over. Runs that did not fail and were not cancelled start over by default,
except a re-run that has not started yet, which is refused.
The new run records `rerun_of`. The REST endpoint
`POST /api/v1/runs/42/rerun` and the MCP tool `rerun` accept the same
options as JSON, for example `{"from_step":"send","payload":{"name":"Ada"}}`
or `{"all":true}`.

Without `--payload`, `rerun` uses the payload as stored, which is the redacted one: where the
original payload held a secret's value, the rerun's holds
`•••• ${secrets.<name>}`. It reads the workflow file as it is now.

A run whose `onq` process ended before the run did (killed, or the machine
went down) is marked `failed` the next time anything opens the history. The
error names the process and says how far the run got: `onq stopped before the
run finished`, or `onq stopped before the run started` for one that was still
`queued`. Nothing is started again: no step, no retry and no `on_failure`
steps.

A re-run stores where it starts together with its run, so it keeps its place
when `onq` is stopped or killed before that step begins, whether it was waiting
for its workflow or a free slot or had just started. It is `failed`, and lists
the outputs it was going to reuse and, as `failed` with no attempt, the step it
was going to start at, so re-running it starts there. If it was killed while a
`for_each` step ran, the items it had kept from the earlier run still count.
Items that finished since are not known, and run again.

A re-run shows no steps until the step it starts at begins, and `--query` does
not find it by a step. Until then it cannot be resumed, not even with `--from`:
`onq rerun` and `--check` say that it has not started yet and at which step it
will. `--all` still works.

A re-run interrupted under OnQ 0.6.0 or earlier did not keep its place:
re-running it starts at the beginning. OnQ 0.6.0 or earlier, opening this
history, shows a waiting re-run's outputs to reuse as `reused` and the step it
will start at as `running`, and its `--query` finds the re-run by those steps.

The rule: each run stores the id of the process running it and when that
process started, and a run still `running` or `queued` whose process no
longer exists is failed. An id the system has since given to another program
does not count, because that program started at another time. On systems other
than Linux, macOS and Windows, and for runs stored by OnQ 0.4.0 or earlier,
the id alone decides: if another program has it, the run stays as it is until
that program ends. The same goes for a run of another container that shares
the data folder, since its process ids mean nothing outside it, unless the
machine has rebooted since. A run left under the id a new `onq serve` gets (always 1 in
a container) is failed when that `serve` starts.

When `onq init` creates a data folder, it writes `retention.max_age: 90d`
as a nested setting in `config.yaml`. The desktop app uses `onq init` too.
Check the `retention` section in your data folder. Change it and restart
OnQ to apply new limits. You can also use `onq runs prune` to delete old
runs and their steps.
Pruning leaves the workflow files in place.

```text
onq runs prune --older-than 30d    runs that started over 30 days ago (or 12h, 90m)
onq runs prune --keep 500          all but the newest 500 of each workflow
onq runs prune                     what retention in config.yaml says
```

With both flags a run past either limit goes. To have `onq serve` do it,
when it starts and then every hour, set `retention` in `config.yaml`; with
neither key set, it deletes nothing:

```text
retention:
  max_age: 90d                  # or a duration like 12h
  max_runs_per_workflow: 1000
```

OnQ always keeps queued and running work, the newest run of all, and each
workflow's newest scheduled run, which `catch_up` counts from. The space is used again by later runs;
the file itself does not shrink.

In `--json`, times are RFC 3339 in UTC and durations are `duration_ms`;
text output shows local time.

## Running OnQ: `serve`

`onq serve` loads every workflow in the data folder and runs its trigger:
schedules on time, polls on their interval, webhooks over HTTP. On the same
address it serves the web UI: the workflows, the runs, each run's steps, and
buttons to re-run a run or fire a workflow by hand.

```text
onq serve [--listen <addr>] [--stop-on-stdin-eof]   default: listen in config.yaml, else 127.0.0.1:8377
```

- A workflow that does not validate is logged with the same error
  `onq validate` gives, and the others run.
- Every 2 seconds it checks the workflows folder. An edited file that
  validates takes the old version's place without a restart; a run
  already going finishes on the version it started with. An edit that
  does not validate is logged, and the last good version keeps running. A
  removed file stops its trigger. A change to the secrets file is read
  too, by workflows and by MCP servers (a server whose secret changed is
  started again on its next call). Two things need a restart: a change to
  `config.yaml`, and a new `web_password`.
- Runs it starts go into the same history as `onq run`, with the same
  redaction, and `onq runs`, `show` and `rerun` work beside it. One
  `serve` owns a data folder: a second refuses to start and names the
  first's process.
- On SIGINT or SIGTERM it stops the triggers and takes no more webhooks,
  lets running steps finish for up to `shutdown_grace`, then stops them
  (those runs are `failed`), and exits 0. Firings still waiting in a queue
  are `failed` too. A second signal exits at once. After that, or a kill or a
  crash, the runs left behind are marked `failed` at the next start and not
  run again (see [Run history](#run-history)). Open event streams
  (`GET /api/v1/events`) end at once, and an API call waiting on a run is
  answered at once with its run id and `"completed": false`. A webhook on a
  connection that is already open gets `503` with `Retry-After`; a new
  connection is refused, so the sender retries.
  With `--stop-on-stdin-eof`, closing standard input starts the same graceful
  shutdown. The desktop app closes its pipe when it quits. At its own
  **Quit OnQ** it allows 45 seconds in all before forcing the server to quit;
  at a quit from the system (a macOS logout, say) it exits at once and the
  server finishes on its own, within `shutdown_grace` (see
  [Desktop app](DESKTOP.md#quitting)).
- `GET /healthz` reports `ok`, `version`, `status` and the counts `workflows`,
  `paused`, `invalid` and `poll_errors`. The status is `degraded` while any
  files are invalid or polls are failing, otherwise `ok`. See
  [Monitoring](INSTALL.md#monitoring) for health checks and Prometheus metrics.
- [Outbound connections](INSTALL.md#outbound-connections) follow the
  `network` settings in `config.yaml`.
- It logs one line per event on standard error, with the time in UTC, and
  never a secret or a request body:

```text
time=2026-11-30T09:00:00.120Z event=fired workflow=new-lead trigger=webhook run=12
time=2026-11-30T09:00:00.470Z event=finished workflow=new-lead run=12 status=ok duration=350ms
```

`config.yaml` keys for `serve`, all optional:

| Key | Default | What it is |
|---|---|---|
| `listen` | `127.0.0.1:8377` | The address to listen on. `--listen` wins over it. |
| `max_runs` | `8` | How many runs execute at once, across every workflow; more wait their turn. |
| `max_queue` | `100` | How many firings of one workflow may wait with `overlap: queue`. It also bounds `overlap: skip` and `overlap: allow` for webhooks (see Overlap and catch-up). |
| `shutdown_grace` | `30s` | How long running steps get to finish when `serve` is stopped. |
| `retention` | keep every run | `max_age` and `max_runs_per_workflow`: which runs `serve` deletes from the history. See Run history. |
| `trust_proxy` | `false` | Set it when a proxy or tunnel in front of `serve` sets `X-Forwarded-Proto` and `X-Forwarded-For`: the web UI then marks its cookies `Secure` when the proxy says the browser used HTTPS, and counts wrong passwords by the last address in `X-Forwarded-For`, the one the proxy wrote. It needs accounts (`users.yaml`) or `web_password`: `serve` refuses to start with `trust_proxy` and neither. |

### The web UI and its password

Open the address `serve` logs (`http://127.0.0.1:8377/` by default). Workflow
files stay the truth: the UI lets editors create, edit, check, pause/resume
and delete workflow files as plain text on disk, shows validation errors,
and when an edit does not validate, notes that the earlier version is still
running. Firing by hand, cancelling and re-running go through `serve` like
any trigger, so `max_runs` and the workflow's `overlap` rule apply; they are
stored with the trigger kind `manual` (runs started via OnQ's MCP server are
stored with the trigger kind `mcp`).

Who may open it, how to set a login and what a wrong password costs are in
[The web UI](INSTALL.md#the-web-ui) and [Accounts](INSTALL.md#accounts). To take
webhooks from the internet, see
[Put it on the internet](INSTALL.md#put-it-on-the-internet).

## Errors

`onq validate [<workflow>]` checks one workflow, or every workflow in the
data folder, and prints every error in a file at once, in file order:

```text
new-lead.yaml: step "post": http.url: secret "chat" is not defined (line 9)
```

That is the file, the step, the field (a path from the step: `http.url`,
`command.argv[1]`, `on.schedule.cron`), the message and the line. It exits
4 when anything is wrong. With `--json` it prints:

```json
{"ok":false,"workflows":["new-lead.yaml"],"errors":[{"file":"new-lead.yaml","step":"post","field":"http.url","line":9,"message":"secret \"chat\" is not defined"}]}
```

`step` is `""` for an error outside the steps, and `#2` for the second step
when it has no usable name; `line` is `0` when there is no one line to point
at.

## Worked examples

Each example is a file in `testdata/workflows/valid/`, and the acceptance
checks that the copy here matches it and validates.

### A webhook that posts JSON

A website posts each new lead to `/hooks/new-lead`; OnQ passes it to a chat
webhook kept as a secret.

<!-- fixture: testdata/workflows/valid/webhook-post-json.yaml -->
```yaml
name: New lead to chat
on:
  webhook:
    path: /hooks/new-lead
    secret: hook_token
steps:
  - name: post
    http:
      method: POST
      url: ${secrets.chat_webhook}
      json:
        text: "New lead: ${trigger.body.name} (${trigger.body.email})"
        source: website
```

### A schedule that runs a command and acts on its exit code

Every morning, check the disk; only when the check fails, post an alert.
`allow_failure` keeps the non-zero exit from failing the run.

<!-- fixture: testdata/workflows/valid/schedule-command.yaml -->
```yaml
name: Disk space check
on:
  schedule:
    cron: "0 7 * * *"
    timezone: Europe/London
steps:
  - name: check
    command:
      shell: test "$(df -P / | awk 'NR==2 {print $5}' | tr -d %)" -lt 90
      allow_failure: true
  - name: alert
    if: ${steps.check.exit_code != 0}
    http:
      method: POST
      url: ${secrets.chat_webhook}
      json:
        text: The disk on the server is over 90% full
```

### A poll that skips when a condition is false

Every five minutes, fetch the issues; each new one starts a run. Runs for
issues that are not open stop at once, and are recorded as `skipped`.

<!-- fixture: testdata/workflows/valid/poll-skip.yaml -->
```yaml
name: New open issues to chat
on:
  poll:
    url: https://api.example.com/issues
    headers:
      Authorization: Bearer ${secrets.api_token}
    every: 5m
    items: ${response.body.issues}
steps:
  - name: only_open
    if: ${trigger.item.state != "open"}
    stop: the issue is not open
  - name: post
    http:
      method: POST
      url: ${secrets.chat_webhook}
      json:
        text: "New issue: ${trigger.item.title}"
```

### A webhook that calls an MCP tool

A bug report form posts to `/hooks/bug-report`; OnQ files it with the
`create_issue` tool of the `tracker` server from the config above, then
posts what the tool said to chat.

<!-- fixture: testdata/workflows/valid/webhook-mcp.yaml -->
```yaml
name: Bug report to the tracker
on:
  webhook:
    path: /hooks/bug-report
steps:
  - name: file_issue
    mcp:
      server: tracker
      tool: create_issue
      arguments:
        title: "Bug: ${trigger.body.title}"
        body: ${trigger.body.details}
        labels: [bug, from-website]
  - name: tell_chat
    http:
      method: POST
      url: ${secrets.chat_webhook}
      json:
        text: "Filed: ${steps.file_issue.text}"
```

### A webhook that asks an agent

A support email arrives at `/hooks/support`; the `local` agent from the
config above reads it and answers in JSON, and chat hears about the urgent
ones.

<!-- fixture: testdata/workflows/valid/webhook-agent.yaml -->
```yaml
name: Triage support email
on:
  webhook:
    path: /hooks/support
steps:
  - name: triage
    agent:
      use: local
      system: You sort support email for a small team.
      prompt: >-
        Read this email and answer with JSON only:
        {"urgent": true or false, "summary": "one sentence"}.
      input: ${trigger.body}
      json: true
    timeout: 2m
  - name: alert
    if: ${steps.triage.json.urgent == true}
    http:
      method: POST
      url: ${secrets.chat_webhook}
      json:
        text: "Urgent: ${steps.triage.json.summary}"
```

### A webhook with delivery deduplication

A sender retries deliveries with a stable `Webhook-Id` header; `dedupe`
ensures retries return the original `run_id` without spawning duplicate runs.

<!-- fixture: testdata/workflows/valid/webhook-dedupe.yaml -->
```yaml
name: Deduped event webhook
on:
  webhook:
    path: /hooks/events
    secret: hook_token
    dedupe: ${trigger.headers['webhook-id']}
steps:
  - name: notify
    http:
      method: POST
      url: ${secrets.chat_webhook}
      json:
        text: "Event ${trigger.body.type}: ${trigger.body.id}"
```

### A cursor-paginated poll

An oldest-first event API paginates via `?after=${cursor}`. OnQ persists the
cursor after each fired item and follows pages while `has_more` is `true`.

<!-- fixture: testdata/workflows/valid/poll-cursor.yaml -->
```yaml
name: Paginated event feed
on:
  poll:
    url: https://api.example.com/events?after=${cursor}
    headers:
      Authorization: Bearer ${secrets.api_token}
    every: 1m
    items: ${response.body.events}
    cursor:
      start: "0"
      next: ${item.id}
      more: ${response.body.has_more}
steps:
  - name: post
    http:
      method: POST
      url: ${secrets.chat_webhook}
      json:
        text: "Event ${trigger.item.id}: ${trigger.item.title}"
```

More in `testdata/workflows/valid/`: a form body with `retry` and `timeout`
(`http-form.yaml`), exponential backoff (`retry-fails.yaml`), the `shell`
form with `dir` and `env` (`shell-command.yaml`) and an early stop
(`early-stop.yaml`).
