//! Owns the tiny phone-proxy sidecar that sits in front of `copher serve`.
//!
//! The phone webview loads from `tauri://localhost`, so its fetches carry an
//! Origin header that `copher serve`'s host guard rejects with 403. Rather than
//! widen CORS on the server — which would mean restarting it and rotating the
//! token — the app starts this proxy on a fixed loopback port pointing at the
//! server it launched. Only frp on the same machine should reach the proxy;
//! every request still needs the copher bearer token.

use std::net::TcpListener;
use std::sync::Mutex;

use serde::Serialize;
use tauri::{AppHandle, Emitter, Manager};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

pub const PORT: u16 = 42091;

#[derive(Default)]
pub struct MobileProxy {
    child: Mutex<Option<CommandChild>>,
    /// Upstream this run's proxy was started with. A workspace switch that lands
    /// on a different `copher serve` port must restart it, or phones keep being
    /// sent to the old process.
    upstream: Mutex<Option<u16>>,
}

#[derive(Clone, Serialize)]
struct LogPayload {
    stream: &'static str,
    line: String,
}

impl MobileProxy {
    fn remember(&self, upstream: u16) {
        *self.upstream.lock().unwrap() = Some(upstream);
    }

    fn forget(&self) {
        *self.upstream.lock().unwrap() = None;
    }

    fn running_with(&self, upstream: u16) -> bool {
        self.child.lock().unwrap().is_some() && *self.upstream.lock().unwrap() == Some(upstream)
    }

    pub fn shutdown(&self) {
        self.forget();
        if let Some(child) = self.child.lock().unwrap().take() {
            let _ = child.kill();
        }
    }
}

/// Keeps one proxy pointed at the live `copher serve`. Called on every start,
/// including workspace switches, so a changed upstream is picked up.
pub fn ensure(app: &AppHandle, upstream_port: u16) -> Result<(), String> {
    if app.state::<MobileProxy>().running_with(upstream_port) {
        return Ok(());
    }
    app.state::<MobileProxy>().shutdown();
    spawn(app, upstream_port)
}

fn emit_log(app: &AppHandle, stream: &'static str, line: &str) {
    let _ = app.emit(
        "mobile-proxy://log",
        LogPayload {
            stream,
            line: line.to_string(),
        },
    );
}

/// Port 42091 is reserved for this proxy. Taking it ourselves fails early and
/// clearly when another process owns it, instead of starting a proxy that dies
/// on bind and leaving the phone pointed at nothing.
fn bind_available() -> Result<(), String> {
    let listener = TcpListener::bind(("127.0.0.1", PORT))
        .map_err(|e| format!("端口 {PORT} 被占用，mobile-proxy 无法启动: {e}"))?;
    drop(listener);
    Ok(())
}

pub fn spawn(app: &AppHandle, upstream_port: u16) -> Result<(), String> {
    let state = app.state::<MobileProxy>();
    if state.child.lock().unwrap().is_some() {
        return Ok(());
    }
    bind_available()?;
    let upstream = format!("http://127.0.0.1:{upstream_port}");
    let listen = format!("127.0.0.1:{PORT}");
    let (mut events, child) = app
        .shell()
        .sidecar("mobile-proxy")
        .map_err(|e| format!("找不到 mobile-proxy sidecar: {e}"))?
        .args(["-listen", &listen, "-upstream", &upstream])
        .spawn()
        .map_err(|e| format!("启动 mobile-proxy 失败: {e}"))?;
    *state.child.lock().unwrap() = Some(child);
    state.remember(upstream_port);

    let app2 = app.clone();
    let log_path = crate::server::log_path(app).ok();
    tauri::async_runtime::spawn(async move {
        let log = |line: &str| {
            if let Some(path) = &log_path {
                let _ = crate::server::append_line(path, line);
            }
        };
        emit_log(
            &app2,
            "out",
            &format!("mobile-proxy listening on {listen} -> {upstream}"),
        );
        log(&format!("=== mobile-proxy {listen} -> {upstream} ==="));
        while let Some(event) = events.recv().await {
            match event {
                CommandEvent::Stdout(bytes) => {
                    let line = String::from_utf8_lossy(&bytes).trim_end().to_string();
                    if line.is_empty() {
                        continue;
                    }
                    emit_log(&app2, "out", &line);
                    log(&line);
                }
                CommandEvent::Stderr(bytes) => {
                    let line = String::from_utf8_lossy(&bytes).trim_end().to_string();
                    if line.is_empty() {
                        continue;
                    }
                    emit_log(&app2, "err", &line);
                    log(&line);
                }
                CommandEvent::Error(message) => {
                    emit_log(&app2, "err", &message);
                    log(&format!("[shell] {message}"));
                }
                CommandEvent::Terminated(_) => {
                    let state = app2.state::<MobileProxy>();
                    state.forget();
                    let _ = state.child.lock().unwrap().take();
                    let _ = app2.emit("mobile-proxy://down", ());
                    log("=== mobile-proxy exited ===");
                    return;
                }
                _ => {}
            }
        }
    });
    Ok(())
}
