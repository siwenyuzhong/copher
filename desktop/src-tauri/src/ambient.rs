//! 唤醒模式的窗口形态与全局快捷键。
//!
//! 唤醒模式不改会话逻辑（那是 Go sidecar 的事）。按下快捷键时不再恢复 1240×820
//! 的主窗口：主窗口留在托盘里，另开一个透明、无边框、置顶的小窗（wake），里面
//! 只有一个输入框。这样唤醒时屏幕上不会出现应用窗口的模糊背景，也不会有整页
//! 切换带来的卡顿。任务完成后弹一个顶部居中的透明通知窗（notifier）。

use std::collections::{HashSet, VecDeque};
use std::io::{Read, Write};
use std::net::{SocketAddr, TcpStream};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use serde::Deserialize;
use serde_json::json;
use tauri::{
    window::Color, AppHandle, Listener, Manager, PhysicalPosition, PhysicalSize, WebviewUrl,
    WebviewWindow, WebviewWindowBuilder,
};
use tauri_plugin_global_shortcut::{Code, GlobalShortcutExt, Modifiers, ShortcutState};

use crate::settings::{self, Settings, WindowPosition};

/// 关掉 App Nap。
///
/// 这是一个常驻托盘的 agent 客户端：窗口随时会被快捷键或托盘叫回前台，后台还跑着
/// agent 任务。系统一旦把它当成"后台应用"降频（App Nap），计时器被合并到秒级、
/// 网络与 CPU 一起被压后，表现出来就是"点一下要好几秒才出内容"——而重启应用立刻
/// 就又快了。桌面壳省那点电没有意义，要的是随时秒回。
#[cfg(target_os = "macos")]
pub fn begin_no_nap() {
    use objc2_foundation::{NSActivityOptions, NSProcessInfo, NSString};
    let info = NSProcessInfo::processInfo();
    let reason = NSString::from_str(
        "Copher stays in the tray: it is brought back to the foreground at any moment and keeps agent tasks running in the background",
    );
    let token = info.beginActivityWithOptions_reason(
        NSActivityOptions::UserInitiatedAllowingIdleSystemSleep,
        &reason,
    );
    // 进程活着就一直持有（不 end）：这里本来就不打算把 App Nap 还回去。
    std::mem::forget(token);
}

#[cfg(not(target_os = "macos"))]
pub fn begin_no_nap() {}

/// 普通窗口的最小尺寸（保留给手动恢复主窗口时用）。
const MIN_W: f64 = 760.0;
const MIN_H: f64 = 480.0;

/// 唤醒输入框窗口：顶部居中的一条玻璃命令栏。尺寸和 web 侧 .wake-shell 一致，
/// 让玻璃卡片正好铺满整个透明窗口，外面不再露第二层面板。
const WAKE_W: f64 = 520.0;
const WAKE_H: f64 = 72.0;
const WAKE_REPORT_H: f64 = 420.0;
/// 任务完成通知窗口：四角椭圆的玻璃卡片，从屏幕顶部中间垂下来。
const NOTIFY_W: f64 = 420.0;
const NOTIFY_H: f64 = 78.0;
/// 任务中心：刘海通知点「查看全部」后打开，列出所有唤醒任务的结果摘要。
const TASKS_W: f64 = 520.0;
const TASKS_H: f64 = 420.0;

static LAST_POSITION_SAVE: Mutex<Option<(String, Instant)>> = Mutex::new(None);

fn default_float_y(label: &str) -> f64 {
    match label {
        "notifier" => 12.0,
        "ambient-tasks" => 116.0,
        _ => 92.0,
    }
}

/// 唤醒窗与通知窗要用的 sidecar 地址（含 token fragment）。token 不能从主窗口的
/// 当前 URL 取：页面加载后会用 replaceState 抹掉 fragment，只剩下一个没凭据的地址。
/// 壳的 Server 状态里始终留着本轮跑起来的 `(port, token)`，从这里取才可靠。
fn page_url(app: &AppHandle) -> Result<String, String> {
    use crate::server::Server;
    let (port, token) = app
        .state::<Server>()
        .served_address()
        .ok_or_else(|| "sidecar address unavailable".to_string())?;
    Ok(format!(
        "http://127.0.0.1:{}/#token={}",
        port,
        percent_encode(&token)
    ))
}

fn fetch_watchdog_report(app: &AppHandle) -> Result<WatchdogReport, String> {
    use crate::server::Server;
    let (port, token) = app
        .state::<Server>()
        .served_address()
        .ok_or_else(|| "sidecar address unavailable".to_string())?;
    let addr = SocketAddr::from(([127, 0, 0, 1], port));
    let mut stream =
        TcpStream::connect_timeout(&addr, Duration::from_millis(500)).map_err(|e| e.to_string())?;
    stream
        .set_read_timeout(Some(Duration::from_secs(2)))
        .map_err(|e| e.to_string())?;
    stream
        .set_write_timeout(Some(Duration::from_secs(2)))
        .map_err(|e| e.to_string())?;
    let request = format!(
        "GET /api/ambient/wakewatchdog?done=1&brief=1 HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nAuthorization: Bearer {token}\r\nAccept: application/json\r\nConnection: close\r\n\r\n"
    );
    stream
        .write_all(request.as_bytes())
        .map_err(|e| e.to_string())?;
    let mut response = Vec::new();
    stream
        .take(16 * 1024 * 1024)
        .read_to_end(&mut response)
        .map_err(|e| e.to_string())?;
    parse_watchdog_response(&response)
}

