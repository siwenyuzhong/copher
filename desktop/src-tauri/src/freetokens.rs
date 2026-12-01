//! Owns the freetokens gateway sidecar embedded in the desktop app.
//!
//! The FreeTokens panel (the "M" button next to settings) talks to this second
//! Go process on whatever address its config.json says. Keeping it as a
//! separate sidecar means all of freetokens' gateway/keys/models/checkin/login
//! logic is reused untouched — only this file and a few command registrations
//! were added to Copher.

use std::io::{Read, Write};
use std::net::TcpStream;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::Duration;

use rand::RngCore;
use serde::Serialize;
use tauri::{AppHandle, Emitter, Manager, State};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

// Copher seeds the config on 3457, not freetokens' default 3456: a user may
// already run the standalone FreeTokens desktop app, which owns 3456 with its
// own admin token. The port is not hardcoded at runtime though: whatever the
// config.json's `listen` says is authoritative, and the panel reads it back
// via `freetokens_admin_addr` instead of assuming a fixed port.
pub const DEFAULT_ADMIN_ADDR: &str = "127.0.0.1:3457";
const SEED: &str = r#"{
  "listen": "127.0.0.1:3457",
  "db_path": "freetokens.db",
  "admin_token": "",
  "providers": []
}
"#;

#[derive(Default)]
pub struct FreeTokens {
    /// Random admin bearer token, generated once per app run and handed both to
    /// the sidecar (via env) and the webview (via `freetokens_admin_token`).
    token: String,
    child: Mutex<Option<CommandChild>>,
    epoch: Mutex<u64>,
}

impl FreeTokens {
    pub fn new() -> Self {
        let mut b = [0u8; 16];
        rand::thread_rng().fill_bytes(&mut b);
        Self {
            token: b.iter().map(|x| format!("{x:02x}")).collect(),
            child: Mutex::new(None),
            epoch: Mutex::new(0),
        }
    }
}

#[derive(Clone, Serialize)]
struct LogPayload {
    stream: &'static str,
    line: String,
}

#[tauri::command]
pub fn freetokens_admin_token(state: State<'_, FreeTokens>) -> String {
    state.token.clone()
}

/// The `listen` field of a config.json body, or None when the file is not
/// JSON, the field is missing, or it is blank after trimming.
fn parse_listen(raw: &str) -> Option<String> {
    let v: serde_json::Value = serde_json::from_str(raw).ok()?;
    let s = v.get("listen")?.as_str()?.trim();
    (!s.is_empty()).then(|| s.to_string())
}

/// The listen address the gateway is configured to bind: read from
/// config.json, falling back to the seed address only when the file is
/// missing or carries no usable `listen`.
fn listen_addr(app: &AppHandle) -> String {
    app_dir(app)
        .ok()
        .and_then(|d| std::fs::read_to_string(d.join("config.json")).ok())
        .as_deref()
        .and_then(parse_listen)
        .unwrap_or_else(|| DEFAULT_ADMIN_ADDR.to_string())
}

#[tauri::command]
pub fn freetokens_admin_addr(app: AppHandle) -> String {
    listen_addr(&app)
}

fn app_dir(app: &AppHandle) -> Result<PathBuf, String> {
    let dir = app
        .path()
        .app_data_dir()
        .map_err(|e| e.to_string())?
        .join("freetokens");
    std::fs::create_dir_all(&dir).map_err(|e| e.to_string())?;
    Ok(dir)
}

fn private(path: &Path) {
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600));
    }
}

/// The config file lives in the app data dir next to its SQLite database.
/// Seeded once on first launch with an empty provider list; the user fills it
/// in from the panel's Settings tab (or imports a CLI config).
fn ensure_config(app: &AppHandle) -> Result<PathBuf, String> {
    let path = app_dir(app)?.join("config.json");
    if !path.exists() {
        std::fs::write(&path, SEED).map_err(|e| format!("写入 freetokens 配置失败: {e}"))?;
        private(&path);
    }
    Ok(path)
}

