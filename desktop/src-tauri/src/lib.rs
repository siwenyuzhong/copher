#[cfg(not(target_os = "android"))]
mod ambient;
#[cfg(not(target_os = "android"))]
mod env;
mod fcm;
#[cfg(not(target_os = "android"))]
mod freetokens;
#[cfg(target_os = "android")]
pub mod mobile;
#[cfg(not(target_os = "android"))]
mod mobile_proxy;
#[cfg(not(target_os = "android"))]
mod server;
#[cfg(not(target_os = "android"))]
mod settings;
#[cfg(not(target_os = "android"))]
mod state;
#[cfg(not(target_os = "android"))]
mod tray;

#[cfg(not(target_os = "android"))]
use std::path::PathBuf;

#[cfg(not(target_os = "android"))]
use settings::Settings;
#[cfg(not(target_os = "android"))]
use tauri::{
    AppHandle, Manager, RunEvent, TitleBarStyle, WebviewUrl, WebviewWindowBuilder, WindowEvent,
};
#[cfg(not(target_os = "android"))]
use tauri_plugin_autostart::MacosLauncher;
#[cfg(not(target_os = "android"))]
use tauri_plugin_dialog::{DialogExt, FilePath};
#[cfg(not(target_os = "android"))]
use tauri_plugin_notification::NotificationExt;

#[cfg(not(target_os = "android"))]
use crate::server::Server;

/// 上一次通知给页面的全屏状态。Resized 在拖动缩放时每帧都来，只有这个值真的
/// 翻转了才值得跨进程发一次事件——页面只关心"进/出全屏"，不关心尺寸。
#[cfg(not(target_os = "android"))]
static LAST_FULLSCREEN: std::sync::atomic::AtomicBool = std::sync::atomic::AtomicBool::new(false);

#[cfg(target_os = "macos")]
fn throttled_traffic_relayout(window: tauri::WebviewWindow) {
    // 拖动缩放时 AppKit 每帧都会把标题栏层摆回默认位置。这里必须每帧都排一次主线程
    // 重摆；250ms 节流会让按钮在拖动过程中停在默认位、停下后又跳回目标位，用户看到
    // 的就是红绿灯一直跳。lower_traffic_lights 自身幂等，重复投递不会叠加位移。
    let w = window.clone();
    let _ = window.run_on_main_thread(move || lower_traffic_lights(&w));
}

#[cfg(not(target_os = "macos"))]
fn throttled_traffic_relayout(_window: tauri::WebviewWindow) {}

