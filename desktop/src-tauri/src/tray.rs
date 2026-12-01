//! The tray: the app's controls while the window is nowhere to be seen.
//!
//! The menu is rebuilt rather than patched after a toggle changes, because the
//! checked items then read their state from the same place the rest of the app
//! does — one code path, and no chance of a menu that lies about the setting.

use tauri::menu::{CheckMenuItem, Menu, MenuBuilder, MenuItem, PredefinedMenuItem};
use tauri::tray::{TrayIcon, TrayIconBuilder};
use tauri::{AppHandle, Manager};
use tauri_plugin_autostart::ManagerExt as _;

use crate::server::Server;
use crate::settings;

pub const SHOW_HIDE: &str = "show-hide";
pub const CHOOSE_WORKSPACE: &str = "choose-workspace";
pub const RECONNECT: &str = "reconnect";
pub const AUTOSTART: &str = "autostart";
pub const CLOSE_TO_TRAY: &str = "close-to-tray";
pub const WAKE: &str = "wake";

/// Managed so a toggle can hand the rebuilt menu back to the icon that is showing.
pub struct Tray(pub TrayIcon);

pub fn build(app: &AppHandle) -> tauri::Result<Tray> {
    // Without an image macOS creates a status item of zero width: the tray menu
    // then exists, responds to nothing, and cannot be opened.
    let Some(image) = app.default_window_icon() else {
        return Err(tauri::Error::Io(std::io::Error::new(
            std::io::ErrorKind::NotFound,
            "no tray icon",
        )));
    };
    let icon = TrayIconBuilder::with_id("copher")
        .menu(&menu(app)?)
        .icon(image.clone())
        .tooltip("Copher")
        .on_menu_event(|app, event| match event.id().as_ref() {
            SHOW_HIDE => toggle_window(app),
            CHOOSE_WORKSPACE => {
                let app = app.clone();
                tauri::async_runtime::spawn(async move {
                    if let Err(e) = change_workspace(&app).await {
                        eprintln!("[copher-desktop] 更换工作目录失败: {e}");
                    }
                });
            }
            RECONNECT => {
                let app = app.clone();
                tauri::async_runtime::spawn(async move {
                    if let Err(e) = reconnect(&app, true).await {
                        eprintln!("[copher-desktop] 重新连接失败: {e}");
                        crate::failed(&app, &e, &crate::server::log_path(&app).unwrap_or_default());
                    }
                });
            }
            AUTOSTART => {
                let autostart = app.autolaunch();
                let enabled = autostart.is_enabled().unwrap_or(false);
                let result = if enabled {
                    autostart.disable()
                } else {
                    autostart.enable()
                };
                if let Err(e) = result {
                    eprintln!("[copher-desktop] 开机自动启动设置失败: {e}");
                }
                let _ = refresh(app);
            }
            CLOSE_TO_TRAY => {
                let mut current = settings::load(app);
                current.close_to_tray = !current.close_to_tray;
                if let Err(e) = settings::save(app, &current) {
                    eprintln!("[copher-desktop] 设置没能保存: {e}");
                }
                let _ = refresh(app);
            }
            WAKE => {
                let mut current = settings::load(app);
                current.wake = !current.wake;
                let on = current.wake;
                if let Err(e) = settings::save(app, &current) {
                    eprintln!("[copher-desktop] 设置没能保存: {e}");
                }
                crate::ambient::update_hotkey(app, &current);
                if on {
                    if let Err(e) = crate::ambient::collapse(app) {
                        eprintln!("[copher-desktop] 收起窗口失败: {e}");
                    }
                } else {
                    crate::ambient::restore(app);
                }
                let _ = refresh(app);
            }
            _ => {}
        })
        .build(app)?;
    Ok(Tray(icon))
}

fn refresh(app: &AppHandle) -> tauri::Result<()> {
    if let Some(tray) = app.try_state::<Tray>() {
        tray.0.set_menu(Some(menu(app)?))?;
    }
    Ok(())
}

fn menu(app: &AppHandle) -> tauri::Result<Menu<tauri::Wry>> {
    let show = MenuItem::with_id(app, SHOW_HIDE, "显示/隐藏窗口", true, None::<&str>)?;
    let workspace = MenuItem::with_id(app, CHOOSE_WORKSPACE, "选择工作目录…", true, None::<&str>)?;
    let reconnect = MenuItem::with_id(app, RECONNECT, "重新连接本地服务", true, None::<&str>)?;
    let autostart = CheckMenuItem::with_id(
        app,
        AUTOSTART,
        "开机自动启动",
        true,
        app.autolaunch().is_enabled().unwrap_or(false),
        None::<&str>,
    )?;
    let current = settings::load(app);
    let close_to_tray = CheckMenuItem::with_id(
        app,
        CLOSE_TO_TRAY,
        "关闭窗口时留在托盘",
        true,
        current.close_to_tray,
        None::<&str>,
    )?;
    let wake = CheckMenuItem::with_id(app, WAKE, "唤醒模式", true, current.wake, None::<&str>)?;
    let quit = PredefinedMenuItem::quit(app, Some("退出 Copher"))?;
    MenuBuilder::new(app)
        .item(&show)
        .item(&PredefinedMenuItem::separator(app)?)
        .item(&workspace)
        .item(&reconnect)
        .item(&PredefinedMenuItem::separator(app)?)
        .item(&autostart)
        .item(&close_to_tray)
        .item(&PredefinedMenuItem::separator(app)?)
        .item(&wake)
        .item(&PredefinedMenuItem::separator(app)?)
        .item(&quit)
        .build()
}

fn toggle_window(app: &AppHandle) {
    let Some(window) = app.get_webview_window("main") else {
        return;
    };
    if window.is_visible().unwrap_or(false) {
        let _ = window.hide();
    } else {
        // 走 ambient::show_main：顺手作废一次还没执行的收起兜底，并让页面撤掉收起遮罩。
        crate::ambient::show_main(app);
    }
}

/// Asks for a new workspace and restarts the server on it.
///
/// The restart is not optional: `-dir` is how copher resolves the project, so a
/// window left on the old address would keep serving the old one. What is optional is
/// how the page finds out: on the address it already has, it is told to reload its own
/// data rather than navigated (see `crate::serve`).
///
/// Both entries reach it — the tray menu and the workspace chip under the input box,
/// which invokes the shell's `choose_workspace` command.
pub(crate) async fn change_workspace(app: &AppHandle) -> Result<(), String> {
    let current = settings::load(app);
    let start_dir = crate::saved_workspace(app, &current);
    let picked = {
        let app = app.clone();
        tauri::async_runtime::spawn_blocking(move || {
            tauri_plugin_dialog::DialogExt::dialog(&app)
                .file()
                .set_directory(&start_dir)
                .set_title("选择 copher 的工作目录")
                .blocking_pick_folder()
        })
        .await
        .map_err(|e| e.to_string())?
    };
    let Some(tauri_plugin_dialog::FilePath::Path(dir)) = picked else {
        return Ok(());
    };
    let mut updated = current.clone();
    updated.workspace = Some(dir.to_string_lossy().into_owned());
    settings::save(app, &updated)?;
    reconnect(app, false).await
}

/// Stops the sidecar and starts it again, then lets the window follow.
///
/// `hard` reloads the page instead of only refreshing it: it is how the tray's
/// 「重新连接本地服务」 recovers from a page that is itself the thing that is stuck.
pub(crate) async fn reconnect(app: &AppHandle, hard: bool) -> Result<(), String> {
    app.state::<Server>().shutdown();
    let current = settings::load(app);
    crate::serve(app, crate::saved_workspace(app, &current), &current, hard).await
}