fn decode_chunked(body: &[u8]) -> Result<Vec<u8>, String> {
    let mut out = Vec::new();
    let mut rest = body;
    loop {
        let line_end = rest
            .windows(2)
            .position(|w| w == b"\r\n")
            .ok_or_else(|| "malformed chunk size".to_string())?;
        let size_text = std::str::from_utf8(&rest[..line_end])
            .map_err(|e| e.to_string())?
            .split(';')
            .next()
            .unwrap_or("")
            .trim();
        let size =
            usize::from_str_radix(size_text, 16).map_err(|e| format!("invalid chunk size: {e}"))?;
        rest = &rest[line_end + 2..];
        if size == 0 {
            return Ok(out);
        }
        let payload_end = size
            .checked_add(2)
            .filter(|end| *end <= rest.len())
            .ok_or_else(|| "truncated chunk".to_string())?;
        if &rest[size..payload_end] != b"\r\n" {
            return Err("chunk is missing its trailing CRLF".to_string());
        }
        out.extend_from_slice(&rest[..size]);
        rest = &rest[payload_end..];
    }
}

fn parse_watchdog_response(response: &[u8]) -> Result<WatchdogReport, String> {
    let split = response
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .ok_or_else(|| "malformed HTTP response".to_string())?;
    let head = std::str::from_utf8(&response[..split]).map_err(|e| e.to_string())?;
    let status = head
        .lines()
        .next()
        .and_then(|line| line.split_whitespace().nth(1))
        .ok_or_else(|| "missing HTTP status".to_string())?;
    if status != "200" {
        return Err(format!("watchdog endpoint returned HTTP {status}"));
    }
    let chunked = head
        .lines()
        .skip(1)
        .filter_map(|line| line.split_once(':'))
        .any(|(name, value)| {
            name.trim().eq_ignore_ascii_case("transfer-encoding")
                && value
                    .split(',')
                    .any(|encoding| encoding.trim().eq_ignore_ascii_case("chunked"))
        });
    let body = &response[split + 4..];
    let decoded;
    let body = if chunked {
        decoded = decode_chunked(body)?;
        decoded.as_slice()
    } else {
        body
    };
    serde_json::from_slice(body).map_err(|e| e.to_string())
}

fn notification_body(task: &WatchdogTask) -> String {
    let overview = if !task.result_brief.trim().is_empty() {
        task.result_brief.trim()
    } else if !task.result.trim().is_empty() {
        task.result.trim()
    } else if !task.input.trim().is_empty() {
        task.input.trim()
    } else if !task.progress.trim().is_empty() {
        task.progress.trim()
    } else {
        "任务已结束"
    };
    let mut out: String = overview.chars().take(120).collect();
    if overview.chars().count() > 120 {
        out.push('…');
    }
    out
}

static WATCHDOG_RUNNING: AtomicBool = AtomicBool::new(false);

pub fn start_watchdog(app: &AppHandle) {
    if WATCHDOG_RUNNING
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return;
    }
    let app = app.clone();
    // 删除任务时 webview 会广播这个事件：把还没弹的那条从队列里摘掉。队列要跨线程
    // 访问，所以用 Arc<Mutex> 包起来；轮询线程每次出队前都会再读一次，删除后就不会弹。
    let notices: Arc<Mutex<VecDeque<(WatchdogTask, bool)>>> = Arc::new(Mutex::new(VecDeque::new()));
    let listener_notices = Arc::clone(&notices);
    let _ = app.listen("ambient://task-deleted", move |event| {
        let id = event.payload().trim_matches('"');
        if let Ok(mut queue) = listener_notices.lock() {
            queue.retain(|(task, _)| task.id != id);
        }
    });
    std::thread::spawn(move || {
        let mut seen = WatchdogSeen::default();
        loop {
            // 桌面通知与任务中心同源（done=1）：wake 任务和 RecordNotice 交上来的
            // 通知都弹。wake 任务曾经被排除在外，因为首次轮询会把全历史当成新完成
            // 重弹一遍；那个问题真正的解法在 WatchdogSeen 的首轮播种，不是靠过滤
            // 掉一整类任务——过滤会让 42 条成功记录在桌面上一条都看不见。
            if let Ok(report) = fetch_watchdog_report(&app) {
                // 用 == "wake" || == "notice" 而不是 != "wake"：字符串比较，mode
                // 缺失时 != "wake" 为真，于是每一条没标 mode 的记录都会被当成可弹的。
                let visible = |task: &WatchdogTask| task.mode == "wake" || task.mode == "notice";
                let mut terminal: Vec<(WatchdogTask, bool)> = report
                    .completed
                    .into_iter()
                    .filter(|t| visible(t))
                    .map(|task| (task, false))
                    .collect();
                terminal.extend(
                    report
                        .failed
                        .into_iter()
                        .filter(|t| visible(t))
                        .map(|task| (task, true)),
                );
                let fresh = seen.fresh(&terminal);
                if !fresh.is_empty() {
                    let _ = tauri::Emitter::emit(&app, "ambient://tasks", "refresh");
                    let mut queue = notices.lock().unwrap_or_else(|e| e.into_inner());
                    for (task, failed) in fresh {
                        let payload = json!({ "taskID": task.id, "status": task.status });
                        let _ = tauri::Emitter::emit(&app, "ambient://watchdog", payload);
                        queue.push_back((task, failed));
                    }
                }
                // 一屏只放一条通知，其余排队。页面自己关闭后才显示下一条，避免同批
                // 终态在同一帧重建窗口，把前几条永久盖掉。
                if app.get_webview_window("notifier").is_none() {
                    let next = notices
                        .lock()
                        .unwrap_or_else(|e| e.into_inner())
                        .pop_front();
                    if let Some((task, failed)) = next {
                        let title = if failed {
                            "后台任务失败"
                        } else {
                            "后台任务完成"
                        };
                        open_notifier(&app, title, &notification_body(&task));
                    }
                }
            }
            std::thread::sleep(Duration::from_secs(2));
        }
    });
}

