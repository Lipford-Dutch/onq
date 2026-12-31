# Migrating from Pipedream Workflows

Ahead of Pipedream Workflows' reported March 2027 sunset, teams running
webhooks, scheduled jobs, and polling pipelines can move those workflows to
self-hosted OnQ. OnQ runs as a single Go binary with plain YAML workflow files
in Git, built-in SQLite run history, and no cloud account or runtime
dependencies.

This guide maps Pipedream concepts to OnQ and walks through three migrations.
To install OnQ on a server, in Docker or as the desktop app, see
[Install](INSTALL.md) and [Desktop app](DESKTOP.md).

## Concept mapping

| Pipedream Workflows | OnQ | Notes |
|---|---|---|
| **HTTP / Webhook trigger** (`$.respond()`) | `on.webhook` + `signature`, `dedupe`, `respond` | Supports `hmac-sha256` and `standard-webhooks` raw-body verification, 24-hour delivery deduplication (`dedupe`), and synchronous HTTP responses (`respond: {mode: sync}` + `respond` step). |
| **Schedule / Cron trigger** | `on.schedule` | Standard 5-field cron with optional IANA `timezone`, `overlap` (`skip`, `queue`, `allow`), and `catch_up: true` for missed runs while stopped. |
| **Polling source** (`$checkpoint`) | `on.poll` | Fetches `url` on an interval (`every`), deduplicates by item hash or `key`, and supports persistent pagination cursors (`cursor: {start, next, more}`) stored in SQLite. |
| **Environment variables & Connected Accounts** | `secrets` (`${secrets.<name>}`) | Stored via `onq secrets set <name>` (mode `0600` file) or `ONQ_SECRET_<NAME>` env vars. Automatically redacted from logs, run history, API responses, and UI. |
| **HTTP Request step** | `http` step | `method`, `url`, `headers`, `json` or `form`, `allow_failure`, `retry`, and `timeout`. Outputs `status`, `ok`, `headers`, `body`. |
| **Node.js / Python / Bash code steps** | `command` step | Runs any local binary or script (`node`, `python3`, `jq`, `sh`) via `argv` (no shell injection) or `shell` with values passed safely through `env`. |
| **App integrations / Actions** | `http` or `mcp` step | Call REST APIs directly with `http`, or connect any [Model Context Protocol](https://modelcontextprotocol.io) server in `config.yaml` and call its tools with `mcp`. |
| **AI / LLM steps** | `agent` step | Optional: calls local or hosted models (`openai`, `anthropic`, `responses` protocols) or CLI agents (`claude -p`, `codex`) configured in `config.yaml`. |
| **Conditional steps & `$.flow.exit()`** | `if`, `steps.<name>.ran`, `stop` | Guard steps with CEL `if: ${...}`, rejoin conditional branches with `steps.<name>.ran`, or end a run cleanly with `stop`. |
| **Loops / Fan-out** | `for_each` + `max_parallel` | Repeats a step over a list (up to 100 items) with bounded concurrency (`1`–`20`) and ordered `results`. |
| **Error workflow / Alerts** | `on_failure` or `on.run` | Run cleanup/alert steps inline via `on_failure`, or watch failures across workflows with `on: { run: { status: failed } }`. |
| **Data Stores / Deduplication** | `on.webhook.dedupe`, `on.poll.cursor`, SQLite | Delivery deduplication (`dedupe`) and poll cursors/seen keys live in OnQ's SQLite database (`onq.db`). For custom state, read/write a local SQLite database or file from a `command` or `mcp` step. |

## Before & after examples

Every OnQ workflow below validates cleanly with `onq validate`.

### 1. Signed webhook with deduplication, sync response, and conditional branch

**Pipedream (before):** an HTTP trigger with custom signature verification,
`$.respond()` for an immediate `200 OK`, a Data Store check to ignore duplicate
deliveries, and two conditional notification steps that rejoin at the end.

**OnQ (after):** save as `workflows/billing-webhook.yaml`. Standard Webhooks
signature verification, 24-hour delivery deduplication, synchronous `respond`,
and conditional branch rejoin via `steps.<name>.ran` are all built in.

<!-- workflow -->
```yaml
name: Billing webhook router
on:
  webhook:
    path: /hooks/billing
    secret: billing_webhook_secret
    signature:
      scheme: standard-webhooks
      tolerance: 5m
    dedupe: ${trigger.headers['webhook-id']}
    respond:
      mode: sync
      timeout: 5s
steps:
  - name: ack
    respond:
      status: 200
      json:
        received: true
        delivery: ${trigger.headers['webhook-id']}

  - name: notify_enterprise
    if: ${trigger.body.tier == "enterprise"}
    http:
      method: POST
      url: ${secrets.enterprise_chat_webhook}
      json:
        text: "Enterprise billing event: ${trigger.body.type}"

  - name: notify_general
    if: ${trigger.body.tier != "enterprise"}
    http:
      method: POST
      url: ${secrets.general_chat_webhook}
      json:
        text: "Billing event: ${trigger.body.type}"

  - name: record_audit
    if: ${steps.notify_enterprise.ran || steps.notify_general.ran}
    command:
      argv: [sh, -c, 'printf "routed %s (status %s)\n" "$EVENT_TYPE" "$STATUS"']
      env:
        EVENT_TYPE: ${trigger.body.type}
        STATUS: "${steps.notify_enterprise.ran ? string(steps.notify_enterprise.status) : string(steps.notify_general.status)}"
```

### 2. Polling source with persistent cursor

**Pipedream (before):** a custom polling source that stores a cursor in
`this.db.get("cursor")` / `this.db.set("cursor", next)` and emits each new item
to a downstream workflow.

```javascript
// Pipedream polling source (before)
export default {
  name: "Poll new orders",
  props: {
    db: "$.service.db",
    timer: { type: "$.interface.timer", default: { intervalSeconds: 300 } },
  },
  async run() {
    const cursor = this.db.get("cursor") || "";
    const res = await fetch(`https://api.example.com/v1/orders?after=${cursor}`);
    const data = await res.json();
    for (const item of data.orders) {
      this.$emit(item, { id: item.id });
    }
    if (data.next_cursor) this.db.set("cursor", data.next_cursor);
  },
};
```

**OnQ (after):** save as `workflows/poll-orders.yaml`. OnQ persists the cursor
in SQLite across restarts, follows pages while `cursor.more` is true (up to 20
pages per poll), and starts one run per item.

<!-- workflow -->
```yaml
name: Poll new orders
on:
  poll:
    url: https://api.example.com/v1/orders?after=${cursor}
    headers:
      Authorization: Bearer ${secrets.orders_api_token}
    every: 5m
    items: ${response.body.orders}
    key: ${item.id}
    cursor:
      start: ""
      next: ${response.body.next_cursor}
      more: ${response.body.has_more}
