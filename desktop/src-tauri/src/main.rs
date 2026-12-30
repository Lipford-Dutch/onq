#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod profiles;

use profiles::{
    evaluate_navigation, may_open_in_browser, plan_switch, NavigationDecision, ProfileStore,
    RemoteProfileRecord, ServerMode, ServerProfile, SwitchPlan,
};
use serde::Serialize;
use std::ffi::OsStr;
use std::fs::{self, File, OpenOptions};
use std::io::{Read, Seek, SeekFrom, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};
use tauri::menu::{Menu, MenuBuilder, MenuItem, MenuItemBuilder, SubmenuBuilder};
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::window::Color;
use tauri::{
    AppHandle, Manager, RunEvent, State, Theme, WebviewUrl, WebviewWindowBuilder, WindowEvent,
};
use url::Url;

#[cfg(target_os = "windows")]
use std::os::windows::process::CommandExt;

#[cfg(target_os = "windows")]
const CREATE_NO_WINDOW: u32 = 0x0800_0000;

const BIN_NAME: &str = if cfg!(target_os = "windows") {
    "onq.exe"
} else {
    "onq"
};

const MENU_SWITCH_SERVER: &str = "switch_server";
const MENU_OPEN_DATA_FOLDER: &str = "open_data_folder";
const MENU_RELOAD_VIEW: &str = "reload_view";
const MENU_QUIT_ONQ: &str = "quit_onq";

const TRAY_ID: &str = "main-tray";
const TRAY_OPEN_ONQ: &str = "tray_open_onq";
const TRAY_ACTIVE_WORKSPACE: &str = "tray_active_workspace";
const TRAY_SWITCH_SERVER: &str = "tray_switch_server";
const TRAY_OPEN_DATA_FOLDER: &str = "tray_open_data_folder";
const TRAY_QUIT_ONQ: &str = "tray_quit_onq";

const MAX_LOCAL_START_ATTEMPTS: usize = 3;
const LOG_TAIL_MAX_LINES: usize = 12;
const LOG_TAIL_MAX_CHARS: usize = 1500;

// Variables that point the `onq` CLI at a remote server or another data
// folder. The bundled server always runs on the app's own data folder, so
// they are removed from every `onq` the app starts. `ONQ_SECRET_*` stays.
const SIDECAR_ENV_REMOVED: [&str; 4] = ["ONQ_URL", "ONQ_PROFILE", "ONQ_TOKEN", "ONQ_DATA"];

// How long the app waits for the server to stop before it kills it: serve's
// default 30s shutdown_grace for running workflows, plus room to drain.
const SERVER_STOP_BACKSTOP: Duration = Duration::from_secs(45);

const TRAY_NOTICE_WIDTH: f64 = 480.0;
const TRAY_NOTICE_HEIGHT: f64 = 260.0;

struct RuntimeState {
    store: ProfileStore,
    local_port: Option<u16>,
    allowed_origin: Option<String>,
    active_origin: Option<String>,
    generation: u64,
    status_message: String,
    last_error: Option<String>,
    bundled_ui_base: String,
    tray_active_item: Option<MenuItem<tauri::Wry>>,
}

#[derive(Clone)]
struct AppState {
    runtime: Arc<Mutex<RuntimeState>>,
    child_slot: Arc<Mutex<Option<Child>>>,
    quitting: Arc<AtomicBool>,
    tray_active: Arc<AtomicBool>,
    config_path: PathBuf,
    app_data_dir: PathBuf,
}

#[derive(Debug, Clone, Serialize)]
struct DesktopStateSnapshot {
    profiles: Vec<ServerProfile>,
    /// Saved servers whose address is no longer accepted.
    rejected_profiles: Vec<RemoteProfileRecord>,
    /// The person has still to choose a server: show the list, open nothing.
    choice_pending: bool,
    active_profile_id: String,
    active_profile: ServerProfile,
    active_origin: Option<String>,
    local_running: bool,
    status_message: String,
    last_error: Option<String>,
    app_data_dir: String,
    tray_active: bool,
    tray_notice_text: String,
}

impl AppState {
    fn snapshot(&self) -> DesktopStateSnapshot {
        let rt = self.runtime.lock().expect("runtime mutex poisoned");
        let active_profile = rt.store.active_profile();
        let tray_notice_text = tray_close_notice_text(active_profile.mode, std::env::consts::OS);
        DesktopStateSnapshot {
            profiles: rt.store.all_profiles(),
            rejected_profiles: rt.store.rejected_profiles.clone(),
            choice_pending: rt.store.choice_pending,
            active_profile_id: active_profile.id.clone(),
            active_profile,
            active_origin: rt.active_origin.clone(),
            local_running: rt.local_port.is_some(),
            status_message: rt.status_message.clone(),
            last_error: rt.last_error.clone(),
            app_data_dir: self.app_data_dir.display().to_string(),
            tray_active: self.tray_active.load(Ordering::SeqCst),
            tray_notice_text,
        }
    }

    fn is_current_generation(&self, gen: u64) -> bool {
        self.runtime
            .lock()
            .map(|rt| rt.generation == gen)
            .unwrap_or(false)
    }

    fn bundled_ui_url(&self, query: Option<&str>) -> Url {
        let base = self
            .runtime
            .lock()
            .map(|rt| rt.bundled_ui_base.clone())
            .unwrap_or_else(|_| default_bundled_ui_base().to_string());
        let trimmed = base.trim_end_matches('/');
        let full = match query {
            Some(q) if !q.is_empty() => format!("{trimmed}/index.html?{q}"),
            _ => format!("{trimmed}/index.html"),
        };
        Url::parse(&full).expect("valid bundled UI URL")
    }

    fn update_tray_workspace_label(&self, profile: &ServerProfile) {
        if let Ok(rt) = self.runtime.lock() {
            if let Some(item) = &rt.tray_active_item {
                let _ = item.set_text(tray_workspace_label(Some(profile)));
            }
        }
    }
}

fn default_bundled_ui_base() -> &'static str {
    if cfg!(target_os = "windows") {
        "http://tauri.localhost"
    } else {
        "tauri://localhost"
    }
}

fn window_background_for_theme(theme: Theme) -> Color {
    match theme {
        Theme::Dark => Color(0x0f, 0x11, 0x13, 0xff),
        _ => Color(0xf6, 0xf7, 0xf8, 0xff),
    }
}

/// The tray's line for the workspace in use, None while there is none to open.
fn tray_workspace_label(profile: Option<&ServerProfile>) -> String {
    let Some(profile) = profile else {
        return "Active: none, choose a server or workspace".to_string();
    };
    match profile.mode {
        ServerMode::Local => format!("Active: {}", profile.name),
        ServerMode::Remote => format!(
            "Active: {} — Local schedules stopped (remote server active)",
            profile.name
        ),
    }
}

fn tray_close_notice_text(mode: ServerMode, os: &str) -> String {
    let (location, menu_phrase) = if os == "macos" {
        ("menu bar", "the menu bar")
    } else {
        ("tray", "the tray menu")
    };
    match mode {
        ServerMode::Local => format!(
            "OnQ keeps running in the {location} when you close this window. Local schedules run only while the local workspace is active. Choose Quit OnQ from {menu_phrase} to stop it."
        ),
        ServerMode::Remote => format!(
            "OnQ stays in the {location} when you close this window. Local schedules are stopped while a remote server is active and run only while the local workspace is active. Choose Quit OnQ from {menu_phrase} to exit."
        ),
    }
}

fn should_hide_on_close(tray_active: bool, quitting: bool) -> bool {
    tray_active && !quitting
}

/// What to do with `RunEvent::ExitRequested`.
#[derive(Debug, PartialEq, Eq)]
enum ExitRequestAction {
    /// The quit already hid the windows and stopped the server: let it end.
    Allow,
    /// The last window closed but the tray keeps OnQ running.
    KeepRunning,
    /// Prevent this exit and quit the way the Quit item does: hide the
    /// windows now, stop the server on another thread, then exit.
    Quit,
}

fn exit_request_action(code: Option<i32>, tray_active: bool, quitting: bool) -> ExitRequestAction {
    if quitting {
        ExitRequestAction::Allow
    } else if code.is_none() && tray_active {
        ExitRequestAction::KeepRunning
    } else {
        ExitRequestAction::Quit
    }
}

fn is_port_in_use_error(log_excerpt: &str) -> bool {
    let lower = log_excerpt.to_ascii_lowercase();
    lower.contains("address already in use")
        || lower.contains("only one usage of each socket address")
        || lower.contains("eaddrinuse")
}

fn read_log_tail(
    log_path: &Path,
    from_offset: u64,
    max_lines: usize,
    max_chars: usize,
) -> Option<String> {
    let mut file = File::open(log_path).ok()?;
    let len = file.metadata().ok()?.len();
    let start = if from_offset <= len { from_offset } else { 0 };
    if file.seek(SeekFrom::Start(start)).is_err() {
        return None;
    }
    let mut buf = Vec::new();
    if file.read_to_end(&mut buf).is_err() || buf.is_empty() {
        return None;
    }
    tail_lines(&String::from_utf8_lossy(&buf), max_lines, max_chars)
}

/// The last non-blank lines of `text`, at most `max_chars` of them.
fn tail_lines(text: &str, max_lines: usize, max_chars: usize) -> Option<String> {
    let lines: Vec<&str> = text
        .lines()
        .map(str::trim_end)
        .filter(|l| !l.trim().is_empty())
        .collect();
    if lines.is_empty() {
        return None;
    }
    let keep_from = lines.len().saturating_sub(max_lines);
    let mut joined = lines[keep_from..].join("\n");
    if joined.chars().count() > max_chars {
        let mut chars: Vec<char> = joined.chars().collect();
        let drop_n = chars.len().saturating_sub(max_chars);
        chars.drain(0..drop_n);
        joined = format!("…{}", chars.into_iter().collect::<String>());
    }
    Some(joined)
}

fn format_startup_failure(summary: &str, log_tail: Option<&str>, log_path: &Path) -> String {
    match log_tail {
        Some(tail) if !tail.trim().is_empty() => {
            format!("{summary}\n\nRecent onq.log output:\n{tail}")
        }
        _ => format!("{summary}\n\nCheck onq.log in {}", log_path.display()),
    }
}

/// Runs a D-Bus command line tool and says whether its answer contains `yes`;
/// None when the tool is missing or the call failed.
#[cfg(target_os = "linux")]
fn dbus_answer(tool: &str, args: &[&str], yes: &str) -> Option<bool> {
    let out = Command::new(tool)
        .args(args)
        .stdin(Stdio::null())
        .stderr(Stdio::null())
        .output()
        .ok()?;
    out.status
        .success()
        .then(|| String::from_utf8_lossy(&out.stdout).contains(yes))
}

#[cfg(target_os = "linux")]
fn detect_tray_available() -> bool {
    let has_watcher = dbus_answer(
        "dbus-send",
        &[
            "--session",
            "--dest=org.freedesktop.DBus",
            "--type=method_call",
            "--print-reply",
            "/org/freedesktop/DBus",
            "org.freedesktop.DBus.NameHasOwner",
            "string:org.kde.StatusNotifierWatcher",
        ],
        "boolean true",
    );
    if let Some(has_watcher) = has_watcher {
        return has_watcher
            && dbus_answer(
                "dbus-send",
                &[
                    "--session",
                    "--dest=org.kde.StatusNotifierWatcher",
                    "--type=method_call",
                    "--print-reply",
                    "/StatusNotifierWatcher",
                    "org.freedesktop.DBus.Properties.Get",
                    "string:org.kde.StatusNotifierWatcher",
                    "string:IsStatusNotifierHostRegistered",
                ],
                "boolean true",
            ) == Some(true);
    }

    let has_watcher = dbus_answer(
        "gdbus",
        &[
            "call",
            "--session",
            "--dest",
            "org.freedesktop.DBus",
            "--object-path",
            "/org/freedesktop/DBus",
            "--method",
            "org.freedesktop.DBus.NameHasOwner",
            "org.kde.StatusNotifierWatcher",
        ],
        "(true,)",
    );
    has_watcher == Some(true)
        && dbus_answer(
            "gdbus",
            &[
                "call",
                "--session",
                "--dest",
                "org.kde.StatusNotifierWatcher",
                "--object-path",
                "/StatusNotifierWatcher",
                "--method",
                "org.freedesktop.DBus.Properties.Get",
                "org.kde.StatusNotifierWatcher",
                "IsStatusNotifierHostRegistered",
            ],
            "true",
        ) == Some(true)
}

