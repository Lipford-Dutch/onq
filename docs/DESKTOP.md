# Desktop App: Local Workspace & Remote Server Mode

The OnQ desktop app (macOS, Windows, and Linux, built with Tauri v2) runs
locally by default with a bundled `onq` binary, and also supports connecting
to any self-hosted remote OnQ server (for example, `https://onq.example.org`).

## Modes

### Local Workspace (default)

On first launch, OnQ starts in **Local Workspace** mode with zero setup:

- Initializes your local data directory (`config.yaml` and `workflows/`) inside
  the platform app data directory on first run.
- Launches the bundled `onq serve --stop-on-stdin-eof` process on a free
  loopback port (`127.0.0.1`).
- Stops the local server cleanly via stdin EOF (allowing HTTP requests and
  running workflows to drain) when you quit the app or switch to a remote
  server.

### Remote Server profiles

You can add one or more **Remote Server** profiles to connect the native desktop
app to a self-hosted remote OnQ server:

1. Open the switcher from the menu bar: **Workspace → Switch Server / Workspace…**
   (or press `Cmd+Shift+S` on macOS / `Ctrl+Shift+S` on Windows and Linux).
2. Click **+ Add Remote Server**.
3. Enter a friendly name (for example, `Production Ops`) and the server's origin
   URL (for example, `https://onq.example.org`).
4. Click **Save & Connect**.

When a remote profile is active:

- OnQ stops the bundled local `onq` server if it is running so no unnecessary
  background process or data-directory lock is left behind.
- Your active profile and saved remote profiles persist across restarts in
  `server-profiles.json` (created with `0600` permissions on Unix) inside the
  platform Tauri app config directory.
- Before navigating, OnQ checks that the remote server is reachable. If it is
  offline or unreachable, OnQ shows a recovery screen with **Retry**,
  **Switch Server…**, and **Use Local Workspace** instead of a dead webview
  error page.

You can switch back to **Local Workspace** at any time from the switcher; OnQ
starts the bundled local server again and navigates straight to your local
workspace.

## Security model

- **Origin-only URL validation:** Remote profiles must be `https://` origins
  without embedded credentials, paths, query strings, or fragments (for example,
  `https://onq.example.org` or `https://onq.example.org:8443`). Plain `http://`
  is permitted only for `http://localhost` and `http://127.0.0.1` during local
  development. Non-HTTP schemes (`javascript:`, `file:`, `data:`, `ftp:`) are
  rejected.
- **Strict webview navigation:** The main window is created programmatically
  with a navigation guard before first load. It only navigates within the active
  profile's exact origin (plus OnQ's bundled launcher/switcher UI). Any external
  `http(s)` link opens in your default system browser; non-HTTP schemes and URLs
  containing credentials are blocked.
- **No password or token storage:** The desktop app never stores raw passwords
  or API tokens. Sign in normally on each remote server's login page; the
  webview keeps standard per-origin session cookies.
- **Scoped desktop IPC:** Tauri commands (`connect_profile`,
  `add_remote_profile`, etc.) are available only to the bundled local switcher
  UI via `desktop/src-tauri/capabilities/default.json` (with no `"remote"`
  entries) and are never exposed to remote web pages.
