use serde::{Deserialize, Serialize};
use std::path::PathBuf;
use tauri::{AppHandle, Manager};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct WindowPosition {
    pub x: i32,
    pub y: i32,
}

/// The shell's own choices, kept beside the window's state and deliberately out
/// of copher's config file: none of this is something the agent reads.
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(default)]
pub struct Settings {
    /// The workspace `copher serve -dir` runs in.
    pub workspace: Option<String>,
    /// Closing the window hides it to the tray instead of quitting the app.
    pub close_to_tray: bool,
    /// A database the shell should hand to the server, overriding copher's own
    /// resolution. Unset is the normal case: it means the desktop app opens the
    /// same sessions the TUI and CLI wrote.
    pub db: Option<String>,
    /// The loopback port the sidecar answered on last time it started cleanly.
    /// Kept so the window's origin — and with it its localStorage — survives a
    /// restart; see `server::start`.
    pub port: Option<u16>,
    /// The bearer token handed to the sidecar. Kept across restarts so a phone
    /// that stored it in its TokenGate keeps working after the desktop app is
    /// relaunched; see `server::start`. Generated once, then reused.
    pub token: Option<String>,
    /// 唤醒模式是否开启。开启后窗口收成灵感球并隐藏到后台。
    pub wake: bool,
    /// 唤醒模式的全局快捷键，格式如 "CommandOrControl+Shift+W"。
    pub wake_hotkey: Option<String>,
    pub notifier_position: Option<WindowPosition>,
    pub tasks_position: Option<WindowPosition>,
}

impl Default for Settings {
    fn default() -> Self {
        // A tray the user cannot find is a vanished app, so the default is the
        // boring one: closing the window quits.
        Self {
            workspace: None,
            close_to_tray: false,
            db: None,
            port: None,
            token: None,
            wake: false,
            wake_hotkey: Some("CommandOrControl+Shift+W".into()),
            notifier_position: None,
            tasks_position: None,
        }
    }
}

fn path(app: &AppHandle) -> Result<PathBuf, String> {
    let dir = match crate::state::dir() {
        Some(dir) => dir.join("Config"),
        None => app.path().app_config_dir().map_err(|e| e.to_string())?,
    };
    Ok(dir.join("copher-desktop.json"))
}

/// load reads the settings file. A missing or unreadable file is defaults, not
/// an error: the app has to open even when its own preferences are broken.
pub fn load(app: &AppHandle) -> Settings {
    let Ok(file) = path(app) else {
        return Settings::default();
    };
    match std::fs::read_to_string(file) {
        Ok(raw) => serde_json::from_str(&raw).unwrap_or_default(),
        Err(_) => Settings::default(),
    }
}

pub fn save(app: &AppHandle, settings: &Settings) -> Result<(), String> {
    let file = path(app)?;
    if let Some(dir) = file.parent() {
        std::fs::create_dir_all(dir).map_err(|e| e.to_string())?;
    }
    std::fs::write(
        &file,
        serde_json::to_vec_pretty(settings).map_err(|e| e.to_string())?,
    )
    .map_err(|e| e.to_string())
}
