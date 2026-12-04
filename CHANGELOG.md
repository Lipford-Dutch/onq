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
