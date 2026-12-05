# Changelog

Versions follow [Semantic Versioning](https://semver.org). Each entry says what
a person running OnQ can now do.

## 0.2.0 (unreleased)

- Choose light, dark or the system's theme from the header of the web UI.
  The choice is remembered, and it holds on the login page too.
- `Docs` in the web UI's navigation opens the documentation; `docs_url` in
  `config.yaml` sets where.
- A settings page in the web UI shows how this OnQ is set up: the version,
  the data folder, the limits, the MCP servers and the names of the secrets,
  never a value.
- A workflow step can ask an agent or a model you already have:
  `agent: {use, prompt, input, system, json}` hands it a prompt and data, and
  later steps read its `text`, or its parsed `json` with `json: true`. OnQ
  still needs no model and ships none.
- `agents` in `config.yaml` names the agents a step may ask: a program that
  reads the prompt on standard input (such as `claude -p` or `codex exec -`),
  or an OpenAI-compatible API with `url`, `model` and an optional `api_key`
  secret. `onq agents list` shows them, and `onq validate` refuses a step
  whose agent is not configured.
- An agent step times out after five minutes unless it sets its own
  `timeout`.
- A redirect to another host or scheme no longer carries an `http` or `agent`
  step's headers or `Referer`.
- OnQ is an MCP server, so an agent can list, read, check, write, delete
  and run workflows and read runs. `onq mcp serve` speaks it over standard
  input and output for an agent on the same machine; `POST /mcp` on
  `onq serve` speaks it over HTTP once the secret `mcp_token` is set, with
  that token as the bearer. Behind a proxy or a tunnel it needs
  `trust_proxy`.
- A run started through MCP is recorded with the trigger `mcp`.
- Create, edit, check and delete a workflow in the web UI, as text. Check
  shows what `onq validate` would say, with the lines; Save writes the file
  only when it is valid, and `onq serve` runs the new version at once. If
  the file changed on disk while you were editing, nothing is written and
  the page shows both.
- The settings page lists the agents in `config.yaml`.
- Accounts: more than one person can log in, each with a role. A viewer
  reads workflows and runs; an editor also fires, re-runs, creates, edits
  and deletes workflows; an admin also sees the settings and manages
  accounts. `onq users add|list|rm|passwd|role` manages them on the machine
  and the Users page does it in the browser. Each person has a profile page
  for their display name and password.
- With no account OnQ behaves as before: `web_password` is one shared login.
  Creating the first account retires the shared password.
- A run fired by hand in the web UI records who fired it.
- Concurrent wrong-password or wrong-token requests are held to the same
  lockout as sequential ones, and `/mcp` requests without an `Authorization`
  header no longer count toward lockout.
- `onq serve` marks runs from killed processes as failed without needing a
  restart.
- Once an account has existed, `web_password` stays retired even if
  `users.yaml` is later emptied.
- The browser editor redacts literal secret values in the text box, refuses
  to save over a symlinked workflow file, and fits narrow phone screens
  without horizontal scrolling.
- `onq mcp serve` answers requests already read from stdin before exiting on
  EOF or a malformed line.
- Webhook `overlap: allow` and skipped webhook history rows are bounded by
  `max_queue`, answering 429 past the limit.

## 0.1.0 (2026-12-03)

The first version.

- Workflows are YAML files with one trigger and ordered steps; values pass
  between steps by name with one expression language. The format is in
  `docs/FORMAT.md`.
- Triggers: a cron schedule with a time zone, a webhook with an optional
  secret, and an HTTP poll that fires once for each new item.
- Steps: an HTTP request, a shell command, a tool call on an MCP server (stdio
  or HTTP), and `stop`. `if` skips a step; `retry` and `timeout` apply to each.
- `onq validate` names the file, step, field and line of every mistake, with
  `--json` for agents and `--online` to check MCP tools and arguments.
- Every run is kept in SQLite with each attempt of each step; `onq runs`,
  `show` and `rerun` read and repeat them.
- Secrets by name, from a file or the environment, redacted in history,
  output and logs.
- `onq serve` runs the triggers, takes webhooks, reloads edited workflows,
  keeps workflows from overlapping themselves, and serves the web UI.
- A web UI for workflows and runs, with the fonts and styles embedded. It is
  behind a login whenever `web_password` is set, on any address; open only
  on a loopback address with no password; and `serve` refuses to start on
  another address, or with `trust_proxy`, without one.
- The run list filters by status and by workflow, each run shows its steps
  as a chain, and a workflow can be fired by hand from its page.
- `onq validate` refuses a `shell` line that holds a value from the trigger,
  an earlier step or a secret; pass it through `env` instead.
- A request that is redirected to another host is followed without the
  step's headers, so a secret header never reaches a host it was not
  written for.
- Release archives for Linux and macOS on amd64 and arm64 with checksums, a
  Dockerfile and Compose file, a systemd unit, an install guide, a guide for
  agents and eight example workflows.
