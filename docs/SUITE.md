# The Lipford-Dutch suite

OnQ can tie together the other Lipford-Dutch apps (Rapport, Cairn, TeChat,
Datum and Penciled) with ordinary workflow files. It does that with the
same three things it uses for any service: a signed webhook in, an `http`
request out, and an `mcp` call to a server the app already has. OnQ holds no
code for any of them, shares no database with them and needs no pairing.

OnQ is the glue for work that spans apps: one event that fans out to two
others, a daily digest, a rule a person wants to change without a release.
A direct link between two records, or a button a person clicks ("Start
project"), belongs in the app itself. Take OnQ away and every app still
works; only the automations stop.

## The recipes

Five recipes in
[`examples/suite/`](https://github.com/Lipford-Dutch/onq/tree/main/examples/suite),
each with a sample payload. Every one is validated by `scripts/accept.sh` and
run in the tests against stand-ins for the apps. Those stand-ins are
only for the tests. To run a recipe yourself, use the
[matching source release](examples.md#try-a-reply-without-sending-a-request)
and set up the apps and connections listed in its **Needs** comment.

| Recipe | When | What it does |
|---|---|---|
| `rapport-deal-won.yaml` | Rapport sends `deal.won` | Reads the deal, opens a kickoff card in Cairn, announces the win in TeChat. A redelivery of the same event returns the first run (`dedupe`). |
| `cairn-eod-digest.yaml` | 17:00 on weekdays | Lists a Cairn project's cards; a local model (optional) picks the overdue and blocked ones; the digest goes to TeChat. |
| `datum-form-triage.yaml` | Datum sends `row.created` from a form | Upserts the lead in Rapport by `external_id`, so a redelivery updates the same contact, and opens a Cairn triage card only for a new lead. |
| `penciled-booking-followup.yaml` | A new upcoming booking in Penciled (poll) | Upserts the visitor in Rapport, adds a follow-up task due that day, and a Cairn card due the same day. |
| `onq-failed-runs-alert.yaml` | Any other workflow's run fails (`on.run`) | Posts the workflow, run and error to TeChat's ops room. |

To use one, copy it into the `workflows` folder of your data folder, copy
the blocks of
[`examples/suite/config.yaml`](https://github.com/Lipford-Dutch/onq/blob/main/examples/suite/config.yaml)
into your `config.yaml`, set the secrets its `Needs:` line names, and change
the placeholder board and project ids to yours. `onq validate` says what is
still missing.

### Secrets

Every address and token is a secret, so no recipe names a host:

| Secret | What it holds |
|---|---|
| `rapport_url`, `rapport_token` | Rapport's address, like `https://rapport.example.com`, and an API token from Settings, API. |
| `techat_url`, `techat_token` | TeChat's address and an agent token with `write`. |
| `penciled_url`, `penciled_token` | Penciled's address and a token made with `penciled tokens create --scope read`. |
| `cairn_mcp_url`, `cairn_token` | Cairn's MCP endpoint, like `https://cairn.example.com/mcp`, and an access token scoped `write`. |
| `rapport_webhook_secret`, `datum_webhook_secret` | The signing secrets (`whsec_...`) each app shows once when you add the webhook. |

```text
printf '%s' 'https://rapport.example.com' | onq secrets set rapport_url
printf '%s' "$RAPPORT_TOKEN" | onq secrets set rapport_token
```

Rapport and Datum sign their webhooks the Standard Webhooks way, so the
recipes check `signature: {scheme: standard-webhooks}` and refuse anything
unsigned with 401. In Datum, choose Standard Webhooks signing for the
webhook.

## One subdomain per app

Give each app its own host name: `onq.example.com`, `cairn.example.com`,
`rapport.example.com`, not one host on different ports or paths.

- HSTS and cookies ignore ports. Two apps on `example.com:8377` and
  `example.com:3000` share cookies, so a login to one can sign a person out
  of the other, and one app's HSTS setting applies to both.
- Each app's login, CSRF checks and `Secure` cookies assume the app owns
  the whole origin, so serve each one at the root of its own host rather
  than under a path (`example.com/onq/`).

Behind a proxy or a tunnel, set `trust_proxy: true` in OnQ's `config.yaml`
(and give OnQ a login: see [Install](INSTALL.md#put-it-on-the-internet)), so
`/mcp` and the web UI accept the forwarded host and mark cookies `Secure`.

## Docker and Tailscale

When the apps run as containers on one machine, put them on one Docker
network and let them call each other by service name:

```text
docker network create suite
docker run -d --name onq --network suite -v onq-data:/data --env-file onq.env onq
# In OnQ's secrets: rapport_url = http://rapport:3000, techat_url = http://techat:4000
```

The apps refuse to send a webhook to a private address unless told it is
expected, so a webhook from a sibling to `http://onq:8377/hooks/...` needs
the sending app's opt-in:

- Cairn: `CAIRN_ALLOW_LOCAL_WEBHOOKS=1`, or `CAIRN_WEBHOOK_ALLOW` with the
  host names or CIDRs it may reach (such as `onq` or Tailscale's
  `100.64.0.0/10`).
- Rapport: `RAPPORT_ALLOW_LOCAL_WEBHOOKS=1`.
- Datum: the webhook's own "private network" option, which only an owner
  can turn on.

Cloud metadata addresses stay blocked whatever the setting.

Over Tailscale, use each machine's MagicDNS name
(`http://onq.tailnet-name.ts.net:8377`) in the secrets and the webhook
addresses. A Tailscale address is in `100.64.0.0/10`, which the apps treat
as private, so the same opt-ins apply. `tailscale serve` in front of OnQ is
a proxy: set `trust_proxy: true`.

## Security rules

- **Never hand untrusted input to an agent that has tools.** A public form,
  an email or a booking note is written by a stranger. A coding agent such
  as `claude -p` or `codex exec` can run commands, and a sentence in the
  form can tell it to. `datum-form-triage.yaml` uses no agent for that
  reason. The digest's model reads only your own Cairn cards and has no
  tools: it can only answer in text. If you add an agent to a recipe fed by
  outside input, use a plain model (a `url` agent), never a `command` agent
  with tools.
- **Never give OnQ Cairn's `start_agents` scope,** nor TeChat's. A workflow
  can be changed by anyone who can edit workflows, and `start_agents` runs
  programs on someone's machine. `write` is all the recipes need.
- **Give each app its own token for OnQ,** scoped to what the recipes do,
  and never give a sibling app OnQ's `mcp_token` or an OnQ token with
  `write`: writing a workflow can add a `command` step, which runs a shell.
- **Keep each webhook's secret.** A recipe without `secret` and `signature`
  starts a run for anyone who finds the path.

## How the recipes are tested

`TestSuiteRecipesRun` and `TestSuiteRecipesServe` in
[`internal/cli/suite_test.go`](https://github.com/Lipford-Dutch/onq/blob/main/internal/cli/suite_test.go)
copy the recipes and `examples/suite/config.yaml` into a data folder, point
the secrets at an HTTP server that answers as Rapport, TeChat, Penciled and a
local model would, and at an MCP server that answers as Cairn. They run each
recipe with the command its header gives, then under `serve`: signed
deliveries, a redelivery answered with the first run, an unsigned delivery
refused, the first poll recording without firing, and a failed run reaching
the ops room. `scripts/accept.sh` validates every recipe with the release
binary.
