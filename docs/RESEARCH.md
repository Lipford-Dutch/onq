# Research notes

Gathered 2026-11-28 by a web-research model working from a written brief, then
spot-checked by the orchestrating session. Treat anything not listed under
"Checked independently" as a lead with a source link, not as established fact:
follow the link before relying on it. Prices, limits and version numbers go stale.

## Checked independently

- n8n's `LICENSE.md` says its code is under the Sustainable Use License, with `.ee.` files under a separate enterprise licence (read from the repository).
- `go-yaml/yaml` (the home of `gopkg.in/yaml.v3`) is archived, last pushed 2025-04-01; `yaml/go-yaml` is active with release v4.0.0 (GitHub API).
- `robfig/cron` was last pushed 2024-07-08 and has no GitHub releases; `netresearch/go-cron` is active at v0.19.0 but small, 66 stars (GitHub API).
- `modelcontextprotocol/go-sdk` is active at release v1.8.0; `expr-lang/expr` is active at v1.18.1 (GitHub API).

## Not checked

- What the Sustainable Use License allows and forbids in detail, beyond the licence file's opening.
- Licences and stacks of Huginn, Activepieces, Windmill, Node-RED, Automatisch and Kestra.
- Zapier prices and limits.
- That the Go MCP SDK supports client use over both stdio and streamable HTTP: confirm in M4 before building on it.
- The security history of expr and the CEL repository move.
- The format pain points, which are a summary of other people's write-ups.

---

## Research: self-hosted file-based workflow automation (2026-11-28)

## 1. n8n licence and learnability

