#[cfg(not(target_os = "android"))]
mod env;
#[cfg(not(target_os = "android"))]
mod freetokens;
mod fcm;
#[cfg(not(target_os = "android"))]
mod server;
#[cfg(not(target_os = "android"))]
mod settings;
#[cfg(not(target_os = "android"))]
mod state;
#[cfg(not(target_os = "android"))]
mod tray;
#[cfg(target_os = "android")]
pub mod mobile;

#[cfg(not(target_os = "android"))]
use std::path::PathBuf;

#[cfg(not(target_os = "android"))]
use settings::Settings;
#[cfg(not(target_os = "android"))]
use tauri::{AppHandle, Manager, RunEvent, WebviewUrl, WebviewWindowBuilder, WindowEvent};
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
        // A login item, not a LaunchAgent: the user toggles this from the tray and
        // expects it in System Settings > Login Items.
        .plugin(tauri_plugin_autostart::init(
            MacosLauncher::AppleScript,
            None,
        ))
        .manage(Server::default())
        .manage(freetokens::FreeTokens::new())
        // The window is a remote origin, so anything it may ask the shell for is a
        // command listed here. Today that is one thing: a new workspace.
        .invoke_handler(tauri::generate_handler![
            choose_workspace,
            set_window_fullscreen,
            restart_app,
            save_text_file,
            freetokens::freetokens_admin_token,
            freetokens::freetokens_admin_addr,
            freetokens::freetokens_restart,
            freetokens::freetokens_import_config
        ])
        .setup(|app| {
            let handle = app.handle().clone();
            app.manage(tray::build(&handle)?);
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
                    let log = server::log_path(&handle).unwrap_or_default();
                    failed(&handle, &reason, &log);
                }
            });
            Ok(())
        })
        .on_window_event(|window, event| {
            // Hiding instead of closing is what keeps the sidecar and the tray alive
            // while the window is out of the way.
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
    // A workspace switch restarts the sidecar, and since the port and the token both
    // survive it, the window already sits on the URL the new process answers. Navigating
    // anyway would tear down the page for nothing: the white frame, the lost scroll, the
    // composer text. So the shell tells the page to reload its own data instead, and the
    // window, its URL and everything the user typed stay put.
    //
    // The fallback is the old path: the first start (no window yet), or a retry that had
    // to take a different port.
    let same = app.state::<Server>().serves_same_address(started.port, &started.token);
    if same && !hard {
        if let Some(window) = app.get_webview_window("main") {
            tauri::Emitter::emit(app, "copher://workspace-changed", dir)
                .map_err(|e| format!("{e}（日志：{}）", started.log_path.display()))?;
            // The tray can switch workspaces while the window is hidden in it: same
            // courtesy `show_url` used to pay on the way.
            let _ = window.show();
            let _ = window.set_focus();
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
    show_url(app, &url).map_err(|e| format!("{e}（日志：{}）", started.log_path.display()))
}

#[cfg(not(target_os = "android"))]
/// Navigates the existing window, or builds it when this is the first start.
fn show_url(app: &AppHandle, url: &str) -> Result<(), String> {
    let parsed = parse_url(url)?;
    match app.get_webview_window("main") {
        Some(window) => {
            let _ = window.show();
            window.navigate(parsed).map_err(|e| e.to_string())?;
            let _ = window.set_focus();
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
    if let Some(dir) = current.workspace.as_ref().filter(|dir| !dir.trim().is_empty()) {
        return PathBuf::from(dir);
    }
    app.path()
        .home_dir()
        .unwrap_or_else(|_| PathBuf::from("/"))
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
    if let Some(dir) = std::env::var("COPHER_WORKSPACE").ok().filter(|dir| !dir.trim().is_empty()) {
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
        builder.hidden_title(true)
    } else {
        builder
    };
    #[cfg(not(target_os = "macos"))]
    let builder = builder;
    #[cfg(debug_assertions)]
    let builder = builder.devtools(true);
    let window = builder.build().map_err(|e| e.to_string())?;
    let _ = window.show();
    let _ = window.set_focus();
    Ok(())
}

#[cfg(not(target_os = "android"))]
fn show_main(app: &AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.unminimize();
        let _ = window.show();
        let _ = window.set_focus();
    }
}

#[cfg(not(target_os = "android"))]
/// Leaves the user on something readable instead of a blank webview.
///
/// Before any window exists that is the packaged placeholder page; afterwards the
/// page is already on screen, so only the title and a notification change.
pub(crate) fn failed(app: &AppHandle, reason: &str, log_path: &std::path::Path) {
    eprintln!(
        "[copher-desktop] {reason}（日志：{}）",
        log_path.display()
    );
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
