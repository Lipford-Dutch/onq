# Assets

The logo, the app icon and the web UI's embedded files, delivered by the
maintainers on 2026-11-30 for M5.

## In `docs/assets/`

| File | Used for |
|---|---|
| `logo/onq-logo.svg`, `logo/onq-logo-on-dark.svg` | The README (a `<picture>` that picks the dark one in dark mode), docs |
| `logo/onq-mark.svg` | The mark; a copy is inline in the web UI's header (`internal/web/templates/onq-mark.svg`) at 22px |
| `logo/onq-glyph.svg`, `logo/onq-glyph-on-dark.svg` | One-color uses |
| `logo/onq-logo-sheet.png` | Every logo form on one sheet, for reference |
| `app-icon/icon.svg` | The app icon; a copy is the web UI's favicon (`internal/web/static/icon.svg`) |
| `app-icon/icon.png`, `icon-192.png`, `icon-maskable.png`, `apple-touch-icon.png` | Not used in v1: the UI has no web app manifest |

## In `internal/web/static/` (embedded in the binary)

| File | Used for |
|---|---|
| `onq.css` | The whole stylesheet: tokens, the delivered components, then the rules they do not cover |
| `fonts/Geist-Variable.woff2`, `fonts/GeistMono-Variable.woff2`, `fonts/OFL.txt` | Geist and Geist Mono, Latin subset, weights 100 to 900, SIL Open Font License |
| `icons/*.svg`, `icons/LICENSE` | Lucide 0.460.0, ISC, rendered inline so `currentColor` works |
| `icon.svg` | The favicon |

## Icon names by use

- Triggers: `clock` (schedule), `webhook`, `refresh-cw` (poll), `play` (manual, and any other kind), `plug` (mcp).
- Steps: `globe` (http), `terminal` (command), `plug` (mcp), `user` (agent), `circle-stop` (stop), `list` (any other kind).
- Statuses: `clock` (queued), `loader` (running), `circle-check` (ok), `circle-x`
  (failed), `circle-stop` (cancelled), `circle-slash` (skipped), `rotate-cw` (reused).
- Elsewhere: `rotate-cw` (Re-run), `arrow-left` (breadcrumbs), `chevron-right`
  (disclosures; turned when open), `search` (the run filter), `file-text`
  (file paths), `triangle-alert` (problems), `clock` and `timer` (a run's start
  and duration), `key` (login, secrets and tokens), `user` and `users` (accounts),
  `x` (Cancel run, Remove), `check` (a saved profile), `external-link` (Docs nav link),
  `monitor`, `sun` and `moon` (theme toggle).
- Delivered and not used yet: `chevron-down`, `copy` (needs JavaScript), `repeat`
  (set for a trigger kind, `run`, that nothing stores).