/// Runs the desktop shell.
///
/// The window cannot come from the config file: the port and the token exist only
/// after the sidecar has been launched, so both the window and its URL are built
/// here, once the server has answered `/healthz`.
#[cfg(not(target_os = "android"))]
pub fn run() {
    // Both of these would reach past this process into the user's: single-instance
    // hands the launch to whatever is already open, window state writes geometry over
    // the real record. Neither belongs in a run that was asked for its own state dir.
    let mut builder = tauri::Builder::default();
    if !state::isolated() {
        builder = builder
            .plugin(tauri_plugin_single_instance::init(|app, _argv, _cwd| {
                show_main(app);
            }))
            .plugin(tauri_plugin_window_state::Builder::new().build());
    }
    builder
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_notification::init())
        .plugin(ambient::plugin())
        // A login item, not a LaunchAgent: the user toggles this from the tray and
        // expects it in System Settings > Login Items.
        .plugin(tauri_plugin_autostart::init(
            MacosLauncher::AppleScript,
            None,
        ))
        .manage(Server::default())
        .manage(freetokens::FreeTokens::new())
        .manage(mobile_proxy::MobileProxy::default())
        // The window is a remote origin, so anything it may ask the shell for is a
        // command listed here. Today that is one thing: a new workspace.
        .invoke_handler(tauri::generate_handler![
            choose_workspace,
            set_window_fullscreen,
            restart_app,
            save_text_file,
            choose_wallpaper,
            pick_folder,
            show_workspace_picker,
            set_window_theme_color,
            ambient::ambient_collapse,
            ambient::ambient_restore,
            ambient::ambient_hide,
            ambient::ambient_set_mode,
            ambient::ambient_get_mode,
            ambient::ambient_close,
            ambient::ambient_wake_view,
            ambient::ambient_open_tasks,
            freetokens::freetokens_admin_token,
            freetokens::freetokens_admin_addr,
            freetokens::freetokens_restart,
            freetokens::freetokens_import_config,
            freetokens::freetokens_status,
            freetokens::freetokens_start,
            freetokens::freetokens_stop
        ])
        .setup(|app| {
            let handle = app.handle().clone();
            app.manage(tray::build(&handle)?);
            // 唤醒模式的全局快捷键要在页面接管之前就可用，否则用户按下时还没有监听。
            ambient::register_hotkey(&handle);
            // 托盘常驻 + 后台跑任务的组合最容易被系统判成"可以节流的后台应用"，
            // 一旦被 App Nap 压住，窗口叫回前台后每次交互都要等几秒。这里明确不要。
            ambient::begin_no_nap();
            // 原生 wakewatchdog 常驻轮询唤醒任务，隐藏主窗口不再漏完成通知。
            ambient::start_watchdog(&handle);
            // The FreeTokens gateway runs as a second sidecar so its whole
            // backend is reused unchanged. Startup must not block boot: a
            // missing/busy gateway only affects the optional panel.
            let ft = handle.clone();
            tauri::async_runtime::spawn(async move {
                if let Err(e) = freetokens::spawn(&ft) {
                    let _ = tauri::Emitter::emit(&ft, "freetokens://down", e);
                }
            });
            tauri::async_runtime::spawn(async move {
                if let Err(reason) = boot(&handle).await {
                    let _ = tauri::Emitter::emit(&handle, "mobile-proxy://down", ());
                    let log = server::log_path(&handle).unwrap_or_default();
                    failed(&handle, &reason, &log);
                }
            });
            Ok(())
        })
        .on_window_event(|window, event| {
            if matches!(window.label(), "notifier" | "ambient-tasks") {
                match event {
                    WindowEvent::Moved(_) => {
                        ambient::remember_window_position(window.app_handle(), window.label())
                    }
                    WindowEvent::CloseRequested { .. } | WindowEvent::Destroyed => {
                        ambient::save_window_position(window.app_handle(), window.label())
                    }
                    _ => {}
                }
            }
            // Hiding instead of closing is what keeps the sidecar and the tray alive
            // while the window is out of the way. Only the main window is a
            // close-to-tray window: the wake and notifier popups must be destroyed
            // when their page calls close(), or the next wake reuses a stale,
            // already-faded-out page and shows nothing.
            if window.label() != "main" {
                return;
            }
            if let WindowEvent::CloseRequested { api, .. } = event {
                if settings::load(window.app_handle()).close_to_tray {
                    api.prevent_close();
                    let _ = window.hide();
                }
            }
            // 全屏进出都会改窗口尺寸，也是 AppKit 重新摆标题栏的时候。全屏期间
            // lower_traffic_lights 自己会跳过，退出全屏后要等 AppKit 把标题栏重新
            // 布局完再摆——这一段动画有几百毫秒，立刻摆会被随后的布局覆盖掉，
            // 所以走 retry（主线程上的短延迟重试），而不是在这里同步调一次。
            if let WindowEvent::Resized(_) = event {
                let full = window.is_fullscreen().unwrap_or(false);
                // 普通缩放时 AppKit 会把标题栏层摆回默认位置，交通灯跑回顶上、与网页
                // 顶栏的收起按钮错位。节流地重摆一次（幂等，已经对位就跳过）。
                // 全屏翻转那次交给下面 exit-fullscreen 的 retry，避免重复排队。
                if !full {
                    if let Some(main) = window.app_handle().get_webview_window("main") {
                        throttled_traffic_relayout(main);
                    }
                }
                if LAST_FULLSCREEN.swap(full, std::sync::atomic::Ordering::Relaxed) != full {
                    if !full {
                        if let Some(main) = window.app_handle().get_webview_window("main") {
                            retry_lower_traffic_lights(main);
                        }
                    }
                    // 同一事件也用来通知页面窗口进了全屏：macOS 全屏会收起交通灯，
                    // 顶栏左侧那条为它们让出的留白得收回去。只有状态真的翻转才发，
                    // 拖动缩放时 Resized 每帧都来，逐帧跨进程发事件纯属浪费。
                    let _ = tauri::Emitter::emit(
                        window.app_handle(),
                        "copher://window-fullscreen",
                        full,
                    );
                }
            }
        })
        .build(tauri::generate_context!())
        .expect("构建 Copher 桌面应用失败")
        .run(|app, event| match event {
            // The server outlives nothing: leaving it behind would keep a token and
            // a listening port alive after the app is gone.
            RunEvent::Exit => {
                ambient::save_open_positions(app);
                app.state::<mobile_proxy::MobileProxy>().shutdown();
                app.state::<Server>().shutdown();
                // freetokens 是常驻后台服务，不随 Copher 退出而关闭；下次启动时
                // spawn() 会先探活，存活就复用，避免反复拉起去请求上游。
            }
            _ => {}
        });
}

#[cfg(not(target_os = "android"))]
async fn boot(app: &AppHandle) -> Result<(), String> {
    let current = settings::load(app);
    let workspace = resolve_workspace(app, &current).await;
    // Nothing is on screen yet, so there is nothing to keep: this one always builds the
    // window and loads the page.
    serve(app, workspace, &current, true).await
}