/// 只编码 fragment 里会破坏 URL 的少量字符；token 是十六进制串，通常原样通过。
fn percent_encode(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                out.push(b as char)
            }
            _ => out.push_str(&format!("%{b:02X}")),
        }
    }
    out
}

/// 注册全局快捷键处理器。
pub fn plugin() -> tauri::plugin::TauriPlugin<tauri::Wry> {
    tauri_plugin_global_shortcut::Builder::new()
        .with_handler(|app, shortcut, event| {
            if event.state != ShortcutState::Pressed {
                return;
            }
            let current = settings::load(app);
            let configured = current.wake_hotkey.as_deref().unwrap_or("");
            if !configured.is_empty() && shortcut == &cfg_shortcut(configured) && current.wake {
                open_wake(app);
            }
        })
        .build()
}

fn cfg_shortcut(s: &str) -> tauri_plugin_global_shortcut::Shortcut {
    s.parse::<tauri_plugin_global_shortcut::Shortcut>()
        .unwrap_or_else(|_| {
            tauri_plugin_global_shortcut::Shortcut::new(Some(Modifiers::empty()), Code::F35)
        })
}

pub fn register_hotkey(app: &AppHandle) {
    let current = settings::load(app);
    if !current.wake {
        return;
    }
    if let Some(key) = current.wake_hotkey.as_deref() {
        if key.trim().is_empty() {
            return;
        }
        if let Err(e) = app.global_shortcut().register(cfg_shortcut(key)) {
            eprintln!("[copher-desktop] 注册唤醒快捷键失败: {e}");
        }
    }
}

pub fn update_hotkey(app: &AppHandle, settings: &Settings) {
    // 只注销上一把快捷键：unregister_all() 会把别的插件/其它入口注册的键一起清掉，
    // 设置开关一开一关就把唤醒键也注销了，之后再按就没反应。
    static REGISTERED: std::sync::Mutex<Option<String>> = std::sync::Mutex::new(None);
    let old = REGISTERED.lock().ok().and_then(|g| g.clone());
    if let Some(ref key) = old {
        let _ = app.global_shortcut().unregister(cfg_shortcut(key));
    }
    *REGISTERED.lock().unwrap() = None;
    if !settings.wake {
        return;
    }
    if let Some(key) = settings.wake_hotkey.as_deref() {
        if key.trim().is_empty() {
            return;
        }
        if let Err(e) = app.global_shortcut().register(cfg_shortcut(key)) {
            eprintln!("[copher-desktop] 注册唤醒快捷键失败: {e}");
        } else {
            *REGISTERED.lock().unwrap() = Some(key.to_string());
        }
    }
}

/// 把浮窗的原生图层裁成圆角。WKWebView 的 under-page 背景即便设了透明，四角
/// 在部分 macOS 版本上仍会透出不透明的白色方块（用户截图里的白角）；CSS 的
/// border-radius 只裁内容、裁不到 webview 的原生层。这里直接给 contentView 的
/// layer 设圆角 + masksToBounds，从根上让四角变成真正的圆角。
#[cfg(target_os = "macos")]
fn clip_window_corners(window: &WebviewWindow, radius: f64) {
    use objc2::rc::Retained;
    use objc2_app_kit::NSView;

    unsafe {
        let Ok(handle) = window.ns_window() else {
            return;
        };
        let ns_window: *mut objc2::runtime::AnyObject = handle as *mut objc2::runtime::AnyObject;
        let ns_window = &*ns_window;
        // NSWindow.contentView 是 objc2-app-kit 的方法；用 msg_send 取，避免
        // 为了一个 getter 去启用 NSWindow 的完整 feature 集。
        let view: Option<Retained<NSView>> = objc2::msg_send![ns_window, contentView];
        let Some(view) = view else {
            return;
        };
        view.setWantsLayer(true);
        if let Some(layer) = view.layer() {
            layer.setCornerRadius(radius);
            layer.setMasksToBounds(true);
        }
    }
}

#[cfg(not(target_os = "macos"))]
fn clip_window_corners(_window: &WebviewWindow, _radius: f64) {}

/// 让整个原生窗口（含 webview 的白底）一起平滑改透明度。
/// 退场时用动画把 alpha 降到 0，卡片和白底同步消失，就不会出现「内容先缩没、
/// 白色底框还留着」的割裂。复用窗口（wake）在 hide 前必须恢复 alpha=1。
#[cfg(target_os = "macos")]
fn animate_window_alpha(window: &WebviewWindow, to: f64, duration_secs: f64) {
    use objc2::runtime::AnyObject;
    use objc2_app_kit::{NSAnimatablePropertyContainer, NSAnimationContext, NSWindow};

    unsafe {
        let Ok(handle) = window.ns_window() else {
            return;
        };
        let ns_window: &NSWindow = &*(handle as *const AnyObject as *const NSWindow);
        let ctx = NSAnimationContext::currentContext();
        ctx.setDuration(duration_secs);
        // animator() 代理让 setAlphaValue 走动画而不是瞬间跳变。
        ns_window.animator().setAlphaValue(to);
    }
}

