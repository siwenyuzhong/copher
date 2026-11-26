//! FCM 插件：在 Android 上注册自定义 Kotlin 插件，
//! 提供 `getToken` 命令让前端获取 FCM 注册 token。

use tauri::{
    plugin::{Builder, TauriPlugin},
    Runtime,
};

#[cfg(target_os = "android")]
const PLUGIN_IDENTIFIER: &str = "com.copher.desktop";

/// 构建 FCM 插件。在 `mobile.rs` 中通过 `.plugin(fcm::init())` 注册。
pub fn init<R: Runtime>() -> TauriPlugin<R> {
    Builder::new("fcm")
        .setup(|_app, api| {
            #[cfg(target_os = "android")]
            {
                // 注册 Kotlin FcmPlugin，前端通过 invoke("getToken") 调用
                let _handle = api.register_android_plugin(PLUGIN_IDENTIFIER, "FcmPlugin")?;
            }
            Ok(())
        })
        .build()
}