#[cfg(not(target_os = "android"))]
/// 在主线程上执行一个闭包并等待其结果。
///
/// 窗口与 WebView 的创建、导航、显隐都必须在主线程进行：从 tokio worker 线程
/// 操作 AppKit 会抛 Objective-C 异常，被 `catch_unwind` 捕获后转成 foreign-exception
/// panic 并 `abort()`，表现为首次启动闪退。`AppHandle::run_on_main_thread` 只负责
/// 把任务投递到主线程，不等待执行，所以用 channel 回传结果。
async fn on_main<F, T>(app: &AppHandle, f: F) -> Result<T, String>
where
    F: FnOnce(AppHandle) -> Result<T, String> + Send + 'static,
    T: Send + 'static,
{
    let (tx, rx) = std::sync::mpsc::channel::<Result<T, String>>();
    let app_for_task = app.clone();
    app.run_on_main_thread(move || {
        let _ = tx.send(f(app_for_task));
    })
    .map_err(|e| e.to_string())?;
    tauri::async_runtime::spawn_blocking(move || rx.recv())
        .await
        .map_err(|e| e.to_string())?
        .map_err(|e| format!("主线程任务结果未收到: {e}"))?
}

#[cfg(not(target_os = "android"))]
/// Starts the sidecar for this workspace and points the window at it.
///
/// `hard` asks the window to load the page again instead of only being told to refresh
/// itself. The tray's 「重新连接本地服务」 is exactly the button a user presses when the
/// page is the thing that is stuck, and an event a stuck page never runs a handler for
/// would not help it.
pub(crate) async fn serve(
    app: &AppHandle,
    workspace: PathBuf,
    current: &Settings,
    hard: bool,
) -> Result<(), String> {
    let dir = workspace.to_string_lossy().into_owned();
    let started = server::start(app, workspace, current.db.clone()).await?;
    // The workspace switch may have moved `copher serve` to another port; the
    // phone proxy is a child of this app and must follow the live upstream.
    {
        let proxy = app.clone();
        let port = started.port;
        tauri::async_runtime::spawn(async move {
            if let Err(e) = mobile_proxy::ensure(&proxy, port) {
                let _ = tauri::Emitter::emit(&proxy, "mobile-proxy://down", e);
            }
        });
    }
    // A workspace switch restarts the sidecar, and since the port and the token both
    // survive it, the window already sits on the URL the new process answers. Navigating
    // anyway would tear down the page for nothing: the white frame, the lost scroll, the
    // composer text. So the shell tells the page to reload its own data instead, and the
    // window, its URL and everything the user typed stay put.
    //
    // The fallback is the old path: the first start (no window yet), or a retry that had
    // to take a different port.
    let same = app
        .state::<Server>()
        .serves_same_address(started.port, &started.token);
    if same && !hard {
        if app.get_webview_window("main").is_some() {
            let log = started.log_path.clone();
            let wake = current.wake;
            on_main(app, move |app: AppHandle| {
                tauri::Emitter::emit(&app, "copher://workspace-changed", dir)
                    .map_err(|e| format!("{e}（日志：{}）", log.display()))?;
                // 唤醒模式下别把主窗口叫回来：它此刻正放完收起动画躲在托盘里，
                // 一次 workspace 事件就 show() 会让界面突然出现又消失（用户抱怨的重复）。
                if !wake {
                    ambient::show_main(&app);
                }
                // sidecar 地址没变，预热窗还有效；只在还没建过时补建。
                ambient::prewarm(&app);
                Ok(())
            })
            .await?;
            return Ok(());
        }
    }
    // The credential goes in the fragment rather than the query because a browser never
    // sends a fragment: it stays out of the sidecar's own access log, out of any Referer
    // the page might hand to somewhere else, and out of the history a query would leave
    // in a browser that had this URL opened in it. The page reads it, stores it under its
    // origin, and scrubs it from the address bar — see web/src/lib/api.ts.
    // `?v=` is the escape hatch for a page cached by the PWA service worker an older
    // build registered: that worker matches navigations by full URL, so a new query
    // misses its cache and loads the freshly embedded shell. Without it the window
    // could keep showing the previous version after the sidecar was upgraded.
    let url = format!(
        "http://127.0.0.1:{}/?v={}#token={}",
        started.port,
        env!("CARGO_PKG_VERSION"),
        started.token
    );
    let log = started.log_path.clone();
    on_main(app, move |app: AppHandle| {
        show_url(&app, &url).map_err(|e| format!("{e}（日志：{}）", log.display()))?;
        // 走到这里说明 sidecar 地址是新的（首次启动或换过端口）。旧的预热窗带着失效 token，
        // 先销毁再重建，否则按快捷键会 show 出一个连不上后端的死页面。
        if let Some(stale) = app.get_webview_window("wake") {
            let _ = stale.close();
        }
        ambient::prewarm(&app);
        Ok(())
    })
    .await?;
    Ok(())
}