#[cfg(not(target_os = "linux"))]
fn detect_tray_available() -> bool {
    true
}

fn pick_free_port() -> Result<u16, String> {
    let listener = TcpListener::bind("127.0.0.1:0")
        .map_err(|e| format!("failed to bind a local port: {e}"))?;
    let port = listener
        .local_addr()
        .map_err(|e| format!("failed to read bound port: {e}"))?
        .port();
    Ok(port)
}

fn resolve_onq_binary(app: &AppHandle) -> Result<PathBuf, String> {
    let mut candidates = Vec::new();

    if let Ok(resource_dir) = app.path().resource_dir() {
        candidates.push(resource_dir.join("resources").join("bin").join(BIN_NAME));
        candidates.push(resource_dir.join("bin").join(BIN_NAME));
    }

    if let Ok(exe_path) = std::env::current_exe() {
        if let Some(exe_dir) = exe_path.parent() {
            candidates.push(exe_dir.join("resources").join("bin").join(BIN_NAME));
            candidates.push(exe_dir.join("bin").join(BIN_NAME));
        }
    }

    #[cfg(debug_assertions)]
    {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        candidates.push(manifest_dir.join("resources").join("bin").join(BIN_NAME));
    }

    for path in &candidates {
        if path.is_file() {
            return Ok(path.clone());
        }
    }

    let searched = candidates
        .iter()
        .map(|p| p.display().to_string())
        .collect::<Vec<_>>()
        .join(", ");
    Err(format!(
        "bundled {BIN_NAME} binary not found (searched: {searched})"
    ))
}

/// A command for the bundled `onq` on the app's data folder: `--data <dir>`
/// first, and none of the variables that would point it elsewhere.
fn sidecar_command<I, A>(bin_path: &Path, data_dir: &Path, args: I) -> Command
where
    I: IntoIterator<Item = A>,
    A: AsRef<OsStr>,
{
    let mut cmd = Command::new(bin_path);
    cmd.arg("--data").arg(data_dir).args(args);
    for name in SIDECAR_ENV_REMOVED {
        cmd.env_remove(name);
    }

    #[cfg(target_os = "windows")]
    {
        cmd.creation_flags(CREATE_NO_WINDOW);
    }

    cmd
}

fn init_command(bin_path: &Path, data_dir: &Path) -> Command {
    sidecar_command(
        bin_path,
        data_dir,
        [OsStr::new("init"), data_dir.as_os_str()],
    )
}

fn serve_command(bin_path: &Path, data_dir: &Path, port: u16) -> Command {
    let addr = format!("127.0.0.1:{port}");
    sidecar_command(
        bin_path,
        data_dir,
        ["serve", "--stop-on-stdin-eof", "--listen", addr.as_str()],
    )
}

/// Creates a folder OnQ needs. The error names the folder and the reason,
/// for the error screen, where Retry tries again.
fn prepare_folder(dir: &Path) -> Result<(), String> {
    fs::create_dir_all(dir).map_err(|e| folder_error(dir, &e))
}

fn folder_error(dir: &Path, err: &std::io::Error) -> String {
    format!(
        "OnQ cannot create its folder {}: {err}.\n\nMake sure you can write there, then choose Retry.",
        dir.display()
    )
}

/// Runs `onq init` when the data folder has no config.yaml yet. A failed
/// init is an error with the last lines init wrote, and nothing is created
/// in its place, so the next launch tries again.
fn ensure_data_dir_initialized(bin_path: &Path, data_dir: &Path) -> Result<(), String> {
    if data_dir.join("config.yaml").is_file() {
        return prepare_folder(&data_dir.join("workflows"));
    }
    prepare_folder(data_dir)?;

    // Init's stderr is read here, not sent to onq.log, so its reason is
    // shown even when the folder (and so the log) cannot be written.
    let output = init_command(bin_path, data_dir)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::piped())
        .output()
        .map_err(|e| format!("failed to launch {}: {e}", bin_path.display()))?;
    let stderr = String::from_utf8_lossy(&output.stderr);
    if !stderr.trim().is_empty() {
        if let Ok(mut log) = OpenOptions::new()
            .create(true)
            .append(true)
            .open(data_dir.join("onq.log"))
        {
            let _ = log.write_all(stderr.as_bytes());
        }
    }
    if output.status.success() {
        return Ok(());
    }

    let summary = format!(
        "OnQ could not set up its data folder {} (onq init: {}).",
        data_dir.display(),
        output.status
    );
    Err(
        match tail_lines(&stderr, LOG_TAIL_MAX_LINES, LOG_TAIL_MAX_CHARS) {
            Some(tail) => format!("{summary}\n\nonq init said:\n{tail}"),
            None => summary,
        },
    )
}

/// The last lines a server wrote to stderr, kept in memory when onq.log
/// cannot be opened.
struct CapturedStderr {
    lines: Arc<Mutex<std::collections::VecDeque<String>>>,
    reader: thread::JoinHandle<()>,
}

impl CapturedStderr {
    fn start(stderr: std::process::ChildStderr) -> Self {
        let lines = Arc::new(Mutex::new(std::collections::VecDeque::new()));
        let sink = Arc::clone(&lines);
        let reader = thread::spawn(move || {
            use std::io::BufRead;
            for line in std::io::BufReader::new(stderr).lines() {
                let Ok(line) = line else { break };
                if let Ok(mut l) = sink.lock() {
                    l.push_back(line);
                    while l.len() > LOG_TAIL_MAX_LINES {
                        l.pop_front();
                    }
                }
            }
        });
        Self { lines, reader }
    }

    /// Everything the server wrote, once it has exited.
    fn finish(self) -> Option<String> {
        let _ = self.reader.join();
        let lines = self.lines.lock().ok()?;
        let text = lines.iter().cloned().collect::<Vec<_>>().join("\n");
        tail_lines(&text, LOG_TAIL_MAX_LINES, LOG_TAIL_MAX_CHARS)
    }
}

/// Starts `onq serve`. Its output goes to onq.log; when that cannot be
/// opened, stderr is kept in memory instead so a failure can say why.
fn spawn_onq(
    bin_path: &Path,
    data_dir: &Path,
    port: u16,
) -> Result<(Child, Option<CapturedStderr>), String> {
    let log_path = data_dir.join("onq.log");
    let log = OpenOptions::new().create(true).append(true).open(&log_path);
    let capture = log.is_err();
    let (stdout_cfg, stderr_cfg) = match log {
        Ok(file) => match file.try_clone() {
            Ok(err_file) => (Stdio::from(file), Stdio::from(err_file)),
            Err(_) => (Stdio::null(), Stdio::from(file)),
        },
        Err(_) => (Stdio::null(), Stdio::piped()),
    };

    let mut child = serve_command(bin_path, data_dir, port)
        .stdin(Stdio::piped())
        .stdout(stdout_cfg)
        .stderr(stderr_cfg)
        .spawn()
        .map_err(|e| format!("failed to launch {}: {e}", bin_path.display()))?;
    let captured = if capture {
        child.stderr.take().map(CapturedStderr::start)
    } else {
        None
    };
    Ok((child, captured))
}

fn check_child_exited(child_slot: &Arc<Mutex<Option<Child>>>) -> Option<String> {
    if let Ok(mut guard) = child_slot.lock() {
        if let Some(child) = guard.as_mut() {
            if let Ok(Some(status)) = child.try_wait() {
                return Some(format!("onq server exited unexpectedly ({status})"));
            }
        }
    }
    None
}

/// Closes the server's stdin, its signal to stop gracefully, and returns at
/// once. The server finishes its shutdown on its own.
fn hand_off(child: &mut Child) {
    drop(child.stdin.take());
}

/// Closes the server's stdin (its signal to stop gracefully) and waits up to
/// `wait` for it to exit. Returns whether it did. Never kills it.
fn close_and_wait(child: &mut Child, wait: Duration) -> bool {
    drop(child.stdin.take());
    let deadline = Instant::now() + wait;
    loop {
        match child.try_wait() {
            Ok(Some(_)) => return true,
            Ok(None) if Instant::now() < deadline => thread::sleep(Duration::from_millis(50)),
            _ => return false,
        }
    }
}

fn stop_child_within(mut child: Child, backstop: Duration) {
    if !close_and_wait(&mut child, backstop) {
        let _ = child.kill();
        let _ = child.wait();
    }
}

fn stop_child(child: Child) {
    stop_child_within(child, SERVER_STOP_BACKSTOP);
}

fn take_child(child_slot: &Arc<Mutex<Option<Child>>>) -> Option<Child> {
    child_slot.lock().ok().and_then(|mut guard| guard.take())
}

fn stop_server(child_slot: &Arc<Mutex<Option<Child>>>) {
    // Take the child out first so the slot is not locked while it stops.
    if let Some(child) = take_child(child_slot) {
        stop_child(child);
    }
}

/// Why the bundled server stopped before it was ready.
#[derive(Debug, PartialEq, Eq)]
enum StartFailure {
    /// Another process took the port between picking it and listening.
    PortTaken,
    /// Another `onq serve` holds the data folder: usually the previous OnQ,
    /// still finishing its runs after a quit.
    FolderBusy,
    Other,
}

fn classify_start_failure(log_tail: Option<&str>) -> StartFailure {
    match log_tail {
        Some(t) if is_port_in_use_error(t) => StartFailure::PortTaken,
        Some(t) if t.contains("another onq serve") && t.contains("is using the data folder") => {
            StartFailure::FolderBusy
        }
        _ => StartFailure::Other,
    }
}

#[derive(Debug, PartialEq, Eq)]
enum AfterFailure {
    RetryNow,
    RetryAfter(Duration),
    GiveUp,
}

struct StartTimings {
    /// How long a started server has to answer.
    ready_timeout: Duration,
    /// While the folder is busy, how often to try again ...
    busy_retry_every: Duration,
    /// ... and for how long in all (see busy_wait_for).
    busy_wait_for: Duration,
}

/// The wait for a busy data folder: the server's shutdown_grace plus 20s,
/// and never under 50s.
fn busy_wait_for(grace: Option<Duration>) -> Duration {
    let floor = Duration::from_secs(50);
    grace
        .map(|g| g.saturating_add(Duration::from_secs(20)).max(floor))
        .unwrap_or(floor)
}

/// `shutdown_grace` from the data folder's config.yaml, when it is set to
/// a plain duration such as `90s`, `2m` or `1m30s`. Anything else: None.
fn read_shutdown_grace(data_dir: &Path) -> Option<Duration> {
    let text = fs::read_to_string(data_dir.join("config.yaml")).ok()?;
    let mut found = None;
    for line in text.lines() {
        let Some(value) = line.strip_prefix("shutdown_grace:") else {
            continue;
        };
        if found.is_some() {
            return None; // set twice: unclear
        }
        let value = value.split(" #").next().unwrap_or("").trim();
        let value = value.trim_matches(|c| c == '"' || c == '\'');
        found = Some(parse_duration(value)?);
    }
    found
}

/// A Go-style duration made of whole numbers with h, m, s or ms units.
fn parse_duration(text: &str) -> Option<Duration> {
    if text.is_empty() {
        return None;
    }
    let mut total = Duration::ZERO;
    let mut rest = text;
    while !rest.is_empty() {
        let digits = rest.find(|c: char| !c.is_ascii_digit())?;
        if digits == 0 {
            return None;
        }
        let n: u64 = rest[..digits].parse().ok()?;
        rest = &rest[digits..];
        let (unit, len) = if rest.starts_with("ms") {
            (Duration::from_millis(1), 2)
        } else if rest.starts_with('h') {
            (Duration::from_secs(3600), 1)
        } else if rest.starts_with('m') {
            (Duration::from_secs(60), 1)
        } else if rest.starts_with('s') {
            (Duration::from_secs(1), 1)
        } else {
            return None;
        };
        total = total.checked_add(unit.checked_mul(u32::try_from(n).ok()?)?)?;
        rest = &rest[len..];
    }
    Some(total)
}

impl StartTimings {
    fn for_data_dir(data_dir: &Path) -> Self {
        Self {
            busy_wait_for: busy_wait_for(read_shutdown_grace(data_dir)),
            ..Self::default()
        }
    }
}

impl Default for StartTimings {
    fn default() -> Self {
        Self {
            ready_timeout: Duration::from_secs(30),
            busy_retry_every: Duration::from_millis(1500),
            busy_wait_for: Duration::from_secs(50),
        }
    }
}

