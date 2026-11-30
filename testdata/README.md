# testdata

Fixture workflows and goldens for the tests and `scripts/accept.sh`. The
format is described in `docs/FORMAT.md`; its examples are copies of files in
`workflows/valid/`, and the acceptance checks that they match.

The valid fixtures use three secrets, set by the tests and the acceptance:
`chat_webhook`, `api_token` and `hook_token`.

## workflows/valid

Each validates. `command-fails`, `secret-echo` and `early-stop` also run
with no network; the acceptance runs the first two.

- `form-to-chat.yaml`: webhook; an `http` GET, then a POST if it was 200.
- `webhook-post-json.yaml`: webhook with a secret; POST JSON. FORMAT.md example.
- `schedule-command.yaml`: schedule with a time zone; a `shell` command with
  `allow_failure`, then an alert on its exit code. FORMAT.md example.
- `poll-skip.yaml`: poll with headers and `items`; a `stop` when the item is
  not open. FORMAT.md example.
- `http-form.yaml`: a `form` body, `retry`, `timeout`, `allow_failure`.
- `shell-command.yaml`: `shell` with `dir` and `env`, a literal `$${`.
- `command-fails.yaml`: the second step exits 3, so the run fails.
- `secret-echo.yaml`: prints a secret, which must come out redacted.
- `early-stop.yaml`: stops unless the payload is a lead.

## workflows/invalid

Each is wrong in one way, named by the file, except `several-errors.yaml`,
which shows every error in a file reported at once in file order.
`testdata/golden/validate/<name>.json` pins what `onq validate --json`
prints for each; rewrite the goldens with `go test ./internal/cli -update`.

## golden

- `validate/<name>.json`: `onq validate --json` for each invalid fixture.
- `list.json`: `onq list --json` for a data folder holding the valid fixtures.