#[cfg(not(target_os = "android"))]
/// Navigates the existing window, or builds it when this is the first start.
fn show_url(app: &AppHandle, url: &str) -> Result<(), String> {
    let parsed = parse_url(url)?;
    match app.get_webview_window("main") {
        Some(window) => {
            window.navigate(parsed).map_err(|e| e.to_string())?;
            // 唤醒模式下只导航、不显示：窗口由唤醒快捷键和托盘控制显隐。
            if !settings::load(app).wake {
                let _ = window.show();
                let _ = window.set_focus();
            }
            Ok(())
        }
        None => open(app, WebviewUrl::External(parsed), "Copher Freetokens", true),
    }
}

#[cfg(not(target_os = "android"))]
fn parse_url(url: &str) -> Result<tauri::Url, String> {
    url.parse::<tauri::Url>().map_err(|e| e.to_string())
}

#[cfg(not(target_os = "android"))]
/// The workspace copher treats as the project, as chosen earlier.
pub(crate) fn saved_workspace(app: &AppHandle, current: &Settings) -> PathBuf {
    if let Some(dir) = current
        .workspace
        .as_ref()
        .filter(|dir| !dir.trim().is_empty())
    {
        return PathBuf::from(dir);
    }
    app.path().home_dir().unwrap_or_else(|_| PathBuf::from("/"))
}

#[cfg(not(target_os = "android"))]
/// The workspace for this run, asking once.
///
/// An agent whose project is the home directory can read everything and means to
/// read none of it, so the first launch opens a folder picker instead.
///
/// `COPHER_WORKSPACE` skips the question. It is how a terminal launch (`open -n
/// Copher.app` with the project already chosen) and the packaged smoke test avoid
/// a modal nobody is there to dismiss.
async fn resolve_workspace(app: &AppHandle, current: &Settings) -> PathBuf {
    if let Some(dir) = std::env::var("COPHER_WORKSPACE")
        .ok()
        .filter(|dir| !dir.trim().is_empty())
    {
        let given = PathBuf::from(dir);
        if given.is_dir() {
            return given;
        }
        eprintln!(
            "[copher-desktop] COPHER_WORKSPACE 不是一个目录，忽略: {}",
            given.display()
        );
    }
    if current.workspace.is_some() {
        return saved_workspace(app, current);
    }
    let home = saved_workspace(app, current);
    let picked = {
        let app = app.clone();
        let start_dir = home.clone();
        tauri::async_runtime::spawn_blocking(move || {
            app.dialog()
                .file()
                .set_directory(&start_dir)
                .set_title("选择 copher 的工作目录")
                .blocking_pick_folder()
        })
        .await
        .ok()
        .flatten()
    };

    match picked {
        Some(FilePath::Path(dir)) if dir.is_dir() => {
            let mut updated = current.clone();
            updated.workspace = Some(dir.to_string_lossy().into_owned());
            if let Err(e) = settings::save(app, &updated) {
                eprintln!("[copher-desktop] 工作目录没能保存: {e}");
            }
            dir
        }
        // Cancelled: serve the home directory for this run only, and ask again next
        // launch rather than silently baking in a choice nobody made.
        _ => home,
    }
}

#[cfg(not(target_os = "android"))]
/// 原生标题栏/窗口背景色跟随主题。这里的值与 web/src/app/globals.css 的 --c-canvas 对齐；
/// 主题字符串来自网页 localStorage（对外暴露 Theme 联合），未知值回落默认深色。
fn window_theme_color(theme: &str) -> tauri::window::Color {
    let (r, g, b) = match theme {
        "light" => (247, 248, 250),
        "beige" => (232, 228, 217),
        "pink" => (253, 242, 247),
        "monokai" => (29, 30, 25),
        _ => (11, 13, 17),
    };
    tauri::window::Color(r, g, b, 255)
}

#[cfg(not(target_os = "android"))]
#[tauri::command]
fn set_window_theme_color(app: AppHandle, theme: String) -> Result<(), String> {
    let color = window_theme_color(&theme);
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.set_background_color(Some(color));
    }
    Ok(())
}

#[cfg(target_os = "macos")]
use objc2_foundation::{NSPoint, NSRect};

