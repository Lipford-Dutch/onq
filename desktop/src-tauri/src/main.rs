#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod profiles;

use profiles::{
    evaluate_navigation, plan_switch, NavigationDecision, ProfileStore, RuntimeSnapshot,
    ServerMode, ServerProfile, SwitchPlan,
};
use serde::Serialize;
use std::fs::{self, File, OpenOptions};
use std::io::{Read, Seek, SeekFrom, Write};
use std::net::{SocketAddr, TcpListener, TcpStream, ToSocketAddrs};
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
    tray_active: bool,
    tray_active_item: Option<MenuItem<tauri::Wry>>,
}

#[derive(Clone)]
struct AppState {
    runtime: Arc<Mutex<RuntimeState>>,
    child_slot: Arc<Mutex<Option<Child>>>,
    quitting: Arc<AtomicBool>,
    config_path: PathBuf,
    app_data_dir: PathBuf,
}

#[derive(Debug, Clone, Serialize)]
struct DesktopStateSnapshot {
    profiles: Vec<ServerProfile>,
    active_profile_id: String,
    active_profile: ServerProfile,
    active_origin: Option<String>,
    local_running: bool,
    status_message: String,
    last_error: Option<String>,
    app_data_dir: String,
    tray_active: bool,
    os: String,
    tray_notice_text: String,
}

