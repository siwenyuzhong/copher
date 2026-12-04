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
#[cfg(not(target_os = "macos"))]
use std::process::Stdio;
use std::sync::Mutex;
use std::time::Duration;

use rand::RngCore;
use serde::Serialize;
use tauri::{AppHandle, Emitter, Manager, State};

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
    /// Admin bearer token persisted in config.json so a detached gateway that
    /// outlives Copher can still be talked to after a restart. `new()` seeds a
    /// random value; `ensure_token` overwrites it with the persisted one at boot.
    token: Mutex<String>,
    epoch: Mutex<u64>,
}

impl FreeTokens {
    pub fn new() -> Self {
        let mut b = [0u8; 16];
        rand::thread_rng().fill_bytes(&mut b);
        Self {
            token: Mutex::new(b.iter().map(|x| format!("{x:02x}")).collect()),
            epoch: Mutex::new(0),
        }
    }
}

/// Read the persisted admin token from config.json. First run generates one and
/// writes it back so a later Copher launch (or a still-running detached gateway)
/// uses the same token. Kept in config.json rather than a separate file because
/// freetokens already treats that field as its admin bearer secret.
fn ensure_token(app: &AppHandle, state: &FreeTokens) -> Result<String, String> {
    let cfg = app_dir(app)?.join("config.json");
    let mut value: serde_json::Value = if cfg.exists() {
        let raw = std::fs::read_to_string(&cfg).map_err(|e| e.to_string())?;
        serde_json::from_str(&raw).unwrap_or_else(|_| serde_json::json!({}))
    } else {
        serde_json::json!({})
    };
    let token = value
        .get("admin_token")
        .and_then(|v| v.as_str())
        .filter(|s| !s.trim().is_empty())
        .map(str::to_string)
        .unwrap_or_else(|| {
            let mut b = [0u8; 16];
            rand::thread_rng().fill_bytes(&mut b);
            b.iter().map(|x| format!("{x:02x}")).collect()
        });
    value["admin_token"] = serde_json::Value::String(token.clone());
    let rendered = serde_json::to_string_pretty(&value).map_err(|e| e.to_string())?;
    // token 和内容都没变化时别重写：用户能直观看到 config.json 的 mtime 每次启动都变，
    // 误以为网关被重启了。幂等跳过还能避免改动正在被网关读取的配置。
    let unchanged = std::fs::read_to_string(&cfg)
        .map(|old| old.trim() == rendered.trim())
        .unwrap_or(false);
    if !unchanged {
        std::fs::write(&cfg, &rendered).map_err(|e| format!("写入 freetokens token 失败: {e}"))?;
        private(&cfg);
    }
    *state.token.lock().unwrap() = token.clone();
    Ok(token)
}

/// PID file of a detached gateway, kept next to its config/database so a fresh
/// Copher launch can tell whether the background service is still alive.
fn pid_path(app: &AppHandle) -> Result<PathBuf, String> {
    Ok(app_dir(app)?.join("freetokens.pid"))
}

fn process_alive(pid: u32) -> bool {
    if pid == 0 {
        return false;
    }
    #[cfg(unix)]
    {
        // kill(pid, 0) succeeds for a live process (including our own children).
        unsafe { libc::kill(pid as i32, 0) == 0 }
    }
    #[cfg(windows)]
    {
        // OpenProcess 只请求查询权限；拿到句柄后 GetExitCodeProcess 返回 STILL_ACTIVE
        // 就说明还在跑。比原来「PID 文件存在即认为活着」可靠：进程崩溃留下残留 PID
        // 时不会误判，仍然能重新拉起 gateway。
        use windows_sys::Win32::Foundation::CloseHandle;
        use windows_sys::Win32::System::Threading::{
            GetExitCodeProcess, OpenProcess, PROCESS_QUERY_LIMITED_INFORMATION,
        };
        const STILL_ACTIVE: u32 = 259;
        unsafe {
            let handle = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid);
            // OpenProcess 失败返回 NULL（不是 INVALID_HANDLE_VALUE，那是 CreateFile 的约定）。
            if handle.is_null() {
                return false;
            }
            let mut code = 0u32;
            let alive = GetExitCodeProcess(handle, &mut code) != 0 && code == STILL_ACTIVE;
            CloseHandle(handle);
            alive
        }
    }
    #[cfg(not(any(unix, windows)))]
    {
        true
    }
}

