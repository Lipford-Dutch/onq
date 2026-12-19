#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

use std::fs::{self, OpenOptions};
use std::io::{Read, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::Mutex;
use std::time::{Duration, Instant};

use tauri::{Emitter, Manager, RunEvent};

#[cfg(target_os = "windows")]
use std::os::windows::process::CommandExt;

#[cfg(target_os = "windows")]
const CREATE_NO_WINDOW: u32 = 0x0800_0000;

const BIN_NAME: &str = if cfg!(target_os = "windows") {
    "onq.exe"
} else {
    "onq"
};

struct ServerProcess {
    child: Mutex<Option<Child>>,
}

impl ServerProcess {
    fn new() -> Self {
        Self {
            child: Mutex::new(None),
        }
    }

    fn set(&self, child: Child) {
        if let Ok(mut guard) = self.child.lock() {
            *guard = Some(child);
        }
    }

    fn check_exited(&self) -> Option<String> {
        if let Ok(mut guard) = self.child.lock() {
            if let Some(child) = guard.as_mut() {
                if let Ok(Some(status)) = child.try_wait() {
                    return Some(format!("onq server exited unexpectedly ({status})"));
                }
            }
        }
        None
    }

    fn stop(&self) {
        if let Ok(mut guard) = self.child.lock() {
            if let Some(mut child) = guard.take() {
                drop(child.stdin.take());
                // Allow HTTP draining and the default 30s workflow grace period.
                let deadline = Instant::now() + Duration::from_secs(45);
                while Instant::now() < deadline {
                    match child.try_wait() {
                        Ok(Some(_)) => return,
                        Ok(None) => std::thread::sleep(Duration::from_millis(50)),
                        Err(_) => break,
                    }
                }
                let _ = child.kill();
                let _ = child.wait();
            }
        }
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

fn resolve_onq_binary(app: &tauri::AppHandle) -> Result<PathBuf, String> {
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

fn notify_error(app: &tauri::AppHandle, message: &str) {
    let _ = app.emit("onq-error", message);
    if let Some(window) = app.get_webview_window("main") {
        if let Ok(encoded) = serde_json::to_string(message) {
            let _ = window.eval(format!(
                "window.__onqSetError && window.__onqSetError({encoded});"
            ));
        }
    }
}

fn notify_status(app: &tauri::AppHandle, message: &str) {
    let _ = app.emit("onq-status", message);
    if let Some(window) = app.get_webview_window("main") {
        if let Ok(encoded) = serde_json::to_string(message) {
            let _ = window.eval(format!(
                "window.__onqSetStatus && window.__onqSetStatus({encoded});"
            ));
        }
    }
}

fn start_backend(app: tauri::AppHandle) -> Result<u16, String> {
    let data_dir = app
        .path()
        .app_data_dir()
        .map_err(|e| format!("failed to resolve app data directory: {e}"))?;
    fs::create_dir_all(&data_dir).map_err(|e| {
        format!(
            "failed to create app data directory {}: {e}",
            data_dir.display()
        )
    })?;

    let bin_path = resolve_onq_binary(&app)?;
    ensure_data_dir_initialized(&bin_path, &data_dir)?;
    let port = pick_free_port()?;
    let child = spawn_onq(&bin_path, &data_dir, port)?;

    let state = app.state::<ServerProcess>();
    state.set(child);
    Ok(port)
}

fn main() {
    let app = tauri::Builder::default()
        .manage(ServerProcess::new())
        .setup(|app| {
            let handle = app.handle().clone();
            std::thread::spawn(move || {
                notify_status(&handle, "Starting local OnQ server…");

                let port = match start_backend(handle.clone()) {
                    Ok(port) => port,
                    Err(err) => {
                        notify_error(&handle, &err);
                        return;
                    }
                };

                let deadline = Instant::now() + Duration::from_secs(30);
                while Instant::now() < deadline {
                    if let Some(exit_err) = handle.state::<ServerProcess>().check_exited() {
                        notify_error(&handle, &exit_err);
                        return;
                    }

                    if probe_http_ready(port) {
                        let url_str = format!("http://127.0.0.1:{port}/");
                        match tauri::Url::parse(&url_str) {
                            Ok(url) => {
                                if let Some(window) = handle.get_webview_window("main") {
                                    if let Err(err) = window.navigate(url) {
                                        notify_error(
                                            &handle,
                                            &format!("failed to navigate to {url_str}: {err}"),
                                        );
                                    }
                                }
                            }
                            Err(err) => {
                                notify_error(
                                    &handle,
                                    &format!("invalid local server URL {url_str}: {err}"),
                                );
                            }
                        }
                        return;
                    }

                    std::thread::sleep(Duration::from_millis(150));
                }

                notify_error(
                    &handle,
                    &format!("Timed out waiting for OnQ on http://127.0.0.1:{port}/"),
                );
            });

            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("error while building OnQ desktop application");

    app.run(|app_handle, event| {
        if let RunEvent::Exit = event {
            app_handle.state::<ServerProcess>().stop();
        }
    });
}