#[cfg(target_os = "macos")]
/// 把 macOS 的三个交通灯按钮垂直下移，让它们的中心和网页顶栏内容对齐。
///
/// 顶栏是 webview 自己画的：高 min-h-11（44px）、内容 items-center 垂直居中，
/// 图标（24px）的中心距窗口顶 22px。Overlay 标题栏默认把交通灯中心放在距顶 16pt。
///
/// ## 为什么不用 setFrameOrigin
///
/// 踩过两次坑，都记在这里：
///
/// 1. **坐标系**：`standardWindowButton` 拿到的 frame 在父视图（NSTitlebarView）
///    坐标系里，不是窗口坐标系。实测 1240x820 的窗口里三个按钮都是 `(9,9,14,14)`。
///    直接拿窗口高度去减，算出的"距顶"是 766 而不是 16，delta 变成 -744，
///    `setFrameOrigin` 把按钮推到窗口外——三个按钮就此消失。
/// 2. **AutoLayout**：即便换算对了，改 frame 也不生效。标题栏给每个按钮挂的是
///    `NSAutoresizingMaskLayoutConstraint`（`attr33 == 9`，标题栏翻转坐标系下的
///    竖直定位），每轮布局都按常量重新求值，frame 写在布局时被打回原值。
///    改那条 constraint 的 constant 也没用——它同样是按模型求值的。
///
/// 3. **layer transform 也不落地**：`wantsLayer = YES` 之后 AppKit 会把 frame 写
///    进 layer 的 position/bounds，`setTransform:` 当场就丢。探针里写完
///    `transform.m42 = -6` 再读 layer.frame，还是原值。
///
/// ## 为什么只挪标题栏层，不动内容层
///
/// 按钮的唯一父视图是 `NSTitlebarContainerView`（高 32pt，按钮在其中居中，
/// 默认中心距窗口顶 16pt）。直接给这一层 `setFrameOrigin` 下移 6pt，按钮中心
/// 就到 22pt，正好和 webview 顶栏里 24px 图标的中心（44px 顶栏垂直居中）重合。
///
/// 不能连内容层一起挪：webview 顶栏是内容层的子视图，内容层下移 6pt 会把顶栏
/// 也带到 28pt，按钮和顶栏的相对差值保持不变，看起来还是顶在上面。曾经就是
/// 这么写的（插空括号把内容层和标题栏层一起平移），实测按钮 16→22pt 但顶栏
/// 22→28pt，等于白挪。
///
/// 按钮自身的 frame 一次都没碰，回不回原值都无关；标题栏层没有约束它的兄弟
/// 视图，`setFrameOrigin` 稳定落地（探针里 0.6s / 1.5s 后都不回弹）。
#[cfg(target_os = "macos")]
pub(crate) fn lower_traffic_lights(window: &tauri::WebviewWindow) {
    use objc2_app_kit::NSWindow;

    unsafe {
        let Ok(handle) = window.ns_window() else {
            return;
        };
        let ns_window: &NSWindow =
            &*(handle as *const objc2::runtime::AnyObject as *const NSWindow);
        // 窗口还没上屏时 AppKit 尚未布局标题栏。等它可见再动手。
        if !window.is_visible().unwrap_or(false) {
            return;
        }
        // 全屏时系统隐藏交通灯并自己接管标题栏位置，挪它没有意义；退出全屏后
        // AppKit 会重新布局，再由调用方补一次即可。
        if window.is_fullscreen().unwrap_or(false) {
            return;
        }

        let content: *mut objc2::runtime::AnyObject = objc2::msg_send![ns_window, contentView];
        if content.is_null() {
            return;
        }
        let superview: *mut objc2::runtime::AnyObject = objc2::msg_send![content, superview];
        if superview.is_null() {
            return;
        }
        // 先认标题栏层：AppKit 的私有视图名变了就整体放弃，宁可红绿灯停在原地，
        // 也别把 webview 或按钮推到窗口外面去。
        let Some(titlebar) = titlebar_layer(superview) else {
            return;
        };

        let titlebar_rect: NSRect = objc2::msg_send![titlebar, frame];
        const TARGET_FROM_TOP: f64 = 22.0;
        const BASELINE_FROM_TOP: f64 = 16.0;
        // 窗口坐标系 y 轴向上：要离顶部更远，就要把标题栏层往下推，即负数。
        let dy = BASELINE_FROM_TOP - TARGET_FROM_TOP; // = -6.0
        let titlebar_shifted = NSPoint::new(titlebar_rect.origin.x, titlebar_rect.origin.y + dy);

        // 幂等：标题栏层默认贴着容器顶部（y = 容器高 - 标题栏高）。已经被挪下去过
        // 就不再重复。窗口缩放时 AppKit 会把它摆回顶部，那时判断自然失效，下一次
        // 调用会重新挪——正好是我们想要的。
        let parent: NSRect = objc2::msg_send![superview, frame];
        let baseline_y = parent.size.height - titlebar_rect.size.height;
        if titlebar_rect.origin.y < baseline_y - 0.5 {
            return;
        }

        // 只挪标题栏层，内容层（连同 webview 顶栏）保持在原位。
        let _: () = objc2::msg_send![titlebar, setFrameOrigin: titlebar_shifted];
    }
}

/// 在层里找标题栏层（`NSTitlebarView`）。
///
/// 只认类名里带 `Titlebar` 的那个私有视图：它是按钮的唯一父视图，AppKit 重排
/// 标题栏时也只动它和内容层这两个兄弟。
#[cfg(target_os = "macos")]
unsafe fn titlebar_layer(
    superview: *mut objc2::runtime::AnyObject,
) -> Option<*mut objc2::runtime::AnyObject> {
    for view in subviews(superview) {
        if class_name(view).contains("Titlebar") {
            return Some(view);
        }
    }
    None
}

