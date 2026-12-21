# OnQ: Design

How OnQ looks and talks, in the web UI, the CLI and the docs. Since M5,
`internal/web/static/onq.css` is the source of truth for every value (colors,
type, space, shape) and this doc keeps the rules. Change a value in the
stylesheet, not here; the tests in `internal/web` check it against these
rules.

## 1. Principles

- **Files first.** Workflow files are the truth. The web UI shows workflows,
  runs, a run's steps and re-run, and lets a person create, edit, check and
  delete a workflow file as plain text. Nothing else holds a workflow, and
  there is no visual editor. Accounts live in `users.yaml`.
- **One binary, no outside calls.** The stylesheet, fonts and icons are
  embedded with `embed.FS`. No CDN, no Google Fonts, no Node toolchain. Plain
  Go `html/template` and one hand-written CSS file.
- **Status is a word plus a color,** never color alone.
- **One brand color.** Cue yellow marks the one primary action per page
  (Re-run, New workflow, Edit, Create workflow, Save, Log in) and the mark.
  Everything else is neutral.
- **Dense and technical.** Tables, payloads, durations. Borders, not shadows.
- **Light and dark** from day one, following the system setting by default
  with a choice in the header (system, light, or dark).
- **Secrets never show,** in the UI, the CLI, logs or history.

## 2. Words

- Product name in prose: **OnQ**. Command and binary: `onq`, always in code
  type. Module path: `github.com/Lipford-Dutch/onq`.
- Use the plan's words: workflow, trigger, step, run, step result, attempt,
  secret, cursor. Trigger kinds: schedule, webhook, poll. Step kinds: HTTP,
  command, MCP tool.
- Run statuses, exactly: **queued, running, ok, failed, cancelled,
  skipped**. Same words in the UI, CLI output, `--json` and docs. A run a
  person or a token stops is `cancelled`, never `failed`, and says who:
  `cancelled by keith`, `cancelled by token:ci`.
- Errors name file, step and field, the same way `onq validate` does:
  `new-lead.yaml: step "post": url: secret "chat" is not defined`.
- Redacted values read `••••` with the secret's name beside them:
  `${secrets.chat_webhook}`.
- Times are absolute (`2026-11-30 09:01:02`). Durations are short (`2.31s`,
  `4m 12s`). Attempts: `attempt 2 of 3`.

## 3. Color

The tokens are the custom properties at the top of `onq.css`: a light set on
`:root` (forced with `:root[data-theme="light"]`), and a dark set under
`:root[data-theme="dark"]` and `@media (prefers-color-scheme: dark)` when no
`data-theme` attribute is set. The rules:

- Surfaces: `surface-100` is the cool neutral page ground, `surface-panel`
  elevated containers (header bar, tables, step list, panels, login card),
  `surface-200` table headers, hovered rows, file-path chips and secondary
  controls, and `surface-300` code and payload blocks and active segmented
  filters. `line` divides rows and edges panels and is decorative only;
  `line-strong` edges inputs, buttons and segmented controls and draws the
  step chain.
- Text: `ink` is primary text and links (neutral, with a `line-strong`
  underline that strengthens to `ink` on hover); `ink-muted` is timestamps,
  durations, attempts and secondary labels; `cue-text` is the focus ring and
  cue as text.
- Status colors `running`, `ok`, `failed` and `skipped` (= `ink-muted`) pair
  with soft semantic tints (`running-surface`, `ok-surface`, `failed-surface`,
  `skipped-surface`) and matching borders (`*-border`) for status pills and
  problem banners; `failed` also colors validation and step errors.
- Every text token is at least 4.5:1 on every surface (`surface-100`,
  `surface-panel`, `surface-200`, `surface-300`), and each status token is at
  least 4.5:1 on its `*-surface` (plus `ink` on `failed-surface`), in both
  themes. A test (`TestContrast`) reads the values from `onq.css` and fails
  below that.
- `cue` is a fill only, reserved for the mark, the active nav indicator, the
  primary CTA (Re-run, Log in) and the trigger's marker. In light it is about
  1.7:1 against the page, so it is never text. Primary buttons are a `cue`
  fill with a `cue` edge; `on-cue` (well over 4.5:1 on `cue`) is the text on a
  `cue` fill.

## 4. Type

Geist and Geist Mono (from v1.9.2, variable weight 100 to 900, Latin subset),
under the SIL Open Font License, embedded from `internal/web/static/fonts/`
with the licence beside them. Six styles, set in the component rules of
`onq.css`:

- `display`: page titles (Workflows, Runs, Run 1042).
- `title`: a workflow's name, a step's name in a run.
- `body`: text and table cells.
- `label`: table headers, form labels, disclosure summaries and sentence-case
  status pills (`Running`, `Failed`, `Cancelled`, `Skipped`, and `OK` uppercase).
- `code` (mono): YAML, step input and output, errors, commands.
- `data` (mono): run ids, durations, attempts, cron lines: anything compared
  down a column.

## 5. Space and shape

A 4px base: `space-1` to `space-6` (4, 8, 12, 16, 24px). Use only these
steps. Three radii: `radius-sm` (3px) for inline code, small chain markers and
condition badges, `radius-md` (6px) for status pills, buttons, inputs, code
blocks and step markers, `radius-lg` (10px) for panels, cards and tables.
Interactive transitions use `--motion` (`150ms` ease-out) and turn off under
`prefers-reduced-motion: reduce`.

## 6. Patterns

The components are the maintainers' delivered set, in the middle part of
`onq.css` with their class names (`.app-header`, `.page-heading`, `.button`,
`.status`, `.table`, `.chain`, `.steps`, `.payload`, `.file-path`,
`.problem`, `.empty`, `.redacted`). The rules they follow:

- **Header (`.app-header`):** full-bleed `surface-panel` bar whose inner
  `.app-header__inner` aligns to the `1200px` page frame: mark, navigation
  (`Workflows`, `Runs`, `Settings` for editors and admins, `Users` for admins, `Docs`
  opening in a new tab), and right-aligned tools (the theme toggle form,
  the account's display name with the `user` icon linking to `/profile`
  when an account is logged in, and `Log out`). Single-line on
  desktop; on narrow screens (`<= 640px`, down to `360px`) the navigation
  wraps onto a second scrollable row below the mark and tools so nothing
  overflows.
- **Settings page:** admins see an overview of the running server, configured MCP
  servers (commands and URLs with secrets shown by name only), configured
  agents (kind, command or URL, and model; never a secret value), and secret
  names (never values), using a `.panel` key-value list (`.kv`) and standard
  `.table-wrap` tables, naming the file to edit (`config.yaml` or `secrets`)
  to change each item. Admins can set and delete file secrets. Editors see
  only the names of MCP servers, agents and secrets.
- **A control the role cannot use is not shown.** A viewer sees no Fire
  form, no Re-run button, and no New workflow, Edit or Delete; only an
  admin sees Users and secret controls. The
  server refuses the request anyway (403, the error page): the routes and
  the least role each needs are one table, `internal/web/routes.go`.
- **Profile page (`/profile`):** two `.panel` forms in a `.form-stack`: the
  display name, and a new password (the current one, the new one twice).
  A saved change shows a `.notice` (`ok-surface`, `check` icon).
- **Users page (`/users`, admin):** the roles explained in a `.kv` panel,
  the accounts in a `.table` with an `.inline-form` per row to change the
  role and to set a password, a Remove link to an ask-first page, and an
  add form in a `.form-row`. With no account yet, a `.notice` says that
  creating the first one (always an admin) retires the shared password or
  the open access.
- **Who fired a run:** beside the trigger, `manual, by keith`, in the run
  list and on the run's page.
- **Status pill (`.status`):** sentence-case word (`Running`, `Failed`,
  `Cancelled`, `Skipped`, and `OK` uppercase), `radius-md`, soft semantic
  tint (`*-surface`), 1px semantic border (`*-border`), and text plus status
  icon (`loader` spinning while running, `circle-check`, `circle-x`,
  `circle-stop` for cancelled, `circle-slash`) in the status color.
  `Cancelled` uses the `skipped` tokens: a cancel is a choice, not a
  problem. The word is always there; the icon is extra.
