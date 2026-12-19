#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod profiles;

use profiles::{
    evaluate_navigation, plan_switch, NavigationDecision, ProfileStore, RuntimeSnapshot,
    ServerMode, ServerProfile, SwitchPlan,
};
use serde::Serialize;
use std::fs::{self, OpenOptions};
use std::io::{Read, Write};
use std::net::{SocketAddr, TcpListener, TcpStream, ToSocketAddrs};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};
use tauri::menu::{Menu, MenuBuilder, MenuItemBuilder, SubmenuBuilder};
use tauri::{AppHandle, Manager, RunEvent, State, WebviewWindowBuilder};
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
const MENU_RELOAD_VIEW: &str = "reload_view";

struct RuntimeState {
    store: ProfileStore,
    local_port: Option<u16>,
    allowed_origin: Option<String>,
    active_origin: Option<String>,
    generation: u64,
    status_message: String,
    last_error: Option<String>,
    bundled_ui_base: String,
}

#[derive(Clone)]
struct AppState {
    runtime: Arc<Mutex<RuntimeState>>,
    child_slot: Arc<Mutex<Option<Child>>>,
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
}

impl AppState {
    fn snapshot(&self) -> DesktopStateSnapshot {
        let rt = self.runtime.lock().expect("runtime mutex poisoned");
        let active_profile = rt.store.active_profile();
        DesktopStateSnapshot {
            profiles: rt.store.all_profiles(),
            active_profile_id: active_profile.id.clone(),
            active_profile,
            active_origin: rt.active_origin.clone(),
            local_running: rt.local_port.is_some(),
            status_message: rt.status_message.clone(),
            last_error: rt.last_error.clone(),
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
}

fn default_bundled_ui_base() -> &'static str {
    if cfg!(target_os = "windows") {
        "http://tauri.localhost"
    } else {
        "tauri://localhost"
    }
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

fn escape_js_string(s: &str) -> String {
    serde_json::to_string(s).unwrap_or_else(|_| "\"Startup error\"".to_string())
}

fn update_window_title(handle: &AppHandle, profile: &ServerProfile) {
    if let Some(win) = handle.get_webview_window("main") {
        let title = match profile.mode {
            ServerMode::Local => "OnQ".to_string(),
            ServerMode::Remote => format!("OnQ — {}", profile.name),
        };
        let _ = win.set_title(&title);
    }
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
    update_window_title(&handle, &target);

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
                rt.status_message = "Connected to Local Workspace.".to_string();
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

                let deadline = Instant::now() + Duration::from_secs(30);
                while Instant::now() < deadline {
                    if !state.is_current_generation(generation) {
                        return;
                    }
                    if let Some(exit_err) = check_child_exited(&state.child_slot) {
                        if state.is_current_generation(generation) {
                            stop_server(&state.child_slot);
                            if let Ok(mut rt) = state.runtime.lock() {
                                if rt.generation == generation {
                                    rt.local_port = None;
                                    rt.active_origin = None;
                                }
                            }
                            show_ui_error(&handle, &state, &exit_err);
                        }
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
                            rt.status_message = "Connected to Local Workspace.".to_string();
                            rt.last_error = None;
                        }
                        if let Ok(url) = Url::parse(&format!("{local_origin}/")) {
                            navigate_webview(&handle, &url);
                        }
                        return;
                    }
                    thread::sleep(Duration::from_millis(150));
                }

                if state.is_current_generation(generation) {
                    stop_server(&state.child_slot);
                    if let Ok(mut rt) = state.runtime.lock() {
                        if rt.generation == generation {
                            rt.local_port = None;
                            rt.active_origin = None;
                        }
                    }
                    show_ui_error(
                        &handle,
                        &state,
                        &format!(
                            "Timed out waiting for OnQ on http://127.0.0.1:{port}/. Check onq.log in {}",
                            state.app_data_dir.display()
                        ),
                    );
                }
            });
        }
    }
}

fn build_menu(handle: &AppHandle) -> tauri::Result<Menu<tauri::Wry>> {
    let switch_item = MenuItemBuilder::with_id(MENU_SWITCH_SERVER, "Switch Server / Workspace…")
        .accelerator("CmdOrCtrl+Shift+S")
        .build(handle)?;
    let reload_item = MenuItemBuilder::with_id(MENU_RELOAD_VIEW, "Reload")
        .accelerator("CmdOrCtrl+R")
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
            .quit()
            .build()?;

        let workspace_menu = SubmenuBuilder::new(handle, "Workspace")
            .item(&switch_item)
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
            .item(&reload_item)
            .separator()
            .item(&tauri::menu::PredefinedMenuItem::quit(handle, None)?)
            .build()?;

        MenuBuilder::new(handle)
            .item(&workspace_menu)
            .item(&edit_menu)
            .build()
    }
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
    state: State<'_, AppState>,
    id: String,
    name: String,
    url: String,
) -> Result<DesktopStateSnapshot, String> {
    {
        let mut rt = state.runtime.lock().expect("runtime mutex poisoned");
        let updated = rt.store.update_remote(&id, &name, &url)?;
        if rt.store.active_profile_id == updated.id {
            rt.allowed_origin = updated.url.clone();
            rt.active_origin = None;
        }
        rt.store.save(&state.config_path)?;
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
        update_window_title(&handle, &fallback_profile);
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
        update_window_title(&handle, &profile);
        let url = Url::parse(&format!("{origin}/")).map_err(|e| e.to_string())?;
        navigate_webview(&handle, &url);
        Ok(())
    } else {
        activate_profile(handle, state.inner().clone(), profile);
        Ok(())
    }
}

fn main() {
    let child_slot: Arc<Mutex<Option<Child>>> = Arc::new(Mutex::new(None));
    let child_for_setup = Arc::clone(&child_slot);
    let child_for_exit = Arc::clone(&child_slot);

    let app = tauri::Builder::default()
        .invoke_handler(tauri::generate_handler![
            get_desktop_state,
            connect_profile,
            retry_active,
            add_remote_profile,
            update_remote_profile,
            remove_remote_profile,
            return_to_active,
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
            }));

            let state = AppState {
                runtime: Arc::clone(&runtime),
                child_slot: Arc::clone(&child_for_setup),
                config_path,
                app_data_dir,
            };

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

            app.manage(state.clone());

            let state_for_menu = state.clone();
            app.on_menu_event(move |app_handle, event| match event.id().as_ref() {
                MENU_SWITCH_SERVER => {
                    let switcher_url = state_for_menu.bundled_ui_url(Some("view=switcher"));
                    navigate_webview(app_handle, &switcher_url);
                }
                MENU_RELOAD_VIEW => {
                    if let Some(win) = app_handle.get_webview_window("main") {
                        let _ = win.eval("window.location.reload();");
                    }
                }
                _ => {}
            });

            activate_profile(handle, state, initial_profile);
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("error while building OnQ desktop application");

    app.run(move |_app_handle, event| {
        if let RunEvent::Exit = event {
            stop_server(&child_for_exit);
        }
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
}