const WAITING_FOR_PREVIOUS: &str = "Waiting for the previous OnQ to finish its runs…";

/// What to do after a failed start: `port_attempts` is how many starts
/// have lost the port race so far, `busy_for` how long the folder has
/// been busy (zero until it first is).
fn after_start_failure(
    kind: &StartFailure,
    port_attempts: usize,
    busy_for: Duration,
    timings: &StartTimings,
) -> AfterFailure {
    match kind {
        StartFailure::PortTaken if port_attempts < MAX_LOCAL_START_ATTEMPTS => {
            AfterFailure::RetryNow
        }
        StartFailure::FolderBusy if busy_for < timings.busy_wait_for => {
            AfterFailure::RetryAfter(timings.busy_retry_every)
        }
        _ => AfterFailure::GiveUp,
    }
}

/// What `start_local_server` reports to the app, without Tauri in it.
struct StartHooks<'a> {
    /// False once the user has switched elsewhere: stop quietly.
    still_wanted: &'a dyn Fn() -> bool,
    status: &'a dyn Fn(&str),
    /// A server was started on this port.
    spawned: &'a dyn Fn(u16),
    /// The server that was started is gone.
    stopped: &'a dyn Fn(),
    /// Whether the server on this port answers.
    ready: &'a dyn Fn(u16) -> bool,
}

#[derive(Debug, PartialEq, Eq)]
enum StartOutcome {
    Ready(u16),
    Abandoned,
    Failed(String),
}

/// Sleeps for `d` in short steps; false if the start stopped being wanted.
fn sleep_while_wanted(d: Duration, still_wanted: &dyn Fn() -> bool) -> bool {
    let deadline = Instant::now() + d;
    while Instant::now() < deadline {
        if !still_wanted() {
            return false;
        }
        thread::sleep(Duration::from_millis(50).min(deadline - Instant::now()));
    }
    still_wanted()
}

/// Whether a running `onq serve` holds the data folder's serve.lock. serve
/// locks the whole file on Unix and a byte of it on Windows; a whole-file
/// try_lock overlaps both. On any doubt, false: starting serve tells.
fn data_folder_locked(data_dir: &Path) -> bool {
    let Ok(file) = File::open(data_dir.join("serve.lock")) else {
        return false;
    };
    match file.try_lock() {
        Ok(()) => {
            let _ = file.unlock();
            false
        }
        Err(std::fs::TryLockError::WouldBlock) => true,
        Err(_) => false,
    }
}

/// The pid in serve's "another onq serve (process N) is using ..." line.
fn holder_pid(text: &str) -> Option<&str> {
    let rest = &text[text.rfind("another onq serve (process ")? + 27..];
    let pid = &rest[..rest.find(')')?];
    (!pid.is_empty() && pid.chars().all(|c| c.is_ascii_digit())).then_some(pid)
}

fn folder_busy_message(output: Option<&str>) -> String {
    let who = match output.and_then(holder_pid) {
        Some(pid) => format!("Another OnQ server (process {pid})"),
        None => "Another OnQ server".to_string(),
    };
    format!(
        "{who} is using this data folder. Close it, or choose another workspace, then choose Retry."
    )
}

/// The failure message with the server's own last lines, from onq.log or,
/// when the log could not be written, from memory.
fn failure_with_output(
    summary: &str,
    output: Option<&str>,
    from_log: bool,
    log_path: &Path,
) -> String {
    match output {
        Some(out) if !from_log => format!("{summary}\n\nonq said:\n{out}"),
        _ => format_startup_failure(summary, output, log_path),
    }
}

/// Starts the bundled server and waits for it to answer. A lost port race
/// is retried at once. A data folder held by another `onq serve` (usually
/// the previous OnQ, finishing its runs after a quit) is watched without
/// starting serve again, so onq.log gets only the first refusal and, if
/// the wait runs out, the last one.
fn start_local_server(
    bin_path: &Path,
    data_dir: &Path,
    child_slot: &Arc<Mutex<Option<Child>>>,
    hooks: &StartHooks,
    timings: &StartTimings,
) -> StartOutcome {
    let log_path = data_dir.join("onq.log");
    let mut port_attempts = 0;
    let mut busy_since: Option<Instant> = None;

    loop {
        if !(hooks.still_wanted)() {
            return StartOutcome::Abandoned;
        }
        let log_offset = fs::metadata(&log_path).map(|m| m.len()).unwrap_or(0);
        let port = match pick_free_port() {
            Ok(p) => p,
            Err(e) => return StartOutcome::Failed(e),
        };
        let (child, captured) = match spawn_onq(bin_path, data_dir, port) {
            Ok(c) => c,
            Err(e) => return StartOutcome::Failed(e),
        };
        if !(hooks.still_wanted)() {
            stop_child(child);
            return StartOutcome::Abandoned;
        }
        if let Ok(mut guard) = child_slot.lock() {
            *guard = Some(child);
        }
        (hooks.spawned)(port);

        let deadline = Instant::now() + timings.ready_timeout;
        let mut exited = None;
        while Instant::now() < deadline {
            if !(hooks.still_wanted)() {
                return StartOutcome::Abandoned;
            }
            if let Some(exit_err) = check_child_exited(child_slot) {
                exited = Some(exit_err);
                break;
            }
            if (hooks.ready)(port) {
                return StartOutcome::Ready(port);
            }
            thread::sleep(Duration::from_millis(150));
        }

        stop_server(child_slot);
        (hooks.stopped)();
        let from_log = captured.is_none();
        let output = match captured {
            Some(c) => c.finish(),
            None => read_log_tail(
                &log_path,
                log_offset,
                LOG_TAIL_MAX_LINES,
                LOG_TAIL_MAX_CHARS,
            ),
        };
        let Some(exit_err) = exited else {
            return StartOutcome::Failed(failure_with_output(
                &format!("Timed out waiting for OnQ on http://127.0.0.1:{port}/."),
                output.as_deref(),
                from_log,
                &log_path,
            ));
        };

        let kind = classify_start_failure(output.as_deref());
        if kind == StartFailure::PortTaken {
            port_attempts += 1;
        }
        let since = match kind {
            StartFailure::FolderBusy => *busy_since.get_or_insert_with(Instant::now),
            _ => Instant::now(),
        };
        match after_start_failure(&kind, port_attempts, since.elapsed(), timings) {
            AfterFailure::RetryNow => {
                (hooks.status)("Local port was taken; retrying on a new port…");
            }
            AfterFailure::RetryAfter(pause) => {
                (hooks.status)(WAITING_FOR_PREVIOUS);
                // Wait for the lock to go, or for the wait to run out; then
                // start serve once more.
                loop {
                    if !sleep_while_wanted(pause, hooks.still_wanted) {
                        return StartOutcome::Abandoned;
                    }
                    if !data_folder_locked(data_dir) || since.elapsed() >= timings.busy_wait_for {
                        break;
                    }
                }
            }
            AfterFailure::GiveUp => {
                let summary = if kind == StartFailure::FolderBusy {
                    folder_busy_message(output.as_deref())
                } else {
                    exit_err
                };
                return StartOutcome::Failed(failure_with_output(
                    &summary,
                    output.as_deref(),
                    from_log,
                    &log_path,
                ));
            }
        }
    }
}

/// Reports whether the local server answers. It asks /healthz, which needs no
/// sign-in: with an account or a web password, / answers with a redirect to
/// the login page.
fn probe_http_ready(port: u16) -> bool {
    let addr: SocketAddr = ([127, 0, 0, 1], port).into();
    let Ok(mut stream) = TcpStream::connect_timeout(&addr, Duration::from_millis(250)) else {
        return false;
    };
    let _ = stream.set_read_timeout(Some(Duration::from_millis(500)));
    let _ = stream.set_write_timeout(Some(Duration::from_millis(500)));

    let request =
        format!("GET /healthz HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nConnection: close\r\n\r\n");
    if stream.write_all(request.as_bytes()).is_err() {
        return false;
    }

    let mut buf = [0u8; 256];
    let Ok(n) = stream.read(&mut buf) else {
        return false;
    };
    if n == 0 {
        return false;
    }

    let header = String::from_utf8_lossy(&buf[..n]);
    let Some(status_line) = header.lines().next() else {
        return false;
    };
    let code = status_line
        .split_whitespace()
        .nth(1)
        .and_then(|s| s.parse::<u16>().ok());
    code == Some(200)
}

/// Probes whether a remote origin is reachable over the network before navigating
/// the webview to it, so offline/unreachable servers show OnQ's recovery screen
/// instead of a bare browser error page.
fn probe_remote_origin(origin: &str) -> Result<(), String> {
    let parsed = Url::parse(origin).map_err(|e| format!("Invalid server URL: {e}"))?;
    let host = parsed
        .host_str()
        .ok_or_else(|| "Server URL has no hostname.".to_string())?;
    // Not from host: an IPv6 address has brackets there, which do not resolve.
    let addrs = parsed
        .socket_addrs(|| None)
        .map_err(|e| format!("Could not resolve {host}: {e}"))?;

    if addrs.is_empty() {
        return Err(format!("No network address found for {host}."));
    }

    let mut last_err = None;
    let mut connected_stream = None;
    for addr in addrs {
        match TcpStream::connect_timeout(&addr, Duration::from_secs(5)) {
            Ok(stream) => {
                connected_stream = Some(stream);
                break;
            }
            Err(e) => {
                last_err = Some(e);
            }
        }
    }

    let Some(mut stream) = connected_stream else {
        let detail = last_err
            .map(|e| e.to_string())
            .unwrap_or_else(|| "connection failed".to_string());
        return Err(format!("Could not reach {origin} ({detail})."));
    };

    // For plain HTTP (localhost / 127.0.0.1 / [::1] dev servers), confirm an HTTP server responds.
    if parsed.scheme() == "http" {
        let _ = stream.set_read_timeout(Some(Duration::from_secs(3)));
        let _ = stream.set_write_timeout(Some(Duration::from_secs(3)));
        let host_header = match parsed.port() {
            Some(p) => format!("{host}:{p}"),
            None => host.to_string(),
        };
        let req =
            format!("GET /healthz HTTP/1.1\r\nHost: {host_header}\r\nConnection: close\r\n\r\n");
        if let Err(e) = stream.write_all(req.as_bytes()) {
            return Err(format!("Connected to {origin}, but request failed: {e}"));
        }
        let mut buf = [0u8; 64];
        match stream.read(&mut buf) {
            Ok(n) if n > 0 => {
                let head = String::from_utf8_lossy(&buf[..n]);
                if !head.starts_with("HTTP/") {
                    return Err(format!("{origin} did not return a valid HTTP response."));
                }
            }
            Ok(_) => {
                return Err(format!(
                    "{origin} closed the connection without responding."
                ));
            }
            Err(e) => {
                return Err(format!(
                    "Timed out waiting for HTTP response from {origin}: {e}"
                ));
            }
        }
    }

    Ok(())
}

/// The program that opens a folder and, except on Windows, a web address.
const OPENER: &str = if cfg!(target_os = "macos") {
    "open"
} else if cfg!(target_os = "windows") {
    "explorer"
} else {
    "xdg-open"
};

fn open_external_url(url: &Url) {
    if !may_open_in_browser(url) {
        return;
    }

    #[cfg(not(target_os = "windows"))]
    {
        let _ = Command::new(OPENER).arg(url.as_str()).spawn();
    }
    #[cfg(target_os = "windows")]
    {
        let mut cmd = Command::new("rundll32");
        cmd.args(["url.dll,FileProtocolHandler", url.as_str()])
            .creation_flags(CREATE_NO_WINDOW);
        let _ = cmd.spawn();
    }
}

fn open_path_in_file_manager(path: &Path) -> Result<(), String> {
    fs::create_dir_all(path)
        .map_err(|e| format!("failed to prepare folder {}: {e}", path.display()))?;

    Command::new(OPENER)
        .arg(path)
        .spawn()
        .map_err(|e| format!("failed to open {}: {e}", path.display()))?;

    Ok(())
}

fn show_and_focus_main_window(handle: &AppHandle) {
    if let Some(win) = handle.get_webview_window("main") {
        let _ = win.unminimize();
        let _ = win.show();
        let _ = win.set_focus();
    }
}