/// Probe a route with our bearer token. A bare /healthz is not enough: another
/// FreeTokens instance (e.g. the standalone app on the same port) also answers
/// it but would reject our token, so we would "reuse" a gateway we can't talk to.
fn admin_ok(addr: &str, token: &str, path: &str) -> bool {
    let Ok(mut s) = TcpStream::connect(addr) else {
        return false;
    };
    let _ = s.set_read_timeout(Some(Duration::from_millis(400)));
    let _ = s.set_write_timeout(Some(Duration::from_millis(400)));
    let req = format!(
        "GET {path} HTTP/1.1\r\nHost: {addr}\r\nAuthorization: Bearer {token}\r\nConnection: close\r\n\r\n"
    );
    if s.write_all(req.as_bytes()).is_err() {
        return false;
    }
    let mut buf = [0u8; 64];
    match s.read(&mut buf) {
        Ok(n) => n > 0 && buf[..n].starts_with(b"HTTP/1.1 200"),
        Err(_) => false,
    }
}

/// True when a previously detached gateway is still running AND accepts our
/// persisted token (so we don't mistake a foreign process on the same port for
/// our own background service).
///
/// Returns the reason alongside the verdict: 「复用失败」的四种情形（没有 PID
/// 文件、PID 读不出、进程已死、端口不应答我们的 token）在现象上完全一样，
/// 都是一次多余的重新拉起，但修法各不相同。把原因写进网关日志，下次发生时
/// 一眼就能看出是哪一截断的，不必再靠时间线去反推。
fn gateway_alive(app: &AppHandle) -> bool {
    let (alive, why) = probe_gateway(app);
    if !alive {
        log_probe_failure(app, &why);
    }
    alive
}

/// 探活的四个判据，依次短路；返回 (是否复用, 失败原因)。
fn probe_gateway(app: &AppHandle) -> (bool, String) {
    let path = match pid_path(app) {
        Ok(p) => p,
        Err(e) => return (false, format!("定位 PID 文件失败: {e}")),
    };
    let raw = match std::fs::read_to_string(&path) {
        Ok(s) => s,
        Err(e) => return (false, format!("读不到 {}: {e}", path.display())),
    };
    let pid = match raw.trim().parse::<u32>() {
        Ok(p) => p,
        Err(_) => return (false, format!("PID 文件内容无效: {:?}", raw.trim())),
    };
    if !process_alive(pid) {
        return (false, format!("旧网关进程 {pid} 已不在"));
    }
    let addr = listen_addr(app);
    let token = app.state::<FreeTokens>().token.lock().unwrap().clone();
    if !admin_ok(&addr, &token, "/admin/config") {
        return (
            false,
            format!("进程 {pid} 存活，但 {addr}/admin/config 未在 400ms 内返回 200"),
        );
    }
    (true, String::new())
}

/// 把探活失败原因追加进网关日志——和 gateway 自己的输出同一个文件，排查时
/// 两边的记录按时间排在一起，能直接看出「是因为探活失败才又拉起了一个」。
fn log_probe_failure(app: &AppHandle, why: &str) {
    let Ok(dir) = app_dir(app) else {
        return;
    };
    let stamp = chrono_like_now();
    if let Ok(mut f) = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(dir.join("freetokens.log"))
    {
        let _ = writeln!(f, "{stamp} [copher] 复用旧网关失败：{why}，重新拉起");
    }
}

/// 网关日志里的时间戳是 Go 的 `2006/01/02 15:04:05`，这里对齐同一种写法，
/// 免得排查时两种格式混在一列里。取不到系统时间就退化成空串，不为此报错。
fn chrono_like_now() -> String {
    use std::time::{SystemTime, UNIX_EPOCH};
    let Ok(d) = SystemTime::now().duration_since(UNIX_EPOCH) else {
        return String::new();
    };
    let secs = d.as_secs() as i64 + local_offset_secs();
    // 网关那几行是本地时间，这一行若写 UTC 会与相邻行差 8 小时，排查时
    // 时间线对不上（实测出现过 13:44 的拉起跟着一行 05:44 的失败）。
    let (y, mo, da, h, mi, s) = civil_from_unix(secs);
    format!("{y:04}/{mo:02}/{da:02} {h:02}:{mi:02}:{s:02}")
}

