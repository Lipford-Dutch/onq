# OnQ for coding agents

How to turn a one-sentence request ("tell me when ...", "every morning ...")
into a workflow that has been run and read back, using only the `onq`
command. This is for an agent writing workflows for a person. The repo's own
`AGENTS.md` is a different file: it is for agents working on OnQ's code.

You need the file format, [FORMAT.md](FORMAT.md), open while you write, and
a data folder (`onq init <dir>`, then `export ONQ_DATA=<dir>`), or a remote
server ([REMOTE.md](REMOTE.md)). Add
`--json` to any command for output you can parse; it is never colored.

## The loop

1. **Read FORMAT.md.** One trigger under `on` (`schedule`, `webhook` or
   `poll`), then `steps` of kind `http`, `command`, `mcp`, `agent` or `stop`. Values
   pass between steps by name: `${steps.lookup.body.name}`. Copy the nearest
   file in [`examples/`](https://github.com/Lipford-Dutch/onq/tree/main/examples) rather than starting from nothing.
2. **Write the file** to `$ONQ_DATA/workflows/<slug>.yaml`. The slug is the
   name you run it by. Never put a secret's value in the file: write
   `${secrets.name}` and tell the person to run `onq secrets set name`
   (the value on standard input).
3. **Validate.** `onq validate <slug> --json`. It exits 4 when anything is
   wrong and lists every error at once.
4. **Fix from the errors.** Each has the file, step, field and line.
   Change that field, validate again, repeat until it exits 0.
5. **Run it by hand** with a sample trigger body: `onq run <slug> --payload
   sample.json --json`. The payload is what `trigger` holds; for a webhook
   it is `{"body": {...}}`, for a poll `{"item": {...}}`, for a schedule
   `{}`. Do this only when its steps are safe to run for real: a step that
   posts, sends or deletes does it.
6. **Read the result.** `onq show <run-id> --json` gives each step's
   input and output. Check that the values are the ones you meant, not
   only that the run is `ok`.
7. **Enable it.** There is nothing to switch on: a running `onq serve`
   reads the `workflows` folder every 2 seconds. Tell the person what you
   wrote, what you ran, and what is left for them (secrets, the URL a
   service must post to, a config entry for an MCP server).

## Exit codes

| Code | Meaning | Read |
|---|---|---|
| 0 | ok | |
| 1 | error (a file or the data folder cannot be read or written) | stderr |
| 2 | usage (wrong flag or arguments) | stderr |
| 3 | not found (workflow, run or MCP server) | stderr |
| 4 | validation failed, or a rerun refused (`rerun --check` too) | `errors` in `validate --json`; stderr |
| 5 | the run failed or was cancelled | `status` and `error` in the run |
| 6 | remote run still running when `--timeout` ended | stdout |
| 130 | interrupted while waiting (remote run keeps going) | stdout / stderr |

A run that ends `skipped` exits 0; a failed or cancelled `run --json` still
prints the run on stdout. With `--json`, errors on stderr are one JSON object:
`{"code":"...","detail":"..."}` (with `"status"` when an HTTP server answered).

## What you will read

`onq validate [<slug>] --json`: one object, errors in file order.

```json
{"ok":false,"workflows":["bad.yaml"],"errors":[{"file":"bad.yaml","step":"post","field":"http.url","line":11,"message":"secret \"chat\" is not defined"}]}
```

`step` is `""` for an error outside the steps; `line` is `0` when there is
no one line. A message often names the fix: `unknown key "jsn" (did you
mean "json"?)`. With `--online` it also asks MCP servers.

`onq run <slug> --json` and `onq show <id> --json`: a run with its steps.
Times are UTC; `duration_ms` is a number. Statuses are `queued` (waiting
for its turn), `running`, `ok`, `failed`, `cancelled` (a person or a token
stopped it; `show --json` adds `cancelled_by`, like `"keith"` or
`"token:ci"`, or `null` when nobody is known) and `skipped`. A failed or
cancelled `for_each` step's `output` is
`{count, results, failed_index, statuses}`, `null` in `results` for each
item that did not finish and each item's end in `statuses` (`ok`,
`failed`, `cancelled`, `not reached`); a rerun runs only the `null` ones. Before a rerun,
`onq rerun <id> --check` says what it would reuse, or why it would be
refused.

```json
{"id":10,"rerun_of":null,"workflow":"f","status":"failed","error":"step \"boom\": exit code 3: oops","started":"2026-11-30T11:57:51Z","duration_ms":23,"payload":{},
 "steps":[{"name":"boom","kind":"command","status":"failed","attempt":1,"attempts":1,"stopped":false,"duration_ms":10,"input":{"shell":"echo oops >&2; exit 3"},"output":{"exit_code":3,"stderr":"oops\n","stdout":""},"error":"exit code 3: oops"}]}
```

A step has one entry per attempt (`attempt` of `attempts`); a skipped step
has `attempt` 0 and `null` input and output. Secrets in `input`, `output`
and `error` read `•••• ${secrets.name}`. `onq runs [<slug>] --json` lists
`{"runs":[{"id","workflow","trigger","status","started","finished","duration_ms","error","rerun_of"}]}`
newest first, and `onq list --json` lists
`{"workflows":[{"slug","file","name","trigger","detail","steps","valid"}]}`.

Outputs you can use in later steps: `http` gives `status`, `ok`, `headers`
and `body`; `command` gives `exit_code`, `stdout` and `stderr`; `mcp` gives
`text`, `content`, `structured` and `is_error`; `agent` gives `text`, and
`json` with `json: true`.

