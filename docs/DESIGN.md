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
  (Re-run or Re-run from a step, Run, New workflow, Create workflow, Save,
  Create token, Add or replace secret, Log in) and the mark.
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
  status pills (`Queued`, `Running`, `Failed`, `Cancelled`, `Skipped`,
  `Paused`, and `OK` uppercase).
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
  (`Workflows`, `Runs`, `Settings` for editors and admins, `Tokens` and
  `Users` for admins, `Docs` opening in a new tab), and right-aligned tools (the theme toggle form,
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
  to change each item. Every `.kv` row has one label style: human words,
  with the config key in `code` beside it (`Run retention` `retention`).
  The server rows include retention, the network policy, `git_commit_on_save`
  and the login lockout, all as the running server loaded them at start
  (never a re-read of `config.yaml`, which may have changed since).
  Notifications are a table of targets by scheme and host only (never a path
  or query, which may hold a secret; a host of three or more labels has its
  leftmost one masked, `https://••••.m.pipedream.net`, since some services
  put the secret there), the signing secret's name and the events. Admins can set and delete file secrets: the
  form sits in a `.panel`, Delete goes through an ask-first page, and each
  change ends in a `.notice` (a busy secrets file is a `.problem`). Each
  secret shows its source (file, environment, or both: "environment wins")
  and what uses it ("Used by": workflows as links, and in words
  `notifications`, `MCP server <name>`, `agent <name>`, `web login`,
  `MCP token`); names that something uses and nobody has set are listed
  under Missing secrets. The ask-first page exists only for a name in the
  file and says what stops working without it. Editors see only the names of MCP
  servers, agents and secrets.
- **Tokens page (`/tokens`, admin):** the tokens in a `.table`, or an
  `.empty` state; the create form in a `.panel` with the scopes in a
  `.scopes` fieldset (checkbox and label on one line, each scope saying what
  it allows and which it includes) and a primary Create token button. A
  created token is shown once, with each setup snippet, in a `.payload`
  inside `.token-reveal`; the token itself uses `.payload--wrap`
  (`overflow-wrap: anywhere`) so all of it shows at 360px.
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
- **Status pill (`.status`):** sentence-case word (`Queued`, `Running`,
  `Failed`, `Cancelled`, `Skipped`, and `OK` uppercase), `radius-md`, soft semantic
  tint (`*-surface`), 1px semantic border (`*-border`), and text plus status
  icon (`loader` spinning while running, `circle-check`, `circle-x`,
  `circle-stop` for cancelled, `circle-slash`) in the status color.
  `Cancelled` uses the `skipped` tokens: a cancel is a choice, not a
  problem. The word is always there; the icon is extra. The `Paused` badge
  (`.status--paused`, muted on `surface-200`) marks a paused workflow; a
  pill whose word is a phrase (the dry run's `Would run`, `Would skip`,
  `Maybe`, `Runs only if a step fails`) adds `.status--literal` so it keeps
  its sentence case.
- **Workflow page:** a 2-column `.workflow-grid` on desktop (`1fr` main column
  for Steps with condition, `timeout` and `retry` badges and inline
  command/URL summaries, Recent runs, and collapsible YAML source; `340px`
  `.panel` sidebar for "Run it now", whose payload box is 8 rows, and the
  webhook address with an example `curl` that wraps in its `.payload`),
  collapsing to one column below `900px`, where "Run it now" comes first. A
  paused workflow says what paused means (schedules and polls do not fire,
  webhooks answer 503, manual runs work). An invalid workflow whose error is
  a missing secret names it and links admins to Settings.
- **Workflows table:** name (a link) over the slug, the trigger, and the
  last run (status pill, small chain, time). Sorted by the name shown, case
  and common Latin accents ignored, slug breaking ties. An invalid file's `.problem` wraps inside its
  cell. Below `640px` each row stacks: name and slug, trigger, then status
  and last-run time; the small chain is hidden.
- **Runs page:** a segmented status filter (`.segmented`: All, Queued,
  Running, OK, Failed, Cancelled, Skipped), then one filter row: the
  workflow selector (fixed width, so the row does not move with the longest
  slug), a search field wide enough for its placeholder ("Search workflow,
  error, payload"), From and To date fields with visible labels, and
  Filter. Paging offers Newest, Newer and Older runs. Workflow names in run
  tables are underlined links.
- **Dry run:** a step list with a pill per step: `Would run` (ok),
  `Would skip`, `Maybe` (queued), `Error` (failed), and `Runs only if a step
  fails` for `on_failure` steps. With a payload of 2 KB or less the preview
  is a GET address carrying it, so reloading repeats the preview and
  submits nothing; a larger payload is previewed straight from the POST, so
  it never sits in a URL, the browser's history or a proxy's header limit.
- **Run page: a clickable labeled chain above a step list.** Near the top, a
  horizontal `.chain--labeled`: the trigger's marker first (filled `cue`, the
  trigger kind's icon and label), then one 24px marker and mono label per
  step, filled with its status color and holding the step kind's icon, dashed
  if skipped, square-cornered on a muted tint if cancelled (a solid muted
  square in the small chain), outlined if not reached; each step node links to its `#step-*`
  card below and carries an `aria-label` with its name and status. Empty
  trigger payloads stay collapsed behind a disclosure. Below it, the `.steps`
  list on `surface-panel`: one `.step` per step with its name, kind (icon and
  word), status pill, duration (the elapsed time while it runs) and attempt,
  its error, and its input, output (auto-opened on failed steps) and earlier
  attempts in `<details>` holding `.payload` blocks. `on_failure` steps that
  ran come after, under their own "On failure" heading with the `on_failure`
  badge, and in the chain after the steps not reached. A `for_each` step
  shows a `.foreach-table`: one row per item with its index, status (or "not
  reached"), attempts with `retry`, the error, and the item's output behind
  a disclosure; the raw output stays in a disclosure below. The header gives
  the started and ended times and the workflow file's hash, labelled
  "workflow file at run time" and linking to the snapshot disclosure.
- **Small chain:** table rows that show a run carry a `.chain--small` strip
  of its steps, each marker labelled with name and status.
- **Tables (workflows, runs):** `surface-panel` frame, `surface-200` header
  row and hover highlight, rows divided by `line`. Ids and durations in
  `data`, right-aligned (`.table__end`).
- **Payload viewer (`.payload`):** a label bar over syntax-highlighted JSON or
  YAML `code` on `surface-300`, scrolling sideways rather than wrapping
  (`.payload--wrap` wraps instead, for a token or a command to copy). Keys
  and comments are `ink-muted`, strings `ok`, numbers `running`, booleans
  `cue-text`; a redacted value is wrapped in `.redacted`, and so is a webhook
  header or query value that was never stored (`•••• (not stored)`).
- **Workflow editor (`.editor-form`, `.editor`, `.notice`):** a plain
  monospace `<textarea>` (`spellcheck="false"`, `wrap="off"`, no script)
  over the file's text as it sits on disk, inside `.editor-wrap` beside a
  numbered gutter (`.editor-gutter`, `aria-hidden`). The server knows the
  line count, so it sizes the box to at least 30 rows and ten more than the
  text, and numbers every row in the same mono metrics (13px/20px), so line
  N of the gutter sits beside line N of the text; a browser test checks it
  at 1280px and 360px. Lines typed past the last row scroll in the box
  until the next Check. Under it, a collapsed "Names you can use" panel
  lists secret, MCP server and agent names (names only). **Check**
  validates without writing and shows either a `.notice` (`ok-surface` with a
  3px `ok` left accent and `circle-check` icon) or a `.problem` list with
  lines; **Save** / **Create workflow** (primary button) writes atomically
  only when valid. Edits carry the file's hash so a file changed on disk is
  never overwritten silently: the page keeps the typed text with the new hash
  and shows the current file on disk read-only below. Deleting asks first on
  its own page with `.button--danger` (`failed` on `failed-surface`) and keeps
  past runs in history. With `git_commit_on_save`, a commit that was skipped
  shows as a `.notice` on the next page and one that failed as a `.problem`.
- **File path (`.file-path`):** the `file-text` icon and the path, shown
  beside the workflow's Edit and Delete actions and in the editor heading.
- **Problem (`.problem`):** `failed-surface` fill, `failed-border` edge with a
  3px `failed` left accent, `triangle-alert` icon and the text in
  `onq validate` wording, for validation errors and anything that went wrong.
- **Re-run:** one action group in the run's heading (`.rerun-form`). The
  primary button (`.button--primary`: `cue` fill, `on-cue` text, the
  `rotate-cw` icon) is "Re-run from <step>" when a failed or cancelled run
  can resume, else "Re-run"; "Re-run all steps" is the ordinary `.button`
  beside it. These buttons post no payload: the server re-runs with the
  stored one. Under them, a `<details>` with the standard chevron, "Edit
  trigger payload before re-running", holds its own form: the payload and an
  ordinary "Re-run with this payload" button (it resumes from the stopped
  step when it can, else runs all steps, and its hint says which). Then the
  hints. While a run is active
  the group is Cancel run and Re-run. The login submit button uses the same
  primary style.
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
  Workflows, and offers "Re-run from <step>" as a failed run does.
- **Resume refused:** when a resume would pass on a stored output that
  history redacted or cut, "Re-run all steps" becomes the primary button and
  the hint under it says why the run cannot resume.
- **Not reached:** when a run failed, was cancelled or stopped early, the
  workflow's `steps` after the last one reached show with an outlined marker
  and the words "not reached", in the run's chain and list and in the small
  chains of tables, as long as the file still starts with the steps the run
  reached (`on_failure` steps that ran are not compared).
- **Running:** a running run's page reloads itself every 5 seconds with a
  `<meta refresh>` (no script), with a link to pause and resume it.
- **Text boxes:** a `<textarea>` start tag is followed by a newline in the
  template, because HTML drops one there; a file or payload that starts with
  a blank line keeps it.
- **Phones:** every page reads at 360px wide with no sideways page scroll.
  Tables scroll sideways inside their frame, except Workflows, whose rows
  stack; the run header and its re-run group stack. At 1280px no table is
  wider than its frame. A word too long for its line (a 300-character
  name or error) wraps anywhere in a heading, a name cell and a step's
  error line; in the Workflows table a long name wraps without squeezing
  the trigger, which stays on one line. A browser test
  (`TestNarrowViewportNoOverflow`) checks both widths.
- **Control characters:** the validator refuses control, bidirectional
  and invisible characters in a workflow name, so a file that has them is
  listed as invalid. Text that can still hold them, a run's error or output,
  shows them as `\u001b`, never raw, keeping tabs and line ends; the CLI
  does the same.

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