#[cfg(not(target_os = "macos"))]
fn animate_window_alpha(_window: &WebviewWindow, _to: f64, _duration_secs: f64) {}

/// 瞬时改透明度（不走 animator）。复位 alpha 只该是「下一帧就是对的」，
/// 交给动画系统反而会排进一次 CA 提交，在 hide 生效前露一帧不透明卡片。
#[cfg(target_os = "macos")]
fn set_window_alpha(window: &WebviewWindow, value: f64) {
    use objc2::runtime::AnyObject;
    use objc2_app_kit::NSWindow;

    unsafe {
        let Ok(handle) = window.ns_window() else {
            return;
        };
        let ns_window: &NSWindow = &*(handle as *const AnyObject as *const NSWindow);
        ns_window.setAlphaValue(value);
    }
}

#[cfg(not(target_os = "macos"))]
fn set_window_alpha(_window: &WebviewWindow, _value: f64) {}

/// 退场时长（秒）：和 web 侧 CSS 的退场动画对齐。窗口淡出与内容动画同时播，
/// 用户看到的是整块浮窗一起淡走，而不是内容缩没后剩一个白框。
const DISMISS_SEC: f64 = 0.26;

/// 唤醒窗正在退场的标记。淡出有 ~320ms 延迟，期间用户可能再次按快捷键；
/// 这时要取消待执行的 hide，并把 alpha 复位，否则刚唤醒的窗会被旧线程藏掉。
static WAKE_DISMISSING: AtomicBool = AtomicBool::new(false);

