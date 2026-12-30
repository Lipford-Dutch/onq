<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo/onq-logo-on-dark.svg">
  <img alt="OnQ" src="docs/assets/logo/onq-logo.svg" height="48">
</picture>

# OnQ

<!-- --8<-- [start:intro] -->
OnQ runs workflows on your own machine or server: when this happens, do that.
A workflow is one plain file, a trigger (a schedule, a webhook or a poll) and
steps (an HTTP request, a shell command or an MCP tool call), so a person or
an agent can write one from a sentence. It is one binary with a run history,
retries and secrets, and it needs no account, no database server and no model.
<!-- --8<-- [end:intro] -->

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/run-dark.png">
  <img alt="The run page in OnQ's web UI: a failed run of a workflow, with its trigger, each step's status and attempts, and a Re-run button" src="docs/screenshots/run-light.png">
</picture>

The run page: what started the run, each step with its status and attempts,
and Re-run. Workflows are plain YAML files, editable on disk or in the browser.

## Try it

[Download the latest release](docs/INSTALL.md#download-a-release) and put
`onq` on your `PATH`. If you already have Go, you can install that same
release from a terminal instead.

```sh
release=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/Lipford-Dutch/onq/releases/latest | sed -n 's|^.*/releases/tag/\(v[0-9][0-9.]*\)$|\1|p') && printf '%s\n' "$release"
go install "github.com/Lipford-Dutch/onq/cmd/onq@${release:?No release found}"
export PATH="$PATH:$(go env GOPATH)/bin"
```

With either installation, start in a new data folder.

```sh
export ONQ_DATA="$HOME/onq-data"
onq init "$ONQ_DATA"
onq run hello

cat > "$ONQ_DATA/workflows/greet.yaml" <<'EOF'
name: Greet
on:
  webhook:
    path: /hooks/greet
steps:
  - name: greet
    command:
      argv: [echo, "Hello, ${trigger.body.name}!"]
EOF
onq serve 2>/dev/null &
until curl -fs localhost:8377/healthz >/dev/null; do sleep 0.2; done
curl -X POST localhost:8377/hooks/greet -H 'Content-Type: application/json' -d '{"name": "Ada"}'
sleep 1; onq runs
kill %1
```

That makes a data folder with a sample workflow, runs it,
adds a workflow that a webhook fires, starts `onq serve`, posts to it, and
lists the runs. `onq show <run-id>` prints what each step got and gave.

<!-- --8<-- [start:about] -->
## What is in it

- **Triggers:** a cron schedule, a webhook (with an optional secret) and an
  HTTP poll that fires once for each new item.
- **Steps:** HTTP requests, shell commands, tool calls to any MCP server
  you already have and, if you want, a question to an agent or a model you
  already have, with values passed between them and `if` and `stop` to skip
  a step or end the run.
- **Runs:** every run is kept with each step's input, output and duration;
  a failed step is retried as the workflow says; `onq rerun` runs it again.
- **Secrets** by name, redacted everywhere they could be printed.
- **A web UI** for workflows (browse, create, edit, check, delete and run)
  and runs, built in (at `http://127.0.0.1:8377/` while `onq serve` runs),
  with accounts and roles (viewer, editor, admin) for more than one person,
  and a CLI with `--json` for agents.

## What it is not

- Not a hosted service: there is no sign-up and no billing. The accounts
  for your own web UI live in a file in your data folder.
- Not a visual editor: the files are the source of truth.
- Not a library of connectors: you reach other services over HTTP, the
  shell or MCP servers; there is no OAuth broker for third-party services.
- Not a sandbox: a `command` step runs anything, as the user OnQ runs as,
  and the owner who writes the workflows is trusted.
- Not an agent runner: OnQ needs no model and ships none. An `agent` step
  asks one you already have, and only a workflow with such a step calls it.
<!-- --8<-- [end:about] -->

## Read on

- [docs/INSTALL.md](docs/INSTALL.md): install, first run, secrets, MCP
  servers, agents, systemd, Docker, a reverse proxy, backups, upgrades.
- [docs/DESKTOP.md](docs/DESKTOP.md): the desktop app for macOS, Windows and
  Linux, which runs `onq` for you or connects to a remote server.
- [docs/REMOTE.md](docs/REMOTE.md): connect `onq` to a remote `onq serve`,
  profiles, `push`/`pull`, `logs`, `tokens` and scopes.
- [docs/FORMAT.md](docs/FORMAT.md): everything a workflow file can say.
- [docs/AGENTS-GUIDE.md](docs/AGENTS-GUIDE.md): how an agent goes from a
  sentence to a tested workflow.
- [examples/](examples): eleven workflows to copy, each with how to try it.
- [docs/PLAN.md](docs/PLAN.md) and [docs/DESIGN.md](docs/DESIGN.md): the
  plan, and how OnQ looks and reads. [CHANGELOG.md](CHANGELOG.md) lists
  what each version changed.

## Licence

MIT, see [LICENSE](LICENSE). The web UI embeds the Geist fonts under the SIL
Open Font License and Lucide icons under the ISC licence; their licence texts
ship in release archives and the Docker image.
