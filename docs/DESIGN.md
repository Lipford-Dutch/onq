# OnQ: Design

How OnQ looks and talks, in the web UI, the CLI and the docs. Status:
**starter**, written 2026-11-30 before any code exists. Every value here is a
proposal. From M5 on, `internal/web/static/onq.css` is the source of truth for
values; keep this doc for the rules and delete the value tables once that file
exists.

## 1. Principles

- **Files first.** Workflow files are the truth. The web UI is read-mostly:
  workflows, runs, a run's steps, re-run. Where another tool would offer an
  edit button, OnQ shows the file path.
- **One binary, no outside calls.** The stylesheet, fonts and any icons are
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

Contrast checked 2026-11-30: every text token passes 4.5:1 on `surface-100`,
`surface-200` and `surface-300` in both themes; `line-strong` passes 3:1 on
`surface-100` and `surface-200` but not on `surface-300` (2.9:1), so a control
that sits on `surface-300` needs more than its border to be seen.
`cue` is a fill only: in light it is 1.7:1 against the page, so never use it
as text or as a control's only edge.

| Token | Light | Dark | Use |
|---|---|---|---|
| `surface-100` | `#f7f7f5` | `#121314` | Page background |
| `surface-200` | `#eeeeeb` | `#1b1c1e` | Header bar, table headers, step list |
| `surface-300` | `#e2e2de` | `#26282a` | Hovered row, code and payload blocks |
| `line` | `#d9d9d4` | `#313336` | Row dividers, panel edges. Decorative only |
| `line-strong` | `#85857f` | `#6b6e73` | Input and button borders, step chain line |
| `ink` | `#18191a` | `#ededeb` | Primary text |
| `ink-muted` | `#5a5b5e` | `#a2a4a8` | Timestamps, durations, attempts, trigger kind |
| `cue` | `#f2b705` | `#f5c518` | Fill: Re-run button, active nav marker, mark |
| `on-cue` | `#18191a` | `#18191a` | Text on a cue fill |
| `cue-text` | `#7d5400` | `#f5c518` | Links, focus ring, cue as text |
| `running` | `#2f5fa8` | `#7aa7ef` | Status: running |
| `ok` | `#2e6b3c` | `#6ccf84` | Status: ok |
| `failed` | `#b42318` | `#f97066` | Status: failed; validation errors |
| `skipped` | = `ink-muted` | = `ink-muted` | Status: skipped |

## 4. Type

Geist and Geist Mono, both under the SIL Open Font License. Embed the woff2
files in `internal/web/static/fonts/`.

| Style | Family | Size / line | Weight | Use |
|---|---|---|---|---|
| `display` | Sans | 26 / 32px | 600 | Page titles: Workflows, Runs, Run #1042 |
| `title` | Sans | 17 / 24px | 600 | Workflow name, step name in a run |
| `body` | Sans | 14 / 20px | 400 | Text, table cells |
| `label` | Sans | 12 / 16px | 600 | Status words (uppercase, 0.04em tracking), table headers |
| `code` | Mono | 13 / 20px | 400 | YAML, step input and output, errors, commands |
| `data` | Mono | 12 / 16px | 500 | Run ids, durations, attempts, cron: anything compared down a column |

## 5. Space and shape

4px base. Use only these steps.

| Token | Value | Use |
|---|---|---|
| `space-1` | 4px | Inside status pills; icon to label |
| `space-2` | 8px | Cell padding (vertical); between steps |
| `space-3` | 12px | Cell padding (horizontal); inside code blocks |
| `space-4` | 16px | Panel padding; between page sections |
| `space-6` | 24px | Page margins; step chain pitch |
| `radius-sm` | 3px | Status pills, inline code |
| `radius-md` | 6px | Buttons, inputs, code blocks, step markers |
| `radius-lg` | 10px | Panels, dialogs |

## 6. Patterns (firm up in M5)