pub fn spawn(app: &AppHandle) -> Result<(), String> {
    let state = app.state::<FreeTokens>();
    if state.child.lock().unwrap().is_some() {
        return Ok(());
    }
    let cfg = ensure_config(app)?;
    let my_epoch = {
        let mut e = state.epoch.lock().unwrap();
        *e += 1;
        *e
    };
    let token = state.token.clone();
    let pid = std::process::id().to_string();
    let (mut rx, child) = app
        .shell()
        .sidecar("freetokens")
        .map_err(|e| format!("找不到 freetokens sidecar: {e}"))?
        .args([
            "serve",
            "-config",
            &cfg.to_string_lossy(),
            "-parent-pid",
            &pid,
        ])
        .envs([("FREETOKENS_ADMIN_TOKEN", token.as_str())])
        .spawn()
        .map_err(|e| format!("启动 freetokens 失败: {e}"))?;
    *state.child.lock().unwrap() = Some(child);

    let app2 = app.clone();
    tauri::async_runtime::spawn(async move {
        while let Some(ev) = rx.recv().await {
            match ev {
                CommandEvent::Stderr(b) => {
                    let line = String::from_utf8_lossy(&b).to_string();
                    let _ = app2.emit(
                        "freetokens://log",
                        LogPayload {
                            stream: "err",
                            line,
                        },
                    );
                }
                CommandEvent::Stdout(b) => {
                    let line = String::from_utf8_lossy(&b).to_string();
                    let _ = app2.emit(
                        "freetokens://log",
                        LogPayload {
                            stream: "out",
                            line,
                        },
                    );
                }
                CommandEvent::Terminated(p) => {
                    let st = app2.state::<FreeTokens>();
                    let latest = *st.epoch.lock().unwrap() == my_epoch;
                    if latest {
                        let _ = st.child.lock().unwrap().take();
                        let _ = app2.emit("freetokens://down", p.code);
                    }
                }
                _ => {}
            }
        }
    });
    Ok(())
}

fn post_shutdown(addr: &str, token: &str) -> std::io::Result<()> {
    let mut s = TcpStream::connect(addr)?;
    s.set_read_timeout(Some(Duration::from_secs(2)))?;
    s.write_all(
        format!(
            "POST /admin/shutdown HTTP/1.1\r\nHost: {addr}\r\nAuthorization: Bearer {token}\r\nContent-Length: 0\r\n\r\n"
        )
        .as_bytes(),
    )?;
    let mut buf = [0u8; 128];
    let _ = s.read(&mut buf);
    Ok(())
}

pub fn shutdown(app: &AppHandle) {
    let state = app.state::<FreeTokens>();
    let token = state.token.clone();
    let addr = listen_addr(app);
    let _ = post_shutdown(&addr, &token);
    std::thread::sleep(Duration::from_millis(150));
    let child = state.child.lock().unwrap().take();
    if let Some(child) = child {
        let _ = child.kill();
    }
}

#[tauri::command]
pub fn freetokens_restart(app: AppHandle) -> Result<(), String> {
    shutdown(&app);
    spawn(&app)
}

/// Import a CLI-side config.json (and its sibling SQLite DB) into the app data dir.
#[tauri::command]
pub fn freetokens_import_config(app: AppHandle, src: String) -> Result<String, String> {
    let raw = std::fs::read_to_string(&src).map_err(|e| format!("读取 {src} 失败: {e}"))?;
    let mut value: serde_json::Value =
        serde_json::from_str(&raw).map_err(|e| format!("配置解析失败: {e}"))?;
    let src_dir = PathBuf::from(&src)
        .parent()
        .ok_or_else(|| "无法定位源目录".to_string())?
        .to_path_buf();
    let db_rel = value
        .get("db_path")
        .and_then(|v| v.as_str())
        .unwrap_or("freetokens.db")
        .to_string();
    let src_db = if PathBuf::from(&db_rel).is_absolute() {
        PathBuf::from(&db_rel)
    } else {
        src_dir.join(&db_rel)
    };
    let dir = app_dir(&app)?;
    if src_db.exists() {
        std::fs::copy(&src_db, dir.join("freetokens.db")).map_err(|e| e.to_string())?;
        for suffix in ["-wal", "-shm"] {
            let p = PathBuf::from(format!("{}{suffix}", src_db.display()));
            if p.exists() {
                let _ = std::fs::copy(
                    &p,
                    PathBuf::from(format!("{}{suffix}", dir.join("freetokens.db").display())),
                );
            }
        }
    }
    // Keep the imported listen address: the gateway must bind whatever the
    // user's config says instead of being re-anchored to a fixed port.
    value["db_path"] = serde_json::Value::String("freetokens.db".into());
    let out = dir.join("config.json");
    std::fs::write(
        &out,
        serde_json::to_string_pretty(&value).map_err(|e| e.to_string())?,
    )
    .map_err(|e| e.to_string())?;
    private(&out);
    Ok(out.display().to_string())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn seed_is_valid_json_with_empty_providers() {
        let v: serde_json::Value = serde_json::from_str(SEED).unwrap();
        assert_eq!(v["listen"], DEFAULT_ADMIN_ADDR);
        assert_eq!(v["providers"].as_array().unwrap().len(), 0);
    }

    #[test]
    fn listen_follows_config_and_ignores_missing_fields() {
        assert_eq!(
            parse_listen(r#"{"listen":"127.0.0.1:4010"}"#).as_deref(),
            Some("127.0.0.1:4010")
        );
        assert_eq!(
            parse_listen(r#"{"listen":" 0.0.0.0:8080 "}"#).as_deref(),
            Some("0.0.0.0:8080")
        );
        assert_eq!(parse_listen(r#"{"listen":""}"#), None);
        assert_eq!(parse_listen(r#"{"listen":7}"#), None);
        assert_eq!(parse_listen(r#"{}"#), None);
        assert_eq!(parse_listen("not json"), None);
    }
}