fn show_tray_notice_window(handle: &AppHandle) {
    if let Some(existing) = handle.get_webview_window("tray-notice") {
        let _ = existing.show();
        let _ = existing.set_focus();
        return;
    }
    let theme = handle
        .get_webview_window("main")
        .and_then(|w| w.theme().ok())
        .unwrap_or(Theme::Light);
    if let Ok(win) = WebviewWindowBuilder::new(
        handle,
        "tray-notice",
        WebviewUrl::App("index.html?view=tray-notice".into()),
    )
    .title("OnQ")
    .inner_size(TRAY_NOTICE_WIDTH, TRAY_NOTICE_HEIGHT)
    .resizable(false)
    .center()
    .visible(false)
    .background_color(window_background_for_theme(theme))
    .build()
    {
        let _ = win.show();
    }
}

/// Hides every window and shows "Stopping OnQ…" in the tray.
fn show_stopping(handle: &AppHandle, state: &AppState) {
    for label in ["main", "tray-notice"] {
        if let Some(win) = handle.get_webview_window(label) {
            let _ = win.hide();
        }
    }
    if let Some(tray) = handle.tray_by_id(TRAY_ID) {
        let _ = tray.set_tooltip(Some("Stopping OnQ…"));
    }
    if let Ok(rt) = state.runtime.lock() {
        if let Some(item) = &rt.tray_active_item {
            let _ = item.set_text("Stopping OnQ…");
        }
    }
}

fn request_quit(handle: &AppHandle, state: &AppState) {
    if state.quitting.swap(true, Ordering::SeqCst) {
        return;
    }
    show_stopping(handle, state);
    let handle_clone = handle.clone();
    let child_slot = Arc::clone(&state.child_slot);
    thread::spawn(move || {
        stop_server(&child_slot);
        handle_clone.exit(0);
    });
}

fn escape_js_string(s: &str) -> String {
    serde_json::to_string(s).unwrap_or_else(|_| "\"Startup error\"".to_string())
}

fn update_window_title(handle: &AppHandle, state: &AppState, profile: &ServerProfile) {
    if let Some(win) = handle.get_webview_window("main") {
        let title = match profile.mode {
            ServerMode::Local => "OnQ".to_string(),
            ServerMode::Remote => format!("OnQ — {}", profile.name),
        };
        let _ = win.set_title(&title);
    }
    state.update_tray_workspace_label(profile);
}

fn show_ui_status(handle: &AppHandle, state: &AppState, msg: &str) {
    if let Ok(mut rt) = state.runtime.lock() {
        rt.status_message = msg.to_string();
        rt.last_error = None;
    }
    if let Some(win) = handle.get_webview_window("main") {
        let js = format!(
            "window.__onqSetStatus && window.__onqSetStatus({});",
            escape_js_string(msg)
        );
        let _ = win.eval(&js);
    }
}

fn show_ui_error(handle: &AppHandle, state: &AppState, msg: &str) {
    if let Ok(mut rt) = state.runtime.lock() {
        rt.last_error = Some(msg.to_string());
    }
    if let Some(win) = handle.get_webview_window("main") {
        let js = format!(
            "window.__onqSetError && window.__onqSetError({});",
            escape_js_string(msg)
        );
        let _ = win.eval(&js);
    }
}

fn navigate_webview(handle: &AppHandle, url: &Url) {
    if let Some(win) = handle.get_webview_window("main") {
        let _ = win.navigate(url.clone());
    }
}

fn activate_profile(handle: AppHandle, state: AppState, target: ServerProfile) {
    update_window_title(&handle, &state, &target);

    let (generation, plan) = {
        let mut rt = state.runtime.lock().expect("runtime mutex poisoned");
        rt.generation = rt.generation.wrapping_add(1);
        let gen = rt.generation;
        rt.last_error = None;

        rt.local_port = rt.local_port.filter(|port| probe_http_ready(*port));
        let plan = plan_switch(rt.local_port, &target);
        (gen, plan)
    };

    let plan = match plan {
        Ok(p) => p,
        Err(e) => {
            show_ui_error(&handle, &state, &e);
            return;
        }
    };

    match plan {
        SwitchPlan::ReuseLocal { port, origin } => {
            if let Ok(mut rt) = state.runtime.lock() {
                rt.local_port = Some(port);
                rt.allowed_origin = Some(origin.clone());
                rt.active_origin = Some(origin.clone());
                rt.status_message = "Connected to local workspace.".to_string();
                rt.last_error = None;
            }
            if let Ok(url) = Url::parse(&format!("{origin}/")) {
                navigate_webview(&handle, &url);
            }
        }
        SwitchPlan::ConnectRemote {
            stop_local,
            origin,
            profile_name,
        } => {
            if let Ok(mut rt) = state.runtime.lock() {
                rt.local_port = None;
                rt.allowed_origin = Some(origin.clone());
                rt.active_origin = None;
            }

            show_ui_status(
                &handle,
                &state,
                &if stop_local {
                    format!("Stopping local OnQ server and connecting to {origin}…")
                } else {
                    format!("Connecting to {origin}…")
                },
            );

            thread::spawn(move || {
                // Stop the bundled local `onq` server cleanly via stdin EOF so no
                // unnecessary background process or data-dir lock is left behind.
                stop_server(&state.child_slot);

                if !state.is_current_generation(generation) {
                    return;
                }

                show_ui_status(&handle, &state, &format!("Connecting to {origin}…"));

                match probe_remote_origin(&origin) {
                    Ok(()) => {
                        if !state.is_current_generation(generation) {
                            return;
                        }
                        if let Ok(mut rt) = state.runtime.lock() {
                            rt.allowed_origin = Some(origin.clone());
                            rt.active_origin = Some(origin.clone());
                            rt.status_message = format!("Connected to {profile_name}.");
                            rt.last_error = None;
                        }
                        if let Ok(url) = Url::parse(&format!("{origin}/")) {
                            navigate_webview(&handle, &url);
                        }
                    }
                    Err(e) => {
                        if !state.is_current_generation(generation) {
                            return;
                        }
                        show_ui_error(
                            &handle,
                            &state,
                            &format!(
                                "Unable to reach {profile_name} ({origin}). {e} Check your connection or switch servers."
                            ),
                        );
                    }
                }
            });
        }
        SwitchPlan::StartLocal => {
            if let Ok(mut rt) = state.runtime.lock() {
                rt.local_port = None;
                rt.allowed_origin = None;
                rt.active_origin = None;
            }

            show_ui_status(&handle, &state, "Starting local OnQ server…");

            thread::spawn(move || {
                stop_server(&state.child_slot);

                if !state.is_current_generation(generation) {
                    return;
                }

                if let Err(e) = fs::create_dir_all(&state.app_data_dir) {
                    if state.is_current_generation(generation) {
                        show_ui_error(
                            &handle,
                            &state,
                            &format!(
                                "Failed to create app data directory {}: {e}",
                                state.app_data_dir.display()
                            ),
                        );
                    }
                    return;
                }

                let bin_path = match resolve_onq_binary(&handle) {
                    Ok(p) => p,
                    Err(e) => {
                        if state.is_current_generation(generation) {
                            show_ui_error(&handle, &state, &e);
                        }
                        return;
                    }
                };

                if let Err(e) = ensure_data_dir_initialized(&bin_path, &state.app_data_dir) {
                    if state.is_current_generation(generation) {
                        show_ui_error(&handle, &state, &e);
                    }
                    return;
                }

                let gen_ok = || state.is_current_generation(generation);
                let status = |msg: &str| show_ui_status(&handle, &state, msg);
                let spawned = |port: u16| {
                    if let Ok(mut rt) = state.runtime.lock() {
                        if rt.generation == generation {
                            rt.local_port = Some(port);
                            rt.allowed_origin = Some(format!("http://127.0.0.1:{port}"));
                        }
                    }
                };
                let stopped = || {
                    if let Ok(mut rt) = state.runtime.lock() {
                        if rt.generation == generation {
                            rt.local_port = None;
                            rt.active_origin = None;
                        }
                    }
                };
                let hooks = StartHooks {
                    still_wanted: &gen_ok,
                    status: &status,
                    spawned: &spawned,
                    stopped: &stopped,
                    ready: &probe_http_ready,
                };
                let outcome = start_local_server(
                    &bin_path,
                    &state.app_data_dir,
                    &state.child_slot,
                    &hooks,
                    &StartTimings::for_data_dir(&state.app_data_dir),
                );
                match outcome {
                    StartOutcome::Ready(port) => {
                        if !state.is_current_generation(generation) {
                            return;
                        }
                        let local_origin = format!("http://127.0.0.1:{port}");
                        if let Ok(mut rt) = state.runtime.lock() {
                            rt.local_port = Some(port);
                            rt.allowed_origin = Some(local_origin.clone());
                            rt.active_origin = Some(local_origin.clone());
                            rt.status_message = "Connected to local workspace.".to_string();
                            rt.last_error = None;
                        }
                        if let Ok(url) = Url::parse(&format!("{local_origin}/")) {
                            navigate_webview(&handle, &url);
                        }
                    }
                    StartOutcome::Failed(msg) => {
                        if state.is_current_generation(generation) {
                            show_ui_error(&handle, &state, &msg);
                        }
                    }
                    StartOutcome::Abandoned => {}
                }
            });
        }
    }
}

fn build_menu(handle: &AppHandle) -> tauri::Result<Menu<tauri::Wry>> {
    let switch_item = MenuItemBuilder::with_id(MENU_SWITCH_SERVER, "Switch server or workspace…")
        .accelerator("CmdOrCtrl+Shift+S")
        .build(handle)?;
    let open_data_item =
        MenuItemBuilder::with_id(MENU_OPEN_DATA_FOLDER, "Open data folder").build(handle)?;
    let reload_item = MenuItemBuilder::with_id(MENU_RELOAD_VIEW, "Reload")
        .accelerator("CmdOrCtrl+R")
        .build(handle)?;
    let quit_item = MenuItemBuilder::with_id(MENU_QUIT_ONQ, "Quit OnQ")
        .accelerator("CmdOrCtrl+Q")
        .build(handle)?;

    let edit_menu = SubmenuBuilder::new(handle, "Edit")
        .undo()
        .redo()
        .separator()
        .cut()
        .copy()
        .paste()
        .select_all()
        .build()?;

    #[cfg(target_os = "macos")]
    {
        let app_menu = SubmenuBuilder::new(handle, "OnQ")
            .about(None)
            .separator()
            .services()
            .separator()
            .hide()
            .hide_others()
            .show_all()
            .separator()
            .item(&quit_item)
            .build()?;

        let workspace_menu = SubmenuBuilder::new(handle, "Workspace")
            .item(&switch_item)
            .item(&open_data_item)
            .item(&reload_item)
            .separator()
            .close_window()
            .build()?;

        let window_menu = SubmenuBuilder::new(handle, "Window")
            .minimize()
            .maximize()
            .build()?;

        MenuBuilder::new(handle)
            .item(&app_menu)
            .item(&workspace_menu)
            .item(&edit_menu)
            .item(&window_menu)
            .build()
    }

    #[cfg(not(target_os = "macos"))]
    {
        let workspace_menu = SubmenuBuilder::new(handle, "Workspace")
            .item(&switch_item)
            .item(&open_data_item)
            .item(&reload_item)
            .separator()
            .item(&quit_item)
            .build()?;

        MenuBuilder::new(handle)
            .item(&workspace_menu)
            .item(&edit_menu)
            .build()
    }
}

fn setup_tray(
    handle: &AppHandle,
    state: &AppState,
    active_profile: Option<&ServerProfile>,
) -> tauri::Result<MenuItem<tauri::Wry>> {
    let open_item = MenuItemBuilder::with_id(TRAY_OPEN_ONQ, "Open OnQ").build(handle)?;
    let active_item =
        MenuItemBuilder::with_id(TRAY_ACTIVE_WORKSPACE, tray_workspace_label(active_profile))
            .enabled(false)
            .build(handle)?;
    let switch_item = MenuItemBuilder::with_id(TRAY_SWITCH_SERVER, "Switch server or workspace…")
        .build(handle)?;
    let data_item =
        MenuItemBuilder::with_id(TRAY_OPEN_DATA_FOLDER, "Open data folder").build(handle)?;
    let quit_item = MenuItemBuilder::with_id(TRAY_QUIT_ONQ, "Quit OnQ").build(handle)?;

    let tray_menu = MenuBuilder::new(handle)
        .item(&open_item)
        .item(&active_item)
        .separator()
        .item(&switch_item)
        .item(&data_item)
        .separator()
        .item(&quit_item)
        .build()?;

    let mut builder = TrayIconBuilder::with_id(TRAY_ID)
        .menu(&tray_menu)
        .tooltip("OnQ")
        .show_menu_on_left_click(cfg!(target_os = "macos"));

    if let Some(icon) = handle.default_window_icon().cloned() {
        builder = builder.icon(icon);
    }

    let state_for_tray = state.clone();
    builder
        .on_menu_event(move |app_handle, event| match event.id().as_ref() {
            TRAY_OPEN_ONQ => {
                show_and_focus_main_window(app_handle);
            }
            TRAY_SWITCH_SERVER => {
                let switcher_url = state_for_tray.bundled_ui_url(Some("view=switcher"));
                navigate_webview(app_handle, &switcher_url);
                show_and_focus_main_window(app_handle);
            }
            TRAY_OPEN_DATA_FOLDER => {
                let _ = open_path_in_file_manager(&state_for_tray.app_data_dir);
            }
            TRAY_QUIT_ONQ => {
                request_quit(app_handle, &state_for_tray);
            }
            _ => {}
        })
        .on_tray_icon_event(|tray, event| {
            if let TrayIconEvent::Click {
                button: MouseButton::Left,
                button_state: MouseButtonState::Up,
                ..
            } = event
            {
                if !cfg!(target_os = "macos") {
                    show_and_focus_main_window(tray.app_handle());
                }
            }
        })
        .build(handle)?;

    Ok(active_item)
}

