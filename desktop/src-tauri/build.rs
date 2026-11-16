fn main() {
    // The window loads http://127.0.0.1:<port>, a remote origin as far as Tauri is
    // concerned, so every command the page may invoke has to be declared here and
    // allowed in capabilities/default.json — otherwise the ACL rejects the call
    // before any Rust code sees it.
    tauri_build::try_build(tauri_build::Attributes::new().app_manifest(
        tauri_build::AppManifest::new().commands(&[
            "choose_workspace",
            "set_window_fullscreen",
            "save_text_file",
        ]),
    ))
    .unwrap();
}
