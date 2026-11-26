//! 手机端壳：远程客户端，不拉 sidecar、不建托盘。
//!
//! 只做一件事——加载打包进包的 web UI 静态产物。远程 copher serve 的地址与
//! token 由前端的 TokenGate 处理，后端不需要在这里知道任何连接细节。

use tauri::{WebviewUrl, WebviewWindowBuilder};

use crate::fcm;

/// Runs the mobile shell.
///
/// 手机端没有窗口要按端口和 token 去拼 URL，所以没有 sidecar 启动的等待：
/// 一进 setup 就同步建一个全屏窗口，加载 `frontendDist` 里打包的 web UI。
/// Android 上窗口必须在主线程创建，不能用 async spawn，否则 Activity 起完
/// 还没有 webview，甚至直接崩掉。
///
/// Tauri v2 在 Android 上要求入口函数用 `#[tauri::mobile_entry_point]` 标注，
/// 它生成 Gradle 校验 `.so` 时所需的 JNI 入口符号，缺失会导致构建失败。
#[cfg_attr(target_os = "android", tauri::mobile_entry_point)]
pub fn run() {
    tauri::Builder::default()
        // FCM 插件让前端能取 FCM token 并接收 fcm-message 推送事件；
        // 通知插件负责本地通知（Android 上 FCM 推送由 FcmService 直接弹系统通知）。
        .plugin(fcm::init())
        .plugin(tauri_plugin_notification::init())
        .setup(|app| {
            // 同步创建主窗口并加载打包进 APK 的静态页面。WebviewUrl::App 指向
            // frontendDist 的根，即 assets/index.html。
            WebviewWindowBuilder::new(app, "main", WebviewUrl::App("index.html".into()))
                .title("Copher")
                .resizable(true)
                .build()?;
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("构建 Copher 手机端失败")
        .run(|_app, _event| {});
}