#[tauri::command]
fn get_desktop_state(state: State<'_, AppState>) -> DesktopStateSnapshot {
    state.snapshot()
}

#[tauri::command]
fn connect_profile(
    handle: AppHandle,
    state: State<'_, AppState>,
    id: String,
) -> Result<DesktopStateSnapshot, String> {
    let target = {
        let mut rt = state.runtime.lock().expect("runtime mutex poisoned");
        rt.store
            .commit(&state.config_path, |s| s.select_profile(&id))?
    };
    activate_profile(handle, state.inner().clone(), target);
    Ok(state.snapshot())
}

#[tauri::command]
fn retry_active(handle: AppHandle, state: State<'_, AppState>) -> DesktopStateSnapshot {
    if let Some(dir) = state.config_path.parent() {
        if let Err(msg) = prepare_folder(dir) {
            show_ui_error(&handle, state.inner(), &msg);
            return state.snapshot();
        }
    }
    let target = {
        let mut rt = state.runtime.lock().expect("runtime mutex poisoned");
        // The folder is ready now, whether or not there is a server to open.
        rt.last_error = None;
        rt.store.startup_profile()
    };
    if let Some(target) = target {
        activate_profile(handle, state.inner().clone(), target);
    }
    state.snapshot()
}

#[tauri::command]
fn add_remote_profile(
    state: State<'_, AppState>,
    name: String,
    url: String,
) -> Result<DesktopStateSnapshot, String> {
    {
        let mut rt = state.runtime.lock().expect("runtime mutex poisoned");
        rt.store
            .commit(&state.config_path, |s| s.add_remote(&name, &url))?;
    }
    Ok(state.snapshot())
}

#[tauri::command]
fn update_remote_profile(
    handle: AppHandle,
    state: State<'_, AppState>,
    id: String,
    name: String,
    url: String,
) -> Result<DesktopStateSnapshot, String> {
    let updated_active = {
        let mut rt = state.runtime.lock().expect("runtime mutex poisoned");
        let updated = rt
            .store
            .commit(&state.config_path, |s| s.update_remote(&id, &name, &url))?;
        let is_active = rt.store.active_profile_id == updated.id;
        if is_active {
            rt.allowed_origin = updated.url.clone();
            rt.active_origin = None;
        }
        if is_active {
            Some(updated)
        } else {
            None
        }
    };
    if let Some(profile) = updated_active {
        update_window_title(&handle, state.inner(), &profile);
    }
    Ok(state.snapshot())
}

#[tauri::command]
fn remove_remote_profile(
    handle: AppHandle,
    state: State<'_, AppState>,
    id: String,
) -> Result<DesktopStateSnapshot, String> {
    let (was_active, fallback_profile) = {
        let mut rt = state.runtime.lock().expect("runtime mutex poisoned");
        let was_active = rt
            .store
            .commit(&state.config_path, |s| s.remove_remote(&id))?;
        if was_active {
            rt.allowed_origin = None;
            rt.active_origin = None;
        }
        (was_active, rt.store.active_profile())
    };
    if was_active {
        update_window_title(&handle, state.inner(), &fallback_profile);
    }
    Ok(state.snapshot())
}

#[tauri::command]
fn return_to_active(handle: AppHandle, state: State<'_, AppState>) -> Result<(), String> {
    let (origin, profile) = {
        let rt = state.runtime.lock().expect("runtime mutex poisoned");
        (rt.active_origin.clone(), rt.store.startup_profile())
    };
    let Some(profile) = profile else {
        return Ok(());
    };
    if let Some(origin) = origin {
        update_window_title(&handle, state.inner(), &profile);
        let url = Url::parse(&format!("{origin}/")).map_err(|e| e.to_string())?;
        navigate_webview(&handle, &url);
        Ok(())
    } else {
        activate_profile(handle, state.inner().clone(), profile);
        Ok(())
    }
}

#[tauri::command]
fn open_data_folder(state: State<'_, AppState>) -> Result<(), String> {
    open_path_in_file_manager(&state.app_data_dir)
}

#[tauri::command]
fn dismiss_tray_notice(handle: AppHandle) -> Result<(), String> {
    if let Some(win) = handle.get_webview_window("tray-notice") {
        win.close().map_err(|e| e.to_string())?;
    }
    Ok(())
}

