# OnQ: Design

How OnQ looks and talks, in the web UI, the CLI and the docs. Since M5,
`internal/web/static/onq.css` is the source of truth for every value (colors,
type, space, shape) and this doc keeps the rules. Change a value in the
stylesheet, not here; the tests in `internal/web` check it against these
rules.

## 1. Principles

- **Files first.** Workflow files are the truth. The web UI is read-mostly:
  workflows, runs, a run's steps, re-run. Where another tool would offer an
  edit button, OnQ shows the file path.
- **One binary, no outside calls.** The stylesheet, fonts and icons are
  embedded with `embed.FS`. No CDN, no Google Fonts, no Node toolchain. Plain
  Go `html/template` and one hand-written CSS file.
- **Status is a word plus a color,** never color alone.
- **One brand color.** Cue yellow marks the one thing to act on (Re-run) and
  the mark. Everything else is neutral.
- **Dense and technical.** Tables, payloads, durations. Borders, not shadows.
- **Light and dark** from day one, following the system setting.
- **Secrets never show,** in the UI, the CLI, logs or history.

## 2. Words

- Product name in prose: **OnQ**. Command and binary: `onq`, always in code
  type. Module path: `github.com/Lipford-Dutch/onq`.
- Use the plan's words: workflow, trigger, step, run, step result, attempt,
  secret, cursor. Trigger kinds: schedule, webhook, poll. Step kinds: HTTP,
  command, MCP tool.
- Run statuses, exactly: **running, ok, failed, skipped**. Same words in the
  UI, CLI output, `--json` and docs.
- Errors name file, step and field, the same way `onq validate` does:
  `new-lead.yaml: step "post": url: secret "chat" is not defined`.
- Redacted values read `••••` with the secret's name beside them:
  `${secrets.chat_webhook}`.
- Times are absolute (`2026-11-30 09:01:02`). Durations are short (`2.31s`,
  `4m 12s`). Attempts: `attempt 2 of 3`.

## 3. Color

The tokens are the custom properties at the top of `onq.css`, a light set and
a dark set under `prefers-color-scheme: dark`. The rules:

- Surfaces: `surface-100` is the page, `surface-200` the header bar, table
  headers and step list, `surface-300` a hovered row and code and payload
  blocks. `line` divides rows and edges panels and is decorative only;
  `line-strong` edges inputs and buttons and draws the step chain.
- Text: `ink` is primary text, `ink-muted` timestamps, durations, attempts
  and the trigger kind. `cue-text` is links, the focus ring and cue as text.
- Status colors `running`, `ok`, `failed` and `skipped` (= `ink-muted`) color
  the status word and its border; `failed` also colors validation errors.
- Every text token is at least 4.5:1 on every surface in both themes. A test
  (`TestContrast`) reads the values from `onq.css` and fails below that.
- `cue` is a fill only (the Re-run button, the active nav marker, the mark,
  the trigger's marker). In light it is about 1.7:1 against the page, so it is
  never text. The Re-run button is a `cue` fill with a `cue` edge, as the
  delivered components draw it; its `on-cue` label (well over 4.5:1 on `cue`)
  is what marks it out in light. `on-cue` is the text on a `cue` fill.

## 4. Type

Geist and Geist Mono (from v1.9.2, variable weight 100 to 900, Latin subset),
under the SIL Open Font License, embedded from `internal/web/static/fonts/`
with the licence beside them. Six styles, set in the component rules of
`onq.css`:

- `display`: page titles (Workflows, Runs, Run 1042).
- `title`: a workflow's name, a step's name in a run.
- `body`: text and table cells.
- `label`: status words (uppercase, 0.04em tracking), table headers, form labels.
- `code` (mono): YAML, step input and output, errors, commands.
- `data` (mono): run ids, durations, attempts, cron lines: anything compared
  down a column.

## 5. Space and shape

A 4px base: `space-1` to `space-6` (4, 8, 12, 16, 24px). Use only these
steps. Three radii: `radius-sm` for pills and inline code, `radius-md` for
buttons, inputs, code blocks and step markers, `radius-lg` for panels and
tables.

## 6. Patterns

The components are the maintainers' delivered set, in the middle part of
`onq.css` with their class names (`.app-header`, `.page-heading`, `.button`,
`.status`, `.table`, `.chain`, `.steps`, `.payload`, `.file-path`,
`.problem`, `.empty`, `.redacted`). The rules they follow:

- **Status pill (`.status`):** uppercase word, `radius-sm`, 1px border and
  text in the status color on the page ground, with the status icon inside
  (`loader`, `circle-check`, `circle-x`, `circle-slash`). No filled pills.
  The word is always there; the icon is extra.
- **Run page: a chain above a step list.** Near the top, a horizontal
  `.chain`: the trigger's marker first (filled `cue`, the trigger kind's
  icon), then one 24px marker per step, filled with its status color and
  holding the step kind's icon, dashed if skipped, outlined if not reached;
  each marker's `aria-label` gives the step's name and status. Below it, the
  `.steps` list: one `.step` per step with its name, kind (icon and word),
  status pill, duration and attempt, its error, and its input, output and
  earlier attempts in `<details>` holding `.payload` blocks.
