use rand::RngCore;
use serde::{Deserialize, Serialize};
use std::fs;
use std::io::Write;
use std::path::Path;
use url::{Host, Url};

pub const LOCAL_PROFILE_ID: &str = "local";
pub const LOCAL_PROFILE_NAME: &str = "Local workspace";
const STORE_VERSION: u32 = 1;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum ServerMode {
    Local,
    Remote,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ServerProfile {
    pub id: String,
    pub name: String,
    pub mode: ServerMode,
    pub url: Option<String>,
}

impl ServerProfile {
    pub fn local() -> Self {
        Self {
            id: LOCAL_PROFILE_ID.to_string(),
            name: LOCAL_PROFILE_NAME.to_string(),
            mode: ServerMode::Local,
            url: None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RemoteProfileRecord {
    pub id: String,
    pub name: String,
    pub url: String,
}

impl From<&RemoteProfileRecord> for ServerProfile {
    fn from(rec: &RemoteProfileRecord) -> Self {
        Self {
            id: rec.id.clone(),
            name: rec.name.clone(),
            mode: ServerMode::Remote,
            url: Some(rec.url.clone()),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProfileStore {
    #[serde(default = "default_version")]
    pub version: u32,
    #[serde(default = "default_active_profile_id")]
    pub active_profile_id: String,
    #[serde(default)]
    pub remote_profiles: Vec<RemoteProfileRecord>,
    /// Saved servers whose address is no longer accepted. They are kept and
    /// listed, never connected to, so their owner can edit or remove them.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub rejected_profiles: Vec<RemoteProfileRecord>,
    /// The server in use became one of them and its owner has not chosen
    /// another yet. Saved, so other edits and a restart do not end the wait;
    /// only `select_profile` does.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub choice_pending: bool,
    #[serde(default)]
    pub tray_notice_shown: bool,
}

fn default_version() -> u32 {
    STORE_VERSION
}

fn default_active_profile_id() -> String {
    LOCAL_PROFILE_ID.to_string()
}

impl Default for ProfileStore {
    fn default() -> Self {
        Self {
            version: STORE_VERSION,
            active_profile_id: LOCAL_PROFILE_ID.to_string(),
            remote_profiles: Vec::new(),
            rejected_profiles: Vec::new(),
            choice_pending: false,
            tray_notice_shown: false,
        }
    }
}

/// Validates and normalizes a remote OnQ server origin.
///
/// Rules:
/// - Must be an `https://` origin, OR `http://localhost` / `http://127.0.0.1` / `http://[::1]`
///   for local dev.
/// - Origin-only: no credentials (`user:pass@`), no non-root path, no query, no fragment.
/// - Written plainly: nothing the URL parser would tidy away (`/admin/..`, backslashes,
///   control characters, `%6fnq.example.org`, `127.1`). Upper case, international
///   names and bracketed IPv6 addresses are plain enough.
/// - Never `tauri.localhost`, which is the app's own page.
/// - Normalized to canonical `scheme://host[:port]` without a trailing slash.
pub fn validate_and_normalize_origin(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("Enter a server URL (for example, https://onq.example.org).".to_string());
    }

    let parsed = Url::parse(trimmed).map_err(|_| {
        "Enter a valid URL starting with https:// (for example, https://onq.example.org)."
            .to_string()
    })?;

    let scheme = parsed.scheme();
    if scheme != "https" && scheme != "http" {
        return Err(
            "Only https:// URLs (or http://localhost / http://127.0.0.1 / http://[::1] for local dev) are allowed."
                .to_string(),
        );
    }

    if !parsed.username().is_empty() || parsed.password().is_some() {
        return Err(
            "Do not include a username or password in the server URL. Sign in on the server's login page instead."
                .to_string(),
        );
    }

    let host = parsed
        .host_str()
        .ok_or_else(|| "Server URL must include a hostname.".to_string())?;

    // ::1 alone: is_loopback is false for IPv4-mapped forms such as ::ffff:127.0.0.1.
    let ipv6_loopback = matches!(parsed.host(), Some(Host::Ipv6(ip)) if ip.is_loopback());
    if scheme == "http" {
        let lower_host = host.to_ascii_lowercase();
        if lower_host != "localhost" && lower_host != "127.0.0.1" && !ipv6_loopback {
            return Err(
                "Remote servers must use https:// (http:// is only allowed for localhost, 127.0.0.1 or [::1])."
                    .to_string(),
            );
        }
    }

    if parsed.path() != "" && parsed.path() != "/" {
        return Err(
            "Enter the server origin only, without a path (for example, https://onq.example.org)."
                .to_string(),
        );
    }

    if parsed.query().is_some() {
        return Err("Server URL must not include a query string.".to_string());
    }

    if parsed.fragment().is_some() {
        return Err("Server URL must not include a URL fragment (#...).".to_string());
    }

    // The checks above read what the parser made of the address; this one
    // reads it as typed, since the parser folds away dot segments, control
    // characters and empty credentials, and takes a backslash for a slash.
    let typed = trimmed
        .split_once("://")
        .map(|(_, rest)| rest.strip_suffix('/').unwrap_or(rest))
        .unwrap_or_default();
    // The full stops the parser takes for a period.
    if typed.contains(['。', '．', '｡']) {
        return Err(
            "Use a period (.) between the parts of the server name (for example, https://onq.example.org)."
                .to_string(),
        );
    }
    if typed.is_empty() || typed.contains(['/', '\\', '@']) || trimmed.contains(char::is_control) {
        return Err(
            "Enter the server origin only, written out in full (for example, https://onq.example.org)."
                .to_string(),
        );
    }

    // A number written another way, or plain http: say which host it means.
    if (scheme == "http" && !ipv6_loopback) || matches!(parsed.host(), Some(Host::Ipv4(_))) {
        let typed_host = typed.split(':').next().unwrap_or_default();
        if !typed_host.eq_ignore_ascii_case(host) {
            return Err(format!(
                "This address means {host}. Enter it that way if it is the server you want."
            ));
        }
    }
    if parsed.host().is_some_and(|h| disguised_host(typed, &h)) {
        return Err(
            "Enter the server origin only, written out in full (for example, https://onq.example.org)."
                .to_string(),
        );
    }
    if host.trim_end_matches('.') == "tauri.localhost" {
        return Err("This hostname is reserved for the desktop app.".to_string());
    }

    // url::Url normalizes scheme and ASCII host to lowercase and omits default ports via port().
    let canonical = match parsed.port() {
        Some(port) => format!("{scheme}://{host}:{port}"),
        None => format!("{scheme}://{host}"),
    };

    Ok(canonical)
}

/// Whether the parser read `host` out of another spelling of it. `typed` is
/// `host[:port]` as the person wrote it.
fn disguised_host(typed: &str, host: &Host<&str>) -> bool {
    let typed_host = typed.split(':').next().unwrap_or_default();
    match host {
        // The parser also takes 127.1, 0x7f000001 and 2130706433.
        Host::Ipv4(ip) => typed_host != ip.to_string(),
        // Only upper case may differ, except in an international label, which
        // the parser turns into its xn-- form.
        Host::Domain(name) if typed_host.is_ascii() => !typed_host.eq_ignore_ascii_case(name),
        Host::Domain(_) => typed_host.contains('%') || typed_host.chars().any(stands_for_ascii),
        Host::Ipv6(_) => false,
    }
}

/// Whether the parser takes `c` for plain ASCII characters or drops it: a
/// full-width letter, a ligature, a soft hyphen, another kind of full stop.
/// A letter of an international name makes its label an xn-- one instead.
fn stands_for_ascii(c: char) -> bool {
    !c.is_ascii()
        && Url::parse(&format!("https://a{c}a"))
            .is_ok_and(|url| url.host_str().is_some_and(|host| !host.starts_with("xn--")))
}

/// Extracts the canonical `scheme://host[:port]` origin from an http(s) URL.
pub fn canonical_http_origin(url: &Url) -> Option<String> {
    let scheme = url.scheme();
    if scheme != "http" && scheme != "https" {
        return None;
    }
    if !url.username().is_empty() || url.password().is_some() {
        return None;
    }
    let host = url.host_str()?;
    Some(match url.port() {
        Some(port) => format!("{scheme}://{host}:{port}"),
        None => format!("{scheme}://{host}"),
    })
}

/// Returns true if `url` is the app's own page, at the address Tauri serves it
/// on this system.
pub fn is_bundled_ui_url(url: &Url) -> bool {
    is_launcher_on(cfg!(windows), url)
}

/// Whether `url` is where Tauri serves the launcher on Windows, or on every
/// other system. That address never has a port or credentials.
fn is_launcher_on(windows: bool, url: &Url) -> bool {
    let launcher = if windows {
        ("http", "tauri.localhost")
    } else {
        ("tauri", "localhost")
    };
    (url.scheme(), url.host_str().unwrap_or_default()) == launcher
        && url.port().is_none()
        && url.username().is_empty()
        && url.password().is_none()
}

/// Whether `url` has the host name Tauri keeps for the launcher, on any system.
fn is_reserved_host(url: &Url) -> bool {
    url.host_str()
        .is_some_and(|host| host.trim_end_matches('.') == "tauri.localhost")
}

/// Whether `url` may open in the system browser: `http` or `https`, without a
/// user name or password, and not on the launcher's host name.
pub fn may_open_in_browser(url: &Url) -> bool {
    canonical_http_origin(url).is_some() && !is_reserved_host(url)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum NavigationDecision {
    AllowInWebview,
    OpenExternal,
    Block,
}

/// Decides whether the main webview may navigate to `target`.
///
/// - The launcher's address on this system is always allowed so the launcher/switcher works.
///   Any other address on its host name is blocked.
/// - `http`/`https` URLs without embedded credentials matching `allowed_app_origin`
///   stay inside the webview.
/// - Other `http`/`https` URLs without embedded credentials open in the system browser.
/// - All other schemes (`javascript:`, `file:`, `data:`, `ftp:`, etc.) or URLs with
///   embedded credentials are blocked.
pub fn evaluate_navigation(target: &Url, allowed_app_origin: Option<&str>) -> NavigationDecision {
    if is_bundled_ui_url(target) {
        return NavigationDecision::AllowInWebview;
    }
    if is_reserved_host(target) {
        return NavigationDecision::Block;
    }

    let scheme = target.scheme();
    if scheme != "http" && scheme != "https" {
        return NavigationDecision::Block;
    }

    if !target.username().is_empty() || target.password().is_some() {
        return NavigationDecision::Block;
    }

    let Some(target_origin) = canonical_http_origin(target) else {
        return NavigationDecision::Block;
    };

    if let Some(allowed) = allowed_app_origin {
        if target_origin == allowed {
            return NavigationDecision::AllowInWebview;
        }
    }

    NavigationDecision::OpenExternal
}

fn generate_profile_id() -> String {
    let mut bytes = [0u8; 8];
    rand::thread_rng().fill_bytes(&mut bytes);
    let mut hex = String::with_capacity(16);
    for b in bytes {
        use std::fmt::Write as _;
        let _ = write!(&mut hex, "{b:02x}");
    }
    format!("remote-{hex}")
}

fn normalize_profile_name(raw_name: &str, canonical_origin: &str) -> String {
    let trimmed = raw_name.trim();
    if !trimmed.is_empty() {
        return trimmed.to_string();
    }
    Url::parse(canonical_origin)
        .ok()
        .and_then(|u| {
            u.host_str().map(|host| match u.port() {
                Some(port) => format!("{host}:{port}"),
                None => host.to_string(),
            })
        })
        .unwrap_or_else(|| canonical_origin.to_string())
}

impl ProfileStore {
    pub fn load(path: &Path) -> Self {
        let Ok(raw) = fs::read(path) else {
            return Self::default();
        };
        let Ok(mut store) = serde_json::from_slice::<Self>(&raw) else {
            // Kept beside it: the next save would write over the saved servers.
            let _ = fs::copy(path, path.with_extension("json.bad"));
            return Self::default();
        };

        // Sanitize loaded remote profiles: drop reserved, empty or repeated
        // IDs, and set aside the servers whose address is not accepted.
        let mut seen_ids = std::collections::HashSet::new();
        let mut seen_urls = std::collections::HashSet::new();
        let mut valid_remotes = Vec::new();
        let mut rejected = Vec::new();
        let rejected_before = std::mem::take(&mut store.rejected_profiles);

        for rec in store.remote_profiles.drain(..).chain(rejected_before) {
            let id = rec.id.trim().to_string();
            if id.is_empty() || id == LOCAL_PROFILE_ID || !seen_ids.insert(id.clone()) {
                continue;
            }
            let Ok(canonical_url) = validate_and_normalize_origin(&rec.url) else {
                let name = normalize_profile_name(&rec.name, &rec.url);
                rejected.push(RemoteProfileRecord { id, name, ..rec });
                continue;
            };
            if !seen_urls.insert(canonical_url.clone()) {
                continue;
            }
            let name = normalize_profile_name(&rec.name, &canonical_url);
            valid_remotes.push(RemoteProfileRecord {
                id,
                name,
                url: canonical_url,
            });
        }
        store.remote_profiles = valid_remotes;
        store.choice_pending |= rejected.iter().any(|p| p.id == store.active_profile_id);
        store.rejected_profiles = rejected;
        store.version = STORE_VERSION;

        // Guarantee active_profile_id refers to an existing profile, else fall back to Local.
        if store.active_profile_id != LOCAL_PROFILE_ID
            && !store
                .remote_profiles
                .iter()
                .any(|p| p.id == store.active_profile_id)
        {
            store.active_profile_id = LOCAL_PROFILE_ID.to_string();
        }

        store
    }

    /// Writes the store. Changes go through `commit`, so only it calls this.
    fn save(&self, path: &Path) -> Result<(), String> {
        if let Some(parent) = path.parent() {
            fs::create_dir_all(parent)
                .map_err(|e| format!("failed creating config directory: {e}"))?;
        }
        let json = serde_json::to_string_pretty(self)
            .map_err(|e| format!("failed serializing server profiles: {e}"))?;
        // A new file under a name nobody can guess, owner-only from the start.
        let tmp_path = path.with_extension(format!("{}.tmp", generate_profile_id()));
        let mut options = fs::OpenOptions::new();
        options.write(true).create_new(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            options.mode(0o600);
        }
        let saved = options
            .open(&tmp_path)
            .and_then(|mut file| file.write_all(json.as_bytes()))
            .map_err(|e| format!("failed writing server profiles: {e}"))
            .and_then(|()| {
                fs::rename(&tmp_path, path)
                    .map_err(|e| format!("failed saving server profiles: {e}"))
            });
        if saved.is_err() {
            let _ = fs::remove_file(&tmp_path);
        }
        saved
    }

    /// Makes `change` and saves it. When either fails, the store keeps what it
    /// had, so memory never says more than the file and a retry can work.
    pub fn commit<T>(
        &mut self,
        path: &Path,
        change: impl FnOnce(&mut Self) -> Result<T, String>,
    ) -> Result<T, String> {
        let mut next = self.clone();
        let done = change(&mut next)?;
        next.save(path)?;
        *self = next;
        Ok(done)
    }

    pub fn all_profiles(&self) -> Vec<ServerProfile> {
        let mut list = Vec::with_capacity(1 + self.remote_profiles.len());
        list.push(ServerProfile::local());
        list.extend(self.remote_profiles.iter().map(ServerProfile::from));
        list
    }

    pub fn find_profile(&self, id: &str) -> Option<ServerProfile> {
        if id == LOCAL_PROFILE_ID {
            return Some(ServerProfile::local());
        }
        self.remote_profiles
            .iter()
            .find(|p| p.id == id)
            .map(ServerProfile::from)
    }

    pub fn active_profile(&self) -> ServerProfile {
        self.find_profile(&self.active_profile_id)
            .unwrap_or_else(ServerProfile::local)
    }

    /// The server to open without being asked, as when the app starts, or
    /// `None` while its owner has still to choose one.
    pub fn startup_profile(&self) -> Option<ServerProfile> {
        (!self.choice_pending).then(|| self.active_profile())
    }

    pub fn select_profile(&mut self, id: &str) -> Result<ServerProfile, String> {
        let profile = self
            .find_profile(id)
            .ok_or_else(|| format!("Server profile '{id}' was not found."))?;
        self.active_profile_id = profile.id.clone();
        self.choice_pending = false;
        Ok(profile)
    }

    pub fn add_remote(&mut self, name: &str, raw_url: &str) -> Result<ServerProfile, String> {
        let canonical_url = validate_and_normalize_origin(raw_url)?;
        if self.remote_profiles.iter().any(|p| p.url == canonical_url) {
            return Err(format!("A profile for {canonical_url} already exists."));
        }
        let clean_name = normalize_profile_name(name, &canonical_url);
        let rec = RemoteProfileRecord {
            id: generate_profile_id(),
            name: clean_name,
            url: canonical_url,
        };
        let profile = ServerProfile::from(&rec);
        self.remote_profiles.push(rec);
        Ok(profile)
    }

    pub fn update_remote(
        &mut self,
        id: &str,
        name: &str,
        raw_url: &str,
    ) -> Result<ServerProfile, String> {
        if id == LOCAL_PROFILE_ID {
            return Err("The built-in local workspace profile cannot be edited.".to_string());
        }
        let canonical_url = validate_and_normalize_origin(raw_url)?;
        if self
            .remote_profiles
            .iter()
            .any(|p| p.id != id && p.url == canonical_url)
        {
            return Err(format!("Another profile already uses {canonical_url}."));
        }
        // With an accepted address it is an ordinary server again.
        if let Some(i) = self.rejected_profiles.iter().position(|p| p.id == id) {
            self.remote_profiles.push(self.rejected_profiles.remove(i));
        }
        let rec = self
            .remote_profiles
            .iter_mut()
            .find(|p| p.id == id)
            .ok_or_else(|| format!("Server profile '{id}' was not found."))?;
        rec.name = normalize_profile_name(name, &canonical_url);
        rec.url = canonical_url;
        Ok(ServerProfile::from(&*rec))
    }

    /// Removes a remote profile. Returns `Ok(true)` if the removed profile was active
    /// (in which case `active_profile_id` falls back to `local`).
    pub fn remove_remote(&mut self, id: &str) -> Result<bool, String> {
        if id == LOCAL_PROFILE_ID {
            return Err("The built-in local workspace profile cannot be removed.".to_string());
        }
        let count = |s: &Self| s.remote_profiles.len() + s.rejected_profiles.len();
        let before = count(self);
        self.remote_profiles.retain(|p| p.id != id);
        self.rejected_profiles.retain(|p| p.id != id);
        if count(self) == before {
            return Err(format!("Server profile '{id}' was not found."));
        }
        let was_active = self.active_profile_id == id;
        if was_active {
            self.active_profile_id = LOCAL_PROFILE_ID.to_string();
        }
        Ok(was_active)
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum SwitchPlan {
    /// Reuse the already-running local `onq` server on `port`.
    ReuseLocal { port: u16, origin: String },
    /// Start the bundled local `onq` server on loopback.
    StartLocal,
    /// Stop the local `onq` server (if running) and connect to the remote origin.
    ConnectRemote {
        stop_local: bool,
        origin: String,
        profile_name: String,
    },
}

/// Computes the lifecycle transition for activating `target`. `local_port` is
/// the running local server's, None when there is none or it does not answer.
pub fn plan_switch(local_port: Option<u16>, target: &ServerProfile) -> Result<SwitchPlan, String> {
    match target.mode {
        ServerMode::Local => {
            if let Some(port) = local_port {
                return Ok(SwitchPlan::ReuseLocal {
                    port,
                    origin: format!("http://127.0.0.1:{port}"),
                });
            }
            Ok(SwitchPlan::StartLocal)
        }
        ServerMode::Remote => {
            let raw = target
                .url
                .as_deref()
                .ok_or_else(|| "Remote profile is missing a server URL.".to_string())?;
            let origin = validate_and_normalize_origin(raw)?;
            Ok(SwitchPlan::ConnectRemote {
                stop_local: local_port.is_some(),
                origin,
                profile_name: target.name.clone(),
            })
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::env;

    fn temp_config_path(label: &str) -> std::path::PathBuf {
        let mut bytes = [0u8; 6];
        rand::thread_rng().fill_bytes(&mut bytes);
        let mut suffix = String::new();
        for b in bytes {
            use std::fmt::Write as _;
            let _ = write!(&mut suffix, "{b:02x}");
        }
        env::temp_dir()
            .join(format!("onq-desktop-test-{label}-{suffix}"))
            .join("server-profiles.json")
    }

    #[test]
    fn default_store_selects_local_workspace() {
        let path = temp_config_path("missing");
        let store = ProfileStore::load(&path);
        assert_eq!(store.active_profile_id, LOCAL_PROFILE_ID);
        let active = store.active_profile();
        assert_eq!(active.id, LOCAL_PROFILE_ID);
        assert_eq!(active.name, LOCAL_PROFILE_NAME);
        assert_eq!(active.mode, ServerMode::Local);
        assert_eq!(active.url, None);
        assert_eq!(store.all_profiles().len(), 1);
    }

    #[test]
    fn validates_and_normalizes_origins() {
        assert_eq!(
            validate_and_normalize_origin("https://onq.example.org").unwrap(),
            "https://onq.example.org"
        );
        assert_eq!(
            validate_and_normalize_origin("  HTTPS://OnQ.Example.ORG/  ").unwrap(),
            "https://onq.example.org"
        );
        assert_eq!(
            validate_and_normalize_origin("https://onq.example.org:443/").unwrap(),
            "https://onq.example.org"
        );
        assert_eq!(
            validate_and_normalize_origin("https://onq.example.org:8443/").unwrap(),
            "https://onq.example.org:8443"
        );
        assert_eq!(
            validate_and_normalize_origin("http://localhost:8080/").unwrap(),
            "http://localhost:8080"
        );
        assert_eq!(
            validate_and_normalize_origin("http://127.0.0.1:8080").unwrap(),
            "http://127.0.0.1:8080"
        );
        assert_eq!(
            validate_and_normalize_origin("http://localhost:80").unwrap(),
            "http://localhost"
        );
    }

    /// Other spellings of 127.0.0.1 and of onq.example.org.
    const DISGUISED_HOSTS: [&str; 19] = [
        "https://127.1",
        "https://127.0.1:8443",
        "https://0x7f000001",
        "https://0x7f.0.0.1",
        "https://0177.0.0.1",
        "https://2130706433",
        "https://127.0.0.1.",
        "https://%31%32%37.0.0.1",
        "https://１２７.0.0.1",
        "https://%6fnq.example.org",
        "https://onq%2Eexample.org",
        "https://ｏnq.example.org",
        "https://on\u{ad}q.example.org",
        // Beside, or inside, a genuine international name.
        "https://ｏnq.bücher.example",
        "https://on\u{ad}q.bücher.example",
        "https://bücher.ｏnq.example",
        "https://onq。bücher.example",
        "https://bü\u{ad}cher.example",
        "https://büｃher.example",
    ];

    /// A list saved by a version that accepted `https://127.1`, in use.
    fn store_with_a_refused_server(path: &Path) -> ProfileStore {
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(
            path,
            r#"{"version": 1, "active_profile_id": "remote-old", "remote_profiles": [
                {"id": "remote-ok", "name": "Good", "url": "https://team.example.org"},
                {"id": "remote-old", "name": "Team", "url": "https://127.1"}
            ]}"#,
        )
        .unwrap();
        ProfileStore::load(path)
    }

    #[test]
    fn rejects_other_spellings_of_an_origin() {
        let bad = [
            // The app's own page.
            "https://tauri.localhost",
            "http://tauri.localhost",
            "https://TAURI.localhost./",
            "https://tauri.localhost:8443",
            // Spellings the URL parser tidies into a bare origin.
            "https://onq.example.org/admin/..",
            "https://onq.example.org/.",
            "https:/onq.example.org",
            "https:onq.example.org",
            "https:///onq.example.org",
            "https:\\\\onq.example.org",
            "https://onq.example.org\\",
            "https://@onq.example.org",
            "https://onq\n.example.org",
            "https://onq.\texample.org",
            // Other ways to write 127.0.0.1.
            "http://127.1:3000",
            "http://0x7f000001:3000",
            "http://2130706433:3000",
        ];
        for input in bad {
            assert!(
                validate_and_normalize_origin(input).is_err(),
                "expected {input:?} to be rejected"
            );
        }
    }

    #[test]
    fn a_disguised_host_is_never_added_saved_over_another_or_loaded() {
        let mut store = ProfileStore::default();
        let good = store
            .add_remote("Good", "https://team.example.org")
            .unwrap();
        let bucher = store
            .add_remote("International", "https://team.bücher.example")
            .unwrap();
        for input in DISGUISED_HOSTS {
            assert!(store.add_remote("Bad", input).is_err(), "added {input}");
            assert!(
                store.update_remote(&good.id, "Good", input).is_err(),
                "edited to {input}"
            );
        }
        let kept = store.remote_profiles.clone();
        assert_eq!(kept.len(), 2);
        assert_eq!(kept[0].url, "https://team.example.org");
        assert_eq!(kept[1].id, bucher.id);
        assert_eq!(kept[1].url, "https://team.xn--bcher-kva.example");

        // The same addresses in a hand-edited file.
        for (i, input) in DISGUISED_HOSTS.iter().enumerate() {
            store.remote_profiles.push(RemoteProfileRecord {
                id: format!("remote-bad-{i}"),
                name: "Bad".to_string(),
                url: input.to_string(),
            });
        }
        store.active_profile_id = "remote-bad-0".to_string();
        let path = temp_config_path("disguised");
        store.save(&path).unwrap();
        let loaded = ProfileStore::load(&path);
        assert_eq!(loaded.remote_profiles, kept);
        assert_eq!(loaded.rejected_profiles.len(), DISGUISED_HOSTS.len());
        assert_eq!(loaded.active_profile_id, LOCAL_PROFILE_ID);
        let _ = fs::remove_dir_all(path.parent().unwrap());
    }

    #[test]
    fn a_saved_server_with_a_refused_address_stays_listed() {
        let path = temp_config_path("refused-kept");
        let mut store = store_with_a_refused_server(&path);

        // Choosing another server, saving and loading again does not lose it.
        store.select_profile("remote-ok").unwrap();
        store.save(&path).unwrap();
        let mut store = ProfileStore::load(&path);
        assert_eq!(store.rejected_profiles.len(), 1);
        assert_eq!(store.rejected_profiles[0].name, "Team");
        assert_eq!(store.rejected_profiles[0].url, "https://127.1");

        // Its owner can remove it, or edit it into an ordinary server.
        let mut removed = store.clone();
        assert_eq!(removed.remove_remote("remote-old"), Ok(false));
        assert!(removed.rejected_profiles.is_empty());
        store
            .update_remote("remote-old", "Team", "https://onq.example.org")
            .unwrap();
        assert!(store.rejected_profiles.is_empty());
        assert!(store.select_profile("remote-old").is_ok());
        let _ = fs::remove_dir_all(path.parent().unwrap());
    }

    #[test]
    fn a_saved_server_with_a_refused_address_cannot_be_opened() {
        let path = temp_config_path("refused-closed");
        let mut store = store_with_a_refused_server(&path);

        // It was in use: the app shows the list instead of opening anything.
        assert_eq!(store.startup_profile(), None);
        assert!(store.select_profile("remote-old").is_err());
        assert!(store.all_profiles().iter().all(|p| p.id != "remote-old"));

        // Editing it to another refused address changes nothing.
        assert!(store
            .update_remote("remote-old", "Team", "https://tauri.localhost")
            .is_err());
        assert!(store.select_profile("remote-old").is_err());
        assert_eq!(store.rejected_profiles[0].url, "https://127.1");

        store.select_profile("remote-ok").unwrap();
        assert_eq!(store.startup_profile().unwrap().id, "remote-ok");
        let _ = fs::remove_dir_all(path.parent().unwrap());
    }

    #[test]
    fn only_choosing_a_server_ends_the_wait_for_a_choice() {
        type Change = fn(&mut ProfileStore);
        let changes: [(&str, Change); 5] = [
            ("nothing", |_| {}),
            ("add", |s| {
                s.add_remote("New", "https://new.example.org").unwrap();
            }),
            ("edit another", |s| {
                s.update_remote("remote-ok", "Renamed", "https://team.example.org")
                    .unwrap();
            }),
            ("correct it", |s| {
                s.update_remote("remote-old", "Team", "https://onq.example.org")
                    .unwrap();
            }),
            ("remove it", |s| {
                s.remove_remote("remote-old").unwrap();
            }),
        ];
        for (what, change) in changes {
            let path = temp_config_path("pending");
            let mut store = store_with_a_refused_server(&path);
            change(&mut store);
            store.save(&path).unwrap();
            for restart in 1..=2 {
                store = ProfileStore::load(&path);
                assert_eq!(store.startup_profile(), None, "{what}, restart {restart}");
                store.save(&path).unwrap();
            }

            // The local workspace is a choice like any other.
            store.select_profile(LOCAL_PROFILE_ID).unwrap();
            store.save(&path).unwrap();
            let store = ProfileStore::load(&path);
            assert_eq!(store.startup_profile(), Some(ServerProfile::local()));
            let _ = fs::remove_dir_all(path.parent().unwrap());
        }
    }

    #[test]
    fn ordinary_hosts_are_accepted_over_https() {
        for (input, origin) in [
            ("https://Onq.Example.ORG", "https://onq.example.org"),
            ("https://onq.example.org.", "https://onq.example.org."),
            ("https://127.0.0.1:8443", "https://127.0.0.1:8443"),
            ("https://192.168.1.50", "https://192.168.1.50"),
            ("https://bücher.example", "https://xn--bcher-kva.example"),
            (
                "https://BÜCHER.example:8443",
                "https://xn--bcher-kva.example:8443",
            ),
            (
                "https://Onq.Bücher.example",
                "https://onq.xn--bcher-kva.example",
            ),
            // The same name typed as u and a combining mark.
            (
                "https://bu\u{308}cher.example",
                "https://xn--bcher-kva.example",
            ),
            ("https://例え.テスト", "https://xn--r8jz45g.xn--zckzah"),
            (
                "https://xn--bcher-kva.example",
                "https://xn--bcher-kva.example",
            ),
            ("https://[::1]", "https://[::1]"),
            ("https://[2001:DB8::1]:8443/", "https://[2001:db8::1]:8443"),
        ] {
            assert_eq!(
                validate_and_normalize_origin(input).as_deref(),
                Ok(origin),
                "{input}"
            );
        }
    }

    #[test]
    fn another_full_stop_between_labels_gets_a_hint() {
        for input in ["https://例え。jp", "https://例え．jp", "https://例え｡jp"] {
            let error = validate_and_normalize_origin(input).unwrap_err();
            assert!(error.contains("Use a period (.)"), "{input}: {error}");
        }
        assert_eq!(
            validate_and_normalize_origin("https://例え.jp").as_deref(),
            Ok("https://xn--r8jz45g.jp")
        );
        // Any other refusal keeps the general message.
        let error = validate_and_normalize_origin("https://127.1").unwrap_err();
        assert!(!error.contains("period"), "{error}");
    }

    #[test]
    fn a_list_saved_by_v0_6_0_loads_and_saves_unchanged() {
        // As v0.6.0 writes it: its field order, spacing and address spelling.
        let saved = r#"{
  "version": 1,
  "active_profile_id": "remote-0000000000000002",
  "remote_profiles": [
    {
      "id": "remote-0000000000000001",
      "name": "Team",
      "url": "https://onq.example.org"
    },
    {
      "id": "remote-0000000000000002",
      "name": "Port",
      "url": "https://onq.example.org:8443"
    },
    {
      "id": "remote-0000000000000003",
      "name": "Dot",
      "url": "https://onq.example.org."
    },
    {
      "id": "remote-0000000000000004",
      "name": "International",
      "url": "https://xn--bcher-kva.example"
    },
    {
      "id": "remote-0000000000000005",
      "name": "IPv4",
      "url": "https://192.168.1.50"
    },
    {
      "id": "remote-0000000000000006",
      "name": "IPv6",
      "url": "https://[2001:db8::1]:8443"
    },
    {
      "id": "remote-0000000000000007",
      "name": "Dev",
      "url": "http://localhost:3000"
    },
    {
      "id": "remote-0000000000000008",
      "name": "Dev by number",
      "url": "http://127.0.0.1"
    }
  ],
  "tray_notice_shown": true
}"#;
        let path = temp_config_path("v0.6.0");
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(&path, saved).unwrap();
        let store = ProfileStore::load(&path);
        assert_eq!(store.remote_profiles.len(), 8);
        assert_eq!(
            store.startup_profile().unwrap().id,
            "remote-0000000000000002"
        );
        store.save(&path).unwrap();
        assert_eq!(fs::read_to_string(&path).unwrap(), saved);
        let _ = fs::remove_dir_all(path.parent().unwrap());
    }

    #[test]
    fn a_failed_save_leaves_no_file_behind() {
        let path = temp_config_path("failed-save");
        // A folder where the file goes makes the save fail.
        fs::create_dir_all(path.join("keep")).unwrap();
        assert!(ProfileStore::default().save(&path).is_err());
        let left: Vec<_> = fs::read_dir(path.parent().unwrap())
            .unwrap()
            .map(|entry| entry.unwrap().file_name())
            .collect();
        assert_eq!(left, ["server-profiles.json"]);
        let _ = fs::remove_dir_all(path.parent().unwrap());
    }

    #[test]
    fn rejects_invalid_or_unsafe_urls() {
        let bad = [
            "",
            "   ",
            "onq.example.org",
            "http://onq.example.org",
            "http://192.168.1.50:8080",
            "javascript:alert(1)",
            "file:///etc/passwd",
            "data:text/html,<script>alert(1)</script>",
            "ftp://onq.example.org",
            "tauri://localhost",
            "https://user:pass@onq.example.org",
            "https://user@onq.example.org",
            "https://onq.example.org/workflows",
            "https://onq.example.org/runs/1",
            "https://onq.example.org/?next=/settings",
            "https://onq.example.org/#section",
            "http://localhost:8080/workflows",
            "http://127.0.0.1:8080?a=1",
        ];
        for input in bad {
            assert!(
                validate_and_normalize_origin(input).is_err(),
                "expected '{input}' to be rejected"
            );
        }
    }

    #[test]
    fn rejects_disguised_and_reserved_origins() {
        // URL parsing folds each of these into a plain origin.
        for input in [
            "https://example.org/a/..",
            "https://example.org/%2e",
            "https:\\\\example.org",
            "https:example.org",
            "https://@example.org",
            "https://exam\tple.org",
            "https://tauri.localhost",
            "https://tauri.localhost:8443",
            "https://tauri.localhost.",
            "https://TAURI.localhost.:8443",
            "http://127.1",
            "http://2130706433",
            "https://127.1",
            "https://2130706433",
            "https://0x7f000001",
            "https://0177.0.0.1:8443",
            "https://127.0.0.1.",
            "https://\u{ff11}27.0.0.1",
            "https://ex%61mple.org",
        ] {
            assert!(
                validate_and_normalize_origin(input).is_err(),
                "expected '{input}' to be rejected"
            );
        }
    }

    #[test]
    fn plain_addresses_and_international_names_are_accepted() {
        for (input, want) in [
            ("https://127.0.0.1:8443", "https://127.0.0.1:8443"),
            ("https://192.168.1.50/", "https://192.168.1.50"),
            ("https://[::1]:8443", "https://[::1]:8443"),
            (
                "https://b\u{fc}cher.example",
                "https://xn--bcher-kva.example",
            ),
        ] {
            assert_eq!(validate_and_normalize_origin(input).unwrap(), want);
        }
    }

    #[test]
    fn plain_http_takes_the_ipv6_loopback_address_and_no_other() {
        for (input, want) in [
            ("http://[::1]", "http://[::1]"),
            ("http://[::1]:8377/", "http://[::1]:8377"),
            ("http://[0:0:0:0:0:0:0:1]:8377", "http://[::1]:8377"),
            (
                "http://[0000:0000:0000:0000:0000:0000:0000:0001]",
                "http://[::1]",
            ),
        ] {
            assert_eq!(validate_and_normalize_origin(input).as_deref(), Ok(want));
        }
        for input in [
            "http://[::ffff:127.0.0.1]:8377", // IPv4-mapped
            "http://[::ffff:7f00:1]",         // the same, in hex
            "http://[::127.0.0.1]",           // IPv4-compatible
            "http://[::]:8377",               // unspecified
            "http://[::2]",
            "http://[fe80::1]:8377", // link-local
            "http://[fc00::1]",      // unique-local
            "http://[fd12:3456:789a::1]:8377",
            "http://[2001:db8::1]:8377",
        ] {
            let err = validate_and_normalize_origin(input).unwrap_err();
            assert!(err.contains("must use https://"), "{input}: {err}");
        }
        // The rest of the origin rules still hold.
        for input in [
            "http://[::1]:8377/workflows",
            "http://user@[::1]:8377",
            "http://[::1%25lo]",
        ] {
            assert!(validate_and_normalize_origin(input).is_err(), "{input}");
        }
    }

    #[test]
    fn a_change_that_cannot_be_saved_is_not_made() {
        let path = temp_config_path("commit");
        let mut store = ProfileStore::default();
        let id = store
            .commit(&path, |s| s.add_remote("Ops", "https://onq.example.org"))
            .unwrap()
            .id;
        store.commit(&path, |s| s.select_profile(&id)).unwrap();
        let before = store.clone();

        // A folder where the file goes makes every save fail.
        fs::remove_file(&path).unwrap();
        fs::create_dir(&path).unwrap();
        assert!(store.commit(&path, |s| s.remove_remote(&id)).is_err());
        assert!(store
            .commit(&path, |s| s.update_remote(
                &id,
                "New",
                "https://b.example.org"
            ))
            .is_err());
        assert!(store
            .commit(&path, |s| s.add_remote("B", "https://b.example.org"))
            .is_err());
        assert!(store
            .commit(&path, |s| s.select_profile(LOCAL_PROFILE_ID))
            .is_err());
        assert_eq!(store, before);

        // The same remove works once the file can be written.
        fs::remove_dir(&path).unwrap();
        assert!(store.commit(&path, |s| s.remove_remote(&id)).unwrap());
        assert!(store.remote_profiles.is_empty());
        assert_eq!(ProfileStore::load(&path), store);

        let _ = fs::remove_dir_all(path.parent().unwrap());
    }

    #[test]
    fn only_the_exact_bundled_ui_address_is_trusted() {
        for input in [
            "tauri://user@localhost",
            "tauri://localhost:123",
            "https://user@tauri.localhost",
            "about:blank",
        ] {
            assert_eq!(
                evaluate_navigation(&Url::parse(input).unwrap(), None),
                NavigationDecision::Block,
                "{input}"
            );
        }
    }

    #[cfg(unix)]
    #[test]
    fn saving_does_not_write_through_a_planted_temporary_file() {
        let path = temp_config_path("planted");
        let dir = path.parent().unwrap();
        fs::create_dir_all(dir).unwrap();
        let victim = dir.join("victim");
        fs::write(&victim, "keep me").unwrap();
        std::os::unix::fs::symlink(&victim, path.with_extension("json.tmp")).unwrap();

        ProfileStore::default().save(&path).unwrap();
        assert_eq!(fs::read_to_string(&victim).unwrap(), "keep me");
        assert!(!fs::symlink_metadata(&path).unwrap().is_symlink());

        // A save that cannot finish leaves no temporary file behind.
        let blocked = dir.join("blocked").join("server-profiles.json");
        fs::create_dir_all(&blocked).unwrap();
        assert!(ProfileStore::default().save(&blocked).is_err());
        assert_eq!(fs::read_dir(blocked.parent().unwrap()).unwrap().count(), 1);

        let _ = fs::remove_dir_all(dir);
    }

    #[test]
    fn persistence_round_trip_and_crud() {
        let path = temp_config_path("crud");
        let mut store = ProfileStore::default();

        let added = store
            .add_remote("Production Ops", "https://onq.example.org/")
            .unwrap();
        assert_eq!(added.name, "Production Ops");
        assert_eq!(added.url.as_deref(), Some("https://onq.example.org"));
        assert_eq!(added.mode, ServerMode::Remote);

        // Duplicate origin is rejected.
        assert!(store
            .add_remote("Duplicate", "https://ONQ.EXAMPLE.ORG")
            .is_err());

        // Blank name falls back to hostname.
        let dev = store.add_remote("   ", "http://localhost:8080").unwrap();
        assert_eq!(dev.name, "localhost:8080");

        // Select remote profile and save.
        store.select_profile(&added.id).unwrap();
        store.save(&path).unwrap();

        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let mode = fs::metadata(&path).unwrap().permissions().mode() & 0o777;
            assert_eq!(mode, 0o600);
        }

        // Reload from disk.
        let mut reloaded = ProfileStore::load(&path);
        assert_eq!(reloaded.active_profile_id, added.id);
        assert_eq!(reloaded.all_profiles().len(), 3);
        assert_eq!(
            reloaded.active_profile().url.as_deref(),
            Some("https://onq.example.org")
        );

        // Edit remote profile.
        let updated = reloaded
            .update_remote(&added.id, "Ops Staging", "https://onq.example.org:8443")
            .unwrap();
        assert_eq!(updated.name, "Ops Staging");
        assert_eq!(updated.url.as_deref(), Some("https://onq.example.org:8443"));

        // Built-in local profile cannot be edited or removed.
        assert!(reloaded
            .update_remote(LOCAL_PROFILE_ID, "Renamed", "https://example.com")
            .is_err());
        assert!(reloaded.remove_remote(LOCAL_PROFILE_ID).is_err());

        // Removing the active remote profile falls back to Local Workspace.
        let was_active = reloaded.remove_remote(&added.id).unwrap();
        assert!(was_active);
        assert_eq!(reloaded.active_profile_id, LOCAL_PROFILE_ID);
        assert_eq!(reloaded.active_profile().mode, ServerMode::Local);

        // Cleanup temp dir.
        if let Some(parent) = path.parent() {
            let _ = fs::remove_dir_all(parent);
        }
    }

    #[test]
    fn an_unreadable_list_is_kept_beside_the_new_one() {
        let path = temp_config_path("unreadable");
        let kept = path.with_extension("json.bad");
        let mut store = ProfileStore::default();
        store
            .add_remote("Team", "https://team.example.org")
            .unwrap();
        store.save(&path).unwrap();
        let list = fs::read_to_string(&path).unwrap();

        // A list the app can read stays as it is, with no copy.
        assert_eq!(ProfileStore::load(&path).remote_profiles.len(), 1);
        assert_eq!(fs::read_to_string(&path).unwrap(), list);
        assert!(!kept.exists());

        // Cut short, not text, not JSON, or a value of the wrong kind: the app
        // starts with no saved servers. The copy is of the last list it could
        // not read, byte for byte.
        let half = &list.as_bytes()[..list.len() / 2];
        let mut damaged = list.clone().into_bytes();
        damaged[list.find("Team").unwrap()] = 0xff; // no longer UTF-8
        let wrong_kind = br#"{"remote_profiles": "none"}"#;
        for unreadable in [half, &damaged, b"", b"not a list", wrong_kind] {
            fs::write(&path, unreadable).unwrap();
            let mut started = ProfileStore::load(&path);
            assert!(started.remote_profiles.is_empty(), "{unreadable:?}");
            assert_eq!(started.active_profile_id, LOCAL_PROFILE_ID);
            assert_eq!(fs::read(&path).unwrap(), unreadable);
            assert_eq!(fs::read(&kept).unwrap(), unreadable);

            // The next save writes a new list and leaves the copy alone.
            started
                .add_remote("New", "https://new.example.org")
                .unwrap();
            started.save(&path).unwrap();
            assert_eq!(ProfileStore::load(&path).remote_profiles.len(), 1);
            assert_eq!(fs::read(&kept).unwrap(), unreadable);
        }

        let _ = fs::remove_dir_all(path.parent().unwrap());
    }

    #[test]
    fn corrupt_or_invalid_persisted_file_falls_back_safely() {
        let path = temp_config_path("corrupt");
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(&path, "{ not valid json").unwrap();
        let store = ProfileStore::load(&path);
        assert_eq!(store.active_profile_id, LOCAL_PROFILE_ID);
        assert!(store.remote_profiles.is_empty());

        // Valid JSON with an unsafe URL and dangling active_profile_id.
        fs::write(
            &path,
            r#"{
                "version": 1,
                "active_profile_id": "remote-bad",
                "remote_profiles": [
                    {"id": "remote-bad", "name": "Bad", "url": "javascript:alert(1)"},
                    {"id": "remote-good", "name": "Good", "url": "https://onq.example.org/"}
                ]
            }"#,
        )
        .unwrap();
        let sanitized = ProfileStore::load(&path);
        assert_eq!(sanitized.active_profile_id, LOCAL_PROFILE_ID);
        assert_eq!(sanitized.remote_profiles.len(), 1);
        assert_eq!(sanitized.remote_profiles[0].url, "https://onq.example.org");

        if let Some(parent) = path.parent() {
            let _ = fs::remove_dir_all(parent);
        }
    }

    /// The app's own page, as Tauri serves it on this system.
    const LAUNCHER_PAGE: &str = if cfg!(windows) {
        "http://tauri.localhost/index.html?view=switcher"
    } else {
        "tauri://localhost/index.html?view=switcher"
    };

    #[test]
    fn the_launcher_has_one_address_on_each_system() {
        for (input, on_windows, elsewhere) in [
            ("tauri://localhost/index.html", false, true),
            ("http://tauri.localhost/index.html", true, false),
            ("https://tauri.localhost/index.html", false, false),
            ("http://tauri.localhost:8080/index.html", false, false),
            ("https://tauri.localhost:8443/", false, false),
            ("http://tauri.localhost./", false, false),
            ("http://user@tauri.localhost/", false, false),
            ("http://user:pw@tauri.localhost/", false, false),
            ("tauri://localhost:1/", false, false),
            ("tauri://user@localhost/", false, false),
            ("tauri://tauri.localhost/", false, false),
            ("http://localhost/", false, false),
        ] {
            let url = Url::parse(input).unwrap();
            assert_eq!(is_launcher_on(true, &url), on_windows, "{input}");
            assert_eq!(is_launcher_on(false, &url), elsewhere, "{input}");
        }
        assert!(is_bundled_ui_url(&Url::parse(LAUNCHER_PAGE).unwrap()));
    }

    #[test]
    fn any_other_address_like_the_launchers_opens_nowhere() {
        let other_system = if cfg!(windows) {
            "tauri://localhost/x"
        } else {
            "http://tauri.localhost/x"
        };
        for input in [
            other_system,
            "https://tauri.localhost/x",
            "http://tauri.localhost:8080/",
            "https://TAURI.localhost./",
        ] {
            let url = Url::parse(input).unwrap();
            let own_origin = canonical_http_origin(&url);
            for active in [None, Some("https://app.example.org"), own_origin.as_deref()] {
                assert_eq!(
                    evaluate_navigation(&url, active),
                    NavigationDecision::Block,
                    "{input}"
                );
            }
            assert!(!may_open_in_browser(&url), "{input}");
        }
        for (input, opens) in [
            ("https://example.org/a?b=1", true),
            ("http://127.0.0.1:4000/", true),
            ("https://user@example.org/", false),
            ("mailto:sam@example.org", false),
            ("file:///etc/passwd", false),
        ] {
            let url = Url::parse(input).unwrap();
            assert_eq!(may_open_in_browser(&url), opens, "{input}");
        }
    }

    #[test]
    fn navigation_policy_enforces_active_origin_and_opens_external() {
        let allowed = Some("https://onq.example.org");

        assert_eq!(
            evaluate_navigation(&Url::parse(LAUNCHER_PAGE).unwrap(), allowed),
            NavigationDecision::AllowInWebview
        );
        assert_eq!(
            evaluate_navigation(
                &Url::parse("https://onq.example.org/runs/42").unwrap(),
                allowed
            ),
            NavigationDecision::AllowInWebview
        );
        assert_eq!(
            evaluate_navigation(
                &Url::parse("https://github.com/Lipford-Dutch/onq").unwrap(),
                allowed
            ),
            NavigationDecision::OpenExternal
        );
        assert_eq!(
            evaluate_navigation(&Url::parse("http://onq.example.org/").unwrap(), allowed),
            NavigationDecision::OpenExternal
        );
        assert_eq!(
            evaluate_navigation(&Url::parse("javascript:alert(1)").unwrap(), allowed),
            NavigationDecision::Block
        );
        assert_eq!(
            evaluate_navigation(&Url::parse("file:///etc/passwd").unwrap(), allowed),
            NavigationDecision::Block
        );
        assert_eq!(
            evaluate_navigation(
                &Url::parse("https://user:pass@onq.example.org/").unwrap(),
                allowed
            ),
            NavigationDecision::Block
        );
    }

    #[test]
    fn switch_plan_transitions() {
        let local = ServerProfile::local();
        let remote = ServerProfile {
            id: "remote-1".to_string(),
            name: "Production Ops".to_string(),
            mode: ServerMode::Remote,
            url: Some("https://onq.example.org".to_string()),
        };

        // Initial launch to local: starts local server.
        assert_eq!(plan_switch(None, &local).unwrap(), SwitchPlan::StartLocal);

        // Local running -> Remote: stops local server and connects to remote.
        assert_eq!(
            plan_switch(Some(41234), &remote).unwrap(),
            SwitchPlan::ConnectRemote {
                stop_local: true,
                origin: "https://onq.example.org".to_string(),
                profile_name: "Production Ops".to_string(),
            }
        );

        // Local running -> Local healthy: reuses existing local server.
        assert_eq!(
            plan_switch(Some(41234), &local).unwrap(),
            SwitchPlan::ReuseLocal {
                port: 41234,
                origin: "http://127.0.0.1:41234".to_string(),
            }
        );

        // Remote -> Local: starts local server.
        assert_eq!(plan_switch(None, &local).unwrap(), SwitchPlan::StartLocal);
    }

    #[test]
    fn tray_notice_flag_defaults_false_and_persists() {
        let path = temp_config_path("tray-notice");
        let mut store = ProfileStore::load(&path);
        assert!(!store.tray_notice_shown);

        store.tray_notice_shown = true;
        store.save(&path).unwrap();

        let reloaded = ProfileStore::load(&path);
        assert!(reloaded.tray_notice_shown);

        if let Some(parent) = path.parent() {
            let _ = fs::remove_dir_all(parent);
        }
    }
}