#[cfg(target_os = "macos")]
unsafe fn subviews(
    superview: *mut objc2::runtime::AnyObject,
) -> Vec<*mut objc2::runtime::AnyObject> {
    let array: *mut objc2::runtime::AnyObject = objc2::msg_send![superview, subviews];
    if array.is_null() {
        return Vec::new();
    }
    let count: usize = objc2::msg_send![array, count];
    (0..count)
        .map(|index| objc2::msg_send![array, objectAtIndex: index])
        .filter(|view: &*mut objc2::runtime::AnyObject| !view.is_null())
        .collect()
}

#[cfg(target_os = "macos")]
unsafe fn class_name(view: *mut objc2::runtime::AnyObject) -> String {
    let object: &objc2::runtime::AnyObject = &*view;
    object.class().name().to_string_lossy().into_owned()
}

#[cfg(not(target_os = "macos"))]
pub(crate) fn lower_traffic_lights(_window: &tauri::WebviewWindow) {}

/// 在窗口首次上屏之后再补一次位移。窗口刚 build 出来时标题栏子视图还没摆好，
/// `standardWindowButton` 取不到按钮；AppKit 要等这一轮布局跑完才有。用主线程
/// 排一个短延迟而不是固定 sleep 一个后台线程：改原生视图必须在主线程上做。
#[cfg(target_os = "macos")]
fn retry_lower_traffic_lights(window: tauri::WebviewWindow) {
    let handle = window.clone();
    std::thread::spawn(move || {
        for delay in [120u64, 400] {
            std::thread::sleep(std::time::Duration::from_millis(delay));
            let w = handle.clone();
            let _ = handle.run_on_main_thread(move || lower_traffic_lights(&w));
        }
    });
}

#[cfg(not(target_os = "macos"))]
fn retry_lower_traffic_lights(_window: tauri::WebviewWindow) {}

#[cfg(not(target_os = "android"))]
/// `hide_title` only affects what macOS draws in the titlebar: the window keeps its
/// accessibility title either way, so the packaged-app check still finds "Copher".
/// The error page is the one window that wants its text visible, because there the
/// titlebar is the only place the reason is guaranteed to be readable.
fn open(app: &AppHandle, url: WebviewUrl, title: &str, hide_title: bool) -> Result<(), String> {
    if app.get_webview_window("main").is_some() {
        return Ok(());
    }
    let builder = WebviewWindowBuilder::new(app, "main", url)
        .title(title)
        .inner_size(1323.0, 716.0)
        .min_inner_size(760.0, 480.0)
        // Tauri's own drag-drop handler swallows file drops before the page sees
        // them; the composer takes files through HTML5 drop, so the webview must
        // keep the events.
        .disable_drag_drop_handler()
        .visible(false);
    #[cfg(target_os = "macos")]
    let builder = if hide_title {
        // 顶栏是 webview 自己画的，原生标题栏只留交通灯按钮浮在上面。
        // Overlay 让 webview 延伸到窗口最顶部，于是壁纸和无壁纸时的主题色
        // 能真正覆盖到 macOS 的 dock/交通灯那一条，而不是应用一层原生纯色。
        builder
            .hidden_title(true)
            .title_bar_style(TitleBarStyle::Overlay)
    } else {
        builder
    };
    #[cfg(not(target_os = "macos"))]
    let builder = builder;
    #[cfg(debug_assertions)]
    let builder = builder.devtools(true);
    let window = builder.build().map_err(|e| e.to_string())?;
    // 顶部交通灯栏是原生窗口区域，网页 CSS 覆盖不到；默认白色 Aqua 会和深色主题
    // 脱节。把窗口背景设成深色画布色，让这一条至少跟随应用主题而不是始终白。
    // 桌面壳默认主题就是深色，所以这里取深色画布色 #0b0d11。
    let _ = window.set_background_color(Some(window_theme_color("dark")));
    // 交通灯默认贴着窗口顶端，比网页顶栏里的图标与文字高出半个按钮；下移到同一条
    // 水平线上。窗口此刻 visible(false)，标题栏往往还没布局好，先试一次。
    // 幂等由 lower_traffic_lights 内部的记账保证。
    lower_traffic_lights(&window);
    // AppKit 在窗口真正上屏后才把标题栏子视图摆好，同步那次可能扑空。排一个短延迟
    // 重试兜住这种情况；已经平移过的话它什么都不做。
    retry_lower_traffic_lights(window.clone());
    // 唤醒模式启动时窗口要直接藏进托盘：先 show() 再让页面收起会有一次闪烁，
    // 而且收起动画结束前窗口是可见的（用户看到的"显示两遍"）。
    if !settings::load(app).wake {
        let _ = window.show();
        let _ = window.set_focus();
        // 可见之后标题栏才布局完，此时才能拿到三个按钮。
        lower_traffic_lights(&window);
    }
    Ok(())
}

