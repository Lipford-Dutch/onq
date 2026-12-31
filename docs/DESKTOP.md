# Desktop app: local workspace and remote server mode

The OnQ desktop app (macOS, Windows, and Linux, built with Tauri v2) runs
locally by default with a bundled `onq` binary, and also connects to any
self-hosted remote OnQ server (for example, `https://onq.example.org`).

## Install the desktop app

Open **Assets** on the [latest release](https://github.com/Lipford-Dutch/onq/releases/latest).
Choose one file by the end of its name. The app includes its own copy of OnQ.

| Computer | Filename ends in | What to do |
| --- | --- | --- |
| Mac with Apple silicon and macOS 15 or newer | `macOS-arm64-signed.dmg` | Open the disk image and drag OnQ to Applications. |
| Windows, x64 | `Windows-x64-setup.exe` | Run the installer and follow the prompts. |
| Linux, x64 with Debian 13 or Ubuntu 24.04 or newer | `Linux-amd64.deb` | Open the package in your software installer and choose Install. |
| Linux, x64 with Ubuntu 26.04 or newer, without a package install | `Linux-x86_64.AppImage` | Allow the file to run as a program in its properties, then open it. |

On Ubuntu 24.04 or Debian 12 and 13, use the `.deb`. The AppImage needs
glibc 2.43 or newer.

The archives that start with `onq_` are for
the [command line](INSTALL.md#download-a-release). On an Intel Mac, for
example, follow the [macOS instructions](INSTALL.md#linux-and-macos)
with `OS=darwin` and `ARCH=amd64`.

Open OnQ. The **Local workspace** has its own workflows and history,
separate from the terminal's default folder and any remote server.

While the local server is running, the sample **Hello** runs at 09:00 each
weekday, in the time zone of the computer that runs OnQ. To stop its
schedule, open **Workflows**, select **Hello** and choose **Pause**.

To try it without a terminal, [run a first workflow](first-workflow.md).

## Modes

### Local workspace (default)

On first launch, OnQ starts in **Local workspace** mode with zero setup:

- Initializes your local data folder (`config.yaml` and `workflows/`) inside
  the platform app data folder on first run. If that fails (for example, the
  folder cannot be written), OnQ shows the error and its reason with
  **Retry**, and tries again at the next launch.
- Launches the bundled `onq serve --stop-on-stdin-eof` process on a free
  loopback port (`127.0.0.1`), retrying if another process claims the port
  first.
- The bundled server always uses the app's own data folder. It ignores
  `ONQ_URL`, `ONQ_PROFILE`, `ONQ_TOKEN` and `ONQ_DATA` in the environment the
  app was started from, so a shell set up for a
  [remote server](REMOTE.md) does not redirect it. `ONQ_SECRET_*` variables
  still reach your workflows.
- Stops the local server cleanly when you quit or switch to a remote server
  (see [Quitting](#quitting)).

A new local workspace opens without a login. If you set up
[accounts](INSTALL.md#accounts) or a shared password, sign in when prompted.
The local server picks a new port each time you open OnQ. A bookmark to
that address may stop working. To connect an agent, use
`onq --data "<path>" mcp serve` (see [Where your data lives](#where-your-data-lives)).

### Remote server profiles

You can add one or more remote server profiles to connect the desktop app to
a self-hosted remote OnQ server:

1. Open the switcher from the menu bar (**Workspace → Switch server or
   workspace…**), from the tray or menu bar icon, or by pressing `Cmd+Shift+S`
   on macOS (`Ctrl+Shift+S` on Windows and Linux).
2. Click **Add remote server**.
3. Enter a name and the full server address, such as
   `https://onq.example.org` or `https://onq.example.org:8443`. Leave off
   any path. If OnQ asks for a period, use a plain dot (`.`) between the
   parts of the address.
4. Click **Save and connect**.

When a remote profile is active:

- OnQ stops the bundled local `onq` server if it is running so no unnecessary
  background process or data-folder lock is left behind. Local schedules do not
  fire while a remote server is active; they run only while **Local workspace**
  is active.
- Your active profile and saved remote profiles persist across restarts in
  `server-profiles.json` (created with `0600` permissions on Unix) inside the
  platform app config folder. On macOS that is the same folder as the data
  folder, so anything that backs up, syncs or commits the data folder (for
  example `git_commit_on_save`) carries the profile list too. It holds names
  and server addresses, never passwords or tokens.
- Before navigating, OnQ checks that the remote server is reachable. If it is
  offline or unreachable, OnQ shows a recovery screen with **Retry**,
  **Switch server…**, and **Use local workspace** instead of a dead webview
  error page.

You can switch back to **Local workspace** at any time from the switcher; OnQ
starts the bundled local server again and navigates straight to your local
workspace.

### If a saved server will not open

A server marked "OnQ no longer accepts this address. Edit or remove it."
stays in the list. Choose **Edit**, enter the full address and choose
**Save changes**. You can then choose **Connect**. To forget the server,
choose **Remove** instead.

If that server was in use, OnQ opens the list and waits for you to choose
a workspace or server. Other saved servers still work.

If the list itself is damaged, OnQ starts a new one. Look beside
`server-profiles.json` in the app config folder for
`server-profiles.json.bad`. This copy holds the last list OnQ could not
read. Keep a separate copy before making changes. If you can still read
names and addresses in it, use **Add remote server** to enter them again.

## Running in the tray

Only one copy of the desktop app runs at a time; launching OnQ again focuses
the running window.

- **macOS and Windows:** Closing the window hides it to the menu bar (macOS)
  or system tray (Windows). While **Local workspace** is active, the bundled
  local server and its schedules keep running; while a remote server is active,
  the local server and its schedules are stopped and the tray label says so.
  The menu shows the active workspace, **Open OnQ**, **Switch server or
  workspace…**, **Open data folder**, and **Quit OnQ**. Choose **Quit OnQ** to
  stop the local server and exit (see [Quitting](#quitting)).
- **Linux:** OnQ uses the system tray when the desktop session provides a
  StatusNotifier watcher with a registered tray host
  (`org.kde.StatusNotifierWatcher` with `IsStatusNotifierHostRegistered`). On
  sessions without a tray host, or when neither `dbus-send` nor `gdbus` is on
  `PATH`, closing the window quits OnQ (see [Quitting](#quitting)) so the app
  cannot disappear without a way to bring it back.

## Quitting

When you choose **Quit OnQ** (from the menu or the tray), the windows close at
once and the tray item reads "Stopping OnQ…" while the local server stops in
the background:

- Running workflows get the server's `shutdown_grace` (30 seconds by default,
  set in `config.yaml`) to finish. After that they are stopped and recorded as
  `failed`.
- OnQ waits at most 45 seconds in all, then ends the server.

A quit that comes from the system (on macOS: **Quit** in the Dock, a logout or
a restart) cannot be put off. OnQ tells the server to stop and ends at once,
and the server finishes the same graceful shutdown on its own, within
`shutdown_grace`. A logout never waits on OnQ.

If you open OnQ again while that server is still finishing its runs, OnQ shows
"Waiting for the previous OnQ to finish its runs…" and starts as soon as the
data folder is free. It waits `shutdown_grace` plus 20 seconds, and at least
50 seconds. If the folder is still in use after that (for example by an
`onq serve` started from a terminal), OnQ names that server's process and
shows the error screen: close that server or choose another workspace, then
choose **Retry**.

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

## Building from source

Build the `onq` binary into `desktop/src-tauri/resources/bin/` (`onq`, or
`onq.exe` on Windows) before `tauri build`; that folder is not committed. The
app bundle carries OnQ's `LICENSE` and the font and icon licences in
`licenses/`, as the CLI archive does.

## Security model

- **Origin-only URL validation:** Remote profiles must be `https://` origins
  without embedded credentials, paths, query strings, or fragments (for
  example, `https://onq.example.org` or `https://onq.example.org:8443`). Plain
  `http://` is permitted only for `http://localhost`, `http://127.0.0.1` and
  `http://[::1]` during local development. Non-HTTP schemes (`javascript:`, `file:`, `data:`,
  `ftp:`) are rejected.
- **Strict webview navigation:** The main window is created programmatically
  with a navigation guard before first load. It only navigates within the
  active profile's exact origin (plus OnQ's bundled launcher/switcher UI). Any
  other address on the launcher's host stays closed, both in OnQ and
  in your browser. OnQ accepts only the launcher address for your system.
  Other external `http(s)` links open in your default browser. Non-HTTP
  links and addresses containing credentials are blocked.
- **No password or token storage:** The desktop app never stores raw passwords
  or API tokens. Sign in normally on each remote server's login page; the
  webview keeps standard per-origin session cookies.
- **Scoped desktop IPC:** Tauri commands (`connect_profile`,
  `add_remote_profile`, `open_data_folder`, etc.) are available only to the
  bundled launcher UI via `desktop/src-tauri/capabilities/default.json` (with
  no `"remote"` entries) and are never exposed to the local web UI or remote
  web pages.
