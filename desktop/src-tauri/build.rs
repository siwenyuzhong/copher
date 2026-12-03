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
            "ambient_collapse",
            "ambient_restore",
            "ambient_hide",
            "ambient_set_mode",
            "ambient_get_mode",
            "ambient_close",
            "ambient_wake_view",
            "ambient_open_tasks",
            // 下面这些只在壳自己那边调用（托盘、设置、跳转），页面并不直接 invoke，
            // 但 tauri-build 只给它名单里出现过的命令生成 allow-* 权限名，
            // capabilities 里写了不在名单的项就会在 build.rs 里 panic。
            "pick_folder",
            "show_workspace_picker",
            "restart_app",
            "choose_wallpaper",
            "set_window_theme_color",
            "freetokens_admin_token",
            "freetokens_admin_addr",
            "freetokens_restart",
            "freetokens_import_config",
            "freetokens_status",
            "freetokens_start",
            "freetokens_stop",
        ]),
    ))
    .unwrap();

    // On Android the Tauri CLI does not copy the frontend dist into the Gradle
    // project's assets directory, and the Gradle Rust plugin callback re-runs
    // `cargo build` (which regenerates the gen/ tree), so any manual copy would be
    // lost. Do it here instead: every `cargo build` — whether triggered by the CLI
    // directly or by Gradle's Rust plugin — re-runs this script and re-syncs the
    // frontend assets into the Android project.
    if let Some(project_path) = std::env::var_os("TAURI_ANDROID_PROJECT_PATH") {
        let project_path = std::path::PathBuf::from(project_path);
        let assets_dir = project_path.join("app/src/main/assets");
        // Write a probe file so we can verify the copy ran even when cargo
        // swallows the build script's stderr.
        std::fs::write(
            project_path.join("build_probe.txt"),
            format!(
                "project={}\nassets={}\n",
                project_path.display(),
                assets_dir.display()
            ),
        )
        .ok();

        // Read frontendDist from tauri.android.conf.json (relative to src-tauri,
        // which is the current working directory when build.rs runs).
        let config_path = std::path::Path::new("tauri.android.conf.json");
        let mut probe = format!(
            "project={}\nassets={}\n",
            project_path.display(),
            assets_dir.display()
        );
        if let Ok(config_text) = std::fs::read_to_string(config_path) {
            probe.push_str(&format!("config_exists=true\n"));
            if let Some(dist) = extract_json_string_field(&config_text, "frontendDist") {
                let dist_path = std::path::Path::new(&dist);
                probe.push_str(&format!(
                    "dist={}\ndist_exists={}\n",
                    dist,
                    dist_path.exists()
                ));
                if dist_path.exists() {
                    copy_dir_contents(dist_path, &assets_dir);
                    probe.push_str("copied=true\n");
                    println!("cargo:rerun-if-changed={}", dist_path.display());

                    // Ensure Gradle's asset merge tasks wait for the Rust build
                    // (which runs this build script and copies the frontend into
                    // src/main/assets). Without this dependency, merge*Assets may
                    // execute before the copy lands, silently dropping _next/.
                    let app_dir = project_path.join("app");
                    let gradle_file = app_dir.join("build.gradle.kts");
                    if let Ok(gradle_text) = std::fs::read_to_string(&gradle_file) {
                        if !gradle_text.contains("build.rs: asset-merge-depends-on-rust") {
                            let dep_block = "\n\
                        // build.rs: asset-merge-depends-on-rust
                        afterEvaluate {
                            tasks.matching { it.name.startsWith(\"merge\") && it.name.contains(\"Assets\") }
                                .configureEach { dependsOn(tasks.named(\"rustBuildUniversalRelease\")) }
                        }
                        ";
                            std::fs::write(&gradle_file, format!("{}{}", gradle_text, dep_block))
                                .ok();
                        }
                    }
                    // AGP 9's default ignoreAssetsPattern includes `<dir>_*`,
                    // which silently drops Next.js's `_next/` asset directory.
                    // Override it with a pattern that keeps underscore-prefixed
                    // directories while still excluding VCS/media junk.
                    const IGNORE_MARKER: &str = "build.rs: keep-underscore-assets";
                    if let Ok(mut gradle_text) = std::fs::read_to_string(&gradle_file) {
                        if !gradle_text.contains(IGNORE_MARKER) {
                            if let Some(pos) = gradle_text.find("    compileSdk = ") {
                                let line_end = gradle_text[pos..]
                                    .find('\n')
                                    .map(|i| pos + i + 1)
                                    .unwrap_or(gradle_text.len());
                                let ignore_line = format!(
                                    "    // {}\n    androidResources.ignoreAssetsPattern = \"!.svn;!.git;!.DS_Store;!*.db;!*.pcm;!*.mp4;!*.m4a;!*.wav;!*.ogg;!*.flac;!*.mid;!*.midi;!*.amr;!*.mp3;!*.aab;!*.webm;!*.mkv;!*.avi;!*.mov;!*.wmv;!*.flv;!*.m4v;!*.mpeg;!*.mpg;!*.3gp;!*.3gpp;!*.ts\"\n",
                                    IGNORE_MARKER
                                );
                                gradle_text.insert_str(line_end, &ignore_line);
                                std::fs::write(&gradle_file, gradle_text).ok();
                            }
                        }
                        // The phone reaches the desktop server over plain HTTP on
                        // the LAN. Release builds default to usesCleartextTraffic=false,
                        // which blocks that; allow it so the remote URL works.
                        if let Ok(gradle_text) = std::fs::read_to_string(&gradle_file) {
                            if gradle_text.contains(
                                "manifestPlaceholders[\"usesCleartextTraffic\"] = \"false\"",
                            ) {
                                let updated = gradle_text.replace(
                                    "manifestPlaceholders[\"usesCleartextTraffic\"] = \"false\"",
                                    "manifestPlaceholders[\"usesCleartextTraffic\"] = \"true\"",
                                );
                                std::fs::write(&gradle_file, updated).ok();
                            }
                        }
                        // R8 strips/renames the reflection-loaded Tauri plugin classes
                        // (FcmPlugin/FcmService) in release builds, causing an immediate
                        // crash on launch. Keep release unminified until proper keep
                        // rules are in place.
                        if let Ok(gradle_text) = std::fs::read_to_string(&gradle_file) {
                            let needle = "            optimization {\n               enable = true\n            }";
                            if gradle_text.contains(needle) {
                                let updated = gradle_text.replacen(
                                    needle,
                                    "            optimization {\n               enable = false\n            }",
                                    1,
                                );
                                std::fs::write(&gradle_file, updated).ok();
                            }
                        }
                    }
                }
            } else {
                probe.push_str("dist=not_found\n");
            }
        } else {
            probe.push_str("config_exists=false\n");
        }
        // Edge-to-edge draws the webview under the status bar, hiding the top
        // bar on phones. Disable it so Android leaves room for the status bar.
        let main_activity =
            project_path.join("app/src/main/java/com/copher/desktop/MainActivity.kt");
        if let Ok(kt) = std::fs::read_to_string(&main_activity) {
            let patched = kt
                .replace("import androidx.activity.enableEdgeToEdge\n", "")
                .replace("    enableEdgeToEdge()\n", "");
            if patched != kt {
                std::fs::write(&main_activity, patched).ok();
            }
        }
        std::fs::write(project_path.join("build_probe.txt"), probe).ok();
    }
}

/// Extracts the value of a string field from a JSON object using a simple
/// substring search — avoids pulling in serde_json as a build dependency.
fn extract_json_string_field(text: &str, field: &str) -> Option<String> {
    let key = format!("\"{field}\"");
    let start = text.find(&key)?;
    let rest = &text[start + key.len()..];
    // Skip whitespace and the colon
    let rest = rest.trim_start();
    let rest = rest.strip_prefix(':')?;
    let rest = rest.trim_start();
    // The value should be a quoted string
    let value_start = rest.find('"')?;
    let after_quote = &rest[value_start + 1..];
    let value_end = after_quote.find('"')?;
    Some(after_quote[..value_end].to_string())
}

/// Copies all files and subdirectories from `src` into `dst`, creating `dst`
/// if it doesn't exist.
fn copy_dir_contents(src: &std::path::Path, dst: &std::path::Path) {
    if !src.is_dir() {
        return;
    }
    std::fs::create_dir_all(dst).ok();
    if let Ok(entries) = std::fs::read_dir(src) {
        for entry in entries {
            let entry = match entry {
                Ok(e) => e,
                Err(_) => continue,
            };
            let src_path = entry.path();
            let dst_path = dst.join(entry.file_name());
            let file_type = match entry.file_type() {
                Ok(ft) => ft,
                Err(_) => continue,
            };
            if file_type.is_dir() {
                copy_dir_contents(&src_path, &dst_path);
            } else {
                if std::fs::copy(&src_path, &dst_path).is_err() {
                    eprintln!(
                        "build.rs: 拷贝 {} -> {} 失败",
                        src_path.display(),
                        dst_path.display()
                    );
                }
            }
        }
    }
}