- **Workflow page:** a 2-column `.workflow-grid` on desktop (`1fr` main column
  for Steps with condition badges and inline command/URL summaries, Recent
  runs, and collapsible YAML source; `340px` `.panel` sidebar for "Run it
  now"), collapsing to one column below `900px`.
- **Runs page:** a segmented status filter (`.segmented`: All, Queued,
  Running, OK, Failed, Cancelled, Skipped) beside the workflow selector.
- **Run page: a clickable labeled chain above a step list.** Near the top, a
  horizontal `.chain--labeled`: the trigger's marker first (filled `cue`, the
  trigger kind's icon and label), then one 24px marker and mono label per
  step, filled with its status color and holding the step kind's icon, dashed
  if skipped, square-cornered on a muted tint if cancelled (a solid muted
  square in the small chain), outlined if not reached; each step node links to its `#step-*`
  card below and carries an `aria-label` with its name and status. Empty
  trigger payloads stay collapsed behind a disclosure. Below it, the `.steps`
  list on `surface-panel`: one `.step` per step with its name, kind (icon and
  word), status pill, duration and attempt, its error, and its input, output
  (auto-opened on failed steps) and earlier attempts in `<details>` holding
  `.payload` blocks.
- **Small chain:** table rows that show a run carry a `.chain--small` strip
  of its steps, each marker labelled with name and status.
- **Tables (workflows, runs):** `surface-panel` frame, `surface-200` header
  row and hover highlight, rows divided by `line`. Ids and durations in
  `data`, right-aligned (`.table__end`).
- **Payload viewer (`.payload`):** a label bar over syntax-highlighted JSON or
  YAML `code` on `surface-300`, scrolling sideways rather than wrapping. Keys
  and comments are `ink-muted`, strings `ok`, numbers `running`, booleans
  `cue-text`; a redacted value is wrapped in `.redacted`.
- **Workflow editor (`.editor-form`, `.editor`, `.notice`):** a plain
  monospace `<textarea>` (`spellcheck="false"`, `wrap="off"`, resizable
  vertically, no script) over the file's text as it sits on disk. **Check**
  validates without writing and shows either a `.notice` (`ok-surface` with a
  3px `ok` left accent and `circle-check` icon) or a `.problem` list with
  lines; **Save** / **Create workflow** (primary button) writes atomically
  only when valid. Edits carry the file's hash so a file changed on disk is
  never overwritten silently: the page keeps the typed text with the new hash
  and shows the current file on disk read-only below. Deleting asks first on
  its own page with `.button--danger` (`failed` on `failed-surface`) and keeps
  past runs in history.
- **File path (`.file-path`):** the `file-text` icon and the path, shown
  beside the workflow's Edit and Delete actions and in the editor heading.
- **Problem (`.problem`):** `failed-surface` fill, `failed-border` edge with a
  3px `failed` left accent, `triangle-alert` icon and the text in
  `onq validate` wording, for validation errors and anything that went wrong.
- **Re-run:** the primary button (`.button--primary`): `cue` fill, `on-cue`
  text, the `rotate-cw` icon (the login submit button uses the same primary
  style). Firing a workflow by hand is an ordinary `.button`.
- **Icons:** inline SVG from `internal/web/static/icons/`, `currentColor`,
  `aria-hidden`. By use: triggers `clock` (schedule), `webhook`, `refresh-cw`
  (poll), `play` (manual), `plug` (mcp); steps `globe` (http), `terminal`
  (command), `plug` (mcp), `circle-stop` (stop); theme `monitor` (system),
  `sun` (light), `moon` (dark); navigation `external-link` (Docs); accounts
  `user` (the profile link, adding an account) and `users` (the
  first-account notice). An icon never carries meaning alone: a word or an
  `aria-label` is always beside it.
- **Focus:** 2px `cue-text` ring on every focusable control, never removed.
  One `:focus-visible` rule covers every element; a test fails if the
  stylesheet removes or recolors an outline.
- **Cancelled:** the run's header says `cancelled by keith`; no red
  problem banner. A cancelled run is not counted in "N failing" on
  Workflows, and offers "Re-run from cancelled step" as a failed run
  offers its own.
- **Resume refused:** when a resume would pass on a stored output that
  history redacted or cut, the run page shows why in place of "Re-run from
  failed step"; "Re-run all steps" stays.
- **Not reached:** when a run failed, was cancelled or stopped early, the steps of the
  workflow file after the last one reached show with an outlined marker and
  the words "not reached", as long as the file still starts with the steps
  the run reached.
- **Running:** a running run's page reloads itself every 2 seconds with a
  `<meta refresh>`; no script.
- **Phones:** every page reads at 360px wide. Tables scroll sideways inside
  their frame; the run header stacks.

## 7. CLI output

The CLI is most people's main view of OnQ, so the same rules apply.

- Status words match the UI: `queued`, `running`, `ok`, `failed`,
  `cancelled`, `skipped`. `cancelled` is dim, as `skipped`.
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
- **Light and dark: system, light, or dark.** Follows the system setting by
  default, with a header control that posts to `/theme` and stores the choice
  in the `onq_theme` cookie (`light` or `dark`; cleared for system). No
  JavaScript is needed.
- Components: re-sync the design system from code after M5.
