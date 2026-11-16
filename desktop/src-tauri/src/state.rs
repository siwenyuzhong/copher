use std::path::PathBuf;

/// A directory the shell keeps its own files in, given from outside.
///
/// macOS answers `app_config_dir()` and `app_log_dir()` out of `NSHomeDirectory`,
/// which ignores `$HOME`, so a smoke test that wants an untouched real home has to
/// name the place itself. Unset is the normal case: the files go where Tauri says.
pub fn dir() -> Option<PathBuf> {
    let raw = std::env::var("COPHER_DESKTOP_STATE").ok()?;
    let dir = raw.trim();
    (!dir.is_empty()).then(|| PathBuf::from(dir))
}

/// Whether this run keeps its state somewhere of its own.
///
/// Such a run is by definition not the instance the user already has open, so it
/// must neither hand off to that one nor be handed off to.
pub fn isolated() -> bool {
    dir().is_some()
}