- **Status pill:** `label` style, uppercase word, `radius-sm`, 1px border and
  text in the status color on the page ground. No filled pills, so text
  stays readable in both themes.
- **Step chain (run view):** one 24px `radius-md` marker per step on a
  1.5px `line-strong` line; marker filled with its status color (running,
  ok, failed), outlined in `line-strong` if not reached, `ink-muted` if
  skipped. Beside each: step name (`title`), duration and attempt (`data`).
  The trigger is the first marker, filled `cue`.
- **Tables (workflows, runs):** `surface-200` header row in `label`, rows
  divided by `line`, hover `surface-300`. Ids and durations in `data`,
  right-aligned.
- **Payload viewer:** `code` on `surface-300`, `radius-md`, `space-3`
  padding, scrolls sideways rather than wrapping JSON.
- **Re-run:** the one primary button. `cue` fill, `on-cue` text, `radius-md`.
- **Focus:** 2px `cue-text` ring on every focusable control, never removed.

## 7. CLI output

The CLI is most people's main view of OnQ, so the same rules apply.

- Status words match the UI: `running`, `ok`, `failed`, `skipped`.
- Color only when stdout is a terminal; none when `NO_COLOR` is set or with
  `--json`. Use the terminal's own 16 colors (blue, green, red, dim), not
  hex values. Color is always beside the word, never instead of it.
- `--json` output has no color, no padding tricks and stable keys.
- Exit codes as `docs/PLAN.md` §6 sets them.

## 8. Starting onq.css (M5)

Drop this in as `internal/web/static/onq.css` and embed it.

```css
:root {
  --surface-100: #f7f7f5; --surface-200: #eeeeeb; --surface-300: #e2e2de;
  --line: #d9d9d4; --line-strong: #85857f;
  --ink: #18191a; --ink-muted: #5a5b5e;
  --cue: #f2b705; --on-cue: #18191a; --cue-text: #7d5400;
  --running: #2f5fa8; --ok: #2e6b3c; --failed: #b42318; --skipped: var(--ink-muted);
  --font-sans: "Geist", system-ui, sans-serif;
  --font-mono: "Geist Mono", ui-monospace, monospace;
  --space-1: 4px; --space-2: 8px; --space-3: 12px; --space-4: 16px; --space-6: 24px;
  --radius-sm: 3px; --radius-md: 6px; --radius-lg: 10px;
  color-scheme: light dark;
}
@media (prefers-color-scheme: dark) {
  :root {
    --surface-100: #121314; --surface-200: #1b1c1e; --surface-300: #26282a;
    --line: #313336; --line-strong: #6b6e73;
    --ink: #ededeb; --ink-muted: #a2a4a8;
    --cue: #f5c518; --on-cue: #18191a; --cue-text: #f5c518;
    --running: #7aa7ef; --ok: #6ccf84; --failed: #f97066;
  }
}
@font-face { font-family: "Geist"; src: url("/static/fonts/Geist-Variable.woff2") format("woff2"); font-weight: 100 900; font-display: swap; }
@font-face { font-family: "Geist Mono"; src: url("/static/fonts/GeistMono-Variable.woff2") format("woff2"); font-weight: 100 900; font-display: swap; }
body { margin: 0; background: var(--surface-100); color: var(--ink); font: 400 14px/20px var(--font-sans); }
code, pre, .data { font-family: var(--font-mono); }
a { color: var(--cue-text); }
:focus-visible { outline: 2px solid var(--cue-text); outline-offset: 2px; }
```

Check the font file names against the Geist release you download; the paths
above are placeholders.

## 9. Still open

- Logo. Until then the mark is a `cue` square (`radius-md`) beside "OnQ" in
  Geist 600.
- Icons: a handful for trigger and step kinds, from one MIT- or ISC-licensed
  set, embedded as SVG. Maybe none in v1.
- Whether the UI gets a manual light/dark toggle or only follows the system.
- Components: re-sync the design system from code after M5.