**Licence.** Self-hosted Community n8n uses the **Sustainable Use License (SUL) v1.0**; files with `.ee.` / enterprise dirs need a separate **n8n Enterprise License** ([LICENSE.md](https://github.com/n8n-io/n8n/blob/master/LICENSE.md); [docs](https://docs.n8n.io/n8n-community-license), dated in search snippets 2026-09-22). SUL grants use/copy/modify/redistribute with limits: use/modify only for **own internal business purposes** or non-commercial/personal use; distribute to others only **free of charge for non-commercial purposes** ([LICENSE.md](https://github.com/n8n-io/n8n/blob/master/LICENSE.md)).

**Allowed (Community FAQ):** run for your business; personal/learning; build client workflows on your instance if clients cannot create/edit them; charge for setup/consulting; use behind a product where users only trigger your workflows; install on a client’s own server ([License FAQ](https://docs.n8n.io/n8n-community-license/community-license/license-faq); Help Center updated 2026-10-06, [support.n8n.io](https://support.n8n.io/article/can-i-use-your-license-for-my-use-case)).

**Not allowed:** host n8n as a service where clients build workflows; let external users configure workflows via UI/API/MCP/AI agent; fork into your own automation product; white-label; use Enterprise features without a key ([License FAQ](https://docs.n8n.io/n8n-community-license/community-license/license-faq)). Source-available / fair-code, not OSI open source ([docs](https://docs.n8n.io/n8n-community-license)).

**Common complaints:** steep curve for non-technical users; JSON “items” between nodes and expressions are the hard part; tutorials jump ahead; production needs error handling/retries beyond linear flowcharts ([r/n8n](https://reddit.com/r/n8n/comments/1xnuzyc/how_easy_is_n8n_for_someone_who_is_not_technical/) 2026-11-04; [community.n8n.io](https://community.n8n.io/t/feeling-stuck-while-learning-n8n-is-it-normal/331077) 2026-11-26; [r/n8n](https://old.reddit.com/r/n8n/comments/1tu0xtl/n8n_learning_curve.json) 2026-06-01).

## 2. Other self-hosted tools

| Tool | Licence | Stack / self-host | Workflow definition |
|------|---------|-------------------|---------------------|
| **Huginn** | MIT ([LICENSE](https://raw.githubusercontent.com/huginn/huginn/master/LICENSE); [README](https://raw.githubusercontent.com/huginn/huginn/master/README.md)) | Ruby on Rails; MySQL or PostgreSQL; Docker (`ghcr.io/huginn/huginn`) or Compose web+worker | Agents wired in UI; events along a graph; JS/Liquid/jq for custom logic ([README](https://raw.githubusercontent.com/huginn/huginn/master/README.md)) |
| **Activepieces** | MIT core; `packages/ee/` and `packages/server/api/src/app/ee` under separate EE licence ([LICENSE](https://raw.githubusercontent.com/activepieces/activepieces/main/LICENSE)) | TypeScript; Docker Compose common | Visual step builder ([activepieces.com](https://www.activepieces.com/docs/mcp/overview)) |
| **Windmill** | AGPLv3 backend/frontend; Apache-2.0 clients; proprietary under `enterprise` flag; Community Docker images include proprietary code with separate terms ([LICENSE](https://raw.githubusercontent.com/windmill-labs/windmill/main/LICENSE)) | Scripts (Python/TS/Go/Bash/…); Docker or Kubernetes | Code-first scripts + flow editor ([windmill.dev](https://www.windmill.dev/docs/core_concepts/mcp)) |
| **Node-RED** | Apache-2.0 ([LICENSE](https://raw.githubusercontent.com/node-red/node-red/master/LICENSE)) | Node.js; light install (Pi to server) | Visual flow editor (nodes + wires) |
| **Automatisch** | AGPL-3.0 except `.ee.` files → enterprise licence ([LICENSE](https://raw.githubusercontent.com/automatisch/automatisch/main/LICENSE)) | Node.js; Docker typical | Visual Zapier-style builder |
| **Kestra** | Apache-2.0 OSS ([LICENSE](https://raw.githubusercontent.com/kestra-io/kestra/develop/LICENSE)); **Enterprise Edition** is a separate commercial product (license key) ([kestra.io/docs/enterprise](https://kestra.io/docs/enterprise)) | Java/JVM 21; Docker single-container or Compose + PostgreSQL ([install docs](https://kestra.io/docs/installation/docker)) | **YAML flows** + UI ([flow docs](https://kestra.io/docs/workflow-components/flow.md)) |

## 3. Zapier pricing

From [zapier.com/pricing](https://zapier.com/pricing) (machine-readable page, `last_updated_at: 2026-11-28`) and Free-plan help ([updated 2026-08-21](https://help.zapier.com/hc/en-us/articles/32337438839565-What-s-included-in-Zapier-s-Free-plan)):

- **Free:** $0; **100 tasks/mo**; two-step Zaps only; 1 user; 15‑min polling; 2,500 table records; 10 form pages.
- **Professional:** from **$19.99/mo** annual / **$29.99** monthly for **750 tasks**; multi-step; 1 user. Higher task tiers scale (e.g. 2,000 → $49 / $73.50).
- **Team:** from **$69/mo** annual / **$103.50** monthly for **2,000 tasks**, up to **25 users**.
- **Enterprise:** contact sales. Annual ~33% off monthly. Failed actions and many built-ins do not count as tasks ([pricing page](https://zapier.com/pricing)).

## 4. File-based workflow prior art

**GitHub Actions.** YAML workflows; data via contexts (`github`, `env`, `steps`, `needs`, `secrets`) and `${{ }}` expressions; `if:` conditions; step/job `outputs` ([Contexts](https://docs.github.com/en/actions/reference/workflows-and-actions/contexts)). Pain: expression/type-coercion cliffs; context availability differs by key; untrusted PR text in shell; YAML poor for complex logic; push–wait–debug loop ([docs](https://docs.github.com/en/actions/reference/workflows-and-actions/contexts); practitioner write-ups 2025–2026).

**Kestra.** YAML `tasks` / `triggers` / `inputs` / `outputs`; pass data with `{{ outputs.task_id.attr }}` (Pebble); `runIf` / If tasks; filters/functions ([expressions](https://kestra.io/docs/expressions), [outputs](https://kestra.io/docs/workflow-components/outputs)). Pain: Pebble + filters + `render()` nesting; hyphenated ids need `outputs['task-id']`; large outputs need purge practices ([best practices](https://kestra.io/docs/best-practices/outputs)).

**Home Assistant.** YAML automations: `triggers` / `conditions` / `actions`; Jinja templates; `trigger` data in actions ([automation YAML](https://www.home-assistant.io/docs/automation/yaml/), [templates](https://www.home-assistant.io/docs/templating/where-to-use/)). Pain: plural vs singular keys (`triggers` vs `- trigger:`); template conditions must yield true/false; limited templates in some fields; entity unknown/unavailable breaks filters ([troubleshooting](https://www.home-assistant.io/docs/automation/troubleshooting/), [template condition](https://www.home-assistant.io/conditions/template/)).

**Avoid in a new format:** dual expression worlds (YAML engine vs shell); context that changes by location; silent type coercion; overloaded templating languages; structural key pitfalls agents mis-emit.

## 5. MCP as workflow connectors

- **n8n:** **MCP Client** node = MCP tools as **regular workflow steps** (transport, endpoint URL, auth Bearer/header/OAuth2, tool + params). **MCP Client Tool** for AI Agent tools. Also exposes n8n as MCP server ([MCP Client docs](https://docs.n8n.io/integrations/builtin/core-nodes/n8n-nodes-langchain.mcpclient)).
- **Activepieces:** **MCP Client** piece **Call Tool** = deterministic call to an external MCP server in a flow; project MCP server URL for inbound clients ([piece](https://www.activepieces.com/pieces/mcp-client); [MCP overview](https://www.activepieces.com/docs/mcp/overview)).
- **Windmill:** MCP mainly as **Windmill → AI clients** (`/api/mcp`); AI agent flow steps can use **external MCP server tools** ([MCP docs](https://www.windmill.dev/docs/core_concepts/mcp); [AI agents blog](https://www.windmill.dev/blog/ai-agents) 2025-11-12). Deterministic “MCP step without LLM” like n8n/Activepieces: **Not verified** beyond agent tooling.

## 6. Go libraries

| Library | Status | Latest (checked) | Licence / notes |
|---------|--------|------------------|-----------------|
| **MCP Go SDK** `github.com/modelcontextprotocol/go-sdk` (import `.../mcp`) | Active (repo updated ~2026-11-27) | Stable **v1.8.0** on pkg.go.dev; **v1.9.0-pre.1** 2026-11-17 | Apache-2.0 new + MIT legacy ([LICENSE](https://github.com/modelcontextprotocol/go-sdk/blob/main/LICENSE)). Client: **stdio** via `CommandTransport` / `StdioTransport`; **streamable HTTP** via `StreamableClientTransport` ([docs](https://go.sdk.modelcontextprotocol.io/), [protocol.md](https://raw.githubusercontent.com/modelcontextprotocol/go-sdk/main/docs/protocol.md)) |
| **gopkg.in/yaml.v3** | **Archived** 2025-04-01; unmaintained ([go-yaml/yaml](https://github.com/go-yaml/yaml)) | — | MIT/Apache-2.0 historically. Prefer **`go.yaml.in/yaml/v4`** (active) or drop-in **`go.yaml.in/yaml/v3`** ([yaml/go-yaml README](https://github.com/yaml/go-yaml/blob/main/README.md)) |
| **github.com/robfig/cron/v3** | Stale; last tagged **v3.0.1**; v3 notes June 2019 ([pkg.go.dev](https://pkg.go.dev/github.com/robfig/cron/v3)); GitHub Releases empty | — | Redistributable (MIT per packaging). Maintained fork: **`github.com/netresearch/go-cron`** (e.g. v0.19.0 2026-11-02) ([go-cron](https://github.com/netresearch/go-cron)) |
| **modernc.org/sqlite** | Active pure-Go driver | **v1.63.0** published **2026-11-22** ([pkg.go.dev](https://pkg.go.dev/modernc.org/sqlite)) | **BSD-3-Clause** |

## 7. Expression languages (Go)

- **expr-lang/expr** (`github.com/expr-lang/expr`): **MIT**; **v1.18.1** on pkg.go.dev; marketed side-effect-free / terminating ([pkg.go.dev](https://pkg.go.dev/github.com/expr-lang/expr)). Has had High advisories (e.g. unbounded recursion DoS, Dec 2025; memory exhaustion Mar 2025) with later nesting/budget hardenings ([security](https://github.com/expr-lang/expr/security)).
- **CEL / cel-go** (`github.com/google/cel-go`, moving to `github.com/cel-expr/cel-go` **2026-06-16**): **Apache-2.0**; **v0.31.0**; designed **non-Turing-complete**, linear eval when macros disabled—built for untrusted policy input ([pkg.go.dev](https://pkg.go.dev/github.com/google/cel-go)).

**Safer default for untrusted-looking workflow expressions:** **CEL** (bounded by design). **Expr** is fine for trusted/admin-authored files if budgets/`MaxNodes` are set; do not treat either as a full sandbox without host-side limits.

## What this means for the plan

- Ship under **OSI-permissive** (MIT/Apache) to avoid n8n SUL and Windmill/Automatisch AGPL/EE traps that block “offer as a service.”
- Compete on **agent-writable single-file workflows** (trigger + ordered steps); treat visual builders as optional, not the source of truth.
- Copy **n8n/Activepieces MCP Client** pattern: named MCP tool as a first-class step (stdio + streamable HTTP via official Go SDK).
- Prefer **Kestra-style explicit step outputs** over GitHub’s context maze or HA’s Jinja edge cases; one expression language, fixed availability everywhere.
- Stack fit already exists: **Go + modernc.org/sqlite + go.yaml.in/yaml/v4 + netresearch/go-cron + MCP go-sdk + CEL**.
- Zapier Free (100 tasks, two-step) and n8n’s expression/JSON learning wall define the gap: unlimited local runs + simple typed data plumbing.
- Keep the schema tiny (few step kinds, explicit `id`/`outputs` refs) so coding agents succeed without a second templating dialect.
- Document licence and “no paid dependency” as product requirements; Enterprise split in competitors is a footgun for embedders.