#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
struct WatchdogTask {
    id: String,
    #[serde(default)]
    mode: String,
    #[serde(default)]
    input: String,
    #[serde(default)]
    status: String,
    #[serde(default)]
    progress: String,
    #[serde(default)]
    result: String,
    #[serde(default)]
    result_brief: String,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
struct WatchdogReport {
    #[serde(default)]
    running: Vec<WatchdogTask>,
    #[serde(default)]
    completed: Vec<WatchdogTask>,
    #[serde(default)]
    failed: Vec<WatchdogTask>,
}

#[derive(Default)]
struct WatchdogSeen {
    seeded: bool,
    terminal: HashSet<String>,
}

impl WatchdogSeen {
    fn fresh(&mut self, tasks: &[(WatchdogTask, bool)]) -> Vec<(WatchdogTask, bool)> {
        if !self.seeded {
            // 首轮静默播种：全历史都算「已经见过」。应用一打开就连弹三条旧任务，
            // 人根本分不清哪些是新完成的；历史统一到侧栏/任务中心里看。
            self.seeded = true;
            for (task, _) in tasks {
                self.terminal.insert(format!("{}:{}", task.id, task.status));
            }
            return Vec::new();
        }
        tasks
            .iter()
            .filter(|(task, _)| self.terminal.insert(format!("{}:{}", task.id, task.status)))
            .map(|(task, failed)| (task.clone(), *failed))
            .collect()
    }
}

fn monitor_contains(monitor: &tauri::window::Monitor, position: PhysicalPosition<i32>) -> bool {
    let origin = monitor.position();
    let size = monitor.size();
    position.x >= origin.x
        && position.y >= origin.y
        && position.x < origin.x + size.width as i32
        && position.y < origin.y + size.height as i32
}

fn clamp_to_monitor(
    position: PhysicalPosition<i32>,
    origin: PhysicalPosition<i32>,
    monitor_size: PhysicalSize<u32>,
    window_size: PhysicalSize<u32>,
) -> PhysicalPosition<i32> {
    let max_x = origin.x + monitor_size.width.saturating_sub(window_size.width) as i32;
    let max_y = origin.y + monitor_size.height.saturating_sub(window_size.height) as i32;
    PhysicalPosition::new(
        position.x.clamp(origin.x, max_x.max(origin.x)),
        position.y.clamp(origin.y, max_y.max(origin.y)),
    )
}

/// 在屏幕顶部中间创建一个透明、无边框、置顶的小窗。
///
/// `visible=false` 用来预热：窗口和页面先建好、藏在后台，等快捷键按下时只做 show，
/// 省掉新建 webview + 加载 Next 页面的一两秒延迟。
fn floating_window(
    app: &AppHandle,
    label: &str,
    url: &str,
    width: f64,
    height: f64,
    visible: bool,
) -> Result<WebviewWindow, String> {
    if let Some(existing) = app.get_webview_window(label) {
        if visible {
            let _ = existing.show();
            let _ = existing.set_focus();
        }
        return Ok(existing);
    }
    // 保留主窗口 URL 上的 #token=[redacted assigned secret]（同源 token），只改 query 里的页面标记。
    // 页面标记用短名（wake/notifier/tasks）：page.tsx 的白名单按它识别浮窗类型，
    // 不能直接用窗口 label（ambient-tasks 会被当成主应用挂进小窗，浮窗就关不掉了）。
    let page_marker = if label == "ambient-tasks" {
        "tasks"
    } else {
        label
    };
    let mut parsed: tauri::Url = match url.parse() {
        Ok(parsed) => parsed,
        Err(e) => return Err(format!("invalid wake page url: {e}")),
    };
    parsed
        .query_pairs_mut()
        .append_pair("ambient", page_marker)
        .append_pair("v", env!("CARGO_PKG_VERSION"));
    let mut builder = WebviewWindowBuilder::new(app, label, WebviewUrl::External(parsed))
        .title("Copher Freetokens")
        .inner_size(width, height)
        .resizable(false)
        .skip_taskbar(true)
        .always_on_top(true)
        .transparent(true)
        // WKWebView 的 under-page background 默认是不透明的白色，会在玻璃卡片
        // 的圆角外填出一块白面板。显式给全透明底色，让整窗只显示页面自己的玻璃层。
        .background_color(Color(0, 0, 0, 0))
        .decorations(false)
        .shadow(false)
        .visible(visible);
    #[cfg(target_os = "macos")]
    {
        builder = builder.hidden_title(true);
    }
    let window = builder.build().map_err(|e| e.to_string())?;
    // 原生裁圆角：唤醒窗用半高半径成胶囊，通知窗用固定大圆角成四角椭圆。
    // CSS 卡片用同样的圆角并铺满窗口，两层对齐后四角不再透出白色 webview 底。
    let radius = if label == "notifier" {
        28.0
    } else if label == "ambient-tasks" {
        24.0
    } else {
        height / 2.0
    };
    clip_window_corners(&window, radius);
    let saved = match label {
        "notifier" => settings::load(app).notifier_position,
        "ambient-tasks" => settings::load(app).tasks_position,
        _ => None,
    }
    .map(|p| PhysicalPosition::new(p.x, p.y));
    let monitors = window.available_monitors().unwrap_or_default();
    let monitor = saved
        .and_then(|p| monitors.iter().find(|m| monitor_contains(m, p)).cloned())
        .or_else(|| window.current_monitor().ok().flatten());
    if let Some(monitor) = monitor {
        let scale = monitor.scale_factor();
        let window_size = window.outer_size().unwrap_or_else(|_| {
            PhysicalSize::new(
                (width * scale).round() as u32,
                (height * scale).round() as u32,
            )
        });
        let origin = monitor.position();
        let size = monitor.size();
        let default = PhysicalPosition::new(
            origin.x + ((size.width as i64 - window_size.width as i64) / 2) as i32,
            origin.y + (default_float_y(label) * scale).round() as i32,
        );
        let target = clamp_to_monitor(saved.unwrap_or(default), *origin, *size, window_size);
        let _ = window.set_position(tauri::Position::Physical(target));
    } else {
        let _ = window.center();
    }
    Ok(window)
}

pub fn save_window_position(app: &AppHandle, label: &str) {
    if !matches!(label, "notifier" | "ambient-tasks") {
        return;
    }
    let Some(window) = app.get_webview_window(label) else {
        return;
    };
    let Ok(position) = window.outer_position() else {
        return;
    };
    let mut current = settings::load(app);
    let saved = WindowPosition {
        x: position.x,
        y: position.y,
    };
    match label {
        "notifier" => current.notifier_position = Some(saved),
        "ambient-tasks" => current.tasks_position = Some(saved),
        _ => return,
    }
    let _ = settings::save(app, &current);
}

pub fn remember_window_position(app: &AppHandle, label: &str) {
    let label = label.to_string();
    let now = Instant::now();
    let mut last = LAST_POSITION_SAVE.lock().unwrap_or_else(|e| e.into_inner());
    if last.as_ref().is_some_and(|(previous, at)| {
        previous == &label && now.duration_since(*at) < Duration::from_millis(250)
    }) {
        return;
    }
    *last = Some((label.clone(), now));
    drop(last);
    save_window_position(app, &label);
}

pub fn save_open_positions(app: &AppHandle) {
    for label in ["notifier", "ambient-tasks"] {
        save_window_position(app, label);
    }
}

/// 预热唤醒窗：sidecar 起来后就把隐藏窗口和页面建好，快捷键按下时只做 show。
/// 新建 WKWebView + 加载 Next 页面要一两秒，是「按了快捷键很久才弹输入框」的根源。
pub fn prewarm(app: &AppHandle) {
    if app.get_webview_window("wake").is_some() {
        return;
    }
    let Ok(url) = page_url(app) else {
        return;
    };
    if let Err(e) = floating_window(app, "wake", &url, WAKE_W, WAKE_H, false) {
        eprintln!("[copher-desktop] 唤醒窗预热失败: {e}");
    }
}

fn set_wake_size(window: &WebviewWindow, expanded: bool) -> Result<(), String> {
    let height = if expanded { WAKE_REPORT_H } else { WAKE_H };
    window
        .set_size(tauri::Size::Logical(tauri::LogicalSize {
            width: WAKE_W,
            height,
        }))
        .map_err(|e| e.to_string())?;
    clip_window_corners(window, if expanded { 24.0 } else { height / 2.0 });
    Ok(())
}

/// 快捷键唤醒：只开唤醒小窗，不动主窗口。优先复用预热好的隐藏窗口。
pub fn open_wake(app: &AppHandle) {
    let window = if let Some(existing) = app.get_webview_window("wake") {
        existing
    } else {
        // 预热失败 / 窗口被外部关掉的兜底：现场建一个可见的。
        let url = match page_url(app) {
            Ok(url) => url,
            Err(e) => {
                eprintln!("[copher-desktop] 唤醒失败：{e}");
                return;
            }
        };
        match floating_window(app, "wake", &url, WAKE_W, WAKE_H, true) {
            Ok(window) => window,
            Err(e) => {
                eprintln!("[copher-desktop] 唤醒窗口创建失败: {e}");
                return;
            }
        }
    };
    // 取消上一次尚未执行的退场：重新唤醒时窗口可能正淡出到一半。复位 alpha
    // 到不透明，并让旧 hide 线程看见标记后放弃，否则刚唤醒的窗会被立刻藏掉。
    WAKE_DISMISSING.store(false, Ordering::SeqCst);
    set_window_alpha(&window, 1.0);
    let _ = set_wake_size(&window, false);
    let _ = window.show();
    let _ = window.set_focus();
    // 重置输入框：预热窗的页面一直活着，上次提交后的文字 / 退场动画要清掉。
    let _ = tauri::Emitter::emit(&window, "ambient://wake", "wake");
}

#[tauri::command]
pub fn ambient_wake_view(app: AppHandle, expanded: bool) -> Result<(), String> {
    let window = app
        .get_webview_window("wake")
        .ok_or_else(|| "no wake window".to_string())?;
    set_wake_size(&window, expanded)
}

/// 任务完成：弹一个刘海样式通知窗，几秒后由页面自己关掉。
fn open_notifier(app: &AppHandle, title: &str, body: &str) {
    let url = match page_url(app) {
        Ok(url) => url,
        Err(_) => return,
    };
    // page_url 形如 http://127.0.0.1:PORT/#token=xxx —— query 必须放在 `#` 之前。
    // 之前把 title/body 拼在 #token 后面，整段落进 fragment，页面的 searchParams
    // 读不到，通知就一直显示兜底的「任务已结束」，任务结果再完整也看不见。
    let (base, fragment) = url.split_once('#').unwrap_or((&url, ""));
    let url = format!(
        "{}?title={}&body={}#{}",
        base,
        percent_encode(title),
        percent_encode(body),
        fragment
    );
    // 通知窗每次都重建：复用旧窗口会带着上一次的 URL 和内容，播放的动画也不会重来。
    if let Some(old) = app.get_webview_window("notifier") {
        let _ = old.close();
    }
    match floating_window(app, "notifier", &url, NOTIFY_W, NOTIFY_H, true) {
        Ok(window) => {
            let payload = json!({ "title": title, "body": body });
            let _ = tauri::Emitter::emit(&window, "ambient://notice", payload);
        }
        Err(e) => eprintln!("[copher-desktop] 通知窗口创建失败: {e}"),
    }
}

/// 任务中心：刘海通知点「查看全部」时打开。窗口复用，但每次都发 refresh，
/// 让已经活着的页面重新拉一遍任务列表，不会停在打开那一刻的旧数据。
pub fn open_tasks(app: &AppHandle) -> Result<(), String> {
    let url = page_url(app)?;
    let window = floating_window(app, "ambient-tasks", &url, TASKS_W, TASKS_H, true)?;
    let _ = tauri::Emitter::emit(&window, "ambient://tasks", "refresh");
    Ok(())
}

#[tauri::command]
pub fn ambient_open_tasks(app: AppHandle) -> Result<(), String> {
    open_tasks(&app)
}

/// 页面调用：关掉自己所在的浮窗（唤醒窗 / 通知窗）。
///
/// 关键是「整窗一起淡出」：先把原生窗口 alpha 动画到 0（webview 的白底也跟着淡走），
/// 动画播完再 hide/close。这样不会出现内容动画缩没、白底却还留着的那段空窗。
/// web 侧同时播自己的内容动画，两者时长一致。
#[tauri::command]
pub fn ambient_close(app: AppHandle, label: String) -> Result<(), String> {
    let Some(window) = app.get_webview_window(&label) else {
        return Ok(());
    };
    animate_window_alpha(&window, 0.0, DISMISS_SEC);

    // 等淡出播完再真正隐藏/销毁。动画时长 + 一点余量，避免还没淡完就消失。
    let wait = std::time::Duration::from_millis((DISMISS_SEC * 1000.0) as u64 + 60);
    let is_wake = label == "wake";
    if is_wake {
        WAKE_DISMISSING.store(true, Ordering::SeqCst);
    }
    std::thread::spawn(move || {
        std::thread::sleep(wait);
        if is_wake {
            // 期间若被重新唤醒，放弃这次 hide，交由 open_wake 复位 alpha 并显示。
            if !WAKE_DISMISSING.swap(false, Ordering::SeqCst) {
                return;
            }
            // 顺序很关键：先把窗口藏起来，再把 alpha 复位成 1。
            // 反过来的话，已经淡到全透明的窗口会被瞬间拉回不透明，而 hide 要等下一帧
            // 才生效 —— 中间那一帧就是用户按 Esc 关门后看到的那下闪。
            let _ = window.hide();
            set_window_alpha(&window, 1.0);
        } else {
            let _ = window.close();
        }
    });
    Ok(())
}

/// 把主窗口切到收起形态（保留给设置里的开关使用）。
///
/// 收起的「最后一刀」由壳来做，而不是等页面动画播完自己调 ambient_hide：主窗口一
/// 藏起来，WKWebView 的计时器就会被系统降频甚至暂停，页面上那个 1400ms 的定时器
/// 可能迟迟不触发 —— 用户看到的就是「收起动画一直挂在屏幕上、下面什么都点不到」。
/// 这里排一个兜底线程，到点无条件把窗口收走（页面动画只是陪衬）。
pub fn collapse(app: &AppHandle) -> Result<(), String> {
    let window = app
        .get_webview_window("main")
        .ok_or_else(|| "no main window".to_string())?;
    apply_form(&window)?;
    let generation = FORM_GEN.fetch_add(1, Ordering::SeqCst) + 1;
    let app = app.clone();
    std::thread::spawn(move || {
        std::thread::sleep(std::time::Duration::from_millis(COLLAPSE_HIDE_MS));
        // 这一轮收起已经被作废（用户又恢复了窗口 / 从托盘点开会话），别再藏。
        if FORM_GEN.load(Ordering::SeqCst) != generation {
            return;
        }
        if let Some(window) = app.get_webview_window("main") {
            if window.is_visible().unwrap_or(false) {
                let _ = window.hide();
            }
        }
    });
    Ok(())
}

/// 页面收起动画的时长（1400ms）加一点余量。比页面自己的定时器晚一点触发，
/// 正常情况下由页面先调用 ambient_hide，这边只是兜底。
const COLLAPSE_HIDE_MS: u64 = 1520;

/// 收起流程的代次。收起要藏窗、恢复要显示，两者可能在 1.5 秒内交错发生；
/// 每次「显示」都把代次推一格，让还没执行的藏窗动作自己作废。
static FORM_GEN: AtomicU64 = AtomicU64::new(0);

/// 作废一次还没执行的收起兜底。
pub fn cancel_pending_collapse() {
    FORM_GEN.fetch_add(1, Ordering::SeqCst);
}

fn apply_form(window: &WebviewWindow) -> Result<(), String> {
    window.set_always_on_top(true).map_err(|e| e.to_string())?;
    window.set_skip_taskbar(true).map_err(|e| e.to_string())?;
    window.show().map_err(|e| e.to_string())?;
    tauri::Emitter::emit(window.app_handle(), "ambient://form", "orb")
        .map_err(|e| e.to_string())?;
    Ok(())
}

pub fn restore(app: &AppHandle) {
    let Some(window) = app.get_webview_window("main") else {
        return;
    };
    // 先作废可能正排着的收起兜底，否则刚恢复的窗口会在半秒后被旧线程又藏回去。
    cancel_pending_collapse();
    let _ = window.set_always_on_top(false);
    let _ = window.set_skip_taskbar(false);
    let _ = window.set_min_size(Some(tauri::Size::Logical(tauri::LogicalSize {
        width: MIN_W,
        height: MIN_H,
    })));
    let _ = window.unminimize();
    let _ = window.show();
    // 唤醒模式建窗口时它还隐着，交通灯取不到；这里已可见，补上那次平移。
    crate::lower_traffic_lights(&window);
    let _ = window.set_focus();
    let _ = tauri::Emitter::emit(app, "ambient://form", "full");
    // 同 show_main：从唤醒模式恢复普通窗口时，页面侧同样需要一次显式数据自愈。
    let _ = tauri::Emitter::emit(app, "ambient://resume", ());
}

/// 从托盘把主窗口叫回来：作废待执行的收起兜底，并让页面把收起遮罩撤掉。
/// 少了这一步，上一轮没收干净的遮罩会在下次点开窗口时还盖在设置页上。
pub fn show_main(app: &AppHandle) {
    cancel_pending_collapse();
    let Some(window) = app.get_webview_window("main") else {
        return;
    };
    // 收起时给窗口加过"置顶 + 不进任务栏"（见 apply_form），从托盘叫回来必须原样撤掉，
    // 否则主窗口会一直浮在所有窗口最上面、盖住别的应用。
    let _ = window.set_always_on_top(false);
    let _ = window.set_skip_taskbar(false);
    let _ = window.set_min_size(Some(tauri::Size::Logical(tauri::LogicalSize {
        width: MIN_W,
        height: MIN_H,
    })));
    let _ = window.unminimize();
    let _ = window.show();
    // 唤醒模式建窗口时它还是隐藏的，交通灯取不到；这里窗口已经可见，补上那次平移。
    crate::lower_traffic_lights(&window);
    let _ = window.set_focus();
    // set_focus 在 macOS 上会先判断"窗口已经可见且没最小化"才去激活应用；刚 show 出来的
    // 这一帧两个条件都可能还不成立，于是应用停在"后台"状态——被系统当成后台应用节流，
    // 后续每次点会话都要等好几秒。再补一次，确保真的成为前台应用。
    let handle = app.clone();
    std::thread::spawn(move || {
        std::thread::sleep(std::time::Duration::from_millis(180));
        if let Some(window) = handle.get_webview_window("main") {
            if window.is_visible().unwrap_or(false) {
                let _ = window.set_focus();
            }
        }
    });
    let _ = tauri::Emitter::emit(app, "ambient://form", "full");
    // 明确告诉页面"你刚从后台回来了"：主窗口在唤醒模式收起期间 SSE 静默死掉，
    // WKWebView 的 visibilitychange 又不可靠，恢复窗口必须主动触发一次数据自愈。
    let _ = tauri::Emitter::emit(app, "ambient://resume", ());
}

pub fn hide(app: &AppHandle) {
    cancel_pending_collapse();
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.hide();
    }
}