#[cfg(not(target_os = "android"))]
fn show_main(app: &AppHandle) {
    crate::ambient::show_main(app);
}

#[cfg(not(target_os = "android"))]
/// Leaves the user on something readable instead of a blank webview.
///
/// Before any window exists that is the packaged placeholder page; afterwards the
/// page is already on screen, so only the title and a notification change.
pub(crate) fn failed(app: &AppHandle, reason: &str, log_path: &std::path::Path) {
    eprintln!("[copher-desktop] {reason}（日志：{}）", log_path.display());
    let _ = app
        .notification()
        .builder()
        .title("Copher 本地服务没能运行")
        .body(format!("{reason}\n日志：{}", log_path.display()))
        .show();

    match app.get_webview_window("main") {
        Some(window) => {
            let _ = window.set_title("Copher Freetokens — 本地服务已退出");
        }
        None => {
            let _ = open(
                app,
                WebviewUrl::App("index.html".into()),
                "Copher Freetokens — 本地服务没能就绪",
                false,
            );
        }
    }
}

#[cfg(not(target_os = "android"))]
/// 输入框下方那枚工作目录标签走这条路：`-dir` 是服务端定项目的唯一入口，所以换目录必须由壳
/// 重启 sidecar。壳起来后给页面发事件让它重新取数据，页面不再整页导航。
#[tauri::command]
async fn choose_workspace(app: AppHandle) -> Result<(), String> {
    tray::change_workspace(&app).await
}

#[cfg(not(target_os = "android"))]
/// 只挑一个目录并把路径交回去，不切工作区：侧栏「工作区」里新建分类走这条路。
///
/// 和 `choose_workspace` 的区别要紧：那条命令会把 `-dir` 改掉并重启 sidecar，整个应用
/// 换到新目录上；这里选中的目录只是页面里的一个分类，服务端仍停在原来的工作区。
/// 取消（`Err("cancelled")`）不算错，调用方安静收场。
#[tauri::command]
async fn pick_folder(app: AppHandle, title: Option<String>) -> Result<String, String> {
    let start_dir = {
        let current = settings::load(&app);
        saved_workspace(&app, &current)
    };
    let picked = {
        let app = app.clone();
        let title = title.unwrap_or_else(|| "选择工作区目录".into());
        tauri::async_runtime::spawn_blocking(move || {
            tauri_plugin_dialog::DialogExt::dialog(&app)
                .file()
                .set_directory(&start_dir)
                .set_title(&title)
                .blocking_pick_folder()
        })
        .await
        .map_err(|e| e.to_string())?
    };
    let Some(tauri_plugin_dialog::FilePath::Path(dir)) = picked else {
        return Err("cancelled".into());
    };
    Ok(dir.to_string_lossy().into_owned())
}

/// 「工作区」里添加分类走的那条路。
///
/// 它一开始挂在 `tauri::command` 上，但网页端调不到：这台窗口加载的是
/// http://127.0.0.1:<port> 这样的远端 origin，壳只放行 capabilities 里点名的命令，
/// 而 tauri-build 只认它自己见过的命令（上面 generate_handler! 里那批）生出的
/// allow-* 权限名，一个「没见过」的 allow-pick-folder 会让整个构建在 build.rs 里 panic。
/// 与其给远端页面开一条读本机路径的通道，不如让 Rust 自己弹框：
/// 侧栏那颗加号改调 `show_workspace_picker`，选完用 `workspace_picker_event` 发回来。
/// 和命令一样，取消（`error: "cancelled"`）不算错，前端安静收场。
///
/// 载荷必须是页面看得懂的 JSON（`{request, dir, error}`），不能直接发 `Result`：
/// serde 把 `Result<String, String>` 序列化成 `{"Ok": "<路径>"}`，页面按目录收的时候
/// 认不出这个形状，于是每次成功都被当成取消——选了目录回来什么都没发生，用户只能
/// 反复重点。`request` 是页面这次点击生成的标记，事件和兜底文件两路都带着它回去，
/// 页面只认领自己的那一条，上一次选择残留在文件里也冒充不了这次的结果。
#[cfg(not(target_os = "android"))]
#[tauri::command]
fn show_workspace_picker(app: AppHandle, request: Option<String>) -> Result<(), String> {
    let start_dir = {
        let current = settings::load(&app);
        saved_workspace(&app, &current)
    };
    let request = request.unwrap_or_default();
    let result_file = std::env::temp_dir().join("copher-workspace-picker.txt");
    // 清掉上一次的选择：事件偶发到不了时前端会轮询兜底文件，旧文件会让这次对话框
    // 还没选完就先把上次的目录当成结果，用户看到「加了个我没选的工作区」。
    // 有 request 在，就算清空慢了一步，页面也不会把旧内容当成这次的结果。
    let _ = std::fs::remove_file(&result_file);
    let handle = app.clone();
    tauri::async_runtime::spawn(async move {
        let picked = {
            let app = handle.clone();
            tauri::async_runtime::spawn_blocking(move || {
                tauri_plugin_dialog::DialogExt::dialog(&app)
                    .file()
                    .set_directory(&start_dir)
                    .set_title("添加工作区")
                    .blocking_pick_folder()
            })
            .await
        };
        let (dir, error) = match picked {
            Ok(Some(tauri_plugin_dialog::FilePath::Path(dir))) => {
                (Some(dir.to_string_lossy().into_owned()), None)
            }
            Ok(Some(_)) | Ok(None) => (None, Some("cancelled".to_string())),
            Err(e) => (None, Some(e.to_string())),
        };
        let payload = serde_json::json!({
            "request": request,
            "dir": dir,
            "error": error,
        });
        // 事件先发，文件兜底：只要有一个通道到得了前端，添加工作区就不会再「点了没反应」。
        // 取消/出错也写进去——只守着事件的话，事件一旦丢了这次 promise 永远落地不了。
        if let Ok(text) = serde_json::to_string(&payload) {
            let _ = std::fs::write(&result_file, text.as_bytes());
        }
        let _ = tauri::Emitter::emit(&handle, "workspace_picker_event", payload);
    });
    Ok(())
}

