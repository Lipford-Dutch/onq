# testdata

Fixture workflows and goldens for the tests and `scripts/accept.sh`. The
format is described in `docs/FORMAT.md`; its examples are copies of files in
`workflows/valid/`, and the acceptance checks that they match.

The valid fixtures use three secrets, set by the tests and the acceptance:
`chat_webhook`, `api_token` and `hook_token`.

## workflows/valid

Each validates. `command-fails`, `retry-fails`, `secret-echo` and
`early-stop` also run with no network; the acceptance runs all four.

- `form-to-chat.yaml`: webhook; an `http` GET, then a POST if it was 200.
- `webhook-post-json.yaml`: webhook with a secret; POST JSON. FORMAT.md example.
- `schedule-command.yaml`: schedule with a time zone; a `shell` command with
  `allow_failure`, then an alert on its exit code. FORMAT.md example.
- `poll-skip.yaml`: poll with headers and `items`; a `stop` when the item is
  not open. FORMAT.md example.
- `http-form.yaml`: a `form` body, `retry`, `timeout`, `allow_failure`.
- `shell-command.yaml`: `shell` with `dir` and `env`, a literal `$${`.
- `command-fails.yaml`: the second step exits 3, so the run fails.
- `retry-fails.yaml`: a step that always fails, tried 3 times with
  exponential backoff, so the run fails.
- `secret-echo.yaml`: prints a secret, which must come out redacted.
- `early-stop.yaml`: stops unless the payload is a lead.
- `schedule-queue.yaml`: schedule with `overlap: queue` and `catch_up`.
  FORMAT.md example.
- `webhook-mcp.yaml`: webhook; an `mcp` tool call, then a POST of its text.
  FORMAT.md example. Its server is in `config/mcp-servers.yaml`.
- `webhook-agent.yaml`: webhook; an `agent` step with `system`, `input` and
  `json`, then a POST when its answer says so. FORMAT.md example. Its agent
  is in `config/agents.yaml`.
- `webhook-dedupe.yaml`: webhook with a secret and `dedupe` by a delivery
  header; POST JSON. FORMAT.md example.
- `poll-cursor.yaml`: poll with `cursor`, which pages through a feed.
  FORMAT.md example.

## config

- `mcp-servers.yaml`: the MCP servers the valid fixtures need (the
  servers `webhook-mcp.yaml` names). FORMAT.md example.
- `agents.yaml`: the agents the valid fixtures need (`webhook-agent.yaml`
  names one). FORMAT.md example. The tests and the acceptance join the two
  into the data folder's `config.yaml`.

## workflows/mcp

- `echo-chain.yaml`: calls the fake MCP server's `echo` tool, then a command
  that prints its text. The acceptance runs it against `fakemcp` over stdio.

## workflows/invalid

Each is wrong in one way, named by the file, except `several-errors.yaml`,
which shows every error in a file reported at once in file order.
`testdata/golden/validate/<name>.json` pins what `onq validate --json`
prints for each; rewrite the goldens with `go test ./internal/cli -update`.

## golden

- `validate/<name>.json`: `onq validate --json` for each invalid fixture.
- `list.json`: `onq list --json` for a data folder holding the valid fixtures.
- `runs.json`, `runs.txt`, `show-2.json`, `show-2.txt`, `show-3.json`: the
  history after running `command-fails`, `retry-fails`, `secret-echo` and
  `early-stop` in that order, under the fixed test clock the tests and the acceptance set;
  the text ones with local time in UTC.
- `mcp-list-fake.json`: `onq mcp list fake --json` against `fakemcp`.
- `agents-list.json`: `onq agents list --json` with `config/agents.yaml`.