impl AppState {
    fn snapshot(&self) -> DesktopStateSnapshot {
        let rt = self.runtime.lock().expect("runtime mutex poisoned");
        let active_profile = rt.store.active_profile();
        let os = std::env::consts::OS;
        let tray_notice_text = tray_close_notice_text(active_profile.mode, os);
        DesktopStateSnapshot {
            profiles: rt.store.all_profiles(),
            active_profile_id: active_profile.id.clone(),
            active_profile,
            active_origin: rt.active_origin.clone(),
            local_running: rt.local_port.is_some(),
            status_message: rt.status_message.clone(),
            last_error: rt.last_error.clone(),
            app_data_dir: self.app_data_dir.display().to_string(),
            tray_active: rt.tray_active,
            os: os.to_string(),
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
                let _ = item.set_text(tray_workspace_label(profile));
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

fn tray_workspace_label(profile: &ServerProfile) -> String {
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
    let text = String::from_utf8_lossy(&buf);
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

#[cfg(target_os = "linux")]
fn detect_tray_available() -> bool {
    let has_watcher_dbus = Command::new("dbus-send")
        .args([
            "--session",
            "--dest=org.freedesktop.DBus",
            "--type=method_call",
            "--print-reply",
            "/org/freedesktop/DBus",
            "org.freedesktop.DBus.NameHasOwner",
            "string:org.kde.StatusNotifierWatcher",
        ])
        .stdin(Stdio::null())
        .stderr(Stdio::null())
        .output();

    if let Ok(out) = has_watcher_dbus {
        if out.status.success() {
            if !String::from_utf8_lossy(&out.stdout).contains("boolean true") {
                return false;
            }
            if let Ok(host_out) = Command::new("dbus-send")
                .args([
                    "--session",
                    "--dest=org.kde.StatusNotifierWatcher",
                    "--type=method_call",
                    "--print-reply",
                    "/StatusNotifierWatcher",
                    "org.freedesktop.DBus.Properties.Get",
                    "string:org.kde.StatusNotifierWatcher",
                    "string:IsStatusNotifierHostRegistered",
                ])
                .stdin(Stdio::null())
                .stderr(Stdio::null())
                .output()
            {
                return host_out.status.success()
                    && String::from_utf8_lossy(&host_out.stdout).contains("boolean true");
            }
            return false;
        }
    }

    let has_watcher_gdbus = Command::new("gdbus")
        .args([
            "call",
            "--session",
            "--dest",
            "org.freedesktop.DBus",
            "--object-path",
            "/org/freedesktop/DBus",
            "--method",
            "org.freedesktop.DBus.NameHasOwner",
            "org.kde.StatusNotifierWatcher",
        ])
        .stdin(Stdio::null())
        .stderr(Stdio::null())
        .output();

    if let Ok(out) = has_watcher_gdbus {
        if out.status.success() {
            if !String::from_utf8_lossy(&out.stdout).contains("(true,)") {
                return false;
            }
            if let Ok(host_out) = Command::new("gdbus")
                .args([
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
                ])
                .stdin(Stdio::null())
                .stderr(Stdio::null())
                .output()
            {
                return host_out.status.success()
                    && String::from_utf8_lossy(&host_out.stdout).contains("true");
            }
            return false;
        }
    }

    false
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

fn ensure_data_dir_initialized(bin_path: &Path, data_dir: &Path) -> Result<(), String> {
    let workflows_dir = data_dir.join("workflows");
    if workflows_dir.is_dir() {
        return Ok(());
    }

    let config_path = data_dir.join("config.yaml");
    if !config_path.exists() {
        let mut init_cmd = Command::new(bin_path);
        init_cmd
            .arg("init")
            .arg(data_dir)
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null());

        #[cfg(target_os = "windows")]
        {
            init_cmd.creation_flags(CREATE_NO_WINDOW);
        }

        let _ = init_cmd.status();
    }

    fs::create_dir_all(&workflows_dir).map_err(|e| {
        format!(
            "failed to create workflows directory {}: {e}",
            workflows_dir.display()
        )
    })?;

    Ok(())
}

fn spawn_onq(bin_path: &Path, data_dir: &Path, port: u16) -> Result<Child, String> {
    let addr = format!("127.0.0.1:{port}");

    let log_path = data_dir.join("onq.log");
    let (stdout_cfg, stderr_cfg) =
        match OpenOptions::new().create(true).append(true).open(&log_path) {
            Ok(file) => match file.try_clone() {
                Ok(err_file) => (Stdio::from(file), Stdio::from(err_file)),
                Err(_) => (Stdio::null(), Stdio::from(file)),
            },
            Err(_) => (Stdio::null(), Stdio::null()),
        };

    let mut cmd = Command::new(bin_path);
    cmd.arg("--data")
        .arg(data_dir)
        .arg("serve")
        .arg("--stop-on-stdin-eof")
        .arg("--listen")
        .arg(&addr)
        .env("ONQ_DATA", data_dir)
        .stdin(Stdio::piped())
        .stdout(stdout_cfg)
        .stderr(stderr_cfg);

    #[cfg(target_os = "windows")]
    {
        cmd.creation_flags(CREATE_NO_WINDOW);
    }

    cmd.spawn()
        .map_err(|e| format!("failed to launch {}: {e}", bin_path.display()))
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

fn stop_child(mut child: Child) {
    drop(child.stdin.take());
    // Allow HTTP draining and the default 30s workflow grace period.
    let deadline = Instant::now() + Duration::from_secs(45);
    while Instant::now() < deadline {
        match child.try_wait() {
            Ok(Some(_)) => return,
            Ok(None) => thread::sleep(Duration::from_millis(50)),
            Err(_) => break,
        }
    }
    let _ = child.kill();
    let _ = child.wait();
}

fn stop_server(child_slot: &Arc<Mutex<Option<Child>>>) {
    if let Ok(mut guard) = child_slot.lock() {
        if let Some(child) = guard.take() {
            stop_child(child);
        }
    }
}

fn probe_http_ready(port: u16) -> bool {
    let addr: SocketAddr = ([127, 0, 0, 1], port).into();
    let Ok(mut stream) = TcpStream::connect_timeout(&addr, Duration::from_millis(250)) else {
        return false;
    };
    let _ = stream.set_read_timeout(Some(Duration::from_millis(500)));
    let _ = stream.set_write_timeout(Some(Duration::from_millis(500)));

    let request = format!("GET / HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nConnection: close\r\n\r\n");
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
    matches!(code, Some(200 | 302))
}

/// Probes whether a remote origin is reachable over the network before navigating
/// the webview to it, so offline/unreachable servers show OnQ's recovery screen
/// instead of a bare browser error page.
fn probe_remote_origin(origin: &str) -> Result<(), String> {
    let parsed = Url::parse(origin).map_err(|e| format!("Invalid server URL: {e}"))?;
    let host = parsed
        .host_str()
        .ok_or_else(|| "Server URL has no hostname.".to_string())?;
    let port = parsed
        .port_or_known_default()
        .ok_or_else(|| "Server URL has no port.".to_string())?;

    let addrs: Vec<_> = (host, port)
        .to_socket_addrs()
        .map_err(|e| format!("Could not resolve {host}: {e}"))?
        .collect();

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

    // For plain HTTP (localhost / 127.0.0.1 dev servers), confirm an HTTP server responds.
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

fn open_external_url(url: &Url) {
    let scheme = url.scheme();
    if (scheme != "http" && scheme != "https")
        || !url.username().is_empty()
        || url.password().is_some()
    {
        return;
    }

    #[cfg(target_os = "macos")]
    {
        let _ = Command::new("open").arg(url.as_str()).spawn();
    }
    #[cfg(target_os = "linux")]
    {
        let _ = Command::new("xdg-open").arg(url.as_str()).spawn();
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

    #[cfg(target_os = "macos")]
    {
        Command::new("open")
            .arg(path)
            .spawn()
            .map_err(|e| format!("failed to open {}: {e}", path.display()))?;
    }
    #[cfg(target_os = "linux")]
    {
        Command::new("xdg-open")
            .arg(path)
            .spawn()
            .map_err(|e| format!("failed to open {}: {e}", path.display()))?;
    }
    #[cfg(target_os = "windows")]
    {
        Command::new("explorer")
            .arg(path)
            .spawn()
            .map_err(|e| format!("failed to open {}: {e}", path.display()))?;
    }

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

fn request_quit(handle: &AppHandle, state: &AppState) {
    if state.quitting.swap(true, Ordering::SeqCst) {
        return;
    }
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

        let local_healthy = rt.local_port.map(probe_http_ready).unwrap_or(false);
        if !local_healthy {
            rt.local_port = None;
        }

        let snap = RuntimeSnapshot {
            local_port: rt.local_port,
            active_origin: rt.active_origin.clone(),
        };
        let plan = plan_switch(&snap, &target, local_healthy);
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
                rt.status_message = if stop_local {
                    format!("Stopping local OnQ server and connecting to {origin}…")
                } else {
                    format!("Connecting to {profile_name} ({origin})…")
                };
                rt.last_error = None;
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
                rt.status_message = "Starting local OnQ server…".to_string();
                rt.last_error = None;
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

                let log_path = state.app_data_dir.join("onq.log");

                for attempt in 1..=MAX_LOCAL_START_ATTEMPTS {
                    if !state.is_current_generation(generation) {
                        return;
                    }

                    let log_offset = fs::metadata(&log_path).map(|m| m.len()).unwrap_or(0);

                    let port = match pick_free_port() {
                        Ok(p) => p,
                        Err(e) => {
                            if state.is_current_generation(generation) {
                                show_ui_error(&handle, &state, &e);
                            }
                            return;
                        }
                    };

                    if !state.is_current_generation(generation) {
                        return;
                    }

                    let child = match spawn_onq(&bin_path, &state.app_data_dir, port) {
                        Ok(c) => c,
                        Err(e) => {
                            if state.is_current_generation(generation) {
                                show_ui_error(&handle, &state, &e);
                            }
                            return;
                        }
                    };

                    if !state.is_current_generation(generation) {
                        stop_child(child);
                        return;
                    }

                    if let Ok(mut guard) = state.child_slot.lock() {
                        *guard = Some(child);
                    }

                    let local_origin = format!("http://127.0.0.1:{port}");
                    if let Ok(mut rt) = state.runtime.lock() {
                        if rt.generation == generation {
                            rt.local_port = Some(port);
                            rt.allowed_origin = Some(local_origin.clone());
                        }
                    }

                    let mut retry_port_race = false;
                    let deadline = Instant::now() + Duration::from_secs(30);
                    while Instant::now() < deadline {
                        if !state.is_current_generation(generation) {
                            return;
                        }
                        if let Some(exit_err) = check_child_exited(&state.child_slot) {
                            stop_server(&state.child_slot);
                            if !state.is_current_generation(generation) {
                                return;
                            }
                            if let Ok(mut rt) = state.runtime.lock() {
                                if rt.generation == generation {
                                    rt.local_port = None;
                                    rt.active_origin = None;
                                }
                            }
                            let tail = read_log_tail(
                                &log_path,
                                log_offset,
                                LOG_TAIL_MAX_LINES,
                                LOG_TAIL_MAX_CHARS,
                            );
                            if attempt < MAX_LOCAL_START_ATTEMPTS
                                && tail.as_deref().is_some_and(is_port_in_use_error)
                            {
                                show_ui_status(
                                    &handle,
                                    &state,
                                    "Local port was taken; retrying on a new port…",
                                );
                                retry_port_race = true;
                                break;
                            }
                            let msg = format_startup_failure(&exit_err, tail.as_deref(), &log_path);
                            show_ui_error(&handle, &state, &msg);
                            return;
                        }
                        if probe_http_ready(port) {
                            if !state.is_current_generation(generation) {
                                return;
                            }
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
                            return;
                        }
                        thread::sleep(Duration::from_millis(150));
                    }

                    if retry_port_race {
                        continue;
                    }

                    if state.is_current_generation(generation) {
                        stop_server(&state.child_slot);
                        if let Ok(mut rt) = state.runtime.lock() {
                            if rt.generation == generation {
                                rt.local_port = None;
                                rt.active_origin = None;
                            }
                        }
                        let tail = read_log_tail(
                            &log_path,
                            log_offset,
                            LOG_TAIL_MAX_LINES,
                            LOG_TAIL_MAX_CHARS,
                        );
                        let msg = format_startup_failure(
                            &format!("Timed out waiting for OnQ on http://127.0.0.1:{port}/."),
                            tail.as_deref(),
                            &log_path,
                        );
                        show_ui_error(&handle, &state, &msg);
                    }
                    return;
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
    active_profile: &ServerProfile,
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
        let profile = rt.store.select_profile(&id)?;
        rt.store.save(&state.config_path)?;
        profile
    };
    activate_profile(handle, state.inner().clone(), target);
    Ok(state.snapshot())
}

#[tauri::command]
fn retry_active(handle: AppHandle, state: State<'_, AppState>) -> DesktopStateSnapshot {
    let target = {
        let rt = state.runtime.lock().expect("runtime mutex poisoned");
        rt.store.active_profile()
    };
    activate_profile(handle, state.inner().clone(), target);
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
        rt.store.add_remote(&name, &url)?;
        rt.store.save(&state.config_path)?;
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
        let updated = rt.store.update_remote(&id, &name, &url)?;
        let is_active = rt.store.active_profile_id == updated.id;
        if is_active {
            rt.allowed_origin = updated.url.clone();
            rt.active_origin = None;
        }
        rt.store.save(&state.config_path)?;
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
        let was_active = rt.store.remove_remote(&id)?;
        if was_active {
            rt.allowed_origin = None;
            rt.active_origin = None;
        }
        rt.store.save(&state.config_path)?;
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
        (rt.active_origin.clone(), rt.store.active_profile())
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
    let tray_active_flag = Arc::new(AtomicBool::new(false));
    let tray_active_for_setup = Arc::clone(&tray_active_flag);
    let tray_active_for_run = Arc::clone(&tray_active_flag);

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

            fs::create_dir_all(&app_config_dir)?;
            let config_path = app_config_dir.join("server-profiles.json");
            let store = ProfileStore::load(&config_path);
            let initial_profile = store.active_profile();

            let runtime = Arc::new(Mutex::new(RuntimeState {
                store,
                local_port: None,
                allowed_origin: initial_profile.url.clone(),
                active_origin: None,
                generation: 0,
                status_message: "Starting OnQ…".to_string(),
                last_error: None,
                bundled_ui_base: default_bundled_ui_base().to_string(),
                tray_active: false,
                tray_active_item: None,
            }));

            let state = AppState {
                runtime: Arc::clone(&runtime),
                child_slot: Arc::clone(&child_for_setup),
                quitting: Arc::clone(&quitting_for_setup),
                config_path,
                app_data_dir,
            };

            if detect_tray_available() {
                if let Ok(active_item) = setup_tray(&handle, &state, &initial_profile) {
                    if let Ok(mut rt) = runtime.lock() {
                        rt.tray_active = true;
                        rt.tray_active_item = Some(active_item);
                    }
                    tray_active_for_setup.store(true, Ordering::SeqCst);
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
                        let tray_active = rt.tray_active;
                        let quitting_now = state_for_close.quitting.load(Ordering::SeqCst);
                        if should_hide_on_close(tray_active, quitting_now) {
                            let first_close = !rt.store.tray_notice_shown;
                            if first_close {
                                rt.store.tray_notice_shown = true;
                                let _ = rt.store.save(&state_for_close.config_path);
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

            activate_profile(handle, state, initial_profile);
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("error while building OnQ desktop application");

    app.run(move |app_handle, event| match event {
        RunEvent::ExitRequested { api, .. } => {
            if should_hide_on_close(
                tray_active_for_run.load(Ordering::SeqCst),
                quitting_for_run.load(Ordering::SeqCst),
            ) {
                api.prevent_exit();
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
            let _ = app_handle;
            stop_server(&child_for_exit);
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

        assert_eq!(tray_workspace_label(&local), "Active: Local workspace");
        assert!(tray_workspace_label(&remote).contains("Production Ops"));
        assert!(tray_workspace_label(&remote)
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
        assert_ne!(
            cargo_ver, "0.3.0",
            "desktop version should be bumped past 0.3.0"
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
    fn release_desktop_workflow_is_hardened() {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        let repo_root = manifest_dir.parent().unwrap().parent().unwrap();
        let wf =
            fs::read_to_string(repo_root.join(".github/workflows/release-desktop.yml")).unwrap();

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
}