#[cfg(not(target_os = "android"))]
/// 预览的全屏要占满整个应用窗口，而不是网页里的一块矩形：窗口级全屏只能由壳下达。
/// 浏览器里打开时调不到这个命令，前端自己退回 DOM 全屏。
#[tauri::command]
fn set_window_fullscreen(app: AppHandle, on: bool) -> Result<(), String> {
    let window = app.get_webview_window("main").ok_or("主窗口已不存在")?;
    window.set_fullscreen(on).map_err(|e| e.to_string())
}

#[cfg(not(target_os = "android"))]
/// 设置页「添加壁纸」的落点：弹原生图片选择器，把选中的图片读成 data URL 交给页面。
/// 走 data URL 而不是文件路径：页面是 http://127.0.0.1 的远程 origin，无法直接读本地
/// 文件；base64 一份交给前端存 localStorage，重启后仍在。取消（Err("cancelled")）
/// 不算错，调用方安静收场。
#[tauri::command]
async fn choose_wallpaper(app: AppHandle) -> Result<String, String> {
    let picked = {
        let app = app.clone();
        tauri::async_runtime::spawn_blocking(move || {
            tauri_plugin_dialog::DialogExt::dialog(&app)
                .file()
                .add_filter("Images", &["png", "jpg", "jpeg", "webp", "gif", "bmp"])
                .blocking_pick_file()
        })
        .await
        .map_err(|e| e.to_string())?
    };
    let Some(tauri_plugin_dialog::FilePath::Path(path)) = picked else {
        return Err("cancelled".into());
    };
    let bytes = std::fs::read(&path).map_err(|e| e.to_string())?;
    let mime = match path
        .extension()
        .and_then(|e| e.to_str())
        .unwrap_or("")
        .to_ascii_lowercase()
        .as_str()
    {
        "jpg" | "jpeg" => "image/jpeg",
        "webp" => "image/webp",
        "gif" => "image/gif",
        "bmp" => "image/bmp",
        _ => "image/png",
    };
    let b64 = base64::Engine::encode(&base64::engine::general_purpose::STANDARD, &bytes);
    Ok(format!("data:{};base64,{}", mime, b64))
}

#[cfg(not(target_os = "android"))]
/// 更新装好后重启整个应用。sidecar 的二进制已被替换，但跑着的进程还是旧 inode，
/// 只有重启才会拉起新版本；RunEvent::Exit 会顺带关掉旧 sidecar。
#[tauri::command]
fn restart_app(app: AppHandle) {
    app.restart();
}

#[cfg(not(target_os = "android"))]
/// 回合详情的一键导出在壳里的落点：webview 装的是远程页面，`<a download>` 在这里不可靠，
/// 所以由壳弹原生「另存为」对话框、把文本写下去。浏览器里调不到这个命令，前端自己退回
/// 锚点下载。用户取消（Err("cancelled")）不算错，页面照常安静收场。
#[tauri::command]
async fn save_text_file(app: AppHandle, content: String, name: String) -> Result<(), String> {
    let picked = {
        let app = app.clone();
        tauri::async_runtime::spawn_blocking(move || {
            tauri_plugin_dialog::DialogExt::dialog(&app)
                .file()
                .set_file_name(&name)
                .blocking_save_file()
        })
        .await
        .map_err(|e| e.to_string())?
    };
    let Some(tauri_plugin_dialog::FilePath::Path(path)) = picked else {
        return Err("cancelled".into());
    };
    std::fs::write(&path, content.as_bytes()).map_err(|e| e.to_string())
}