/// 本地时区相对 UTC 的偏移（秒），含夏令时。用 libc 的 `localtime_r` 取，
/// 免得为一个日志时间戳拖一个时区库进来；取不到就按 UTC 处理。
fn local_offset_secs() -> i64 {
    #[cfg(unix)]
    unsafe {
        let now = libc::time(std::ptr::null_mut());
        let mut tm: libc::tm = std::mem::zeroed();
        if libc::localtime_r(&now, &mut tm).is_null() {
            return 0;
        }
        tm.tm_gmtoff as i64
    }
    #[cfg(not(unix))]
    {
        0
    }
}

/// 公历换算（Howard Hinnant 的 civil_from_days），避免为一个时间戳引入依赖。
fn civil_from_unix(secs: i64) -> (i64, u32, u32, u32, u32, u32) {
    let days = secs.div_euclid(86_400);
    let rem = secs.rem_euclid(86_400);
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1_460 + doe / 36_524 - doe / 146_096) / 365;
    let y = yoe + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = (doy - (153 * mp + 2) / 5 + 1) as u32;
    let m = if mp < 10 { mp + 3 } else { mp - 9 } as u32;
    let year = if m <= 2 { y + 1 } else { y };
    (
        year,
        m,
        d,
        (rem / 3_600) as u32,
        ((rem % 3_600) / 60) as u32,
        (rem % 60) as u32,
    )
}

#[derive(Clone, Serialize)]
struct LogPayload {
    stream: &'static str,
    line: String,
}

