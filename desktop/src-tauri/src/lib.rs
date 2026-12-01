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
use tauri::{AppHandle, Manager, RunEvent, TitleBarStyle, WebviewUrl, WebviewWindowBuilder, WindowEvent};
#[cfg(not(target_os = "android"))]
use tauri_plugin_autostart::MacosLauncher;
#[cfg(not(target_os = "android"))]
use tauri_plugin_dialog::{DialogExt, FilePath};
#[cfg(not(target_os = "android"))]
use tauri_plugin_notification::NotificationExt;

#[cfg(not(target_os = "android"))]
use crate::server::Server;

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
            freetokens::freetokens_import_config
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
                freetokens::shutdown(app);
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
            tauri::Emitter::emit(app, "copher://workspace-changed", dir)
                .map_err(|e| format!("{e}（日志：{}）", started.log_path.display()))?;
            // 唤醒模式下别把主窗口叫回来：它此刻正放完收起动画躲在托盘里，
            // 一次 workspace 事件就 show() 会让界面突然出现又消失（用户抱怨的重复）。
            if !current.wake {
                ambient::show_main(app);
            }
            // sidecar 地址没变，预热窗还有效；只在还没建过时补建。
            ambient::prewarm(app);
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
    show_url(app, &url).map_err(|e| format!("{e}（日志：{}）", started.log_path.display()))?;
    // 走到这里说明 sidecar 地址是新的（首次启动或换过端口）。旧的预热窗带着失效 token，
    // 先销毁再重建，否则按快捷键会 show 出一个连不上后端的死页面。
    if let Some(stale) = app.get_webview_window("wake") {
        let _ = stale.close();
    }
    ambient::prewarm(app);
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
        None => open(app, WebviewUrl::External(parsed), "Copher", true),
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
        .inner_size(1240.0, 820.0)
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
    // 唤醒模式启动时窗口要直接藏进托盘：先 show() 再让页面收起会有一次闪烁，
    // 而且收起动画结束前窗口是可见的（用户看到的"显示两遍"）。
    if !settings::load(app).wake {
        let _ = window.show();
        let _ = window.set_focus();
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
            let _ = window.set_title("Copher — 本地服务已退出");
        }
        None => {
            let _ = open(
                app,
                WebviewUrl::App("index.html".into()),
                "Copher — 本地服务没能就绪",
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
