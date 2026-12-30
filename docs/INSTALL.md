# Install OnQ

OnQ is one binary, `onq`. This guide takes you from nothing to a workflow
that a webhook fires, then covers secrets, MCP servers, running it as a
service, putting it on the internet, backups and upgrades. To control a
running server from another machine, see [REMOTE.md](REMOTE.md). The file
format is in [FORMAT.md](FORMAT.md); ready-made workflows are in
[`examples/`](https://github.com/Lipford-Dutch/onq/tree/main/examples).

For a window instead of a terminal, [install the desktop app](DESKTOP.md).
For a container, go to [Docker](#docker). If someone already runs OnQ,
open their server in your browser or [connect remotely](REMOTE.md).
Each server keeps its own workflows and runs. The desktop and CLI use
[separate local folders](DESKTOP.md#where-your-data-lives) by default.

## Get `onq`

### Download a release

Releases are on <https://github.com/Lipford-Dutch/onq/releases/latest>, one archive
per system: `onq_<version>_<os>_<arch>.tar.gz` for `linux` and `darwin`
(macOS), and `onq_<version>_windows_<arch>.zip` for Windows, on `amd64` and
`arm64`. Each holds the binary, `LICENSE`, `README.md`
and `licenses/` with the texts for the fonts (`OFL-Geist.txt`) and icons
(`ISC-Lucide.txt`) the web UI embeds. `checksums.txt` lists their SHA-256
hashes.

### Windows PowerShell

Download the Windows CLI zip for your processor and `checksums.txt`
from the same release. Put just those two downloads in a new folder
and open PowerShell there. The commands use a new data folder under
your home directory. Stop if any command fails.

```powershell
$zip = Get-Item .\onq_*_windows_*.zip
$hash = (Get-FileHash $zip.FullName -Algorithm SHA256).Hash
$pattern = '^' + $hash + '\s+\*?' + [regex]::Escape($zip.Name) + '$'
if (-not (Select-String -Path .\checksums.txt -Pattern $pattern)) { throw "Checksum mismatch" }
Expand-Archive -LiteralPath $zip.FullName -DestinationPath .
$onq = Join-Path $zip.DirectoryName ($zip.BaseName + '\onq.exe')
& $onq version
$env:ONQ_DATA = Join-Path $HOME 'onq-data'
& $onq init $env:ONQ_DATA
& $onq run hello
& $onq serve
```

Look for `run hello: ok`, then open <http://127.0.0.1:8377/> and check
**Runs**. Keep PowerShell open while you [try a workflow](first-workflow.md).
Press Ctrl-C to stop the server. In a fresh PowerShell window, open the
same folder and repeat the lines that set `$zip`, `$onq` and `$env:ONQ_DATA`.
Run `& $onq serve` to start again. Skip `init` for an existing folder.

### Linux and macOS

The first line asks GitHub for the latest release. Check that it prints a
tag before continuing. Stop if a command fails or the checksum is wrong.

```text
release=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/Lipford-Dutch/onq/releases/latest | sed -n 's|^.*/releases/tag/\(v[0-9][0-9.]*\)$|\1|p') && printf '%s\n' "$release"
VERSION=${release#v} OS=linux ARCH=amd64        # darwin for macOS; arm64 for Apple silicon and ARM servers
BASE=https://github.com/Lipford-Dutch/onq/releases/download/v${VERSION:?No release found}
curl -fsSLO $BASE/onq_${VERSION}_${OS}_${ARCH}.tar.gz
curl -fsSLO $BASE/checksums.txt
grep " onq_${VERSION}_${OS}_${ARCH}.tar.gz\$" checksums.txt | sha256sum -c -    # macOS: shasum -a 256 -c -
tar -xzf onq_${VERSION}_${OS}_${ARCH}.tar.gz
sudo install -m 0755 onq_${VERSION}_${OS}_${ARCH}/onq /usr/local/bin/onq
onq version
```

`sha256sum -c` must print `OK`. The binaries are not signed or notarized.
A file downloaded with a browser on macOS is quarantined; `curl` does not
quarantine it, and `xattr -d com.apple.quarantine onq` clears it.

### Build from source

For a local build, use the Go version in `go.mod`. For [Docker](#docker),
you only need the source files and Docker.

The first command asks GitHub which release is the latest. Git fetches
that release. Its “detached HEAD” message is expected. On Windows, use
Git Bash. Without Git, download **Source code (zip)** from the
[latest release](https://github.com/Lipford-Dutch/onq/releases/latest)
and unpack it. Rename the unpacked folder `onq` and open it in a terminal
in place of these commands.

```sh
release=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/Lipford-Dutch/onq/releases/latest | sed -n 's|^.*/releases/tag/\(v[0-9][0-9.]*\)$|\1|p') && printf '%s\n' "$release"
git clone --branch "${release:?No release found}" https://github.com/Lipford-Dutch/onq.git
cd onq
```

For a local build, run these commands in that folder.

```sh
CGO_ENABLED=0 go build -o onq ./cmd/onq
./onq version
```

A build from a Git checkout reports `dev` and a short commit ID. Copy
`onq` somewhere on your `PATH`, or use `./onq` in what follows.

### Desktop app

The desktop app for macOS, Windows and Linux (a DMG, a Windows installer,
and a `.deb` and an AppImage) is on the same releases page. It bundles
`onq`, runs it for you on a loopback port with its own data folder, and can
switch to a remote OnQ server instead. [DESKTOP.md](DESKTOP.md) covers where
it keeps its data, how it stops, and remote profiles. The rest of this guide
is about the `onq` command and `onq serve`, which the app runs for you.

## First run

A data folder holds everything OnQ keeps: workflows, `config.yaml`, secrets
and the run history. Make one, and tell `onq` where it is.

```text
$ onq init ~/onq-data
Created /home/you/onq-data with a sample workflow, /home/you/onq-data/workflows/hello.yaml.
Try it: onq --data /home/you/onq-data run hello
$ export ONQ_DATA=~/onq-data
$ onq validate
hello.yaml: ok
$ onq run hello
ok       greet          0.00s
skipped  nothing_said
ok       repeat         0.00s
run hello: ok in 0.00s (onq show 1)
$ onq runs
STATUS   RUN  WORKFLOW  STARTED                TOOK  TRIGGER
ok         1  hello     2026-11-30 06:40:19   0.00s  manual
```

(With `ONQ_DATA` already naming the folder, the second line is just
`Try it: onq run hello`.) Without `ONQ_DATA` or `--data <dir>`, `onq` looks
in `~/.local/share/onq` on Linux (`$XDG_DATA_HOME/onq` when that is set),
`~/Library/Application Support/onq` on macOS, and `%LocalAppData%\onq` on
Windows. Both `onq init` and a new desktop workspace set `retention.max_age`
to `90d` in the data folder's `config.yaml`. Check that file for your
[history limits](FORMAT.md#run-history). Change the limits and restart
OnQ to apply them. Without either limit, OnQ keeps history until you prune it.
`onq show 1` prints its steps with their input and output, and
`onq show 1 --json` the same for a program to read.

### Stop the sample schedule

When `onq serve` runs, `hello` runs at 09:00 Monday to Friday in the
server's time zone. To keep it for manual runs only, pause it. In each
new terminal, set `ONQ_DATA` again so OnQ finds the same folder.

```sh
export ONQ_DATA=~/onq-data
onq pause hello
```

Look for `Paused workflow hello.` You can still use `onq run hello`.

### A workflow fired by a webhook

A workflow is a file in the `workflows` folder. Save this one as
`~/onq-data/workflows/hello-webhook.yaml` (it is also `examples/hello-webhook.yaml`):

<!-- example: examples/hello-webhook.yaml -->
```yaml
# Hello webhook: answers each POST to /hooks/hello by running a command.
# A body without a name stops the run early, as a success (skipped).
# Triggers: webhook. Steps: stop, command.
#
# Needs: nothing
# Try it: onq run examples/hello-webhook.yaml --payload examples/payloads/hello-webhook.json
# Live:   copy it into the workflows folder of the data folder, run onq serve, then
#         curl -X POST localhost:8377/hooks/hello -H 'Content-Type: application/json' -d '{"name": "Ada"}'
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

Check it, try it by hand with a sample payload, then start the server and
post to it from another terminal:

```text
$ onq validate hello-webhook
hello-webhook.yaml: ok
$ echo '{"body": {"name": "Ada"}}' > payload.json
$ onq run hello-webhook --payload payload.json
skipped  need_a_name
ok       greet         0.01s
run hello-webhook: ok in 0.01s (onq show 2)

$ onq serve
```

Wait for `event=listening`. In the second terminal, point OnQ at the same
data folder. Use the `run_id` from your reply in the last command.

```text
$ export ONQ_DATA=~/onq-data

$ curl -X POST localhost:8377/hooks/hello -H 'Content-Type: application/json' -d '{"name": "Ada"}'
{"run_id":3,"status":"running"}
$ onq show 3
```

Look for `ok` next to `greet` and the greeting in its output.

`onq serve` keeps running; stop it with Ctrl-C. While it runs it reads the
workflows folder every 2 seconds, so a file you add or edit takes effect
without a restart, and an edit that does not validate is logged while the
last good version keeps running. It listens on `127.0.0.1:8377` only. To
change that, set `listen` in `config.yaml` or pass `--listen`.

The webhook trigger can also require a secret in the `X-OnQ-Secret` header;
see Secrets below and `examples/forward-webhook.yaml`.

### Outbound connections

By default, workflows can call local services, including Ollama on loopback
and hosts on a private LAN or Tailscale. OnQ blocks cloud metadata and
credential services by default even on those networks: all of link-local
(`169.254.0.0/16`, which holds `169.254.169.254` and the ECS credentials
address `169.254.170.2`, and `fe80::/10`), `fd00:ec2::254`,
`100.100.100.200` and `168.63.129.16`. An IPv6 address that carries an IPv4
one, NAT64 (`64:ff9b::/96`, and the local-use `64:ff9b:1::/48`, read the
same way: the IPv4 address is its last 32 bits, so the other RFC 6052
prefix lengths under the local-use prefix are not unwrapped), 6to4
(`2002::/16`), Teredo (`2001::/32`) or IPv4-compatible (`::a.b.c.d`), must
pass every rule for the IPv4 address too, as if that were dialed.

To restrict private access, add this to `config.yaml` and restart `onq serve`.
This example permits the LAN except for its gateway.

<!-- config: examples/config/network.yaml -->
```yaml
network:
  allow_private: false
  block_metadata: true
  allow_cidrs: [192.168.1.0/24]
  deny_cidrs: [192.168.1.1/32]
```

- `block_metadata` defaults to `true` and takes priority over every exception,
  `allow_cidrs` included. Setting it to `false` leaves the other rules in
  effect; to reach a link-local device, set it to `false` and list the
  metadata addresses in `deny_cidrs`.
- `deny_cidrs` blocks matching addresses even if `allow_cidrs` includes them.
  Both lists accept IPv4 and IPv6 prefixes. An invalid prefix stops config loading.
- `allow_private` defaults to `true`. With `false`, only public unicast
  destinations and explicit exceptions in `allow_cidrs` are allowed. To reach
  local services, include `127.0.0.1/32` and `::1/128` as needed.
  The allow list adds exceptions. Other public addresses remain reachable.

OnQ checks the resolved address before each new connection, including after
redirects, for HTTP steps, polls, HTTP agents and HTTP MCP servers. These
requests connect directly and ignore environment proxy settings. Commands,
stdio servers and external tools control their own networking. Use host or
container network rules to restrict those processes.

### Monitoring

`GET /healthz` is public. A bad workflow file or a failed poll changes
`status` from `ok` to `degraded`. Check the `invalid` and `poll_errors`
counts, then look in the server log for details. Both states return HTTP 200
and `ok: true` so Docker and `onq healthcheck` keep treating the server as live.

Scrape `GET /metrics` with a bearer token that has the `read` scope.
Like the REST API, an open loopback server also accepts direct local requests
without a token. The Prometheus text response contains aggregate values only.

- `onq_runs_total` counts runs completed by this server since startup by
  status (`ok`, `failed`, `cancelled`, `skipped`). Pruning history leaves these counts intact.
- `onq_runs_in_progress`, `onq_workflows_loaded`, `onq_workflows_invalid`
  and `onq_poll_errors` show current counts. A workflow with an invalid edit
  can still run its last valid version and count toward both workflow gauges.
- `onq_uptime_seconds` reports elapsed seconds since startup.

### Writing your own

1. Copy an example from [`examples/`](https://github.com/Lipford-Dutch/onq/tree/main/examples) or start from the
   [format](FORMAT.md): a `name`, one trigger under `on`, and `steps`.
2. `onq validate <workflow>` prints every mistake with its file, step and
   field, and exits 4 when there is one. Fix them from what it says.
3. `onq run <workflow> --payload payload.json` runs it by hand, with the
   trigger's data from the file. `onq show <run-id>` shows what each step
   got and gave.
4. Leave the file in the `workflows` folder of a running `onq serve`: that
   is the whole of "enabling" it.

Agents can follow the same loop; [AGENTS-GUIDE.md](AGENTS-GUIDE.md) writes it
out.

### Edit in the browser

While `onq serve` runs, you can also create, edit, check and delete workflows
as YAML text in the web UI at <http://127.0.0.1:8377/>:

- Click **New workflow** on the workflows page to start from the sample
  workflow; the name becomes `<name>.yaml` in the `workflows` folder.
- Open any workflow and click **Edit** (even if the file on disk currently has
  errors). **Check** validates the text with the same rules as `onq validate`
  without writing; **Save** validates and writes the file atomically, then
  reloads `onq serve` immediately.
- If the file on disk changed while the editor was open, Save writes nothing,
  shows the current file on disk below, and lets you compare before saving
  again.
- Click **Delete** on a workflow's page to confirm removing its `.yaml` file;
  past runs stay in the run history.

## Secrets

A workflow names a secret and never holds its value:
`${secrets.chat_webhook}`. A secret comes from the secrets file or from the
environment.

```text
$ printf '%s' 'https://chat.example.com/hook/abc123' | onq secrets set chat_webhook
secret chat_webhook set in /home/you/onq-data/secrets
$ onq secrets list
chat_webhook
$ onq secrets rm chat_webhook
```

`set` reads the value from standard input, so it stays out of your shell
history. The file `secrets` in the data folder is written with mode `0600`,
and OnQ refuses to read it if other users can. The environment also works,
and wins: `ONQ_SECRET_CHAT_WEBHOOK=... onq serve` defines `chat_webhook`. A
value must be at least 8 characters. Wherever OnQ would print or store a
secret's value, in run output, history and logs, it prints
`•••• ${secrets.chat_webhook}` instead.

Admins can also add or replace a secret on **Settings** by entering its
name and new value. **Delete** beside a file entry asks first, then removes
the stored value. Both use the same private file as the CLI, and a notice
confirms each change. The page never returns a value. Each secret shows
where it comes from (the file, the environment, or both, where the
environment wins) and what uses it: workflows, notifications, MCP servers,
agents, the web login; secrets that something uses and nobody has set are
listed as missing. Deleting asks first and says what stops working. An environment variable still
wins after an edit or deletion, and the page says so. Restart `onq serve`
to change the shared login password (`web_password`).

The `ONQ_SECRET_*` variables are not passed on to `command` steps or MCP
servers; hand one on through the step's `env`.

## Signed run notifications

Store the receiver’s Standard Webhooks signing key with
`onq secrets set lifecycle_key`. Use the complete `whsec_` value followed
by its base64 key material. Add targets to `config.yaml` and restart serve.

    notifications:
      - url: https://example.org/onq
        secret_ref: lifecycle_key
        events: [run.failed, run.succeeded, run.started, run.cancelled]

Omit `events` for failures only. A run a person or a token cancels sends
`run.cancelled`, never `run.failed`, so it pages nobody unless a target
lists `run.cancelled`; its error says who, like `cancelled by keith`. Each JSON POST includes `type`, `workflow`,
`run_id`, `status` and `started`. Completed runs include `finished`. Failures
include a redacted error summary and the failed step when known. Trigger
payloads and step inputs and outputs stay out of the message.

Verify the Standard Webhooks 1.0 headers `webhook-id`, `webhook-timestamp`
and `webhook-signature` against the raw body. OnQ signs
`id.timestamp.body` with HMAC-SHA256 and prefixes the base64 result with
`v1,`. Deduplicate by message ID. Deliveries can arrive out of order.

The same network rules apply as for HTTP steps. Redirects are disabled.
Delivery runs in the background with a three-second timeout per attempt.
Network errors, 408, 429 and 5xx responses get up to three retries after
200, 400 and 800 ms. Delivery is best effort. OnQ drops new deliveries
when 32 are in flight. Standalone commands wait for delivery before exiting.

## Connect an MCP server

An `mcp` step calls a tool on an MCP server you already have. List the
servers under `mcp_servers` in `config.yaml` in the data folder. This one is
the reference "everything" server, free and local; it needs Node.js for
`npx`:

<!-- config: examples/config/config.yaml -->
```yaml
# The config.yaml that examples/mcp-echo.yaml needs. Copy the mcp_servers
# block into the config.yaml in your data folder.
mcp_servers:
  everything:
    command: [npx, -y, "@modelcontextprotocol/server-everything"]
```

Then copy `examples/mcp-echo.yaml` into the `workflows` folder and try it:

```text
$ onq mcp list
SERVER      TRANSPORT  STARTS
everything  stdio      npx -y @modelcontextprotocol/server-everything
$ onq mcp list everything          # starts it and lists its tools
echo
  Echoes back the input string
  message  string  required  Message to echo
...
$ onq validate --online mcp-echo   # also checks the tool and its arguments
mcp-echo.yaml: ok
$ echo '{"body": {"word": "hello"}}' > payload.json
$ onq run mcp-echo --payload payload.json
ok       say    3.04s
ok       show   0.00s
run mcp-echo: ok in 3.05s (onq show 4)
```

`onq mcp list <server>` shows the tool names and arguments to write in a step. A server over HTTP is a `url`
instead of a `command`, with `headers` that may hold `${secrets.<name>}`;
FORMAT.md has the whole table. Config changes need a restart of `onq serve`.

### Expose OnQ as an MCP server

OnQ can also act as an MCP server so a coding agent can list, read, validate,
write, delete and run workflows and inspect runs:

- **Over stdio:** run `onq --data <dir> mcp serve`. It writes only MCP frames
  to standard output and can run beside a live `onq serve` on the same data
  folder. It reads one message per line, 4 MiB at most; a longer line, or one
  that is not a JSON-RPC message, is answered with an error (`id: null` when
  the line has no usable id) and the session goes on.
- **Over HTTP on `onq serve` (`POST /mcp`):** set the secret `mcp_token` (at
  least 8 characters) before starting `serve`, then send
  `Authorization: Bearer <token>` on requests to `/mcp`:

```text
$ printf '%s' 'choose-a-long-mcp-token' | onq secrets set mcp_token
$ onq serve
time=... event=listening addr=127.0.0.1:8377 version=... workflows=2 invalid=0 web=open-loopback mcp=on
```

`mcp_token` is read at start, like `web_password` (restart `onq serve` after
changing it). Without `mcp_token`, `/mcp` returns `404` and the log says
`mcp=off`. Like `/hooks/`, `/mcp` is outside the web UI login and form
checks; wrong tokens are slowed by client address (honoring `trust_proxy`):
after 5 wrong tokens from one address, each try from it waits a second, then
longer, up to 5 minutes. A right token does not clear that count, so one
client's valid token cannot wipe the wrong ones another sent. A right
scoped token (`onq_tk_...`, see Tokens below) is never slowed: it is random
and long, so there is nothing to guess. The legacy `mcp_token`, which you
chose, goes through the count even when right, so a client using it can be
slowed by wrong tokens sent from its own address. Runs `/mcp` starts are
recorded with the trigger `mcp`. If you expose `/mcp` behind a reverse proxy or tunnel, set
`trust_proxy: true` in `config.yaml`: without it, requests arriving on
`127.0.0.1` with a non-localhost `Host` header are refused with `403` (invalid
Host).

Connect Claude Code (stdio or HTTP):

```text
claude mcp add onq -- onq --data ~/onq-data mcp serve
claude mcp add --transport http onq http://127.0.0.1:8377/mcp --header "Authorization: Bearer $ONQ_MCP_TOKEN"
```

Or Codex in `~/.codex/config.toml`:

```toml
[mcp_servers.onq]
command = "onq"
args = ["--data", "/path/to/onq-data", "mcp", "serve"]

[mcp_servers.onq-http]
url = "http://127.0.0.1:8377/mcp"
bearer_token_env_var = "ONQ_MCP_TOKEN"
```

See [AGENTS-GUIDE.md](AGENTS-GUIDE.md) for the tool list.

### Tokens

Scoped tokens let a script, a CI job or an agent use `/api/v1` and `/mcp`
without the one `mcp_token`. They live in `tokens.yaml` in the data folder,
each stored only as a hash; `onq serve` notices a change at once. Make one on
the machine, or as an admin on the web UI's Tokens page or with
`POST /api/v1/tokens`:

```text
$ onq tokens create ci --scopes read,run --workflows deploy,build --expires 30d
```

The token is shown once. Send it as `Authorization: Bearer <token>`.

- **Scopes.** `read` sees workflows, runs and events, and validates and
  dry-runs workflows. `run` also starts runs, re-runs and cancels them, and
  starts the MCP servers in `config.yaml`: listing a server's tools
  (`GET /api/v1/mcp-servers/{name}/tools`, MCP `list_mcp_tools`) and
  validating with `online: true` run the server's command, so they need
  `run`. `edit` also writes, pauses and deletes workflows. `admin` can do
  everything, including making and revoking tokens.
- **`--workflows`** limits what a `read` or `run` token sees and starts to
  the workflows named: other workflows and their runs and events are not
  listed, and asking for one by name or run id is answered as if it did not
  exist. A token with a list cannot save an `on.run` trigger that watches a
  workflow outside it, or every workflow (no `workflows` key): that run
  would read the watched runs' errors. It is not a secrecy boundary for an
  `edit` token: an `edit` token can change its workflows to read any secret
  by name and run any command, so treat it like an editor's account. An `admin` token cannot be limited
  (it can make an unlimited token), so `--workflows` with `admin` is
  refused. A `tokens.yaml` from before this rule that gives an admin token a
  list still loads; the token is listed as allowed `all` workflows and
  `serve` logs `event=token-workflows-ignored` naming it at start.
- **Revoking** (`onq tokens revoke <name>`) takes effect at once, also for an
  event stream (`GET /api/v1/events` as `text/event-stream`) the token has
  open: the stream ends. So does a change to the token's scopes or
  workflows, or its expiry.
- Wrong tokens are slowed as on `/mcp` (above); a right scoped token is
  never slowed.
- **`Idempotency-Key`** (REST) and `idempotency_key` (MCP) belong to the
  token that sends them: two tokens using one key start two runs.

`GET /api/v1/openapi.json` describes the API, with the scope each endpoint
needs; [AGENTS-GUIDE.md](AGENTS-GUIDE.md#the-same-over-rest) covers
`Idempotency-Key`, `If-Match`, the rerun options, the dry run and reading the
newest events with `?tail=`.

## Connect an agent

OnQ needs no agent and ships none: nothing in it calls a model unless a
workflow has an `agent` step. When you want one, an `agent` step hands a
prompt, and data, to an agent or a model you already have, and later steps
use its answer. Name what you have under `agents` in `config.yaml` in the
data folder. An agent is one of two kinds:

- a `command`: a program that reads the prompt on standard input and prints
  the answer, such as `claude -p` (Claude Code) or `codex exec -` (Codex);
- a `url`: an OpenAI-compatible API, with its `model`, such as a local
  Ollama or llama.cpp server or a hosted service. Its key, if it needs one,
  is a secret: `onq secrets set openai_key`, then `api_key: openai_key`.

<!-- config: examples/config/agents.yaml -->
```yaml
# The agents block that examples/support-triage.yaml needs, with one agent
# of each kind OnQ can ask. Copy it into the config.yaml in your data
# folder and keep the ones you have; the example uses local.
agents:
  # Claude Code: with -p it reads the prompt on standard input and prints the answer.
  claude:
    command: [claude, -p]
  # Codex: exec reads the prompt on standard input when it is given "-".
  codex:
    command: [codex, exec, --skip-git-repo-check, "-"]
  # An OpenAI-compatible server on this machine, such as Ollama.
  local:
    url: http://127.0.0.1:11434/v1
    model: llama3.2
  # A hosted API. The key is a secret: onq secrets set openai_key
  hosted:
    url: https://api.openai.com/v1
    model: gpt-4o-mini
    api_key: openai_key
```

Then copy `examples/support-triage.yaml` into the `workflows` folder and
try it with whichever agent you have, by changing its `use`:

```text
$ onq agents list
AGENT   KIND     RUNS                                MODEL
claude  command  claude -p                           -
codex   command  codex exec --skip-git-repo-check -  -
hosted  url      https://api.openai.com/v1           gpt-4o-mini
local   url      http://127.0.0.1:11434/v1           llama3.2
$ onq validate support-triage      # checks that the agent is named; asks nothing
support-triage.yaml: ok
$ onq run support-triage --payload examples/payloads/support-triage.json
ok       triage  2.41s
ok       alert   0.00s
run support-triage: ok in 2.41s (onq show 1)
```

A `command` agent runs as the user OnQ runs as, with that user's login to
the tool, and an agent such as Claude Code or Codex can act on the machine
as far as its own settings allow. Give it the permissions you would give a
`command` step. An agent step's answers are kept in the run history like
any step's output. Config changes need a restart of `onq serve`.

[AGENTS-GUIDE.md](AGENTS-GUIDE.md) says when a workflow is better off with
an agent step and when a plain step does the job.

## The web UI

`onq serve` also serves a web UI on the same address, at
<http://127.0.0.1:8377/>. It shows the workflows (each with its file path,
its trigger and any validation errors), the runs, one run with every
step's input, output, duration and attempts, and a Settings page
(`/settings`) showing the version, data folder, listen address, concurrency,
proxy, retention, network, notification and `git_commit_on_save` settings,
the login lockout, configured MCP servers and agents (with secrets by name
only) and defined secret names (never values). A workflow's page has a button
to fire it by hand. **Re-run** (or **Re-run all steps**) starts over. On a
failed or cancelled run, **Re-run from <step>** reuses the outputs of the
steps before it. Those buttons reuse the stored payload; to change it, expand
**Edit trigger payload before re-running** and use **Re-run with this
payload**. The editor numbers its lines and lists the
secret, MCP server and agent names a workflow can use. The header also includes a
theme toggle (system, light, or dark) and a `Docs` link, which opens
`https://lipfordutch.com/onq/docs/` by default; set `docs_url` in `config.yaml`
to point it at another `http` or `https` address. New workflow, Edit and
Delete change the workflow files themselves, as plain text, after
checking them as `onq validate` does. What each person may do follows their
role (see [Accounts](#accounts)): only an editor or admin fires, re-runs or
changes a workflow. Editors see only secret, MCP server and agent names
on Settings. Admins also see server details and can manage secrets.

To record workflow changes locally, set `git_commit_on_save: true` in
`config.yaml` and restart OnQ. This is off by default. Install Git and
initialize a Git repository in `workflows/` itself (recommended, so the
secrets file, accounts, tokens and database stay outside the repository).
If the data folder itself is the Git repository, add `secrets`,
`secrets.lock`, `users.yaml*`, `tokens.yaml*`, `onq.db*`, `serve.lock` and
`.accounts-enabled` to `.gitignore` so a `git add -A` cannot commit them;
`onq serve` logs a warning at start if the data folder is the repository
and `secrets` is not ignored. If `workflows/` merely sits inside a larger
parent repository (such as a home-directory dotfiles repo), OnQ skips the
commit and reports why rather than committing into the enclosing repository.
Each create, edit, pause, resume or deletion through the web UI, REST or MCP
commits just that workflow, with the account or token name when available.
The local pause and resume commands also use this setting. OnQ never pushes.
An unchanged save or deleting a workflow that was never committed skips the
commit. If Git skips or fails a commit, the file change still stands, the
reason is logged, and the browser editor shows it.

![The run page](screenshots/run-light.png#only-light)
![The run page](screenshots/run-dark.png#only-dark)

Who can open it follows one rule:

- **There is an account** (in `users.yaml`, see [Accounts](#accounts)):
  every page asks for a name and password, on any address, `127.0.0.1`
  included, and each account's role says what it may do. `web_password`
  no longer logs anyone in, and it stays retired: the first account leaves
  a file named `.accounts-enabled` in the data folder, so emptying
  `users.yaml` later locks everyone out until `onq users add <name>` adds
  an account. Keep that file in backups.
- **No account, and a password is set** (the secret `web_password`, at
  least 8 characters): every page asks for it, on any address. It is one
  shared login that may do everything. `web_password` is read at start, so
  setting or changing it takes effect after restarting `onq serve`.
- **No account, no password and `onq serve` on a loopback address**
  (`127.0.0.1`, the default, or `::1` or `localhost`) **without
  `trust_proxy`**: no login; only this machine can reach it. A request that came through a
  proxy or a tunnel (it has a `Forwarded` or `X-Forwarded-*` header, or a
  `Host` other than `localhost`, `127.0.0.1` or `[::1]`) is refused with
  403: give OnQ a login first. `/hooks/` and `/healthz` still answer it.
- **No account, no password and any other address, or `trust_proxy: true`**
  (below): `onq serve` refuses to start.

`/hooks/`, `/healthz` and (when `mcp_token` is set) `/mcp` stay open to the
web login in every mode; webhooks and `/mcp` have their own secrets. The
`listening` log line says which modes are in force: `web=accounts`,
`web=password` or `web=open-loopback`, and `mcp=on` or `mcp=off`.

```text
$ onq serve --listen 0.0.0.0:8377
onq: serve listens on [::]:8377, beyond this machine, so the web UI needs a password or an account and has neither.
Add an account with: onq users add <name>, or set a shared password with: onq secrets set web_password (or the variable ONQ_SECRET_WEB_PASSWORD); or listen on 127.0.0.1.
$ onq users add keith
Password for keith:
Again:
account keith added as admin to /home/keith/.local/share/onq/users.yaml
$ onq serve --listen 0.0.0.0:8377
time=... event=listening addr=[::]:8377 version=... workflows=2 invalid=0 web=accounts
```

A login lasts 30 days, until Log out, or until `serve` restarts. Wrong
passwords are counted for each name from each address: after 5 wrong
passwords for one name, the next try for that name waits a second, then
longer, up to 5 minutes. After 20 wrong passwords from one address for any
names, every try from it waits the same way. The refusal says which count
it was: too many wrong passwords for this account, or from this address.
A right password clears only
its own name's count from that address, never another name's and never the
address's, which empties an hour after its last wrong password. An IPv6
address counts by its /64, the block one client usually holds. Only four passwords are checked at a time, so a flood of
logins cannot slow the workflows down; a login that finds them all busy
for 5 seconds is asked to try again.

## Accounts

More than one person can log in, each with their own name, password and
role. The accounts live in `users.yaml` in the data folder, beside
`secrets`: mode `0600` (OnQ refuses the file when other users can read it),
each password stored only as a salted PBKDF2-SHA256 hash. Change them with
`onq users` on the machine or, as an admin, on the web UI's Users page;
`onq serve` notices a change to the file and applies it at once.

| Role | May |
|---|---|
| `viewer` | read workflows and runs, set the theme, change their own display name and password |
| `editor` | also see names on Settings and fire, re-run, create, edit and delete workflows |
| `admin` | also manage secrets, see server details and manage accounts on the Users page |

**An editor is trusted with the machine.** A `command` step runs anything
as the user OnQ runs as, so whoever can fire or change a workflow can run
commands there. Give `editor` and `admin` only to people you would give a
shell; give everyone else `viewer`.

```text
onq users add <name> [--role viewer|editor|admin] [--display "Their Name"]
onq users list [--json]
onq users passwd <name>
onq users role <name> <role>
onq users rm <name>
```

A password is read from the terminal without being shown, twice, or from
standard input when it is not a terminal (`onq users add ann < password-file`);
never from the command line. It has 10 to 256 characters. A name is 1 to 32
lower case letters, digits, `-` and `_`.

**The first account** is an admin (`onq users add` makes it one when the file
is empty). Add it with `onq users add <name>`, or in the browser: the
shared-password login, or the open UI on `127.0.0.1`, may open
`/users` as an admin. Creating the first account retires the shared password
and the open access: from then on every address needs an account, and the
browser that made it logs in again. Remove `web_password` once everyone has
an account: `onq secrets rm web_password`.

A run fired or re-run by hand from the web UI records the account that fired
it: the run list and the run's page say `manual, by keith`, and `onq show` and
`onq runs --json` carry it as `fired_by`. A trigger, or `onq run` from the
CLI, records no one.

Changing an account's role or password, or removing it, logs it out
everywhere; changing your own password on your profile (`/profile`, the
name at the right of the header) logs out your other browsers only. There
is always at least one admin: the last one can be neither removed nor given
a lesser role.

**Lost the last admin's password?** On the machine, as the user OnQ runs as:
`onq users passwd <name>` sets a new one, and `onq users list` shows the names.

## Run it as a service

### systemd

[`deploy/onq.service`](https://github.com/Lipford-Dutch/onq/blob/main/deploy/onq.service) runs `onq serve` as a dedicated
user, keeps its data in `/var/lib/onq`, restarts it on failure and turns on
the hardening that leaves `command` steps working.

```text
sudo useradd --system --home-dir /var/lib/onq --shell /usr/sbin/nologin onq
sudo install -m 0755 onq /usr/local/bin/onq
sudo install -d -o onq -g onq -m 0700 /var/lib/onq
sudo -u onq onq init /var/lib/onq
sudo install -m 0644 deploy/onq.service /etc/systemd/system/onq.service
sudo systemctl enable --now onq
journalctl -u onq -f
```

Put workflows in `/var/lib/onq/workflows/` (owned by `onq`). Secrets:
`printf '%s' "$VALUE" | sudo -u onq onq --data /var/lib/onq secrets set name`,
or lines of `ONQ_SECRET_<NAME>=value` in `/etc/onq/env` (mode `0600`, owned
by root), which the unit reads when the file exists; `ONQ_SECRET_WEB_PASSWORD`
goes there too, for the web UI's password (see "Put it on the internet").
`command` steps run as
the `onq` user, so they can read and write only what that user can.

### Docker

Start with the [released source files](#build-from-source). Run the
commands from the `onq` folder. The default image runs as a non-root user
and stores data in `/data`. It has no shell. Use the webhook below for
your first run in this image.

If you used a zip, set `release` to the tag printed on its release page,
including the leading `v`. Choose either Docker or Compose. Replace the sample
password before starting. Keep an existing environment file when upgrading.

**The container listens beyond localhost, so the web UI needs a password
or an account, and `onq` will not start with neither.** Put it in a file only you can read
and hand the file to Docker; it is never in the image or in a Compose file:

```text
install -m 0600 /dev/null onq.env
echo "ONQ_SECRET_WEB_PASSWORD=choose-a-long-password" >> onq.env
docker build --build-arg VERSION="${release#v}" -t onq .
docker run -d --name onq --stop-timeout 45 -p 127.0.0.1:8377:8377 -v onq-data:/data --env-file onq.env onq
```

`VERSION` is what `onq version` and `/healthz` report; without it the image
says `dev`. Other `ONQ_SECRET_<NAME>` lines in the same file are secrets for workflows.
Behind a proxy, add `trust_proxy: true` to `config.yaml` in the volume (see
"Put it on the internet").
Instead of the file, `printf '%s' "$PASSWORD" | docker run --rm -i -v onq-data:/data onq secrets set web_password`
stores the password in the volume before the first start. For
[accounts](#accounts) instead, add the first one to the volume the same way:
`printf '%s\n' "$PASSWORD" | docker run --rm -i -v onq-data:/data onq users add keith`.

As an alternative, Compose uses `deploy/compose.yaml`
with a named volume, a port bound to localhost and the password from
`deploy/onq.env` (Git ignores it):

```text
install -m 0600 /dev/null deploy/onq.env
echo "ONQ_SECRET_WEB_PASSWORD=choose-a-long-password" >> deploy/onq.env
ONQ_VERSION="${release#v}" docker compose -f deploy/compose.yaml up -d --build
```

#### Try a webhook in the default image

Save this as `answer.yaml` in the current folder. It sends the order number
back to the caller without starting an external program.

<!-- workflow -->
```yaml
name: Answer a webhook
on:
  webhook:
    path: /hooks/answer
    respond:
      mode: sync
steps:
  - name: reply
    respond:
      json:
        received: ${trigger.body.order}
```

Copy the file into the running container and check it.

```sh
docker cp answer.yaml onq:/data/workflows/
docker exec onq /onq validate answer
```

With Compose, use these two commands instead.

```sh
docker compose -f deploy/compose.yaml cp answer.yaml onq:/data/workflows/
docker compose -f deploy/compose.yaml exec onq /onq validate answer
```

After `answer.yaml: ok`, allow two seconds for OnQ to reload the folder.
Send a request from the host.

```sh
curl -fsS -H 'Content-Type: application/json' -d '{"order":42}' http://127.0.0.1:8377/hooks/answer
```

You should see `{"received":42}`. Open <http://127.0.0.1:8377/>, sign in
and choose **Runs**. The `answer` run should say **ok**.

#### Workflows that need a shell

**The default image has no shell and no programs, so `command` steps cannot
run in it** (`exec: "echo": executable file not found`). `http` steps and
MCP servers reached by `url` work. For `command` steps, build on a base
that has what you need, with one line:

```text
docker build --build-arg RUNTIME=alpine:3.22 --build-arg VERSION="$(git describe --tags --always | sed 's/^v//')" -t onq .
```

In Compose, uncomment the `RUNTIME` line under `build: args:`, and set
`ONQ_VERSION` when you build so the image reports its version. A base with a shell is
also what an MCP server started with `npx` or `uvx` needs, plus Node.js or
Python in it. `onq init /data` in a new volume writes the sample
`hello.yaml`, which uses `echo`, so it fails in the default image.

The image has a `HEALTHCHECK`: `onq healthcheck` asks the serve in the
container for `/healthz` and exits 1 when it does not answer ok, with no
shell or `curl` needed, so `docker ps` shows the container as `healthy` or
`unhealthy`. It asks port 8377 on loopback, or the `listen` in
`config.yaml`; if you start `serve` on another port, override it with
`--health-cmd "/onq healthcheck --listen 127.0.0.1:<port>"` (Compose:
`healthcheck: test: [CMD, /onq, healthcheck, --listen, "127.0.0.1:<port>"]`).

The image keeps `LICENSE` and the font and icon licences in `/licenses`,
as the release archives do.

## Put it on the internet

OnQ speaks plain HTTP. To take webhooks, or the web UI, from the internet,
put a reverse proxy or a tunnel in front of it that gives it HTTPS: a
webhook secret and the web password travel in headers and forms, so without
HTTPS anyone on the path can read them. Webhook bodies are limited to 1 MiB
whichever way they arrive.

### The whole site: webhooks and the web UI

A proxy or tunnel on the same machine reaches OnQ on `127.0.0.1`, so keep
`listen` at its default, set a password, and tell OnQ to trust the proxy's
headers:

```text
printf '%s' 'choose-a-long-password' | onq secrets set web_password
```

`web_password` is read when `onq serve` starts, so restart `onq serve` after
setting or changing it.

```text
trust_proxy: true      # in config.yaml; restart onq serve
```

Then point the proxy or tunnel at `http://127.0.0.1:8377` and pass everything
through. Every page is behind the login; `/hooks/` and `/healthz` stay open.
`onq serve` refuses to start with `trust_proxy: true` and neither an account
nor a password.

Caddy gets its certificate by itself:

```text
onq.example.com {
	reverse_proxy 127.0.0.1:8377
}
```

nginx, with a certificate you already have:

```text
server {
    listen 443 ssl;
    server_name onq.example.com;
    ssl_certificate     /etc/ssl/onq.example.com.pem;
    ssl_certificate_key /etc/ssl/onq.example.com.key;

    location / {
        proxy_pass http://127.0.0.1:8377;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        client_max_body_size 1m;
    }
}
```

A tunnel (a Cloudflare Tunnel, Tailscale Funnel, ngrok and the like) needs
no open port: point it at `http://127.0.0.1:8377` and it gives you an HTTPS
address.

- **`X-Forwarded-Proto: https`** is the header that tells OnQ the request
  arrived over TLS. With `trust_proxy: true` OnQ believes it and marks the
  login's cookies `Secure`; without `trust_proxy` they are not `Secure`.
  Caddy sets the header itself; the nginx block above does; check what your
  tunnel sends.
- **`X-Forwarded-For`** is read the same way: wrong passwords are counted by
  the browser's address, not the proxy's. OnQ takes the last address in the
  header, the one your proxy wrote; anything before it came from the client.
  Behind two proxies (a CDN in front of your own proxy, say), the last
  address is the first proxy's, so every client shares one count, and 20
  wrong passwords from anyone slow everyone. Have the proxy next to OnQ
  replace the header with the client address it trusts, or run one proxy.
- Set `trust_proxy` only when a proxy you control is the one reaching OnQ,
  since anyone who can reach OnQ directly could send these headers. Keep
  OnQ's port closed to the outside.
- The proxy must pass the original `Host` header (both snippets do), or the
  web UI's form checks refuse the posts.

### Webhooks only

If the web UI should not be on the internet at all, pass only `/hooks/`
through, and the password is optional. Caddy:

```text
onq.example.com {
	@hooks path /hooks/*
	reverse_proxy @hooks 127.0.0.1:8377
}
```

For nginx, change `location /` to `location /hooks/` in the block above. In
that setup, leave `trust_proxy` off, and reach the web UI over an SSH tunnel
from your own machine: `ssh -L 8377:127.0.0.1:8377 yourserver`, then open
<http://127.0.0.1:8377/>.

## Back up the data folder

Use the data folder of the OnQ instance you want to back up. Check
**Settings** as an admin or [find the desktop folder](DESKTOP.md#where-your-data-lives).
Keep a separate copy of any service settings, environment files and scripts
outside that folder. Store backups somewhere private on another device.

| What | Where | Back it up? |
|---|---|---|
| Workflows | `workflows/` | Yes. They are the whole of what you wrote; keep them in Git too. |
| Settings | `config.yaml` | Yes. |
| Secrets | `secrets` (mode `0600`) | Yes, somewhere private. Or keep them in your password manager and set them again. |
| Accounts | `users.yaml` (mode `0600`) | Yes, somewhere private. It holds password hashes, never passwords. |
| Run history and poll cursors | `onq.db` (and `onq.db-wal`, `onq.db-shm` while running) | If you want the past. Deleting it loses history, never a workflow, but a poll then starts again with a first poll. To delete only old runs, use [`onq runs prune` or `retention`](FORMAT.md#run-history). |
| API tokens and account state | `tokens.yaml`, `.accounts-enabled` when present | Yes. Include hidden files. |
| Locks | `serve.lock`, `users.yaml.lock` | No. |

### Partial copy while OnQ runs

This copies only the database, workflows and settings. It needs SQLite's
`sqlite3` command, an existing database and `config.yaml`. Set `ONQ_DATA`
to your data folder first. Choose a new backup folder for each copy.
Stop if any command fails.

```sh
(
  umask 077
  mkdir "$HOME/onq-partial" &&
  sqlite3 "${ONQ_DATA:?Set ONQ_DATA first}/onq.db" ".backup '$HOME/onq-partial/onq.db'" &&
  cp -R "$ONQ_DATA/workflows" "$ONQ_DATA/config.yaml" "$HOME/onq-partial/"
)
```

The [backup workflow](examples.md#backup-workflows) copies just the
workflows and settings. Neither copy is a full backup.

### Back up the whole folder

Stop the service, quit the desktop app or press Ctrl-C in the terminal
running `onq serve`. Wait for it to exit. Keep other writers stopped.
The commands below use a new private folder outside `ONQ_DATA`.

```sh
(
  umask 077
  mkdir "$HOME/onq-backup" &&
  tar -C "${ONQ_DATA:?Set ONQ_DATA first}" -czf "$HOME/onq-backup/data.tar.gz" . &&
  tar -tzf "$HOME/onq-backup/data.tar.gz" >/dev/null
)
```

### Check a restore

Leave the original folder untouched. Pick a new name if `onq-restored`
already exists. Use the same OnQ version and supply any external settings
needed for validation. Restore only an archive you trust.

```sh
restored="$HOME/onq-restored"
(
  umask 077
  mkdir "$restored" &&
  tar -xzf "$HOME/onq-backup/data.tar.gz" -C "$restored" &&
  onq --data "$restored" validate &&
  onq --data "$restored" runs
)
```

Check that your workflows pass and the run list includes the last run
you expected. If either check fails, keep the original and check the archive
and settings. To switch over, point your service or `ONQ_DATA` at the
restored folder. For desktop, keep the app closed and move the original
folder aside before putting the checked copy at the original path.
Start only one copy. Check **Workflows** and **Runs** before retiring
the old data.

### Back up and restore a Docker volume

Set `container` to the container name from Docker and `image` to the
same OnQ image used to start it. For the Docker run example these are
`onq` and `onq`. For Compose use the actual container name and `onq:local`.
Keep the environment file separately. This stops OnQ and uses Alpine to
read the mounted data without changing it.

```sh
docker stop "$container"
(
  umask 077
  mkdir "$HOME/onq-volume-backup" &&
  docker run --rm --volumes-from "$container:ro" alpine:3.22 tar -C /data -czf - . > "$HOME/onq-volume-backup/data.tar.gz" &&
  tar -tzf "$HOME/onq-volume-backup/data.tar.gz" >/dev/null
)
```

For a routine backup, restart the original container with
`docker start "$container"`. To recover instead, leave it stopped.
The next commands create an empty volume and print its name. Save that
name. They leave the original volume attached to the stopped container.

```sh
restored_volume=$(docker volume create) &&
printf '%s\n' "$restored_volume" &&
docker run --rm -i -v "$restored_volume:/data" alpine:3.22 tar -C /data -xzf - < "$HOME/onq-volume-backup/data.tar.gz" &&
docker run --rm -v "$restored_volume:/data" "$image" --data /data validate &&
docker run --rm -v "$restored_volume:/data" "$image" --data /data runs
```

Check the workflow names and recent runs. If validation needs environment
variables, supply the same environment file to both OnQ checks.
To use the restored volume, start a replacement container with a new name,
the same settings and the printed volume name in place of `onq-data`.
For Compose, declare the volume as external and set its `name` to the
printed name. Keep the old volume until you have checked the running
replacement. If a check fails, stop the replacement before restarting the
original.

## Upgrade

[Back up the data folder](#back-up-the-data-folder) first. If you installed
a binary, [download the latest release](#download-a-release). Stop the
service before replacing the binary. If you used a zip, unpack the new
release separately and keep your existing data and settings.

Skip the Git steps for a downloaded binary or zip. For a Git checkout,
open the folder you originally cloned.

If you used to update with `git pull`, your copy may be newer than the latest
release. Check before switching so you never start an older version on
updated data.

```sh
git fetch --tags
release=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/Lipford-Dutch/onq/releases/latest | sed -n 's|^.*/releases/tag/\(v[0-9][0-9.]*\)$|\1|p') && printf '%s\n' "$release"
git rev-list --count "refs/tags/$release..HEAD"
```

The second line prints the release name. If it prints nothing, check your
connection and try again. Stop if any command reports an error.

- **0**: go ahead with the update.
- **Any higher number**: your copy has changes the release does not include,
  so wait for the next release.

Continue in the same terminal so Git uses the release you just checked.

```sh
git checkout "$release"
```

For a source build, repeat the [build and install steps](#build-from-source)
in your existing checkout. For [Docker](#docker), skip the first-time setup. Keep the same data volume and environment
file. With Compose, run this from the checkout.

```sh
ONQ_VERSION="${release#v}" docker compose -f deploy/compose.yaml up -d --build
```

If you used `docker run` above, rebuild the image first. Stop the old
container with `docker stop onq` and rename it with
`docker rename onq onq-previous` (choose an unused name). Repeat the
`docker run` line with your existing volume and environment file.

For systemd, run `sudo systemctl restart onq`. Run `onq validate` against
the same data folder as the service. With Compose use
`docker compose -f deploy/compose.yaml exec onq /onq validate`. The database
updates when it opens. Keep the backup until you have checked your runs.

If you push workflows to a server, upgrade every computer that pushes.
Save any local edits separately, then [pull each workflow again](REMOTE.md#sync-workflows-with-pull-and-push)
before editing so your next push preserves its state on the server.

[CHANGELOG.md](reference/changelog.md) lists what each version changed.

## Who can do what

One trusted owner writes every workflow, and a `command` step runs anything,
as the user OnQ runs as. So anyone who can write a file in the `workflows`
folder — or anyone holding `mcp_token` — can run commands on that machine:
guard the data folder, `mcp_token` and whatever reaches OnQ's port as you
would a shell. An account with the `editor` or `admin` role, and the shared
`web_password` while there is no account, may fire and re-run workflows and
create, edit and delete them in the browser (and so run any command): give those only to people you would
give a shell, and keep passwords long and private. A `viewer` can read workflows
and runs, but cannot start a run or change a workflow.