#[tauri::command]
pub fn freetokens_admin_token(app: AppHandle, state: State<'_, FreeTokens>) -> String {
    ensure_token(&app, &state).unwrap_or_else(|_| state.token.lock().unwrap().clone())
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

// macOS: 交给 launchd 托管网关。fork/setsid 不可靠——中间进程 setsid 后 PPID 仍是
// Copher，Copher 退出（尤其 Dock 强制退出）时它被 reparent 给 launchd 并进 host
// teardown 名单，连带孙进程和网关一起被清掉。实测每次重启 Copher，pid 文件里的旧
// PID 全部不存在，正是这个原因。launchd 直接 KeepAlive 的服务不受宿主退出影响。
#[cfg(target_os = "macos")]
const LAUNCHD_LABEL: &str = "dev.copher.freetokens";

#[cfg(target_os = "macos")]
fn launchd_uid() -> String {
    std::process::Command::new("id")
        .arg("-u")
        .output()
        .ok()
        .and_then(|o| String::from_utf8(o.stdout).ok())
        .map(|s| s.trim().to_string())
        .unwrap_or_else(|| "501".to_string())
}

#[cfg(target_os = "macos")]
fn launchd_plist_path() -> Result<PathBuf, String> {
    let home = std::env::var("HOME").map_err(|_| "读不到 HOME".to_string())?;
    Ok(PathBuf::from(home)
        .join("Library/LaunchAgents")
        .join(format!("{LAUNCHD_LABEL}.plist")))
}

#[cfg(target_os = "macos")]
fn xml_escape(s: &str) -> String {
    s.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('"', "&quot;")
}

#[cfg(target_os = "macos")]
fn spawn_via_launchd(program: &Path, cfg: &Path, token: &str, log: &Path) -> Result<u32, String> {
    let session = format!("gui/{}", launchd_uid());
    let unit = format!("{session}/{LAUNCHD_LABEL}");
    // plist 可能因 token/路径变化而更新；先卸载旧服务再重新 bootstrap。
    // 注意：只有网关确实没在跑（spawn 前面的探活都失败）才会走到这里，所以
    // 这次卸载不会打断一个健康网关。
    let _ = std::process::Command::new("launchctl")
        .args(["bootout", &unit])
        .output();
    let body = format!(
        r#"<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>{label}</string>
<key>ProgramArguments</key><array>
<string>{program}</string><string>serve</string><string>-config</string><string>{cfg}</string>
</array>
<key>EnvironmentVariables</key><dict><key>FREETOKENS_ADMIN_TOKEN</key><string>{token}</string></dict>
<key>StandardOutPath</key><string>{log}</string>
<key>StandardErrorPath</key><string>{log}</string>
<key>KeepAlive</key><true/>
<key>RunAtLoad</key><true/>
</dict></plist>
"#,
        label = LAUNCHD_LABEL,
        program = xml_escape(&program.to_string_lossy()),
        cfg = xml_escape(&cfg.to_string_lossy()),
        token = xml_escape(token),
        log = xml_escape(&log.to_string_lossy()),
    );
    let plist = launchd_plist_path()?;
    std::fs::write(&plist, body).map_err(|e| format!("写 LaunchAgent plist 失败: {e}"))?;
    let out = std::process::Command::new("launchctl")
        .args(["bootstrap", &session, &plist.to_string_lossy().to_string()])
        .output()
        .map_err(|e| format!("launchctl bootstrap 失败: {e}"))?;
    if !out.status.success() {
        return Err(format!(
            "launchctl bootstrap 失败: {}",
            String::from_utf8_lossy(&out.stderr).trim()
        ));
    }
    // 从 launchctl print 读托管进程的 PID 写进 pid 文件（前端状态与旧判据用）。
    for _ in 0..30 {
        if let Ok(o) = std::process::Command::new("launchctl")
            .args(["print", &unit])
            .output()
        {
            let text = String::from_utf8_lossy(&o.stdout);
            if let Some(pid) = text.lines().find_map(|l| {
                l.trim()
                    .strip_prefix("pid = ")
                    .and_then(|v| v.parse::<u32>().ok())
            }) {
                return Ok(pid);
            }
        }
        std::thread::sleep(Duration::from_millis(100));
    }
    Err("launchd 已加载但读不到网关 PID".to_string())
}

pub fn spawn(app: &AppHandle) -> Result<(), String> {
    let state = app.state::<FreeTokens>();
    let cfg = ensure_config(app)?;
    let token = ensure_token(app, &state)?;
    // 常驻后台：若上一次拉起的 gateway 还活着且认我们的 token，就直接复用，
    // 不重复 spawn，也就不会每次 Copher 启停都去请求 workbuddy 等上游。
    //
    // 复用判据不能只看 PID 文件：用户反馈每次重启 Copher 都会重启 freetokens，
    // 日志里是「旧网关进程 XXXX 已不在」——PID 文件可能过期、被别的实例覆盖，
    // 甚至进程还活着但 PID 对不上。这里改成先按「端口 + token」探活：只要网关
    // 正在用我们的 admin token 应答 /admin/config，就认定服务正常，直接复用，
    // 不碰它的进程、也不重写 PID 文件（它的时间保持固定）。只有端口上确实没有
    // 健康网关时才回退到旧的 PID 判据，并按需 spawn。
    let addr = listen_addr(app);
    if admin_ok(&addr, &token, "/admin/config") {
        // 网关健康且认我们的 token：不管 PID 文件写的是谁，都直接复用，
        // 不重启服务、也不重写 PID 文件（用户说它的时间固定，就让它保持固定）。
        return Ok(());
    }
    if gateway_alive(app) {
        return Ok(());
    }
    let my_epoch = {
        let mut e = state.epoch.lock().unwrap();
        *e += 1;
        *e
    };
    // 用真正脱离父进程的裸进程启动 gateway：shell() 的 sidecar 会把子进程的
    // stdout/stderr 接到 pipe，Copher 退出后 pipe 读端关闭，gateway 一写日志就
    // 收到 SIGPIPE 而死，于是每次重启 Copher 都探活失败、反复重新拉起（还会
    // 重复请求上游）。setsid + stdout/stderr 重定向到日志文件后，gateway 与
    // Copher 的生命周期彻底解耦，日志文件继续喂给前端的 freetokens://log。
    let log = app_dir(app)?.join("freetokens.log");
    let sidecar = sidecar_path()?;
    #[cfg(target_os = "macos")]
    let pid = spawn_via_launchd(&sidecar, &cfg, &token, &log)?;
    #[cfg(not(target_os = "macos"))]
    let pid = spawn_detached(&sidecar, &cfg, &token, &log)?;
    // 写 PID 前先确认它真的活着：spawn 成功只表示 fork 成功，配置错、端口被占
    // 时进程会立刻退出，留下一个死 PID 会让下次启动的探活一直失败。
    std::thread::sleep(Duration::from_millis(150));
    if !process_alive(pid) {
        let _ = app.emit("freetokens://down", Option::<i32>::None);
        // 旧 PID 文件此时指向的是一个死进程（它正是这次拉起的原因）。留着它，下一次
        // 探活还会拿同一个旧 PID 报「进程 XXXX 已不在」，看起来像网关进程还残留着。
        // 清掉，失败原因就只落在本次启动上。
        if let Ok(p) = pid_path(app) {
            let _ = std::fs::remove_file(p);
        }
        return Err(format!("freetokens 启动后立刻退出，详见 {}", log.display()));
    }
    let _ = std::fs::write(pid_path(app)?, pid.to_string());

    // tail 日志文件，维持既有的 freetokens://log 事件；进程退出由 shutdown 主动发。
    // 起点用 spawn 前的文件长度：这样只推送本次运行新写的内容，也不会漏掉
    // 进程启动后、tail 线程起来前那一小段。
    let start = std::fs::metadata(&log).map(|m| m.len()).unwrap_or(0);
    let app2 = app.clone();
    std::thread::spawn(move || tail_log(&app2, log, start, my_epoch));
    Ok(())
}

/// sidecar 的实际路径：与 tauri-plugin-shell 的 relative_command_path 一致
/// （可执行文件同目录下的 freetokens-<rust target triple>）。
fn sidecar_path() -> Result<PathBuf, String> {
    let exe = std::env::current_exe().map_err(|e| e.to_string())?;
    let dir = exe.parent().ok_or("无法定位可执行文件目录")?;
    // tauri 打包后 sidecar 被重命名成 `freetokens`（无 triple 后缀）；dev 模式
    // 下才是 `freetokens-<triple>`。两种都认，先找打包后的名字。
    let direct = dir.join(if cfg!(windows) {
        "freetokens.exe"
    } else {
        "freetokens"
    });
    if direct.exists() {
        return Ok(direct);
    }
    let found = std::fs::read_dir(dir)
        .map_err(|e| e.to_string())?
        .filter_map(|e| e.ok().map(|e| e.path()))
        .find(|p| {
            p.file_name()
                .and_then(|n| n.to_str())
                .is_some_and(|n| n.starts_with("freetokens-"))
        });
    found.ok_or_else(|| format!("找不到 freetokens sidecar: {}", dir.display()))
}

/// Launch the gateway as a session leader with stdio detached from Copher, so it
/// survives Copher's exit. Returns the child PID for the PID file / liveness probe.
/// macOS 上改用 launchd 托管（见 spawn_via_launchd），只有其它平台走这里。
#[cfg(not(target_os = "macos"))]
fn spawn_detached(program: &Path, cfg: &Path, token: &str, log: &Path) -> Result<u32, String> {
    // 日志是追加写的，别让它无限长：超过 5MB 就挪成 .1（只留一份历史即可，
    // 这里是排查用的流水，不是审计数据）。
    const MAX_LOG: u64 = 5 * 1024 * 1024;
    if std::fs::metadata(log).is_ok_and(|m| m.len() > MAX_LOG) {
        let _ = std::fs::rename(log, log.with_extension("log.1"));
    }
    let out = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(log)
        .map_err(|e| format!("打开 freetokens 日志失败: {e}"))?;
    let err = out
        .try_clone()
        .map_err(|e| format!("克隆 freetokens 日志句柄失败: {e}"))?;
    // fd 数值要在 Stdio::from(out) move 掉句柄之前取：孙进程 dup2 的就是这两个
    // fd（move 只动 Rust 句柄，内核 fd 仍然有效）。unix 分支要用它们，非 unix
    // 分支无害地多取一次。
    #[cfg(unix)]
    let (log_fd, err_fd) = {
        use std::os::unix::io::AsRawFd;
        (out.as_raw_fd(), err.as_raw_fd())
    };
    let mut cmd = std::process::Command::new(program);
    cmd.args(["serve", "-config", &cfg.to_string_lossy()])
        .env("FREETOKENS_ADMIN_TOKEN", token)
        .stdin(Stdio::null())
        .stdout(Stdio::from(out))
        .stderr(Stdio::from(err));
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        const DETACHED_PROCESS: u32 = 0x00000008;
        const CREATE_NEW_PROCESS_GROUP: u32 = 0x00000200;
        cmd.creation_flags(DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP);
    }

    // macOS/Linux：双重 fork，让网关的父进程链里有一个不随 Copher 死的进程。
    //
    // 历史（判据每次都看错，记录下来免得再走回头路）：
    // 1. pre_exec 里 setsid()：PPID 仍挂 Copher，以为没脱离 —— 错，PPID 不变是
    //    fork 的正常现象，setsid 已经改了 PGID。
    // 2. `sh -c '... &'`：PPID=1，但 PGID 仍是 Copher 的进程组，Dock 强制退出按
    //    进程组清理，网关被带走。
    // 3. pre_exec 里 setsid() 直接 spawn：PGID 已是自己，Cmd+Q 正常退出后网关确实
    //    活下来并被复用 —— 但 Dock「强制退出」后网关仍在 21ms 内死亡。查系统日志：
    //    Copher 被 SIGKILL 后 launchd 做 host teardown，把「reparent 到 launchd 名下
    //    的进程」当宿主退出的服务清掉。网关 PPID=1 恰恰让它进了这份名单 ——
    //    PPID=1 不是「脱离了」，是「被 launchd 收养」，收养反而是死亡原因。
    //
    // 所以这里双重 fork：Copher fork 中间进程，中间进程 setsid 后 fork 孙进程，
    // 孙进程再 exec 网关。进程链是 Copher → 中间进程 → 孙进程 → 网关，中间进程
    // 和孙进程都只 wait 不干别的。Copher 被强杀时中间进程（PGID 独立）活着，孙进程
    // 和网关的父进程链不断，永远不会被 reparent 到 launchd，teardown 波及不到。
    // 代价是常驻两个轻量进程（各等一个 waitpid），换来网关真正活过强制退出。
    //
    // 安全约束：fork 之后到 exec 之间只有 async-signal-safe 的 libc 调用
    // （getpid/write/close/execve/_exit）。std::process::Command 会在孙进程里碰
    // Rust 分配器，而 Copher 是多线程进程，fork 时 malloc 锁可能已被别的线程持有，
    // 那是经典死锁。所以 fd 重定向、setenv、argv 拼装全部在 fork 前的 Copher 里做。
    #[cfg(unix)]
    {
        // argv/env 在这里拼。孙进程 fork 后只做 async-signal-safe 的 libc 调用
        // （dup2/close/fork/execve/write/waitpid/_exit），不碰 Rust 分配器 ——
        // Copher 是多线程进程，fork 时 malloc 锁可能已被别的线程持有，孙进程里
        // format!/CString 会死锁。
        let args: Vec<String> = [
            "serve".to_string(),
            "-config".to_string(),
            cfg.to_string_lossy().into_owned(),
        ]
        .into_iter()
        .collect();
        let arg0_c = std::ffi::CString::new(program.to_string_lossy().into_owned())
            .map_err(|e| format!("网关路径含非法字符: {e}"))?;
        // argv 里的 CString 必须由这里一直持有到 fork 之后：孙进程 execve 时还要读它们。
        // 早先的写法是在 map 闭包里现场 CString::new(...).map(|s| s.as_ptr())，指针拿到
        // 的同时 CString 已经被释放，argv 指向的是一块随时可能被后续分配覆盖的堆内存。
        // serve 能不能起来全看运气 —— 日志里那次「没给命令 → 打印 usage 立刻退出」就是
        // 指针被回收后读成空串/乱码导致的，于是 pid 文件一直是旧值、页面一直显示网关未运行。
        let args_c: Vec<std::ffi::CString> = args
            .iter()
            .map(|a| std::ffi::CString::new(a.as_str()))
            .collect::<Result<Vec<_>, _>>()
            .map_err(|e| format!("网关参数含非法字符: {e}"))?;
        let argv: Vec<*const libc::c_char> = std::iter::once(arg0_c.as_ptr())
            .chain(args_c.iter().map(|c| c.as_ptr()))
            .chain(std::iter::once(std::ptr::null()))
            .collect();
        // env 也在 fork 前拼好：孙进程 fork 后只做 async-signal-safe 的 libc
        // 调用，不碰 Rust 分配器。
        let env_c = std::ffi::CString::new(format!("FREETOKENS_ADMIN_TOKEN={}", token))
            .map_err(|e| format!("admin token 含非法字符: {e}"))?;

        // 孙进程 spawn 网关后把网关 pid 经管道回传：双重 fork 后 Copher 拿不到
        // 网关 pid，只能让孙进程写出来。
        let mut pid_buf = [0u8; 4];
        let mut fds = [0i32; 2];
        if unsafe { libc::pipe(fds.as_mut_ptr()) } != 0 {
            return Err(format!(
                "创建 pid 管道失败: {}",
                std::io::Error::last_os_error()
            ));
        }
        let (pr, pw) = (fds[0], fds[1]);
        match unsafe { libc::fork() } {
            0 => {
                // 中间进程：只 setsid + fork 孙进程 + 等孙进程，全程 libc。
                unsafe {
                    libc::close(pr);
                    if libc::setsid() == -1 {
                        libc::_exit(1);
                    }
                    match libc::fork() {
                        0 => {
                            // 孙进程：dup2 日志 fd、fork 网关进程、回传网关 pid、
                            // 等网关退出。全是 syscall，不碰分配器。
                            libc::dup2(log_fd, 1);
                            libc::dup2(err_fd, 2);
                            libc::close(log_fd);
                            libc::close(err_fd);
                            libc::close(0);
                            let envp = [env_c.as_ptr(), std::ptr::null()];
                            let gateway_pid = match unsafe { libc::fork() } {
                                0 => {
                                    libc::execve(arg0_c.as_ptr(), argv.as_ptr(), envp.as_ptr());
                                    libc::_exit(127);
                                }
                                pid => pid as u32,
                            };
                            let _ = libc::write(
                                pw as libc::c_int,
                                gateway_pid.to_ne_bytes().as_ptr() as *const libc::c_void,
                                4,
                            );
                            let _ = libc::close(pw);
                            libc::waitpid(gateway_pid as libc::pid_t, std::ptr::null_mut(), 0);
                            libc::_exit(0);
                        }
                        _ => {
                            // 中间进程：等孙进程退出后自己退出，网关的孤儿状态由
                            // 它兜住（孙进程活多久中间进程活多久）。
                            libc::close(pw);
                            let mut status: i32 = 0;
                            libc::waitpid(-1, &mut status, 0);
                            libc::_exit(0);
                        }
                    }
                }
            }
            child => {
                // Copher：读孙进程回传的网关 pid，回收中间进程放线程 —— spawn
                // 不能阻塞到网关退出，否则主线程会卡死。
                unsafe {
                    libc::close(pw);
                    let n = libc::read(
                        pr as libc::c_int,
                        pid_buf.as_mut_ptr() as *mut libc::c_void,
                        pid_buf.len(),
                    );
                    libc::close(pr);
                    if n != pid_buf.len() as isize {
                        libc::waitpid(child, std::ptr::null_mut(), 0);
                        return Err("启动 freetokens 失败：孙进程没有回传网关 pid".to_string());
                    }
                }
                let pid = u32::from_ne_bytes(pid_buf);
                if pid == 0 {
                    return Err("启动 freetokens 失败：孙进程回传了空 pid".to_string());
                }
                let child = child;
                std::thread::spawn(move || unsafe {
                    libc::waitpid(child, std::ptr::null_mut(), 0);
                });
                return Ok(pid);
            }
        }
    }

    #[cfg(not(unix))]
    {
        let child = cmd
            .spawn()
            .map_err(|e| format!("启动 freetokens 失败: {e}"))?;
        Ok(child.id())
    }
}

