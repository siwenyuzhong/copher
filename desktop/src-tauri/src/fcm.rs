//! FCM 桥接插件：把 Android 侧的 [`FcmPlugin`] 注册进 Tauri。
//!
//! Kotlin 侧 `@TauriPlugin` 注解由注解处理器负责把命令接入 IPC，但 Rust 侧仍要
//! 显式调用 `register_android_plugin` 才能在 setup 阶段实例化该插件类——这是
//! `tauri-plugin-notification` 等官方插件在移动端的做法，自定义插件同此。
//! 插件不暴露任何 Rust 命令，全部逻辑在 Kotlin 侧。

use tauri::plugin::{Builder, TauriPlugin};
use tauri::Runtime;

/// 注册 FCM 插件，使前端能调用 `plugin:fcm|getToken` 并收到 `fcm-message` 事件。
#[cfg(target_os = "android")]
pub fn init<R: Runtime>() -> TauriPlugin<R> {
    Builder::new("fcm")
        .setup(|_app, api| {
            // 第一个参数是插件标识符（Kotlin 类所在的包名），第二个才是类名。
            // 传 "fcm" 会让 Tauri 去找不到 com.fcm.FcmPlugin，注册失败并 panic，
            // panic 跨越 JNI 边界被 stop_unwind 转成 abort —— 表现为启动即闪退。
            api.register_android_plugin("com.copher.desktop", "FcmPlugin")?;
            Ok(())
        })
        .build()
}

// 非 Android 构建不需要这个插件：桌面端没有 FCM，前端在浏览器/桌面壳里
// 调用 FCM 时 desktop.ts 会因 invoke 不存在而静默跳过。存在只是为了让模块在
// 桌面目标上也能编译，移动端之外没有调用方。
#[allow(dead_code)]
#[cfg(not(target_os = "android"))]
pub fn init<R: Runtime>() -> TauriPlugin<R> {
    Builder::new("fcm").build()
}
