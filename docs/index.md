# OnQ

--8<-- "README.md:intro"

![The run page in OnQ's web UI: a failed run of a workflow, with its trigger, each step's status and attempts, and a Re-run button](screenshots/run-light.png#only-light)
![The run page in OnQ's web UI: a failed run of a workflow, with its trigger, each step's status and attempts, and a Re-run button](screenshots/run-dark.png#only-dark)

The run page: what started the run, each step with its status and attempts,
and Re-run. Workflows are plain YAML files, editable on disk or in the browser.

## Where to start

[Run a first workflow in the desktop app or browser](first-workflow.md)
to try a sample order and check the reply.

<div class="grid cards" markdown>

- **Install it**

    Download a release or build from source, make a data folder, run the
    sample workflow, then start `onq serve`.

    [Install](INSTALL.md)

- **Write a workflow**

    Everything a workflow file can say, and eleven workflows to copy.

    [The workflow format](FORMAT.md) · [Examples](examples.md)

- **Hand it to an agent**

    How a coding agent goes from one sentence to a tested workflow, with
    the JSON it reads and the exit codes.

    [For agents](AGENTS-GUIDE.md)

</div>

## Try it

[Download the latest release](INSTALL.md#download-a-release) and put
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
onq serve
```

Then open <http://127.0.0.1:8377/>.

## What starts a workflow

A [trigger](FORMAT.md#triggers-on) can be a schedule, a webhook or a regular
check for new items. A [step](FORMAT.md#steps) can call a web service, run
a command or ask an MCP tool or an agent to do something. You can pass the
result to the next step. You only need a model if you choose to use one.

You run OnQ on your own machine. Choose who can change workflows with
care. A command runs as the user running OnQ. See [Accounts](INSTALL.md#accounts).

## What happens to a run

Open **Runs** and choose a run to see what each step received, what it
returned and how long it took. New folders made by `onq init` or the desktop app
start with a 90-day history limit. Check or change `retention` in the data
folder's `config.yaml`, then restart OnQ. Without a limit there is no
automatic cleanup. See [Run history](FORMAT.md#run-history).