/// Follow the gateway's log file and emit the same events the piped sidecar used to.
fn tail_log(app: &AppHandle, log: PathBuf, start: u64, epoch: u64) {
    use std::io::{BufRead, BufReader, Seek, SeekFrom};
    // 从 spawn 前记录的位置开始：这个日志是「每次启动追加」的，从 0 开始会把
    // 上一次运行的整段历史重放给前端，用户以为网关刚又跑了一遍。
    let mut pos = start;
    loop {
        if let Ok(mut f) = std::fs::File::open(&log) {
            // 文件被截断/轮转时 pos 会超过实际长度，回退到开头。
            let len = f.metadata().map(|m| m.len()).unwrap_or(0);
            if pos > len {
                pos = 0;
            }
            let _ = f.seek(SeekFrom::Start(pos));
            let mut reader = BufReader::new(f);
            let mut line = String::new();
            loop {
                line.clear();
                match reader.read_line(&mut line) {
                    Ok(0) => break,
                    Ok(n) => {
                        pos += n as u64;
                        let text = line.trim_end_matches(['\r', '\n']).to_string();
                        if !text.is_empty() {
                            let _ = app.emit(
                                "freetokens://log",
                                LogPayload {
                                    stream: "out",
                                    line: text,
                                },
                            );
                        }
                    }
                    Err(_) => break,
                }
            }
        }
        // 进程一旦不在了就停 tail：避免无限轮询日志文件。
        let st = app.state::<FreeTokens>();
        let alive = *st.epoch.lock().unwrap() == epoch;
        if !alive {
            break;
        }
        std::thread::sleep(Duration::from_millis(400));
        let path = match pid_path(app) {
            Ok(p) => p,
            Err(_) => break,
        };
        let pid = std::fs::read_to_string(path)
            .ok()
            .and_then(|s| s.trim().parse::<u32>().ok())
            .unwrap_or(0);
        if !process_alive(pid) {
            let _ = app.emit("freetokens://down", Option::<i32>::None);
            break;
        }
    }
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
    let token = state.token.lock().unwrap().clone();
    let addr = listen_addr(app);
    let pid = pid_path(app)
        .ok()
        .and_then(|p| std::fs::read_to_string(p).ok())
        .and_then(|s| s.trim().parse::<u32>().ok())
        .unwrap_or(0);
    // launchd 托管时先卸载服务，否则 KeepAlive 会在网关退出后立刻把它拉回来。
    #[cfg(target_os = "macos")]
    {
        let session = format!("gui/{}", launchd_uid());
        let _ = std::process::Command::new("launchctl")
            .args(["bootout", &format!("{session}/{LAUNCHD_LABEL}")])
            .output();
    }
    let _ = post_shutdown(&addr, &token);
    // 网关是脱离 Copher 的独立进程，只能靠 /admin/shutdown 让它自己退；这里轮询
    // 等它真的消失再把 PID 文件删掉。先删文件后确认的写法会在 gateway 没退干净时
    // 留下一半状态——下次启动读不到 PID，会再拉起一个抢同一个端口。
    for _ in 0..20 {
        if !process_alive(pid) {
            break;
        }
        std::thread::sleep(Duration::from_millis(100));
    }
    // epoch 递增让上一轮 tail_log 线程停下。
    {
        let mut e = state.epoch.lock().unwrap();
        *e += 1;
    }
    if !process_alive(pid) {
        if let Ok(path) = pid_path(app) {
            let _ = std::fs::remove_file(path);
        }
    }
    let _ = app.emit("freetokens://down", Option::<i32>::None);
}

#[tauri::command]
pub fn freetokens_restart(app: AppHandle) -> Result<(), String> {
    shutdown(&app);
    spawn(&app)
}

/// Status for the page's manual start/stop control.
#[tauri::command]
pub fn freetokens_status(app: AppHandle) -> bool {
    gateway_alive(&app)
}

#[tauri::command]
pub fn freetokens_start(app: AppHandle) -> Result<(), String> {
    spawn(&app)
}

#[tauri::command]
pub fn freetokens_stop(app: AppHandle) -> Result<(), String> {
    shutdown(&app);
    Ok(())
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