fn main() {
    let child_slot: Arc<Mutex<Option<Child>>> = Arc::new(Mutex::new(None));
    let child_for_setup = Arc::clone(&child_slot);
    let child_for_exit = Arc::clone(&child_slot);
    let quitting = Arc::new(AtomicBool::new(false));
    let quitting_for_setup = Arc::clone(&quitting);
    let quitting_for_run = Arc::clone(&quitting);
    let tray_active = Arc::new(AtomicBool::new(false));
    let tray_active_for_run = Arc::clone(&tray_active);

    let app = tauri::Builder::default()
        .plugin(tauri_plugin_single_instance::init(|app, _args, _cwd| {
            show_and_focus_main_window(app);
        }))
        .invoke_handler(tauri::generate_handler![
            get_desktop_state,
            connect_profile,
            retry_active,
            add_remote_profile,
            update_remote_profile,
            remove_remote_profile,
            return_to_active,
            open_data_folder,
            dismiss_tray_notice,
        ])
        .setup(move |app| {
            let handle = app.handle().clone();
            let app_data_dir = app
                .path()
                .app_data_dir()
                .map_err(|e| format!("app_data_dir failed: {e}"))?;
            let app_config_dir = app
                .path()
                .app_config_dir()
                .map_err(|e| format!("app_config_dir failed: {e}"))?;

            // An unwritable folder is shown on the error screen, not a crash.
            let folder_error = prepare_folder(&app_config_dir).err();
            let config_path = app_config_dir.join("server-profiles.json");
            let store = ProfileStore::load(&config_path);
            let startup_profile = store.startup_profile();

            let runtime = Arc::new(Mutex::new(RuntimeState {
                store,
                local_port: None,
                allowed_origin: startup_profile.as_ref().and_then(|p| p.url.clone()),
                active_origin: None,
                generation: 0,
                status_message: "Starting OnQ…".to_string(),
                last_error: None,
                bundled_ui_base: default_bundled_ui_base().to_string(),
                tray_active_item: None,
            }));

            let state = AppState {
                runtime: Arc::clone(&runtime),
                child_slot: Arc::clone(&child_for_setup),
                quitting: Arc::clone(&quitting_for_setup),
                tray_active: Arc::clone(&tray_active),
                config_path,
                app_data_dir,
            };

            if detect_tray_available() {
                if let Ok(active_item) = setup_tray(&handle, &state, startup_profile.as_ref()) {
                    if let Ok(mut rt) = runtime.lock() {
                        rt.tray_active_item = Some(active_item);
                    }
                    state.tray_active.store(true, Ordering::SeqCst);
                }
            }

            let menu = build_menu(&handle)?;
            app.set_menu(menu)?;

            let runtime_for_nav = Arc::clone(&runtime);
            let win_cfg = app
                .config()
                .app
                .windows
                .first()
                .cloned()
                .ok_or("missing main window configuration")?;

            let window = WebviewWindowBuilder::from_config(&handle, &win_cfg)?
                .visible(false)
                .on_navigation(move |url| {
                    let allowed = runtime_for_nav
                        .lock()
                        .ok()
                        .and_then(|rt| rt.allowed_origin.clone());
                    match evaluate_navigation(url, allowed.as_deref()) {
                        NavigationDecision::AllowInWebview => true,
                        NavigationDecision::OpenExternal => {
                            open_external_url(url);
                            false
                        }
                        NavigationDecision::Block => false,
                    }
                })
                .build()?;

            // Match the native window background to the system theme before showing
            // so light mode does not flash dark and dark mode does not flash white.
            let theme = window.theme().unwrap_or(Theme::Light);
            let _ = window.set_background_color(Some(window_background_for_theme(theme)));
            let _ = window.show();

            // Record the exact bundled UI origin Tauri used on this platform.
            if let Ok(initial_url) = window.url() {
                if let Some(host) = initial_url.host_str() {
                    let scheme = initial_url.scheme();
                    let base = match initial_url.port() {
                        Some(p) => format!("{scheme}://{host}:{p}"),
                        None => format!("{scheme}://{host}"),
                    };
                    if let Ok(mut rt) = runtime.lock() {
                        rt.bundled_ui_base = base;
                    }
                }
            }

            let state_for_close = state.clone();
            let handle_for_close = handle.clone();
            window.on_window_event(move |event| {
                if let WindowEvent::CloseRequested { api, .. } = event {
                    let (tray_active, should_show_notice) = {
                        let mut rt = state_for_close
                            .runtime
                            .lock()
                            .expect("runtime mutex poisoned");
                        let tray_active = state_for_close.tray_active.load(Ordering::SeqCst);
                        let quitting_now = state_for_close.quitting.load(Ordering::SeqCst);
                        if should_hide_on_close(tray_active, quitting_now) {
                            let first_close = !rt.store.tray_notice_shown;
                            if first_close {
                                let saved = rt.store.commit(&state_for_close.config_path, |s| {
                                    s.tray_notice_shown = true;
                                    Ok(())
                                });
                                if saved.is_err() {
                                    // Not again until the next launch.
                                    rt.store.tray_notice_shown = true;
                                }
                            }
                            (true, first_close)
                        } else {
                            (false, false)
                        }
                    };

                    if tray_active {
                        api.prevent_close();
                        if let Some(win) = handle_for_close.get_webview_window("main") {
                            let _ = win.hide();
                        }
                        if should_show_notice {
                            show_tray_notice_window(&handle_for_close);
                        }
                    }
                }
            });

            app.manage(state.clone());

            let state_for_menu = state.clone();
            app.on_menu_event(move |app_handle, event| match event.id().as_ref() {
                MENU_SWITCH_SERVER => {
                    let switcher_url = state_for_menu.bundled_ui_url(Some("view=switcher"));
                    navigate_webview(app_handle, &switcher_url);
                    show_and_focus_main_window(app_handle);
                }
                MENU_OPEN_DATA_FOLDER => {
                    let _ = open_path_in_file_manager(&state_for_menu.app_data_dir);
                }
                MENU_RELOAD_VIEW => {
                    if let Some(win) = app_handle.get_webview_window("main") {
                        let _ = win.eval("window.location.reload();");
                    }
                }
                MENU_QUIT_ONQ => {
                    request_quit(app_handle, &state_for_menu);
                }
                _ => {}
            });

            // With the server in use refused, the person chooses what to open.
            match (folder_error, startup_profile) {
                (Some(msg), _) => show_ui_error(&handle, &state, &msg),
                (None, Some(profile)) => activate_profile(handle, state, profile),
                (None, None) => {}
            }
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("error while building OnQ desktop application");

    app.run(move |app_handle, event| match event {
        RunEvent::ExitRequested { code, api, .. } => {
            match exit_request_action(
                code,
                tray_active_for_run.load(Ordering::SeqCst),
                quitting_for_run.load(Ordering::SeqCst),
            ) {
                ExitRequestAction::Allow => {}
                ExitRequestAction::KeepRunning => api.prevent_exit(),
                ExitRequestAction::Quit => {
                    if let Some(state) = app_handle.try_state::<AppState>() {
                        api.prevent_exit();
                        request_quit(app_handle, state.inner());
                    }
                }
            }
        }
        #[cfg(target_os = "macos")]
        RunEvent::Reopen {
            has_visible_windows: false,
            ..
        } => {
            show_and_focus_main_window(app_handle);
        }
        RunEvent::Exit => {
            // The process ends when this returns, so do not wait: the window
            // goes with the process, and a busy server finishes its own
            // shutdown. A relaunch meanwhile waits for it (start_local_server).
            let _ = app_handle;
            quitting_for_run.store(true, Ordering::SeqCst);
            if let Some(mut child) = take_child(&child_for_exit) {
                hand_off(&mut child);
            }
        }
        _ => {}
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn probe_remote_origin_detects_reachable_and_unreachable_http_servers() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let server_thread = thread::spawn(move || {
            if let Ok((mut stream, _)) = listener.accept() {
                let mut req_buf = [0u8; 256];
                let _ = stream.read(&mut req_buf);
                let _ = stream.write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok");
            }
        });

        let origin = format!("http://127.0.0.1:{port}");
        assert!(probe_remote_origin(&origin).is_ok());
        let _ = server_thread.join();

        // Pick a closed port and confirm probe fails cleanly.
        let closed_port = pick_free_port().unwrap();
        let closed_origin = format!("http://127.0.0.1:{closed_port}");
        assert!(probe_remote_origin(&closed_origin).is_err());
    }

    #[test]
    fn a_server_saved_by_ipv6_address_passes_the_connection_check() {
        let Ok(listener) = TcpListener::bind("[::1]:0") else {
            eprintln!("skipped: this machine has no IPv6 loopback");
            return;
        };
        let port = listener.local_addr().unwrap().port();
        let mut store = profiles::ProfileStore::default();
        let saved = store
            .add_remote("v6", &format!("https://[::1]:{port}"))
            .unwrap();
        assert_eq!(probe_remote_origin(saved.url.as_deref().unwrap()), Ok(()));

        // Over http the server must also answer, asked for by its own name.
        let (mut first, _) = listener.accept().unwrap();
        assert_eq!(first.read(&mut [0u8; 1]).unwrap(), 0);
        let server = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            let mut request = [0u8; 256];
            let n = stream.read(&mut request).unwrap();
            stream.write_all(b"HTTP/1.1 200 OK\r\n\r\n").unwrap();
            String::from_utf8_lossy(&request[..n]).into_owned()
        });
        let saved = store
            .add_remote("v6 http", &format!("http://[::1]:{port}"))
            .unwrap();
        assert_eq!(probe_remote_origin(saved.url.as_deref().unwrap()), Ok(()));
        let request = server.join().unwrap();
        assert!(request.contains(&format!("\r\nHost: [::1]:{port}\r\n")));
    }

    /// Serves HTTP on loopback the way `onq serve` answers: `answer` picks
    /// the status line and headers for a request path.
    fn http_server(answer: fn(&str) -> &'static str) -> u16 {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        thread::spawn(move || {
            for stream in listener.incoming() {
                let Ok(mut stream) = stream else { return };
                let mut buf = [0u8; 512];
                let n = stream.read(&mut buf).unwrap_or(0);
                let request = String::from_utf8_lossy(&buf[..n]).to_string();
                let path = request.split_whitespace().nth(1).unwrap_or("");
                let _ = stream.write_all(
                    format!(
                        "HTTP/1.1 {}\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
                        answer(path)
                    )
                    .as_bytes(),
                );
            }
        });
        port
    }

    #[test]
    fn a_local_workspace_that_asks_for_a_login_is_ready() {
        // With an account, or a web password, serve sends / to its login page.
        let with_login = http_server(|path| match path {
            "/healthz" => "200 OK",
            _ => "303 See Other\r\nLocation: /login",
        });
        assert!(probe_http_ready(with_login));

        let broken = http_server(|_| "500 Internal Server Error");
        assert!(!probe_http_ready(broken));

        let not_onq = http_server(|path| match path {
            "/" => "200 OK",
            _ => "404 Not Found",
        });
        assert!(!probe_http_ready(not_onq));
    }

    #[test]
    fn port_in_use_error_detection() {
        assert!(is_port_in_use_error(
            "listen tcp 127.0.0.1:41234: bind: address already in use"
        ));
        assert!(is_port_in_use_error(
            "listen tcp 127.0.0.1:41234: bind: Only one usage of each socket address"
        ));
        assert!(is_port_in_use_error("error: EADDRINUSE"));
        assert!(!is_port_in_use_error(
            "another onq serve holds serve.lock in /data"
        ));
    }

    #[test]
    fn read_log_tail_reads_recent_lines_after_offset() {
        let dir = std::env::temp_dir().join(format!("onq-log-tail-{}", std::process::id()));
        fs::create_dir_all(&dir).unwrap();
        let log_path = dir.join("onq.log");

        let old = "old line 1\nold line 2\n";
        fs::write(&log_path, old).unwrap();
        let offset = old.len() as u64;

        let mut f = OpenOptions::new().append(true).open(&log_path).unwrap();
        writeln!(f, "new line 1").unwrap();
        writeln!(f, "new line 2").unwrap();
        writeln!(f, "new line 3").unwrap();
        writeln!(f, "new line 4").unwrap();
        drop(f);

        let tail = read_log_tail(&log_path, offset, 2, 200).unwrap();
        assert_eq!(tail, "new line 3\nnew line 4");

        let msg = format_startup_failure("onq server exited unexpectedly", Some(&tail), &log_path);
        assert!(msg.contains("Recent onq.log output:"));
        assert!(msg.contains("new line 4"));

        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn should_hide_on_close_respects_tray_and_quitting() {
        assert!(should_hide_on_close(true, false));
        assert!(!should_hide_on_close(true, true));
        assert!(!should_hide_on_close(false, false));
        assert!(!should_hide_on_close(false, true));
    }

    #[test]
    fn tray_labels_and_notice_text_reflect_profile_mode_and_os() {
        let local = ServerProfile::local();
        let remote = ServerProfile {
            id: "remote-1".to_string(),
            name: "Production Ops".to_string(),
            mode: ServerMode::Remote,
            url: Some("https://onq.example.org".to_string()),
        };

        assert_eq!(
            tray_workspace_label(Some(&local)),
            "Active: Local workspace"
        );
        assert_eq!(
            tray_workspace_label(None),
            "Active: none, choose a server or workspace"
        );
        assert!(tray_workspace_label(Some(&remote)).contains("Production Ops"));
        assert!(tray_workspace_label(Some(&remote))
            .contains("Local schedules stopped (remote server active)"));

        let local_win = tray_close_notice_text(ServerMode::Local, "windows");
        assert!(local_win.contains("tray"));
        assert!(local_win.contains("only while the local workspace is active"));

        let local_mac = tray_close_notice_text(ServerMode::Local, "macos");
        assert!(local_mac.contains("menu bar"));
        assert!(!local_mac.contains("tray"));
        assert!(local_mac.contains("only while the local workspace is active"));

        let remote_win = tray_close_notice_text(ServerMode::Remote, "windows");
        assert!(remote_win.contains("Local schedules are stopped while a remote server is active"));
        assert!(remote_win.contains("tray"));

        let remote_mac = tray_close_notice_text(ServerMode::Remote, "macos");
        assert!(remote_mac.contains("Local schedules are stopped while a remote server is active"));
        assert!(remote_mac.contains("menu bar"));
        assert!(!remote_mac.contains("tray"));
    }

    #[test]
    fn window_background_matches_system_theme_tokens() {
        assert_eq!(
            window_background_for_theme(Theme::Light),
            Color(0xf6, 0xf7, 0xf8, 0xff)
        );
        assert_eq!(
            window_background_for_theme(Theme::Dark),
            Color(0x0f, 0x11, 0x13, 0xff)
        );
    }

    #[test]
    fn desktop_version_matches_cargo_and_tauri_conf() {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let conf_raw = fs::read_to_string(manifest_dir.join("tauri.conf.json")).unwrap();
        let conf: serde_json::Value = serde_json::from_str(&conf_raw).unwrap();
        let tauri_ver = conf["version"].as_str().unwrap();
        let cargo_ver = env!("CARGO_PKG_VERSION");
        assert_eq!(
            cargo_ver, tauri_ver,
            "Cargo.toml and tauri.conf.json versions must match"
        );
    }

    #[test]
    fn capabilities_keep_ipc_boundary() {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let cap_raw = fs::read_to_string(manifest_dir.join("capabilities/default.json")).unwrap();
        let cap: serde_json::Value = serde_json::from_str(&cap_raw).unwrap();
        assert!(
            cap.get("remote").is_none(),
            "capabilities/default.json must not grant remote origins"
        );
        let conf_raw = fs::read_to_string(manifest_dir.join("tauri.conf.json")).unwrap();
        let conf: serde_json::Value = serde_json::from_str(&conf_raw).unwrap();
        if let Some(csp) = conf["app"]["security"]["csp"].as_str() {
            let lower = csp.to_ascii_lowercase();
            assert!(
                !lower.contains("http:") && !lower.contains("https:"),
                "CSP must not allow remote origins: {csp}"
            );
        }
    }

    #[test]
    fn launcher_supports_light_and_dark_theme_geist_and_sentence_case() {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let conf_raw = fs::read_to_string(manifest_dir.join("tauri.conf.json")).unwrap();
        let conf: serde_json::Value = serde_json::from_str(&conf_raw).unwrap();
        assert!(
            conf["app"]["windows"][0].get("backgroundColor").is_none(),
            "main window should not hardcode a dark backgroundColor"
        );

        let ui_dir = manifest_dir.parent().unwrap().join("ui");
        let html = fs::read_to_string(ui_dir.join("index.html")).unwrap();
        assert!(html.contains("--surface-100: #f6f7f8;"));
        assert!(html.contains("@media (prefers-color-scheme: dark)"));
        assert!(html.contains("fonts/Geist-Variable.woff2"));
        assert!(html.contains("fonts/GeistMono-Variable.woff2"));
        assert!(html.contains("Workspaces and servers"));
        assert!(html.contains("Local workspace"));
        assert!(html.contains("Add remote server"));
        assert!(!html.contains("Workspaces &amp; Servers"));
        assert!(!html.contains("Add Remote Server"));
        assert!(ui_dir.join("fonts/Geist-Variable.woff2").is_file());
        assert!(ui_dir.join("fonts/GeistMono-Variable.woff2").is_file());
        assert!(ui_dir.join("fonts/OFL.txt").is_file());
        assert_eq!(profiles::LOCAL_PROFILE_NAME, "Local workspace");
    }

    #[test]
    fn launcher_surfaces_data_folder_and_tray_notice() {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let html =
            fs::read_to_string(manifest_dir.parent().unwrap().join("ui/index.html")).unwrap();
        assert!(html.contains("open_data_folder"));
        assert!(html.contains("Open folder"));
        assert!(html.contains("Copy path"));
        assert!(html.contains("data-folder-error"));
        assert!(html.contains("tray_notice_text"));
        assert!(html.contains("only while the local workspace is active"));
    }

    #[test]
    fn launcher_reports_failures() {
        let dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let run = Command::new("node")
            .arg(dir.join("tests/launcher.js"))
            .arg(dir.join("../ui/index.html"))
            .output();
        let run = match run {
            Ok(run) => run,
            // Every CI runner has Node; a machine without it can still test.
            Err(e) if std::env::var_os("CI").is_none() => {
                eprintln!("skipped: this test needs node ({e})");
                return;
            }
            Err(e) => panic!("this test needs node: {e}"),
        };
        assert!(
            run.status.success(),
            "{}",
            String::from_utf8_lossy(&run.stderr)
        );
        let seen: serde_json::Value = serde_json::from_slice(&run.stdout).unwrap();
        // The add and edit form is hidden while a server is being removed.
        assert_eq!(seen["remove_error"], "disk full");
        assert_eq!(seen["after_copy"], "Copied");
        assert_eq!(seen["after_refusal"], "Copy path");
        assert!(seen["copy_error"]
            .as_str()
            .unwrap()
            .contains("Could not copy path"));
    }

    #[test]
    fn release_desktop_workflow_is_hardened() {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let repo_root = manifest_dir.parent().unwrap().parent().unwrap();
        // A Windows checkout may turn line ends into CRLF.
        let wf = fs::read_to_string(repo_root.join(".github/workflows/release-desktop.yml"))
            .unwrap()
            .replace("\r\n", "\n");

        assert!(
            wf.contains("permissions:\n  contents: read"),
            "workflow-level permissions must be contents: read"
        );
        assert!(
            wf.contains("refs/tags/"),
            "workflow_dispatch must check out refs/tags/<release_tag>"
        );
        assert!(
            wf.contains("git rev-parse HEAD"),
            "workflow must verify checked-out commit matches tag"
        );
        assert!(
            wf.contains("github.ref == 'refs/heads/main'"),
            "signing and publish must be gated to tag pushes or dispatches from main"
        );
        assert!(
            wf.contains("inputs.release_tag != '' && inputs.release_tag"),
            "concurrency group must be keyed on the release tag"
        );
        assert!(
            !wf.contains("existing or new"),
            "release_tag description must not claim new tags work"
        );
        assert!(
            !wf.contains("@tauri-apps/cli@2\n") && !wf.contains("@tauri-apps/cli@2 "),
            "Tauri CLI version must be pinned"
        );

        assert!(
            !wf.lines()
                .any(|l| l.contains("gh release view") && l.contains("| grep -q")),
            "the publish wait must not pipe gh into grep -q under pipefail"
        );
        assert!(
            wf.contains("secrets.PPLE_NOTARY_PASSWORD"),
            "keep the PPLE_NOTARY_PASSWORD fallback: the secret may be stored under that name"
        );

        for line in wf.lines() {
            let trimmed = line.trim();
            if let Some(rest) = trimmed
                .strip_prefix("- uses: ")
                .or_else(|| trimmed.strip_prefix("uses: "))
            {
                let spec = rest.split('#').next().unwrap().trim();
                let (_, rev) = spec
                    .split_once('@')
                    .expect("action uses: line must have @ref");
                assert!(
                    rev.len() == 40 && rev.chars().all(|c| c.is_ascii_hexdigit()),
                    "action must be pinned by 40-char commit SHA: {spec}"
                );
            }
        }
    }

    fn scratch_dir(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("onq-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[test]
    fn exit_requests_quit_like_the_quit_item() {
        use ExitRequestAction::*;
        // Our own quit already stopped the server: let it end.
        assert_eq!(exit_request_action(Some(0), true, true), Allow);
        assert_eq!(exit_request_action(Some(0), false, true), Allow);
        assert_eq!(exit_request_action(None, true, true), Allow);
        assert_eq!(exit_request_action(None, false, true), Allow);
        // The last window closed while the tray keeps OnQ running.
        assert_eq!(exit_request_action(None, true, false), KeepRunning);
        // The last window closed without a tray, or an exit OnQ did not
        // start: hide the windows and stop the server off the main thread.
        assert_eq!(exit_request_action(None, false, false), Quit);
        assert_eq!(exit_request_action(Some(0), true, false), Quit);
        assert_eq!(exit_request_action(Some(1), false, false), Quit);
    }

    #[cfg(unix)]
    #[test]
    fn a_system_quit_hands_off_without_waiting() {
        let mut child = spawn_sh("cat >/dev/null; sleep 1");
        let started = Instant::now();
        hand_off(&mut child);
        assert!(started.elapsed() < Duration::from_millis(100), "no wait");
        // The server stops on its own once its stdin is closed.
        let deadline = Instant::now() + Duration::from_secs(10);
        while child.try_wait().unwrap().is_none() {
            assert!(Instant::now() < deadline, "the server did not stop on EOF");
            thread::sleep(Duration::from_millis(20));
        }
    }

    #[test]
    fn a_busy_data_folder_is_waited_for_then_reported() {
        let t = StartTimings::default();
        assert_eq!(t.busy_retry_every, Duration::from_millis(1500));
        assert_eq!(t.busy_wait_for, Duration::from_secs(50));
        assert!(t.busy_wait_for > SERVER_STOP_BACKSTOP);

        let busy = "onq: another onq serve (process 53137) is using the data folder /x";
        let port = "listen tcp 127.0.0.1:5000: bind: address already in use";
        assert_eq!(classify_start_failure(Some(busy)), StartFailure::FolderBusy);
        assert_eq!(classify_start_failure(Some(port)), StartFailure::PortTaken);
        assert_eq!(
            classify_start_failure(Some("onq: config.yaml: bad")),
            StartFailure::Other
        );
        assert_eq!(classify_start_failure(None), StartFailure::Other);

        use AfterFailure::*;
        let fb = StartFailure::FolderBusy;
        assert_eq!(
            after_start_failure(&fb, 0, Duration::ZERO, &t),
            RetryAfter(t.busy_retry_every)
        );
        assert_eq!(
            after_start_failure(&fb, 0, Duration::from_secs(49), &t),
            RetryAfter(t.busy_retry_every)
        );
        assert_eq!(
            after_start_failure(&fb, 0, Duration::from_secs(50), &t),
            GiveUp
        );
        let pt = StartFailure::PortTaken;
        assert_eq!(after_start_failure(&pt, 1, Duration::ZERO, &t), RetryNow);
        assert_eq!(
            after_start_failure(&pt, MAX_LOCAL_START_ATTEMPTS, Duration::ZERO, &t),
            GiveUp
        );
        assert_eq!(
            after_start_failure(&StartFailure::Other, 0, Duration::ZERO, &t),
            GiveUp
        );
    }

    #[cfg(unix)]
    fn busy_then_serving_onq(dir: &Path, refusals: u32) -> PathBuf {
        // Refuses `refusals` times the way serve does while another serve
        // holds the folder, then "serves" (writes `ready`) until stdin EOF.
        fake_onq(
            dir,
            &format!(
                r#"n=$(cat "{d}/count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "{d}/count"
if [ $n -le {refusals} ]; then echo "onq: another onq serve (process 4242) is using the data folder $2" >&2; exit 1; fi
touch "{d}/ready"; cat >/dev/null"#,
                d = dir.display()
            ),
        )
    }

    #[cfg(unix)]
    fn run_start(dir: &Path, bin: &Path, timings: &StartTimings) -> (StartOutcome, Vec<String>) {
        let data = dir.join("data");
        fs::create_dir_all(&data).unwrap();
        let slot: Arc<Mutex<Option<Child>>> = Arc::new(Mutex::new(None));
        let statuses = Mutex::new(Vec::new());
        let ready_file = dir.join("ready");
        let hooks = StartHooks {
            still_wanted: &|| true,
            status: &|m: &str| statuses.lock().unwrap().push(m.to_string()),
            spawned: &|_| {},
            stopped: &|| {},
            ready: &|_| ready_file.exists(),
        };
        let outcome = start_local_server(bin, &data, &slot, &hooks, timings);
        stop_server(&slot);
        let statuses = statuses.into_inner().unwrap();
        (outcome, statuses)
    }

    #[cfg(unix)]
    #[test]
    fn a_relaunch_waits_for_the_previous_server_to_let_go() {
        let dir = scratch_dir("start-busy");
        let bin = busy_then_serving_onq(&dir, 2);
        let timings = StartTimings {
            ready_timeout: Duration::from_secs(10),
            busy_retry_every: Duration::from_millis(50),
            busy_wait_for: Duration::from_secs(10),
        };
        let (outcome, statuses) = run_start(&dir, &bin, &timings);
        assert!(matches!(outcome, StartOutcome::Ready(_)), "{outcome:?}");
        assert_eq!(fs::read_to_string(dir.join("count")).unwrap().trim(), "3");
        assert_eq!(statuses, vec![WAITING_FOR_PREVIOUS, WAITING_FOR_PREVIOUS]);
        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(unix)]
    #[test]
    fn a_folder_that_stays_busy_ends_on_the_error_screen() {
        let dir = scratch_dir("start-busy-forever");
        let bin = busy_then_serving_onq(&dir, 1000);
        let timings = StartTimings {
            ready_timeout: Duration::from_secs(10),
            busy_retry_every: Duration::from_millis(50),
            busy_wait_for: Duration::from_millis(400),
        };
        let started = Instant::now();
        let (outcome, statuses) = run_start(&dir, &bin, &timings);
        assert!(started.elapsed() < Duration::from_secs(10));
        let StartOutcome::Failed(msg) = outcome else {
            panic!("want Failed, got {outcome:?}");
        };
        assert!(
            msg.starts_with("Another OnQ server (process 4242) is using this data folder."),
            "{msg}"
        );
        assert!(msg.contains("choose another workspace"), "{msg}");
        assert!(statuses.len() >= 2);
        assert!(statuses.iter().all(|s| s == WAITING_FOR_PREVIOUS));
        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(unix)]
    fn held_onq(dir: &Path) -> PathBuf {
        // Refuses while the test holds serve.lock (marked by `held`).
        fake_onq(
            dir,
            &format!(
                r#"n=$(cat "{d}/count" 2>/dev/null || echo 0); echo $((n+1)) > "{d}/count"
if [ -e "{d}/held" ]; then echo "onq: another onq serve (process 777) is using the data folder $2" >&2; exit 1; fi
touch "{d}/ready"; cat >/dev/null"#,
                d = dir.display()
            ),
        )
    }

    #[cfg(unix)]
    fn hold_lock(dir: &Path) -> File {
        let data = dir.join("data");
        fs::create_dir_all(&data).unwrap();
        let lock = File::create(data.join("serve.lock")).unwrap();
        lock.lock().unwrap();
        fs::write(dir.join("held"), "").unwrap();
        lock
    }

    #[cfg(unix)]
    fn refusals_logged(dir: &Path) -> usize {
        fs::read_to_string(dir.join("data/onq.log"))
            .unwrap_or_default()
            .matches("another onq serve (process 777)")
            .count()
    }

    #[cfg(unix)]
    #[test]
    fn a_held_folder_is_watched_without_restarting_serve() {
        let dir = scratch_dir("start-held");
        let bin = held_onq(&dir);
        let lock = hold_lock(&dir);
        assert!(data_folder_locked(&dir.join("data")));
        let held = dir.join("held");
        let count = dir.join("count");
        let releaser = thread::spawn(move || {
            // Let go once serve has been refused once, not after a fixed
            // time: a new script's first run can be slow (macOS scans it).
            let deadline = Instant::now() + Duration::from_secs(20);
            while !fs::read_to_string(&count).is_ok_and(|c| c.trim() == "1") {
                assert!(Instant::now() < deadline, "serve was never started");
                thread::sleep(Duration::from_millis(20));
            }
            thread::sleep(Duration::from_millis(300));
            fs::remove_file(&held).unwrap();
            drop(lock);
        });
        let timings = StartTimings {
            ready_timeout: Duration::from_secs(10),
            busy_retry_every: Duration::from_millis(50),
            busy_wait_for: Duration::from_secs(10),
        };
        let (outcome, _) = run_start(&dir, &bin, &timings);
        releaser.join().unwrap();
        assert!(matches!(outcome, StartOutcome::Ready(_)), "{outcome:?}");
        // One refused start, then one that worked: no start every 50ms.
        assert_eq!(fs::read_to_string(dir.join("count")).unwrap().trim(), "2");
        assert_eq!(refusals_logged(&dir), 1);
        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(unix)]
    #[test]
    fn a_held_folder_logs_the_first_and_last_refusal_only() {
        let dir = scratch_dir("start-held-forever");
        let bin = held_onq(&dir);
        let _lock = hold_lock(&dir);
        let timings = StartTimings {
            ready_timeout: Duration::from_secs(10),
            busy_retry_every: Duration::from_millis(50),
            busy_wait_for: Duration::from_millis(600),
        };
        let (outcome, _) = run_start(&dir, &bin, &timings);
        let StartOutcome::Failed(msg) = outcome else {
            panic!("want Failed, got {outcome:?}");
        };
        assert!(msg.starts_with("Another OnQ server (process 777)"), "{msg}");
        assert_eq!(fs::read_to_string(dir.join("count")).unwrap().trim(), "2");
        assert_eq!(refusals_logged(&dir), 2);
        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(unix)]
    #[test]
    fn serve_without_a_log_reports_what_it_said() {
        let dir = scratch_dir("serve-nolog");
        // onq.log cannot be opened: a folder stands in its place.
        fs::create_dir_all(dir.join("data/onq.log")).unwrap();
        let bin = fake_onq(
            &dir,
            r#"echo "onq: open $2/serve.lock: permission denied" >&2; exit 1"#,
        );
        let (outcome, _) = run_start(&dir, &bin, &StartTimings::default());
        let StartOutcome::Failed(msg) = outcome else {
            panic!("want Failed, got {outcome:?}");
        };
        assert!(msg.contains("onq said:"), "{msg}");
        assert!(msg.contains("serve.lock: permission denied"), "{msg}");
        assert!(!msg.contains("Check onq.log"), "{msg}");
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn the_busy_wait_follows_shutdown_grace() {
        assert_eq!(parse_duration("120s"), Some(Duration::from_secs(120)));
        assert_eq!(parse_duration("2m"), Some(Duration::from_secs(120)));
        assert_eq!(parse_duration("1m30s"), Some(Duration::from_secs(90)));
        assert_eq!(parse_duration("1h"), Some(Duration::from_secs(3600)));
        assert_eq!(parse_duration("500ms"), Some(Duration::from_millis(500)));
        for bad in ["", "30", "1.5m", "-5s", "s", "soon", "30 s", "5d"] {
            assert_eq!(parse_duration(bad), None, "{bad}");
        }

        let floor = Duration::from_secs(50);
        assert_eq!(busy_wait_for(None), floor);
        assert_eq!(busy_wait_for(Some(Duration::from_secs(10))), floor);
        assert_eq!(busy_wait_for(Some(Duration::from_secs(30))), floor);
        assert_eq!(
            busy_wait_for(Some(Duration::from_secs(31))),
            Duration::from_secs(51)
        );
        assert_eq!(
            busy_wait_for(Some(Duration::from_secs(120))),
            Duration::from_secs(140)
        );

        let dir = scratch_dir("grace");
        let grace = |config: Option<&str>| {
            let _ = fs::remove_file(dir.join("config.yaml"));
            if let Some(c) = config {
                fs::write(dir.join("config.yaml"), c).unwrap();
            }
            read_shutdown_grace(&dir)
        };
        assert_eq!(grace(None), None);
        assert_eq!(grace(Some("listen: 127.0.0.1:8377\n")), None);
        assert_eq!(
            grace(Some("max_runs: 2\nshutdown_grace: 120s\n")),
            Some(Duration::from_secs(120))
        );
        assert_eq!(
            grace(Some("shutdown_grace: \"2m\" # drain\n")),
            Some(Duration::from_secs(120))
        );
        assert_eq!(grace(Some("shutdown_grace: soon\n")), None);
        assert_eq!(
            grace(Some("shutdown_grace: 1m\nshutdown_grace: 2m\n")),
            None
        );
        assert_eq!(grace(Some("# shutdown_grace: 5m\n")), None);
        assert_eq!(grace(Some("other:\n  shutdown_grace: 5m\n")), None);
        assert_eq!(
            StartTimings::for_data_dir(&dir).busy_wait_for,
            floor,
            "nested key ignored"
        );
        grace(Some("shutdown_grace: 120s\n"));
        assert_eq!(
            StartTimings::for_data_dir(&dir).busy_wait_for,
            Duration::from_secs(140)
        );
        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(unix)]
    #[test]
    fn an_unwritable_folder_becomes_an_error_with_its_reason() {
        use std::os::unix::fs::PermissionsExt;
        let dir = scratch_dir("folder-ro");
        let parent = dir.join("Application Support");
        fs::create_dir_all(&parent).unwrap();
        fs::set_permissions(&parent, fs::Permissions::from_mode(0o555)).unwrap();
        let target = parent.join("com.lipforddutch.onq");
        let result = prepare_folder(&target);
        fs::set_permissions(&parent, fs::Permissions::from_mode(0o755)).unwrap();
        if target.exists() {
            // Running as root: permissions do not apply.
            let _ = fs::remove_dir_all(&dir);
            return;
        }
        let msg = result.unwrap_err();
        assert!(msg.contains(&target.display().to_string()), "{msg}");
        assert!(msg.to_lowercase().contains("permission denied"), "{msg}");
        assert!(msg.contains("Retry"), "{msg}");
        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(unix)]
    #[test]
    fn init_in_a_read_only_folder_reports_what_init_said() {
        use std::os::unix::fs::PermissionsExt;
        let dir = scratch_dir("init-ro");
        let data = dir.join("data");
        fs::create_dir_all(&data).unwrap();
        let bin = fake_onq(
            &dir,
            r#"echo "onq: open $4/config.yaml: permission denied" >&2; exit 1"#,
        );
        fs::set_permissions(&data, fs::Permissions::from_mode(0o555)).unwrap();
        let writable = OpenOptions::new()
            .create(true)
            .append(true)
            .open(data.join("onq.log"))
            .is_ok();
        let result = ensure_data_dir_initialized(&bin, &data);
        fs::set_permissions(&data, fs::Permissions::from_mode(0o755)).unwrap();
        if !writable {
            let msg = result.unwrap_err();
            assert!(msg.contains("onq init said:"), "{msg}");
            assert!(msg.contains("config.yaml: permission denied"), "{msg}");
        }
        let _ = fs::remove_dir_all(&dir);
    }

    fn command_args(cmd: &Command) -> Vec<String> {
        cmd.get_args()
            .map(|a| a.to_string_lossy().into_owned())
            .collect()
    }

    fn removed_env(cmd: &Command) -> Vec<String> {
        let mut names: Vec<String> = cmd
            .get_envs()
            .filter(|(_, v)| v.is_none())
            .map(|(k, _)| k.to_string_lossy().into_owned())
            .collect();
        names.sort();
        names
    }

    fn set_env(cmd: &Command) -> Vec<String> {
        cmd.get_envs()
            .filter(|(_, v)| v.is_some())
            .map(|(k, _)| k.to_string_lossy().into_owned())
            .collect()
    }

    #[test]
    fn sidecar_commands_use_the_app_data_folder_and_drop_remote_settings() {
        let bin = Path::new("/app/resources/bin/onq");
        let data = Path::new("/home/u/Library/Application Support/com.lipforddutch.onq");
        let d = data.display().to_string();
        let want_removed = vec!["ONQ_DATA", "ONQ_PROFILE", "ONQ_TOKEN", "ONQ_URL"];

        let init = init_command(bin, data);
        assert_eq!(init.get_program(), bin.as_os_str());
        assert_eq!(command_args(&init), vec!["--data", &d, "init", &d]);
        assert_eq!(removed_env(&init), want_removed);
        assert!(set_env(&init).is_empty(), "init sets no variables");

        let serve = serve_command(bin, data, 51234);
        assert_eq!(serve.get_program(), bin.as_os_str());
        assert_eq!(
            command_args(&serve),
            vec![
                "--data",
                &d,
                "serve",
                "--stop-on-stdin-eof",
                "--listen",
                "127.0.0.1:51234"
            ]
        );
        assert_eq!(removed_env(&serve), want_removed);
        assert!(set_env(&serve).is_empty(), "serve sets no variables");
        // Secrets reach workflows through ONQ_SECRET_*: never removed.
        for cmd in [&init, &serve] {
            assert!(!removed_env(cmd).iter().any(|k| k.starts_with("ONQ_SECRET")));
        }
    }

    #[cfg(unix)]
    fn fake_onq(dir: &Path, script: &str) -> PathBuf {
        use std::os::unix::fs::PermissionsExt;
        let bin = dir.join("onq");
        fs::write(&bin, format!("#!/bin/sh\n{script}\n")).unwrap();
        fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).unwrap();
        bin
    }

    #[cfg(unix)]
    #[test]
    fn a_failed_init_is_shown_and_tried_again_next_launch() {
        let dir = scratch_dir("init-retry");
        let data = dir.join("data");

        let refusing = fake_onq(
            &dir,
            "echo 'onq: `onq init` works only on the machine OnQ runs on' >&2; exit 2",
        );
        let err = ensure_data_dir_initialized(&refusing, &data).unwrap_err();
        assert!(err.contains("could not set up its data folder"), "{err}");
        assert!(err.contains("onq init said:"), "{err}");
        assert!(
            err.contains("works only on the machine OnQ runs on"),
            "{err}"
        );
        assert!(
            !data.join("workflows").exists(),
            "no workflows/ before init succeeds"
        );
        assert!(!data.join("config.yaml").exists());

        // The next launch runs init again, with --data and the folder.
        fs::remove_file(&refusing).unwrap();
        let working = fake_onq(
            &dir,
            r#"[ "$1" = --data ] && [ "$3" = init ] || exit 9
mkdir -p "$4/workflows" && echo 'listen: 127.0.0.1:8377' > "$4/config.yaml" && echo ok > "$4/workflows/hello.yaml""#,
        );
        ensure_data_dir_initialized(&working, &data).unwrap();
        assert!(data.join("config.yaml").is_file());
        assert!(data.join("workflows/hello.yaml").is_file());

        // An initialised folder does not run init again.
        fs::remove_file(&working).unwrap();
        let never = fake_onq(&dir, "exit 3");
        ensure_data_dir_initialized(&never, &data).unwrap();

        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(unix)]
    #[test]
    fn a_folder_without_config_from_a_skipped_init_is_repaired() {
        // What a first launch with ONQ_URL set used to leave behind.
        let dir = scratch_dir("init-repair");
        let data = dir.join("data");
        fs::create_dir_all(data.join("workflows")).unwrap();
        let working = fake_onq(&dir, r#"echo 'listen: x' > "$4/config.yaml""#);
        ensure_data_dir_initialized(&working, &data).unwrap();
        assert!(data.join("config.yaml").is_file());
        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(unix)]
    fn spawn_sh(script: &str) -> Child {
        Command::new("/bin/sh")
            .arg("-c")
            .arg(script)
            .stdin(Stdio::piped())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .unwrap()
    }

    #[cfg(unix)]
    #[test]
    fn close_and_wait_signals_the_server_and_never_kills_it() {
        // A server that stops on stdin EOF is waited for.
        let mut quick = spawn_sh("cat >/dev/null");
        assert!(close_and_wait(&mut quick, Duration::from_secs(5)));

        // A busy server is left running once the wait is over.
        let mut busy = spawn_sh("cat >/dev/null; sleep 30");
        let started = Instant::now();
        assert!(!close_and_wait(&mut busy, Duration::from_millis(300)));
        assert!(started.elapsed() < Duration::from_secs(5));
        assert!(
            busy.try_wait().unwrap().is_none(),
            "the handoff must not kill"
        );
        let _ = busy.kill();
        let _ = busy.wait();
    }

    #[cfg(unix)]
    #[test]
    fn stop_server_kills_after_the_backstop_and_frees_the_slot() {
        let slot: Arc<Mutex<Option<Child>>> =
            Arc::new(Mutex::new(Some(spawn_sh("cat >/dev/null"))));
        stop_server(&slot);
        assert!(slot.lock().unwrap().is_none());

        let stubborn = spawn_sh("trap '' TERM; cat >/dev/null; sleep 30");
        let started = Instant::now();
        stop_child_within(stubborn, Duration::from_millis(300));
        assert!(started.elapsed() < Duration::from_secs(5));
    }

    #[test]
    fn bundle_ships_licences_and_no_developer_note() {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let repo_root = manifest_dir.parent().unwrap().parent().unwrap();
        let conf_raw = fs::read_to_string(manifest_dir.join("tauri.conf.json")).unwrap();
        let conf: serde_json::Value = serde_json::from_str(&conf_raw).unwrap();
        let resources = conf["bundle"]["resources"]
            .as_object()
            .expect("bundle.resources maps each source to its place in the bundle");

        // The licence texts are the very files the CLI archive ships.
        let release = fs::read_to_string(repo_root.join("scripts/build-release.sh")).unwrap();
        let script_var = |name: &str| {
            release
                .lines()
                .find_map(|l| l.strip_prefix(&format!("{name}=")))
                .unwrap_or_else(|| panic!("{name} not in build-release.sh"))
                .to_string()
        };
        let want = [
            ("../../LICENSE".to_string(), "LICENSE"),
            (
                format!("../../{}", script_var("fonts_licence")),
                "licenses/OFL-Geist.txt",
            ),
            (
                format!("../../{}", script_var("icons_licence")),
                "licenses/ISC-Lucide.txt",
            ),
            ("resources/bin/".to_string(), "resources/bin/"),
        ];
        for (src, dest) in &want {
            assert_eq!(
                resources.get(src).and_then(|v| v.as_str()),
                Some(*dest),
                "bundle.resources must map {src} to {dest}"
            );
            assert!(manifest_dir.join(src).exists(), "{src} must exist");
        }
        assert_eq!(resources.len(), want.len(), "unexpected bundle resources");

        // Only the sidecar lives in resources/: no build note ships.
        for entry in fs::read_dir(manifest_dir.join("resources")).unwrap() {
            let name = entry.unwrap().file_name();
            assert_eq!(name, "bin", "unexpected file in resources/: {name:?}");
        }
    }
}
