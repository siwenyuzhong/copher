//! Owning the `copher serve` process the window talks to: its port, its token,
//! its log, and its death.

use std::io::{Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Mutex;
use std::time::Duration;

use tauri::{AppHandle, Manager};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

/// Managed state: the window's existence depends on it, and quitting must not
/// leave the server behind.
#[derive(Default)]
pub struct Server {
    child: Mutex<Option<CommandChild>>,
    /// The sidecar the app currently considers its own. A retry or a restart kills
    /// the previous process, and that exit must not be reported as a crash.
    pid: Mutex<Option<u32>>,
    stopping: AtomicBool,
    /// The token handed to the live sidecar. Reusing it within one app run is what
    /// lets a workspace switch keep the window on the same URL instead of navigating;
    /// see `lib::serve`. Persisted in the desktop settings file so a phone that
    /// stored it keeps working after the app is relaunched; never logged.
    token: Mutex<Option<String>>,
    /// The `(port, token)` the window was last pointed at, so the next start can tell
    /// whether the address it is about to build is one the window already sits on.
    served: Mutex<Option<(u16, String)>>,
}

impl Server {
    /// Asks the sidecar to stop. Idempotent: a second call has nothing to kill.
    pub fn shutdown(&self) {
        self.stopping.store(true, Ordering::SeqCst);
        *self.pid.lock().unwrap() = None;
        if let Some(child) = self.child.lock().unwrap().take() {
            let _ = child.kill();
        }
    }

    /// The token this app run has been using, if it has started one yet.
    pub fn cached_token(&self) -> Option<String> {
        self.token.lock().unwrap().clone()
    }

    fn remember_token(&self, token: &str) {
        *self.token.lock().unwrap() = Some(token.to_string());
    }

    /// 当前生效的 `(port, token)`，给唤醒/通知小窗构造同源地址用。
    pub fn served_address(&self) -> Option<(u16, String)> {
        self.served.lock().unwrap().clone()
    }

    /// True when a fresh sidecar would answer on the very address the window is on,
    /// which is the case that no longer needs a navigation. Records the pair either
    /// way, so the next start compares against this one.
    pub fn serves_same_address(&self, port: u16, token: &str) -> bool {
        let same = *self.served.lock().unwrap() == Some((port, token.to_string()));
        *self.served.lock().unwrap() = Some((port, token.to_string()));
        same
    }

    fn claim(&self, child: CommandChild) -> u32 {
        let pid = child.pid();
        *self.child.lock().unwrap() = Some(child);
        *self.pid.lock().unwrap() = Some(pid);
        // A live sidecar again: a crash from here on is worth reporting, even if an
        // earlier attempt was stopped on purpose.
        self.stopping.store(false, Ordering::SeqCst);
        pid
    }

    fn owns(&self, pid: u32) -> bool {
        !self.stopping.load(Ordering::SeqCst) && *self.pid.lock().unwrap() == Some(pid)
    }
}

pub struct Started {
    pub port: u16,
    pub token: String,
    pub log_path: PathBuf,
}

/// The ports a desktop sidecar may be started on, and therefore the only origins the
/// window is given the shell's permissions for: `capabilities/default.json` enumerates
/// this range, so a page loaded from anywhere else cannot reach Rust at all.
///
/// A wildcard `http://127.0.0.1:*` was what the capability said while the port was
/// ephemeral, and it meant any process that happened to be listening on a local port
/// when the window pointed at it would have been granted the same IPC. A fixed range is
/// small enough to name every member of it, and the health check below is what says the
/// thing answering on one of them is copher.
const PORT_RANGE: std::ops::RangeInclusive<u16> = 42090..=42109;

/// A port in that range nobody is listening on yet, or None when all of them are taken.
///
/// The listener is dropped before returning, so the gap between here and `copher
/// serve` binding it is a real, if narrow, race. The caller retries on a fresh
/// port when the health check fails, which is what makes this workable without
/// parsing the server's own startup line.
fn free_port(avoid: &[u16]) -> Option<u16> {
    PORT_RANGE
        .clone()
        .filter(|port| !avoid.contains(port))
        .find(|port| TcpListener::bind(("127.0.0.1", *port)).is_ok())
}

/// An address for a page whose port is not one the shell knows about: still usable,
/// still speaking to its own sidecar, and without the IPC that is granted by origin.
fn ephemeral_port() -> Result<u16, String> {
    let listener = TcpListener::bind("127.0.0.1:0").map_err(|e| e.to_string())?;
    Ok(listener.local_addr().map_err(|e| e.to_string())?.port())
}

/// Last launch's port, if it is still free and still one of the listed origins.
///
/// The webview namespaces its storage by origin, and the port is part of that
/// origin: a fresh ephemeral port every start means the window forgets its theme,
/// language and sidebar state each time. Reusing the port keeps one origin, so
/// those survive a restart. A port somebody else took is abandoned for this run.
fn preferred_port(app: &AppHandle) -> Option<u16> {
    let port = crate::settings::load(app).port?;
    // A port saved by a build that picked it randomly is not usable now: reusing it
    // would put the window on an origin the capability does not name, and the shell
    // would answer to nothing on a page that looks entirely normal.
    if !PORT_RANGE.contains(&port) {
        return None;
    }
    TcpListener::bind(("127.0.0.1", port))
        .is_ok()
        .then_some(port)
}

fn remember_port(app: &AppHandle, port: u16) {
    let mut current = crate::settings::load(app);
    if current.port == Some(port) {
        return;
    }
    current.port = Some(port);
    if let Err(e) = crate::settings::save(app, &current) {
        eprintln!("[copher-desktop] 端口没能保存: {e}");
    }
}

fn token() -> Result<String, String> {
    let mut bytes = [0u8; 32];
    getrandom::fill(&mut bytes).map_err(|e| e.to_string())?;
    Ok(bytes.iter().map(|b| format!("{b:02x}")).collect())
}

/// The token from the settings file, generating and saving one on first launch.
///
/// The sidecar only ever receives this value, so the phone's stored credential
/// survives a desktop restart. A damaged settings file falls back to defaults,
/// in which case a fresh token is generated and written back.
fn remembered_token(app: &AppHandle) -> Result<String, String> {
    let mut current = crate::settings::load(app);
    if let Some(token) = current.token.clone() {
        return Ok(token);
    }
    let token = token()?;
    current.token = Some(token.clone());
    if let Err(e) = crate::settings::save(app, &current) {
        eprintln!("[copher-desktop] token 没能保存: {e}");
    }
    Ok(token)
}

/// `/healthz` needs no token, so it is the cheapest proof that the process behind
/// the port is copher rather than whatever else grabbed it.
fn healthy(port: u16) -> bool {
    let addr = std::net::SocketAddr::new([127, 0, 0, 1].into(), port);
    let Ok(mut stream) = TcpStream::connect_timeout(&addr, Duration::from_millis(500)) else {
        return false;
    };
    let _ = stream.set_read_timeout(Some(Duration::from_millis(1000)));
    let request = format!("GET /healthz HTTP/1.0\r\nHost: 127.0.0.1:{port}\r\n\r\n");
    if stream.write_all(request.as_bytes()).is_err() {
        return false;
    }
    // HTTP/1.0 asks for no keep-alive, so the server closes the connection and
    // read_to_end terminates.
    let mut response = Vec::new();
    if stream.read_to_end(&mut response).is_err() {
        return false;
    }
    let text = String::from_utf8_lossy(&response);
    text.starts_with("HTTP/1.0 200") || text.starts_with("HTTP/1.1 200")
}

/// Spawns the sidecar and waits for it to answer, once on a second port if the
/// first was taken.
pub async fn start(
    app: &AppHandle,
    workspace: PathBuf,
    db: Option<String>,
) -> Result<Started, String> {
    let mut reason = String::from("copher serve 没能在 15 秒内响应 /healthz");
    let mut avoid: Vec<u16> = Vec::new();
    for _ in 0..2 {
        let port = match preferred_port(app) {
            Some(port) if !avoid.contains(&port) => port,
            _ => match free_port(&avoid) {
                Some(port) => port,
                None => {
                    // Every listed port is held by something else, which on one machine
                    // means either twenty stale sidecars or somebody who meant to be
                    // listening here. The page still works from an ephemeral port; what
                    // it loses is the shell's IPC, because that is granted per origin and
                    // this origin is not one of the twenty named in the capability. So the
                    // tray still switches workspaces and the button in the page does not.
                    // That asymmetry belongs in the log the failure page asks for.
                    let note = "42090-42109 全部被占用，改用临时端口：这个 origin 不在壳的授权列表里，页面内的壳菜单会失灵 / \
                        all listed ports were busy, so an ephemeral one is used; it is not an origin the shell grants IPC to";
                    let _ = append_line(&log_path(app)?, note);
                    ephemeral_port()?
                }
            },
        };
        avoid.push(port);
        // One token across app runs: a workspace switch restarts the sidecar on the
        // same port, and a different token would make the URL change, which is the
        // reload the window is meant to avoid. Persisting it also keeps a phone's
        // stored TokenGate credential valid across desktop restarts.
        let token = match app.state::<Server>().cached_token() {
            Some(token) => token,
            None => remembered_token(app)?,
        };
        let started = spawn(app, port, &token, &workspace, db.clone()).await?;
        let ready = tauri::async_runtime::spawn_blocking(move || {
            for _ in 0..60 {
                if healthy(port) {
                    return true;
                }
                std::thread::sleep(Duration::from_millis(250));
            }
            false
        })
        .await
        .map_err(|e| e.to_string())?;
        if ready {
            remember_port(app, port);
            app.state::<Server>().remember_token(&token);
            return Ok(started);
        }
        reason = format!("端口 {port} 上的 copher serve 没有就绪");
        app.state::<Server>().shutdown();
    }
    Err(reason)
}

async fn spawn(
    app: &AppHandle,
    port: u16,
    token: &str,
    workspace: &PathBuf,
    db: Option<String>,
) -> Result<Started, String> {
    let log_path = log_path(app)?;
    let address = format!("127.0.0.1:{port}");

    let mut args: Vec<String> = vec![
        "serve".into(),
        "-addr".into(),
        address.clone(),
        "-token".into(),
        token.to_string(),
        "-dir".into(),
        workspace.to_string_lossy().into_owned(),
        // /api/terminals lets a request run a shell in the workspace with no
        // permission prompt in front of it, so the server leaves it unregistered.
        // This is the one caller that may turn it on: loopback only, and a token this
        // process generated itself and never wrote to a log.
        "-terminals".into(),
    ];
    if let Some(db) = db {
        args.push("-db".into());
        args.push(db);
    }

    let home = app.path().home_dir().unwrap_or_else(|_| PathBuf::from("/"));
    let path = crate::env::from_env(&home);

    let command = app
        .shell()
        .sidecar("copher")
        .map_err(|e| format!("找不到自带的 copher 可执行文件: {e}"))?
        .args(&args)
        .env("PATH", &path)
        .env("COPHER_DESKTOP", "1");

    let (events, child) = command
        .spawn()
        .map_err(|e| format!("启动 copher serve 失败: {e}"))?;
    let pid = app.state::<Server>().claim(child);

    // Written before the window can load: when the server fails, whether PATH was
    // augmented is the difference between "工具找不到" and "工具坏了".
    let _ = append_line(
        &log_path,
        &format!(
            "=== copher serve pid={pid} addr={address} dir={} ===",
            workspace.to_string_lossy()
        ),
    );
    let _ = append_line(&log_path, &format!("PATH={path}"));

    pump_logs(app.clone(), events, log_path.clone(), pid);

    Ok(Started {
        port,
        token: token.to_string(),
        log_path,
    })
}

/// Copies the server's output into the log file, and reports an exit the app did
/// not ask for.
fn pump_logs(
    app: AppHandle,
    mut events: tauri::async_runtime::Receiver<CommandEvent>,
    log_path: PathBuf,
    pid: u32,
) {
    tauri::async_runtime::spawn(async move {
        while let Some(event) = events.recv().await {
            match event {
                CommandEvent::Stdout(bytes) | CommandEvent::Stderr(bytes) => {
                    let line = String::from_utf8_lossy(&bytes);
                    let _ = append_line(&log_path, line.trim_end_matches(['\r', '\n']));
                }
                CommandEvent::Error(message) => {
                    let _ = append_line(&log_path, &format!("[shell] {message}"));
                }
                CommandEvent::Terminated(payload) => {
                    let _ = append_line(
                        &log_path,
                        &format!(
                            "=== copher serve pid={pid} exited code={:?} signal={:?} ===",
                            payload.code, payload.signal
                        ),
                    );
                    if app.state::<Server>().owns(pid) {
                        crate::failed(
                            &app,
                            &format!("copher serve 意外退出（code={:?}）", payload.code),
                            &log_path,
                        );
                    }
                    return;
                }
                _ => {}
            }
        }
    });
}

pub(crate) fn append_line(log_path: &PathBuf, line: &str) -> std::io::Result<()> {
    let mut file = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(log_path)?;
    writeln!(file, "{line}")
}

pub(crate) fn log_path(app: &AppHandle) -> Result<PathBuf, String> {
    let dir = match crate::state::dir() {
        Some(dir) => dir.join("Logs"),
        None => app
            .path()
            .app_log_dir()
            .or_else(|_| app.path().app_config_dir())
            .map_err(|e| e.to_string())?,
    };
    std::fs::create_dir_all(&dir).map_err(|e| e.to_string())?;
    Ok(dir.join("copher-serve.log"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_range_is_the_twenty_origins_it_claims_to_be() {
        assert_eq!(PORT_RANGE.clone().count(), 20);
    }

    /// The range here and the list in `capabilities/default.json` are one decision
    /// written down twice, and both halves of the drift are bad: a port this file can
    /// pick that the capability does not name is a window with no shell IPC, and an
    /// origin the capability names that nothing here can bind is a door kept open for
    /// nobody. So the two are compared rather than trusted.
    #[test]
    fn every_port_in_the_range_is_an_origin_the_shell_trusts() {
        let raw = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/capabilities/default.json"
        ))
        .expect("the capability file sits beside this source");
        let doc: serde_json::Value =
            serde_json::from_str(&raw).expect("the capability file is JSON");
        let listed: Vec<String> = doc["remote"]["urls"]
            .as_array()
            .expect("remote.urls is a list")
            .iter()
            .map(|u| {
                u.as_str()
                    .unwrap_or_else(|| panic!("remote.urls holds {u}, not a string"))
                    .to_string()
            })
            .collect();
        for port in PORT_RANGE.clone() {
            let origin = format!("http://127.0.0.1:{port}");
            assert!(
                listed.contains(&origin),
                "{origin} can be bound here but is not in the capability: {listed:?}"
            );
        }
        assert_eq!(
            listed.len(),
            PORT_RANGE.clone().count(),
            "the capability names {listed:?}, which is not exactly the range here"
        );
        // The wildcard is the thing this replaced: a local process that got a port
        // first would have been granted everything the page is allowed to ask for.
        assert!(
            !listed.iter().any(|u| u.contains('*')),
            "a wildcard origin is back in the capability: {listed:?}"
        );
    }
}
