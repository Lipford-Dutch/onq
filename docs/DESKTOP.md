# Desktop app: local workspace and remote server mode

The OnQ desktop app (macOS, Windows, and Linux, built with Tauri v2) runs
locally by default with a bundled `onq` binary, and also connects to any
self-hosted remote OnQ server (for example, `https://onq.example.org`).

## Modes

### Local workspace (default)

On first launch, OnQ starts in **Local workspace** mode with zero setup:

- Initializes your local data folder (`config.yaml` and `workflows/`) inside
  the platform app data folder on first run.
- Launches the bundled `onq serve --stop-on-stdin-eof` process on a free
  loopback port (`127.0.0.1`), retrying if another process claims the port
  first.
- Stops the local server cleanly via stdin EOF (allowing HTTP requests and
  running workflows up to 45 seconds to drain) when you choose **Quit OnQ** or
  switch to a remote server.

### Remote server profiles

You can add one or more remote server profiles to connect the desktop app to
a self-hosted remote OnQ server:

1. Open the switcher from the menu bar (**Workspace → Switch server or
   workspace…**), from the tray or menu bar icon, or by pressing `Cmd+Shift+S`
   on macOS (`Ctrl+Shift+S` on Windows and Linux).
2. Click **Add remote server**.
3. Enter a friendly name (for example, `Production Ops`) and the server's
   origin URL (for example, `https://onq.example.org`).
4. Click **Save and connect**.

When a remote profile is active:

- OnQ stops the bundled local `onq` server if it is running so no unnecessary
  background process or data-folder lock is left behind. Local schedules do not
  fire while a remote server is active; they run only while **Local workspace**
  is active.
- Your active profile and saved remote profiles persist across restarts in
  `server-profiles.json` (created with `0600` permissions on Unix) inside the
  platform app config folder.
- Before navigating, OnQ checks that the remote server is reachable. If it is
  offline or unreachable, OnQ shows a recovery screen with **Retry**,
  **Switch server…**, and **Use local workspace** instead of a dead webview
  error page.

You can switch back to **Local workspace** at any time from the switcher; OnQ
starts the bundled local server again and navigates straight to your local
workspace.

## Running in the tray

Only one copy of the desktop app runs at a time; launching OnQ again focuses
the running window.

- **macOS and Windows:** Closing the window hides it to the menu bar (macOS)
  or system tray (Windows). While **Local workspace** is active, the bundled
  local server and its schedules keep running; while a remote server is active,
  the local server and its schedules are stopped and the tray label says so.
  The menu shows the active workspace, **Open OnQ**, **Switch server or
  workspace…**, **Open data folder**, and **Quit OnQ**. Choose **Quit OnQ** to
  stop the local server (waiting up to 45 seconds for running workflows to
  finish) and exit.
- **Linux:** OnQ uses the system tray when the desktop session provides a
  StatusNotifier watcher with a registered tray host
  (`org.kde.StatusNotifierWatcher` with `IsStatusNotifierHostRegistered`). On
  sessions without a tray host, or when neither `dbus-send` nor `gdbus` is on
  `PATH`, closing the window stops the local server (waiting up to 45 seconds
  for running workflows to finish) and exits so the app cannot disappear
  without a way to bring it back.

## Where your data lives

The desktop app stores its workflows, `config.yaml`, run history, secrets, and
`onq.log` in its own platform app data folder, separate from the `onq` CLI's
default data folder:

| OS | Desktop app data folder | CLI default data folder |
| --- | --- | --- |
| macOS | `~/Library/Application Support/com.lipforddutch.onq` | `~/Library/Application Support/onq` |
| Windows | `%APPDATA%\com.lipforddutch.onq` | `%LocalAppData%\onq` |
| Linux | `$XDG_DATA_HOME/com.lipforddutch.onq` (default `~/.local/share/com.lipforddutch.onq`) | `$XDG_DATA_HOME/onq` (default `~/.local/share/onq`) |

You can view the exact path in the **Workspaces and servers** switcher with
**Open folder** and **Copy path**, or open it from the tray or menu bar.

The commands below require the `onq` CLI on your `PATH` (see
[Install](INSTALL.md)); use the same `onq` version as the desktop app when
opening the same data folder.

To inspect or run the desktop app's workflows from a terminal, pass `--data`:

```bash
onq --data "<path>" list
```

To connect an AI agent (such as Claude Code or Codex) to the desktop app's
local workspace over MCP:

```bash
onq --data "<path>" mcp serve
```

## Security model

- **Origin-only URL validation:** Remote profiles must be `https://` origins
  without embedded credentials, paths, query strings, or fragments (for
  example, `https://onq.example.org` or `https://onq.example.org:8443`). Plain
  `http://` is permitted only for `http://localhost` and `http://127.0.0.1`
  during local development. Non-HTTP schemes (`javascript:`, `file:`, `data:`,
  `ftp:`) are rejected.
- **Strict webview navigation:** The main window is created programmatically
  with a navigation guard before first load. It only navigates within the
  active profile's exact origin (plus OnQ's bundled launcher/switcher UI). Any
  external `http(s)` link opens in your default system browser; non-HTTP
  schemes and URLs containing credentials are blocked.
- **No password or token storage:** The desktop app never stores raw passwords
  or API tokens. Sign in normally on each remote server's login page; the
  webview keeps standard per-origin session cookies.
- **Scoped desktop IPC:** Tauri commands (`connect_profile`,
  `add_remote_profile`, `open_data_folder`, etc.) are available only to the
  bundled launcher UI via `desktop/src-tauri/capabilities/default.json` (with
  no `"remote"` entries) and are never exposed to the local web UI or remote
  web pages.
