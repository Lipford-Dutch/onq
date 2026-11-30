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

A file has exactly three keys:

| Key | Required | What it is |
|---|---|---|
| `name` | yes | A short title, as text. |
| `on` | yes | The one trigger that starts a run. |
| `steps` | yes | The steps, run in order, one at a time. At least one. |

Rules that apply everywhere:

- Every key has one spelling. A key the format does not define is an error,
  and so is a key written twice in the same map.
- YAML anchors and aliases (`&name`, `*name`, `<<`) are not supported; write
  values out.
- Any value may hold an expression, written `${ ... }` (see Expressions);
  `on` is the exception, see each trigger.
- Durations are written like `30s`, `5m`, `1h` or `1h30m`.

## Triggers: `on`

`on` holds exactly one of `schedule`, `webhook` or `poll`. Nothing in `on`
may use an expression except where the table says so. Whatever the trigger,
`onq run <workflow>` fires a workflow by hand.

| Trigger | Key | Required | What it is |
|---|---|---|---|
| `schedule` | `cron` | yes | Five fields: minute, hour, day of month, month, day of week. Numbers, `*`, ranges `1-5`, lists `1,15` and steps `*/10`. Day of week is 0 to 7, Sunday is 0 or 7. No names like `MON`. |
| | `timezone` | no | A time zone name like `Europe/Paris`. Default: the server's. |
| `webhook` | `path` | yes | Starts with `/hooks/`, then letters, digits, `.`, `_`, `~`, `-` and `/`. A POST to this path starts a run. |
| | `secret` | no | The name of a secret the sender must present; requests without it are refused. |
| `poll` | `url` | yes | An `http` or `https` URL fetched every `every`. May use `secrets`. |
| | `headers` | no | A map of header name to text. May use `secrets`. |
| | `every` | yes | How often to fetch, a duration of at least `10s`. |
| | `items` | yes | One expression that picks a list out of the response, like `${response.body.items}`. `response` has `status`, `headers`, `body` and `ok`, as an `http` step's output. Each item OnQ has not seen before starts one run. |

What `trigger` holds in a run:

| How the run started | `trigger` |
|---|---|
| `schedule` | `{time}`: when it fired, as text like `2026-11-30T09:00:00Z`. |
| `webhook` | `{body, headers, query}`: the request body (parsed when it is JSON, else text), header names in lower case, and query parameters. |
| `poll` | `{item}`: one item from the list `items` picked. |
| `onq run --payload p.json` | The JSON in the file, as it is. Without `--payload`, `{}`. |

## Steps

Every step is a map with a `name`, exactly one kind key, and optionally
`if`, `retry` and `timeout`.

| Key | Required | What it is |
|---|---|---|
| `name` | yes | Lowercase letters, digits and `_`, starting with a letter: `post_message`. Unique in the file. Later steps read this step's output as `steps.<name>`. |
| `if` | no | One expression that gives true or false, like `${steps.check.exit_code != 0}`. When it is false the step is skipped. `true` and `false` are allowed too. |
| `retry` | no | `{attempts: 3, delay: 10s}`: try up to `attempts` times in all (1 to 10), waiting `delay` (default `1s`) before the second try. Checked now; acted on from M2. |
| `timeout` | no | A duration; the step fails if it takes longer. Checked now; acted on from M2. |
| `http`, `command` or `stop` | one of them | The kind of step and its settings, below. |

### `http`: send one request

| Input | Required | What it is |
|---|---|---|
| `url` | yes | An `http` or `https` URL. |
| `method` | no | `GET` (the default), `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD` or `OPTIONS`. |
| `headers` | no | A map of header name to text. |
| `json` | no | Any value; sent as JSON with `Content-Type: application/json`. |
| `form` | no | A map of field name to text; sent as `application/x-www-form-urlencoded`. A request has `json` or `form`, not both. |
| `allow_failure` | no | `true` keeps a status outside 200 to 299 from failing the step; read `ok` and `status` instead. |

| Output | Type | What it is |
|---|---|---|
| `status` | number | The status code, like `200`. |
| `ok` | true or false | Whether the status is 200 to 299. |
| `headers` | map | Response headers, names in lower case: `steps.get.headers["content-type"]`. |
| `body` | any | Parsed JSON when the response says it is JSON, else text. A response that says it is JSON and is not fails the step. |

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

The program inherits OnQ's environment, except the `ONQ_SECRET_*`
variables: pass a secret explicitly through `env`. More than 1 MiB on either
stream fails the step. A program that cannot be started fails the step.

### `stop`: end the run early, as a success

`stop` takes the reason as text and gives the output `reason`. Put an `if`
on it to stop only sometimes; the steps after it do not run.

## Expressions

An expression is [CEL](https://cel.dev) written inside `${ ... }`, in any
value of a step and where the trigger table allows it.

Names, the same in every field of every step:

| Name | What it is |
|---|---|
| `trigger` | What started the run (see Triggers). |
| `steps.<name>.<output>` | An output of an earlier step: `steps.lookup.status`. Only steps above this one; never itself. |
| `secrets.<name>` | A secret's value, as text. |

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
- An expression is stopped if it does too much work, so a mistake cannot
  hang a run.

`onq validate` checks every expression before anything runs: syntax, names,
that a step it reads exists and comes earlier, that the output it reads
exists, that a secret is defined, and types it can know (an `http` step's
`status` is a number; `stdout` is text). What it cannot know: fields inside
`trigger`, and fields under an `http` step's `body`, because they depend on
what arrives. A mistake there fails the step when the run gets to it, with
the expression in the message.

A step that was skipped has no output. A later step that reads it fails;
give it the same `if`, or guard it with a `stop`.

## Secrets

A workflow names a secret, never its value. `secrets.chat_webhook` is the
environment variable `ONQ_SECRET_CHAT_WEBHOOK`. A secret set to the empty
string is not defined. Wherever OnQ prints a value
that came from a secret it shows `•••• ${secrets.chat_webhook}` instead.

## Runs

`onq run <workflow> [--payload <file>]` runs the steps in order. For each
step: if its `if` is false it is `skipped`; otherwise its expressions are
filled in and it runs, and it is `ok` or `failed`. The run stops at the
first failed step or at a `stop` step.

A run ends with one of these statuses:

| Status | When |
|---|---|
| `ok` | No step failed and at least one step that is not `stop` ran. |
| `failed` | A step failed. `onq run` exits 5. |
| `skipped` | Nothing was done: every step was skipped by its `if`, or a `stop` step ended the run before any other step ran. |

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

More in `testdata/workflows/valid/`: a form body with `retry` and `timeout`
(`http-form.yaml`), the `shell` form with `dir` and `env`
(`shell-command.yaml`) and an early stop (`early-stop.yaml`).