#[tauri::command]
pub fn ambient_collapse(app: AppHandle, mode: String) -> Result<(), String> {
    if mode != "wake" {
        return Err(format!("unknown ambient mode: {mode}"));
    }
    collapse(&app)
}

#[tauri::command]
pub fn ambient_restore(app: AppHandle) -> Result<(), String> {
    restore(&app);
    Ok(())
}

#[tauri::command]
pub fn ambient_hide(app: AppHandle) -> Result<(), String> {
    hide(&app);
    Ok(())
}

#[tauri::command]
pub fn ambient_set_mode(
    app: AppHandle,
    mode: String,
    enabled: bool,
    hotkey: Option<String>,
) -> Result<Settings, String> {
    let mut current = settings::load(&app);
    if mode != "wake" {
        return Err(format!("unknown ambient mode: {mode}"));
    }
    current.wake = enabled;
    if let Some(key) = hotkey {
        current.wake_hotkey = Some(key);
    }
    settings::save(&app, &current)?;
    update_hotkey(&app, &current);
    // 关掉模式时把已经弹出来的唤醒输入框一起收走。wake 窗是预热后长期存活的
    // 隐藏窗，只靠快捷键 show、页面 Esc/关闭按钮 hide；设置开关拨到「关」若只
    // 改配置和注销快捷键，那个「下达任务」输入框会继续挂在屏幕上关不掉。
    if !enabled {
        if let Some(wake) = app.get_webview_window("wake") {
            WAKE_DISMISSING.store(false, Ordering::SeqCst);
            let _ = wake.hide();
            // 若正赶上退场淡出到一半，hide 后复位 alpha，免得下次唤醒是透明的。
            set_window_alpha(&wake, 1.0);
        }
    }
    Ok(current)
}