- **Small chain:** table rows that show a run carry a `.chain--small` strip
  of its steps, each marker labelled with name and status.
- **Tables (workflows, runs):** `surface-200` header row, rows divided by
  `line`. Ids and durations in `data`, right-aligned (`.table__end`).
- **Payload viewer (`.payload`):** a label bar over `code` on `surface-300`,
  scrolling sideways rather than wrapping JSON. Keys are `ink-muted`; a
  redacted value is wrapped in `.redacted`.
- **File path (`.file-path`):** the `file-text` icon and the path, wherever
  another tool would offer an edit button.
- **Problem (`.problem`):** `triangle-alert` and the text in `onq validate`
  wording, for validation errors and anything that went wrong.
- **Re-run:** the one primary button (`.button--primary`): `cue` fill,
  `on-cue` text, the `rotate-cw` icon. Firing a workflow by hand is an
  ordinary `.button`.
- **Icons:** inline SVG from `internal/web/static/icons/`, `currentColor`,
  `aria-hidden`. By use: triggers `clock` (schedule), `webhook`, `refresh-cw`
  (poll), `play` (manual); steps `globe` (http), `terminal` (command), `plug`
  (mcp), `circle-stop` (stop). An icon never carries meaning alone: a word or
  an `aria-label` is always beside it.
- **Focus:** 2px `cue-text` ring on every focusable control, never removed.
  One `:focus-visible` rule covers every element; a test fails if the
  stylesheet removes or recolors an outline.
- **Not reached:** when a run failed or stopped early, the steps of the
  workflow file after the last one reached show with an outlined marker and
  the words "not reached", as long as the file still starts with the steps
  the run reached.
- **Running:** a running run's page reloads itself every 2 seconds with a
  `<meta refresh>`; no script.
- **Phones:** every page reads at 360px wide. Tables scroll sideways inside
  their frame; the run header stacks.

## 7. CLI output

The CLI is most people's main view of OnQ, so the same rules apply.

- Status words match the UI: `running`, `ok`, `failed`, `skipped`.
- Color only when stdout is a terminal; none when `NO_COLOR` is set or with
  `--json`. Use the terminal's own 16 colors (blue, green, red, dim), not
  hex values. Color is always beside the word, never instead of it.
- `--json` output has no color, no padding tricks and stable keys.
- Exit codes as `docs/PLAN.md` §6 sets them.

## 8. The stylesheet

`internal/web/static/onq.css` is one hand-written file with no build step and
no framework, in three parts: the tokens and `@font-face` rules, the
delivered components as delivered, and the rules the components do not cover
(the page frame, forms, paging, disclosures, the 360px layout). No hex color
appears outside the two `:root` blocks; a test checks. No feature needs
JavaScript, and no page has a script or an inline style: the
Content-Security-Policy allows neither. Everything under `static/` is embedded
with `embed.FS` and served under `/static/<hash>/`, where the hash covers
every static file, so a URL's content never changes and it is cached for a
year.

## 9. Decisions and what is open

- **Icons: Lucide 0.460.0 (ISC), decided on 2026-11-30** (M5), delivered
  by the maintainers. A subset in `internal/web/static/icons/` with its
  `LICENSE`, embedded and rendered inline. This replaces an earlier "no
  icons in v1".
- **Logo: chosen, 2026-11-30.** The mark (`onq-mark.svg`, a cue square with
  a Q) sits inline in the header at 22px; `icon.svg` is the favicon. All the
  logo and app icon files are in `docs/assets/`.
- **Light and dark: follow the system only in v1, decided on 2026-11-30**
  (M5). No manual switch; a switch needs a stored preference and a control on
  every page, and the system setting already says what the person wants.
- Components: re-sync the design system from code after M5.