steps:
  - name: sync_order
    retry: { attempts: 3, delay: 5s, backoff: exponential, max_delay: 1m }
    http:
      method: POST
      url: https://internal.example.com/orders
      headers:
        Authorization: Bearer ${secrets.internal_api_token}
      json:
        order_id: ${trigger.item.id}
        total: ${trigger.item.total}
```

### 3. Scheduled job running a Python/Node script with failure alerts

**Pipedream (before):** a cron trigger running a Python or Node step with
environment secrets, plus a separate error-handling workflow.

**OnQ (after):** save as `workflows/nightly-report.yaml`. Pass secrets and
inputs through `env` (never interpolated into a `shell` string) and attach
`on_failure` directly to the workflow.

<!-- workflow -->
```yaml
name: Nightly warehouse report
overlap: skip
catch_up: true
on:
  schedule:
    cron: "0 7 * * 1-5"
    timezone: America/New_York
steps:
  - name: generate
    timeout: 5m
    command:
      argv: [python3, /srv/scripts/nightly_report.py, --date, "${trigger.time}"]
      env:
        DATABASE_URL: ${secrets.warehouse_db_url}
  - name: post_summary
    http:
      method: POST
      url: ${secrets.ops_chat_webhook}
      json:
        text: "Nightly report ready: ${steps.generate.stdout}"
on_failure:
  - name: alert_ops
    http:
      method: POST
      url: ${secrets.ops_chat_webhook}
      json:
        text: "Nightly report failed on step ${run.failed_step}: ${run.error}"
```

## Step-by-step migration checklist

1. **Initialize a data directory:**
   ```text
   onq init ~/onq-data
   export ONQ_DATA=~/onq-data
   ```
2. **Import your secrets**. Each value needs at least 8 characters. These
   commands read the values from standard input to keep them out of shell
   history.
   ```text
   printf '%s' "$BILLING_SECRET" | onq secrets set billing_webhook_secret
   printf '%s' "$ORDERS_TOKEN"   | onq secrets set orders_api_token
   ```
   Or provide them via environment variables (`ONQ_SECRET_BILLING_WEBHOOK_SECRET=...`).
3. **Translate each workflow** into a `.yaml` file under `$ONQ_DATA/workflows/`
   and check every expression, secret reference, and step output before running:
   ```text
   onq validate
   ```
4. **Preview the billing workflow.** Use a test data folder. Set
   `billing_webhook_secret`, `enterprise_chat_webhook` and
   `general_chat_webhook` for the example above. Use test destinations for
   both chats. A webhook payload needs the headers and body the steps read.

   ```sh
   printf '%s\n' '{"headers":{"webhook-id":"test-42"},"body":{"tier":"enterprise","type":"invoice.paid"}}' > sample-event.json
   onq run billing-webhook --dry-run --payload sample-event.json
   ```

   Look for `run` beside `notify_enterprise` and `skip` beside
   `notify_general`. The audit step may show an unresolved status because
   the preview sent no request. There is no run ID or history entry.

5. **Send one test message.** Check the destinations again. Only run this
   command when you want to send a message to the test chat.

   ```sh
   onq run billing-webhook --payload sample-event.json
   ```

   Copy the `onq show` command printed at the end, including the run number.
   Check that the enterprise step succeeded and the general step was skipped.
   Confirm that one message arrived. This manual run skips the webhook
   listener. Test a signed delivery from the sender before switching over.

6. **Cut over webhook URLs** to `https://<your-onq-host>/hooks/<path>` once
   `onq serve` is running behind HTTPS.

For the complete workflow specification, see [The workflow format](FORMAT.md).
