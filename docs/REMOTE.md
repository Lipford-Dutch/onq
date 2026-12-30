# Remote CLI

Use the `onq` command from a laptop, CI runner or agent against an `onq serve`
instance running on another machine (OnQ 0.3 or later). Every `--json` shape
and table matches local mode.

## Try a connection

The desktop switcher changes only the desktop app. The CLI needs its
own server address and token.

Start with the [answer workflow](INSTALL.md#try-a-webhook-in-the-default-image)
on a test server. Ask its operator for a token limited to `answer`.
To follow the editing example below, the operator can run this in the
server's terminal with `ONQ_DATA` set to the server's data folder.

```sh
onq --data "$ONQ_DATA" tokens create answer-test --scopes read,edit,run --workflows answer --expires 1d
```

Save the token when it appears. The operator can pass it to you privately.
In Bash on your computer, use the server's address below. Paste the
token at the prompt and press Enter.

```sh
export ONQ_URL=https://onq.example.com
read -rs -p 'OnQ token: ' ONQ_TOKEN
echo
export ONQ_TOKEN
onq list
```

Look for `answer` and `/hooks/answer`. Keep this terminal open to
[edit the test workflow](#edit-a-test-workflow-on-another-machine).

To return to local work, clear the two variables and name your local
folder explicitly. This example uses the folder from [Install](INSTALL.md#first-run).

```sh
unset ONQ_URL ONQ_TOKEN
export ONQ_DATA="$HOME/onq-data"
onq --data "$ONQ_DATA" list
```

## Connect to a server

Flags beat environment variables, and environment variables beat the profile
file's `default_profile`:

| Given | Target |
|---|---|
| `--data <dir>` together with `--url` or `--profile` | Usage error (exit 2) |
| `--data <dir>` | Local (beats `ONQ_URL` and `default_profile`) |
| `--url <url>` or `--profile <name>` | Remote |
| `ONQ_URL` | Remote (local-only commands refuse with exit 2 unless `--data` is passed) |
| `ONQ_DATA` | Local (beats `default_profile`) |
| `default_profile` in profile file | Remote for remote-capable commands only; local-only commands still run locally |
| None of the above | Local default data folder |

Authentication uses a scoped bearer token from `ONQ_TOKEN` by default, or from
another variable named by `--token-env <var>`. Create tokens on the server with
`onq tokens create` or on `/tokens` in the web UI.

```text
export ONQ_URL=https://onq.example.com
export ONQ_TOKEN=onq_tk_...
onq list
onq --url https://onq.example.com --token-env MY_ONQ_TOKEN list --json
```

The client never follows HTTP redirects and requires `application/json` or
`application/problem+json` on every response. Pointing it at an older OnQ
server, a login page or a reverse proxy returning HTML fails with exit 1. With
`--json`, errors are written as one JSON object on stderr.

## Edit a test workflow on another machine

Use a test server with the [answer webhook](INSTALL.md#try-a-webhook-in-the-default-image)
already running. Start with a new, empty folder on your computer.
Use the server's address and a [token](#manage-tokens) with `read`, `edit`
and `run` for `answer`. Set `ONQ_URL` and `ONQ_TOKEN` as described above.

### Check which copy you are changing

```sh
onq list
```

Check that the list shows `answer` and the trigger `/hooks/answer`. If it
doesn't, stop and check the address and your access.

```sh
onq pull answer --out ./answer.yaml
```

Open `answer.yaml` in a text editor. The new copy says `enabled: false`.
The server's webhook is still on. Change just the first line to
`name: Order received` and save. Keep the hidden file beside it. OnQ
uses it to notice if the server's copy changes.

### Check the file, then send it back

```sh
onq --data . validate ./answer.yaml
```

The dot tells OnQ to use this folder for the local check, even with
`ONQ_URL` set. Look for `answer.yaml: ok` before you continue.

```sh
onq push ./answer.yaml
onq list
```

OnQ reports whether the server's copy is on or paused. Look for **Order
received** on the `answer` row. To change the server's state deliberately,
use `onq pause answer` or `onq resume answer` against that server.

### Run it and check the result

```sh
printf '%s\n' '{"body":{"order":42}}' > order.json
onq run answer --payload order.json
onq runs answer --limit 1
onq logs --workflow answer --limit 3
```

The run command prints a number. Look for that number and `run.finished`
in the log. Use `onq show` followed by the number to inspect the reply.
The output includes `"received":42`. A manual run has no waiting caller,
so `sent` is false. A webhook request sends the reply to the caller.

### If the server changed while you were editing

If the push says the workflow changed since the last pull, keep your file.
Pull the current version into a separate, empty folder.

```sh
mkdir current
onq pull answer --out current/answer.yaml
```

Compare the two files and apply the edits you still want to
`current/answer.yaml`. Check that copy and push from its new path.

```sh
onq --data . validate current/answer.yaml && onq push current/answer.yaml
```

Keep working from the new copy. Its hidden file records the latest push.
Using `--force` on the older copy could overwrite someone else's work.

## Profiles

Store named server connections in `~/.config/onq/config.yaml` (or
`$XDG_CONFIG_HOME/onq/config.yaml` on Linux, `%USERPROFILE%\.config\onq\config.yaml`
on Windows):

```yaml
default_profile: prod
profiles:
  prod:
    url: https://onq.example.com
    token_env: ONQ_PROD_TOKEN
  staging:
    url: https://staging.onq.example.com
    token: onq_tk_...
```

- `default_profile` is used automatically by commands that can work remotely
  when no `--profile`, `--url`, `--data`, `ONQ_URL` or `ONQ_DATA` is given.
  Local-only commands (`serve`, `init`, `mcp serve`, `users`, `secrets set|rm`,
  `runs prune`, `rerun --check`) never fail because of `default_profile` alone.
- `token_env` names an environment variable holding the bearer token
  (recommended). `token` stores the token inline.
- **File permissions (0600 rule):** if any profile stores an inline `token`,
  `onq` refuses to read the file unless only the owner can access it
  (`chmod 600 ~/.config/onq/config.yaml`).
- Naming a profile with `--profile <name>` that does not exist fails with an
  error naming the config file.

```text
onq --profile prod list
```

## Remote vs. local-only commands

When `--url`, `--profile`, or `ONQ_URL` (without `--data`) is in effect,
local-only commands refuse with exit 2 and touch nothing on the local machine.
Pass `--data <dir>` to override `ONQ_URL` and run locally.

| Command | Mode | Notes |
|---|---|---|
| `list`, `validate`, `runs`, `show`, `logs` | Local or remote | Same `--json` shapes and columns in both modes |
| `run`, `rerun` | Local or remote | Remote supports `--no-wait` and `--timeout` (`rerun --check` is local-only) |
| `pause`, `resume` | Local or remote | Toggles `enabled` on the workflow |
| `tokens create\|list\|revoke` | Local or remote | Remote requires `admin` scope |
| `secrets list` | Local or remote | Names only; values are never returned |
| `mcp list`, `agents list` | Local or remote | Configured servers, tools and agents; a server's tools need `run` remotely |
| `push`, `pull`, `cancel` | Remote only | Require `--url`, `ONQ_URL`, `--profile`, or `default_profile` |
| `healthcheck` | Local or remote | Follows the target rule above (`--listen` forces local) |
| `secrets set`, `secrets rm` | Local only | Refused with exit 2 under `--url`/`--profile`/`ONQ_URL` |
| `users add\|list\|rm\|passwd\|role` | Local only | Refused with exit 2 under `--url`/`--profile`/`ONQ_URL` |
| `runs prune` | Local only | Refused with exit 2 under `--url`/`--profile`/`ONQ_URL` |
| `init`, `serve`, `mcp serve` | Local only | Refused with exit 2 under `--url`/`--profile`/`ONQ_URL` |
| `version`, `help` | Indifferent | Always work regardless of remote settings |

Run `onq <command> --help` or `-h` (exit 0) to see the exact flags a command
accepts; local-only commands omit the remote flags.

## Sync workflows with `pull` and `push`

`pull` writes the workflow file atomically (temp file and rename) and records
the pulled hash beside it in a hidden sidecar (`.<file>.onq-sync`) that
`onq serve` and `onq validate` ignore.

- `pull` writes the workflow paused (`enabled: false`), whatever the server's
  file says, so nothing starts it by itself until you turn it on. It prints the
  command that does, such as `onq --data ~/onq-data resume hello`. The `--data`
  matters: with `ONQ_URL` or a default profile set, a plain `onq resume hello`
  goes to the server.
- When a pull changes a workflow that is on here, it is paused again: check
  what changed, then turn it on. Until then its webhook answers `503` and its
  schedule and poll do not run. "Changes" compares the text: a different
  comment, blank line or order of keys pauses it too. When only its on/off line
  differs, or nothing does, it stays on, and the file is not written over.
  Turning a workflow on or off here does not count as a local edit.
- `pull --enable` switches the workflow on here at once. A running `onq serve`
  can start it within seconds.
- `push` leaves the workflow on or paused as it was on the server when you last
  pulled or pushed it. Turning your copy on or off, by `pull`, `--enable`,
  `onq pause` or `onq resume`, does not reach the server. Use `onq pause` or
  `onq resume` against the server for that. `--force` also undoes a pause or
  resume made on the server since. A file with no pull record is sent as it is.
  With another `--slug`, `push` makes another workflow, which is on or paused as
  your copy is: paused, after a plain pull.
- Update OnQ on every machine that pushes. v0.6.0 and older send your copy's own
  state, so they can switch the workflow off or on on the server. The first push
  after the update does too when the sync file was written by one of them. Pull
  again after updating and before editing, to record the server's state.
- `pull` rejects malformed YAML and invalid workflow structure before writing
  either file. Missing local secrets, agents or MCP servers produce warnings
  so you can still edit a workflow that runs on the server.
- `pull` refuses to overwrite a local file that differs from what was last
  pulled unless `--force` is given.
- Without `--out`, `pull` also refuses to replace the file of a workflow with
  another name, such as `hello` when you pull `Hello` on a disk that ignores
  case, unless `--force` is given. It refuses a name that holds `?`, `*`, `<`,
  `>`, `|` or `"`, which Windows does not allow in a file name. Use `--out` to
  choose the file in both cases.
- `push` uses the sidecar's slug as the default target when `--slug` is not
  given (even if the file was pulled under another filename) and sends
  `If-Match` with the hash from the sidecar. If the remote workflow changed
  since the last pull, the server answers 412 and `push` refuses without
  `--force`.
- If there is no sidecar for the target slug, `push` creates the workflow when
  the slug does not exist on the server, and refuses without `--force` when it
  already exists.
- `--force` sends no precondition and overwrites; after a successful push, the
  sidecar is updated. Passing `--slug <other>` does not move the file's sidecar
  off the slug it was pulled from, so the next plain `onq push` still updates
  the original workflow.

```text
onq pull hello --out ./hello.yaml
onq push ./hello.yaml
onq push ./hello.yaml --slug hello-copy
onq push ./hello.yaml --force
onq pull hello --out ./hello.yaml --force
onq pull hello --enable
```

## Run, wait, cancel, pause and resume

`onq run` and `onq rerun` against a remote server start the run, print its run
id right away, and wait until it finishes with no client timeout shorter than
the wait you ask for.

- `--no-wait` prints the run id and exits 0 immediately.
- `--timeout <duration>` bounds how long to wait. If the run is still running
  when the timeout ends, `onq` prints `run <id> is still running: onq show <id>`
  and exits 6 (never 5; exit 5 is only for a run that finished failed or
  cancelled).
- Pressing **Ctrl-C** while waiting stops waiting and exits 130 without
  cancelling the run on the server (`onq cancel <id>` cancels it).
- Transient network errors during polling are retried with backoff; if polling
  still fails after retries, the error names the run id so you can inspect it
  with `onq show <id>` instead of starting a duplicate.

```text
onq run hello
onq run hello --no-wait
onq run hello --timeout 30s
onq rerun 1 --all --no-wait
onq cancel 1
onq pause hello
onq resume hello
```

## Stream events with `logs`

Without `--after`, `onq logs` shows the newest 50 events in ascending order
(change the count with `--limit <n>`) and prints a hint on stderr when older
events exist.

With `--follow`, `onq logs` streams new events over Server-Sent Events,
reconnecting with backoff from the last sequence seen (`Last-Event-ID`). It
prints one line on stderr when the stream drops and one line when it is back,
and exits 1 only if it gives up or the server refuses authentication (401/403).

```text
onq logs --limit 20
onq logs --workflow hello --after 10
onq logs --follow --workflow hello
```

## Manage tokens

Create, list and revoke scoped tokens locally or against a remote server (with
an `admin` token). `--expires` accepts a duration (`30d`, `24h`) or a future
RFC 3339 timestamp; timestamps in the past are refused with exit 2.

```text
onq tokens create ci-runner --scopes read,run --workflows hello --expires 30d
onq tokens list
onq tokens revoke ci-runner
```

### Token scopes

Read access comes with every scope (`run`, `edit` and `admin` all include
`read`).

| Scope | Allowed operations |
|---|---|
| `read` | `list`, `validate`, `runs`, `show`, `logs`, `pull`, `secrets list`, `mcp list` (servers only), `agents list`, `run --dry-run` |
| `run` | Everything in `read`, plus `run`, `rerun`, `cancel`, `mcp list <server>` and `validate --online` (both start the configured MCP servers) |
| `edit` | Everything in `read`, plus `push`, `pause`, `resume`, creating/editing/deleting workflows |
| `admin` | Everything above, plus `tokens create`, `tokens list`, `tokens revoke` |

A `--workflows` allow-list restricts which workflow slugs a token may access.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | ok (including `--no-wait`, `help`, and `--help` / `-h`) |
| 1 | error (network, auth, conflict, non-OnQ API, or I/O failure) |
| 2 | usage (bad flag/argument, `--data` with `--url`/`--profile`, local-only command under remote, past `--expires`) |
| 3 | not found (workflow, run, token or MCP server) |
| 4 | validation failed |
| 5 | run finished with status `failed` or `cancelled` |
| 6 | timed out waiting for a remote run (`--timeout` ended while still running) |
| 130 | interrupted while waiting (Ctrl-C / SIGINT; the remote run keeps going) |

See [INSTALL.md](INSTALL.md) for running `onq serve`, [FORMAT.md](FORMAT.md)
for the workflow file format, and [AGENTS-GUIDE.md](AGENTS-GUIDE.md) for the
`--json` contract.