#[tauri::command]
pub fn ambient_get_mode(app: AppHandle) -> Result<Settings, String> {
    Ok(settings::load(&app))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn task(id: &str, status: &str) -> WatchdogTask {
        WatchdogTask {
            id: id.into(),
            mode: "notice".into(),
            input: "检查任务".into(),
            status: status.into(),
            progress: String::new(),
            result: String::new(),
            result_brief: "已完成检查".into(),
        }
    }

    #[test]
    fn watchdog_response_parses_the_grouped_report() {
        let body = json!({
            "running": [{ "id": "r1", "status": "running", "input": "正在跑" }],
            "completed": [{ "id": "d1", "status": "done", "resultBrief": "完成" }],
            "failed": []
        })
        .to_string();
        let response = format!(
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
            body.len(),
            body
        );
        let report = parse_watchdog_response(response.as_bytes()).expect("valid response");
        assert_eq!(report.running[0].id, "r1");
        assert_eq!(report.completed[0].result_brief, "完成");
        assert!(report.failed.is_empty());
    }

    #[test]
    fn watchdog_response_decodes_chunked_json() {
        let body = json!({
            "running": [],
            "completed": [{ "id": "d1", "status": "done", "resultBrief": "完成" }],
            "failed": []
        })
        .to_string();
        let mut response =
            b"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n".to_vec();
        for chunk in body.as_bytes().chunks(5) {
            response.extend_from_slice(format!("{:X}\r\n", chunk.len()).as_bytes());
            response.extend_from_slice(chunk);
            response.extend_from_slice(b"\r\n");
        }
        response.extend_from_slice(b"0\r\n\r\n");
        let report = parse_watchdog_response(&response).expect("valid chunked response");
        assert_eq!(report.completed[0].id, "d1");
        assert_eq!(report.completed[0].result_brief, "完成");
    }

    #[test]
    fn watchdog_seeds_history_silently_then_notifies_each_transition_once() {
        let mut seen = WatchdogSeen::default();
        // 首轮静默：应用一打开不补弹任何历史任务，全历史统一到侧栏/任务中心里看。
        let old = vec![
            (task("a", "done"), false),
            (task("b", "failed"), true),
            (task("c", "done"), false),
            (task("d", "done"), false),
        ];
        assert!(seen.fresh(&old).is_empty());
        assert!(seen.fresh(&old).is_empty());

        let next = vec![(task("new", "done"), false), (task("bad", "failed"), true)];
        let fresh = seen.fresh(&next);
        assert_eq!(fresh.len(), 2);
        let mut notices = VecDeque::new();
        for notice in fresh {
            notices.push_back(notice);
        }
        assert_eq!(notices.pop_front().unwrap().0.id, "new");
        assert_eq!(notices.pop_front().unwrap().0.id, "bad");
        assert!(notices.is_empty());
        assert!(seen.fresh(&next).is_empty());
    }

    #[test]
    fn watchdog_sees_wake_tasks_as_well_as_notices() {
        // 桌面通知与任务中心同源：wake 任务也要弹，否则 42 条成功记录在桌面一条都看不见。
        let visible = |t: &WatchdogTask| t.mode == "wake" || t.mode == "notice";
        let mut wake = task("w", "done");
        wake.mode = "wake".into();
        let mut notice = task("n", "done");
        notice.mode = "notice".into();
        let mut symbiosis = task("s", "done");
        symbiosis.mode = "symbiosis".into();
        assert!(visible(&wake));
        assert!(visible(&notice));
        assert!(!visible(&symbiosis));
    }

    #[test]
    fn notification_prefers_the_short_result() {
        let mut value = task("done", "done");
        value.result = "full result".into();
        assert_eq!(notification_body(&value), "已完成检查");
    }

    #[test]
    fn floating_defaults_leave_room_for_the_result_notice() {
        assert_eq!(default_float_y("notifier"), 12.0);
        assert_eq!(default_float_y("ambient-tasks"), 116.0);
        assert!(default_float_y("ambient-tasks") > default_float_y("notifier") + NOTIFY_H + 8.0);
    }

    #[test]
    fn saved_position_stays_inside_the_monitor() {
        let origin = PhysicalPosition::new(-1440, 0);
        let monitor = PhysicalSize::new(1440, 900);
        let window = PhysicalSize::new(420, 78);
        assert_eq!(
            clamp_to_monitor(PhysicalPosition::new(2000, 1200), origin, monitor, window),
            PhysicalPosition::new(-420, 822)
        );
        assert_eq!(
            clamp_to_monitor(PhysicalPosition::new(-2000, 1200), origin, monitor, window),
            PhysicalPosition::new(-1440, 822)
        );
        assert_eq!(
            clamp_to_monitor(PhysicalPosition::new(-1000, 100), origin, monitor, window),
            PhysicalPosition::new(-1000, 100)
        );
    }
}
