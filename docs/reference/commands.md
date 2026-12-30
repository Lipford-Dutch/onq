# Commands, REST and MCP

Use `onq help` to list commands and `onq help run` to see the options for
one. The examples below use a workflow named `answer`. Its **slug** is the
file name without `.yaml`. Replace `7` with a run number from `onq runs`.

## Choose where to run a command

- `onq --data ./test-data list` reads a local folder.
- `onq --profile staging list` uses a [saved server](../REMOTE.md#profiles).
- `onq version` prints the local command's version.

Check [which commands work remotely](../REMOTE.md#remote-vs-local-only-commands)
before switching machines. To try the examples with a test workflow,
[set up the answer webhook](../INSTALL.md#try-a-webhook-in-the-default-image).

## Workflows and runs

For the run and preview examples, save `{"body":{"order":42}}` in a file
named `order.json` in the current folder.

REST paths in the tables start after `/api/v1`. For example,
`GET /workflows` means `GET /api/v1/workflows`. The last column gives
the MCP tool name.

| Command | REST | MCP |
| --- | --- | --- |
| `onq list` | `GET /workflows` | `list_workflows` |
| `onq validate answer` | `POST /workflows/answer/validate` | `validate_workflow` |
| `onq run answer --dry-run --payload order.json` | `POST /workflows/answer/dry-run` | `dry_run_workflow` |
| `onq run answer --payload order.json` | `POST /workflows/answer/run` | `run_workflow` |
| `onq runs answer` | `GET /runs?workflow=answer` | `list_runs` |
| `onq show 7` | `GET /runs/7` | `read_run` |
| `onq rerun 7` | `POST /runs/7/rerun` | `rerun` |
| `onq cancel 7` (remote) | `POST /runs/7/cancel` | `cancel_run` |
| `onq pause answer` | `POST /workflows/answer/pause` | `pause_workflow` |
| `onq resume answer` | `POST /workflows/answer/resume` | `resume_workflow` |

A dry run previews inputs. A real run can send messages or change records.
Use `onq rerun 7 --check` locally to see which results a retry would reuse.
See [Runs](../FORMAT.md#runs) for payloads, retries and history.

## Files, services and accounts

| Task | Where to start |
| --- | --- |
| Create a data folder and start the server | [`onq init` and `onq serve`](../INSTALL.md#first-run) |
| Check a running server | [`onq healthcheck`](../INSTALL.md#monitoring), `GET /health` or `get_health` |
| Copy workflows between machines | [`onq pull` and `onq push`](../REMOTE.md#sync-workflows-with-pull-and-push) |
| Watch run events | [`onq logs --follow`](../REMOTE.md#stream-events-with-logs) or `GET /events` |
| Remove old runs | [`onq runs prune`](../FORMAT.md#run-history) |
| Manage sign-ins and access | [`onq users`](../INSTALL.md#accounts) and [`onq tokens`](../REMOTE.md#manage-tokens) |
| List available names | [`onq secrets list`](../INSTALL.md#secrets), [`onq agents list`](../INSTALL.md#connect-an-agent) |
| Inspect or provide tools | [`onq mcp list`](../INSTALL.md#connect-an-mcp-server) and [`onq mcp serve`](../INSTALL.md#expose-onq-as-an-mcp-server) |

## Connect a program

Open `/api/v1/openapi.json` on the server for the request fields, responses
and required scope for each REST call. See [token scopes](../REMOTE.md#token-scopes)
and [how to retry a request or save an edit](../AGENTS-GUIDE.md#the-same-over-rest).

For MCP, start with [connection instructions](../AGENTS-GUIDE.md#connect-over-mcp).
The [tool list](../AGENTS-GUIDE.md#tools) covers arguments and access.
[Resources](../AGENTS-GUIDE.md#resources) let a client read the workflow
format, and [prompts](../AGENTS-GUIDE.md#prompts) help write or debug a workflow.

For scripts, `onq runs --json` writes structured output. Check the
[exit code](../AGENTS-GUIDE.md#exit-codes) as well. A remote wait that
times out returns 6. Check the run number before starting another run.