## An agent step or a plain step

An `agent` step asks a model or an agent the person already has (named
under `agents` in `config.yaml`; `onq agents list` shows them) and costs
time, and often money, on every run. Use it only for what needs judgment
on words: sorting or summing up free text, pulling fields out of an email,
drafting a reply. Use `json: true` and an `if` on `steps.<name>.json` when
a later step acts on the answer. Anything a rule can decide (a status code,
a number over a limit, a field that is set, a date) is an `if` with an
expression, and a call to a known API is an `http` or `mcp` step: they are
fast, free and give the same answer every time. Never add an agent the
person has not configured; if `onq validate` says none is, tell them.

## Three requests

### "When someone posts their name to a webhook, say hello"

A webhook trigger and a command; stop when the name is missing.

<!-- workflow -->
```yaml
name: Hello webhook
on:
  webhook:
    path: /hooks/hello
steps:
  - name: need_a_name
    if: ${!has(trigger.body.name)}
    stop: the body has no name
  - name: greet
    command:
      argv: [echo, "Hello, ${trigger.body.name}!"]
```

Test with `{"body": {"name": "Ada"}}` (expect `ok`, and `Hello, Ada!` in
`greet`'s output) and with `{"body": {}}` (expect `skipped`).

### "Every morning at 7, tell me if it is cold in London"

A schedule with a time zone, an `http` GET, a `stop` that ends the run when
it is mild, then a push notification through ntfy.sh. Say that the person
needs `onq secrets set ntfy_topic` and a subscription to that topic.

<!-- workflow -->
```yaml
name: Weather alert
on:
  schedule:
    cron: "0 7 * * *"
    timezone: Europe/London
steps:
  - name: forecast
    http:
      url: "https://api.open-meteo.com/v1/forecast?latitude=51.51&longitude=-0.13&current=temperature_2m"
  - name: mild
    if: ${steps.forecast.body.current.temperature_2m > 3.0}
    stop: it is above 3 degrees
  - name: alert
    http:
      method: POST
      url: https://ntfy.sh
      json:
        topic: ${secrets.ntfy_topic}
        title: Cold morning
        message: "It is ${steps.forecast.body.current.temperature_2m} degrees in London."
```

Run it by hand: if it is mild, `forecast` is `ok`, `mild` is `ok` with
`stopped` true, and no notification was sent. To see the alert, lower the
test by editing `3.0` to `40.0`, run, then put it back.

### "Tell me when a new release of cli/cli comes out"

A poll: the first poll records what is there and fires nothing, so test the
steps with a made-up item. `key` names what makes an item the same one:
without it, a change anywhere in a release (its download counts, here)
would count as a new release.

<!-- workflow -->
```yaml
name: GitHub release watch
on:
  poll:
    url: https://api.github.com/repos/cli/cli/releases?per_page=5
    headers:
      Accept: application/vnd.github+json
    every: 30m
    items: ${response.body}
    key: ${item.id}
steps:
  - name: tell
    http:
      method: POST
      url: https://ntfy.sh
      json:
        topic: ${secrets.ntfy_topic}
        title: "New release: ${trigger.item.name}"
        message: ${trigger.item.html_url}
```

Test with `{"item": {"name": "v1.2.3", "html_url": "https://github.com/cli/cli/releases/tag/v1.2.3"}}`.

## Habits that save a round

- Read the error, not the whole file again: it names the field.
- `trigger` and an `http` body are not checked until a run; test with a
  payload shaped like the real one.
- A shell variable is `$VAR` or `$${VAR}`; a bare `${...}` is an OnQ expression.
- A `${...}` of any kind inside a `shell` line does not validate: the shell would run it as code. Use `argv`, or put the value in
  `env` and read `"$NAME"` in the line.
- A step that was skipped has no output; do not read it later without the
  same `if`.
- `onq mcp list <server>` shows a tool's arguments; `onq validate --online`
  checks them.

## Connect over MCP

```text
claude mcp add onq -- onq --data ~/onq-data mcp serve
claude mcp add --transport http onq http://127.0.0.1:8377/mcp --header "Authorization: Bearer $ONQ_MCP_TOKEN"
```

```toml
# ~/.codex/config.toml (HTTP: url = "http://127.0.0.1:8377/mcp", bearer_token_env_var = "ONQ_MCP_TOKEN")
[mcp_servers.onq]
command = "onq"
args = ["--data", "/path/to/onq-data", "mcp", "serve"]
```

Tools: `list_workflows`, `read_workflow`, `validate_workflow`, `write_workflow`, `delete_workflow`, `run_workflow`, `list_runs`, `read_run`, `rerun` (redacted JSON; fixable mistakes return tool errors). `write_workflow` validates before atomically replacing `<slug>.yaml` (optional `expected_hash` prevents clobbering); `delete_workflow` keeps history. On `serve`, both reload before returning, runs record trigger `mcp`, and `/mcp` behind a proxy or tunnel needs `trust_proxy: true` (else 403 invalid Host).

A token limited to some workflows (`onq tokens create <name> --workflows a,b`) sees only those: `list_runs` and `GET /api/v1/runs` and `/events` list only their runs and events, and a run or workflow outside the list answers "not found", as one that does not exist. The list limits a `read` or `run` token; an `edit` token can rewrite its workflows to read any secret, so the list does not keep secrets from it, and an `admin` token cannot have one. A revoked or changed token's open event stream ends.
