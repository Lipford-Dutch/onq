# OnQ

OnQ runs workflows on your own machine or server: when this happens, do that.
A workflow is one plain file, a trigger (a schedule, a webhook or a poll) and
steps (an HTTP request, a shell command or an MCP tool call), so a person or
an agent can write one from a sentence. It is one binary with a run history,
retries and secrets, and it needs no account, no database server and no model.

![The run page in OnQ's web UI: a failed run of a workflow, with its trigger, each step's status and attempts, and a Re-run button](screenshots/run-light.png#only-light)
![The run page in OnQ's web UI: a failed run of a workflow, with its trigger, each step's status and attempts, and a Re-run button](screenshots/run-dark.png#only-dark)

The run page: what started the run, each step with its status and attempts,
and Re-run. Workflows are plain YAML files, editable on disk or in the browser.

## Where to start

<div class="grid cards" markdown>

- **Install it**

    Download a release or build from source, make a data folder, run the
    sample workflow, then start `onq serve`.

    [Install](INSTALL.md)

- **Write a workflow**

    Everything a workflow file can say, and eight workflows to copy.

    [The workflow format](FORMAT.md) · [Examples](examples.md)

- **Hand it to an agent**

    How a coding agent goes from one sentence to a tested workflow, with
    the JSON it reads and the exit codes.

    [For agents](AGENTS-GUIDE.md)

</div>

## Try it

You need Go, or a [release download](INSTALL.md). Paste this into a terminal:

```text
go install github.com/Lipford-Dutch/onq/cmd/onq@latest
export PATH="$PATH:$(go env GOPATH)/bin" ONQ_DATA="$HOME/onq-data"
onq init "$ONQ_DATA"
onq run hello
onq serve
```

Then open <http://127.0.0.1:8377/>.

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
  and runs, built in, with accounts and roles for more than one person, and
  a CLI with `--json` for agents.

## What it is not

- Not a hosted service: there is no sign-up and no billing. The accounts
  for your own web UI live in a file in your data folder.
- Not a visual editor: the files are the source of truth.
- Not a library of connectors: you reach other services over HTTP, the
  shell or MCP servers.
- Not a sandbox: a `command` step runs anything, as the user OnQ runs as,
  and the owner who writes the workflows is trusted.
- Not an agent runner: OnQ needs no model and ships none. An `agent` step
  asks one you already have, and only a workflow with such a step calls it.
- No Windows build.
