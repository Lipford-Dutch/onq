# Remote CLI

Use the `onq` command from a laptop, CI runner or agent against an `onq serve`
instance running on another machine (OnQ 0.3 or later). Every `--json` shape
and table matches local mode.

## Connect to a server

Point `onq` at a server in one of three ways, in order of precedence:

1. `--url <url>` on the command line.
2. `ONQ_URL` in the environment.
3. `--profile <name>`, or `default_profile` in the profile file.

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

- `default_profile` is used automatically when no `--profile`, `--url` or
  `ONQ_URL` is given.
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

When `--url`, `ONQ_URL`, `--profile` or `default_profile` is in effect,
local-only commands refuse with exit 2 and touch nothing on the local machine.

| Command | Mode | Notes |
|---|---|---|
| `list`, `validate`, `runs`, `show`, `logs` | Local or remote | Same `--json` shapes and columns in both modes |
| `run`, `rerun` | Local or remote | Remote supports `--no-wait` and `--timeout` |
| `pause`, `resume` | Local or remote | Toggles `enabled` on the workflow |
| `tokens create\|list\|revoke` | Local or remote | Remote requires `admin` scope |
| `secrets list` | Local or remote | Names only; values are never returned |
| `mcp list`, `agents list` | Local or remote | Configured servers, tools and agents |
| `push`, `pull`, `cancel` | Remote only | Require `--url`, `ONQ_URL` or `--profile` |
| `healthcheck` | Local or `--url` | Honours `--url` explicitly; ignores `ONQ_URL` |
| `secrets set`, `secrets rm` | Local only | Refused with exit 2 when remote is active |
| `users add\|list\|rm\|passwd\|role` | Local only | Refused with exit 2 when remote is active |
| `runs prune` | Local only | Refused with exit 2 when remote is active |
| `init`, `serve`, `mcp serve` | Local only | Refused with exit 2 when remote is active |
| `version`, `help` | Indifferent | Always work regardless of remote settings |

Run `onq <command> --help` or `-h` (exit 0) to see the exact flags a command
accepts; local-only commands omit the remote flags.

## Sync workflows with `pull` and `push`

`pull` writes the workflow file atomically (temp file and rename) and records
the pulled hash beside it in a hidden sidecar (`.<file>.onq-sync`) that
`onq serve` and `onq validate` ignore.

- `pull` refuses to overwrite a local file that differs from what was last
  pulled unless `--force` is given.
- `push` sends `If-Match` with the hash from the sidecar. If the remote
  workflow changed since the last pull, the server answers 412 and `push`
  refuses without `--force`.
- If there is no sidecar for the target slug, `push` creates the workflow when
  the slug does not exist on the server, and refuses without `--force` when it
  already exists.
- `--force` sends no precondition and overwrites; after a successful push, the
  sidecar is updated.

```text
onq pull hello --out ./hello.yaml
onq push ./hello.yaml
onq push ./hello.yaml --slug hello-copy
onq push ./hello.yaml --force
onq pull hello --out ./hello.yaml --force
```

## Run, wait, cancel, pause and resume

`onq run` and `onq rerun` against a remote server start the run, print its run
id right away, and wait until it finishes with no client timeout shorter than
the wait you ask for.

- `--no-wait` prints the run id and exits 0 immediately.
- `--timeout <duration>` bounds how long to wait. If the run is still running
  when the timeout ends, `onq` prints `run <id> is still running: onq show <id>`
  and exits 6 (never 5; exit 5 is only for a run that finished failed).
- If the network drops after the run id is known, the error names the run id so
  you can inspect it with `onq show <id>` instead of starting a duplicate.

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

| Scope | Allowed operations |
|---|---|
| `read` | `list`, `validate`, `runs`, `show`, `logs`, `pull`, `secrets list`, `mcp list`, `agents list`, `run --dry-run` |
| `run` | `run`, `rerun`, `cancel` (combine with `read` to poll status and inspect runs) |
| `edit` | `push`, `pause`, `resume`, creating/editing/deleting workflows |
| `admin` | `tokens create`, `tokens list`, `tokens revoke`, plus all of the above |

A `--workflows` allow-list restricts which workflow slugs a token may access.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | ok (including `--no-wait`, `help`, and `--help` / `-h`) |
| 1 | error (network, auth, conflict, non-OnQ API, or I/O failure) |
| 2 | usage (bad flag/argument, local-only command with remote active, past `--expires`) |
| 3 | not found (workflow, run, token or MCP server) |
| 4 | validation failed |
| 5 | run finished with status `failed` |
| 6 | timed out waiting for a remote run (`--timeout` ended while still running) |

See [INSTALL.md](INSTALL.md) for running `onq serve`, [FORMAT.md](FORMAT.md)
for the workflow file format, and [AGENTS-GUIDE.md](AGENTS-GUIDE.md) for the
`--json` contract.
