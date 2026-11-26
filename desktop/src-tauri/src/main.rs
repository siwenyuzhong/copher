#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

fn main() {
    // 手机端是远程客户端：不拉 sidecar、不建托盘，只加载 web UI 静态产物，
    // 由前端的 TokenGate 处理远程 copher serve 的连接。
    #[cfg(target_os = "android")]
    copher_desktop_lib::mobile::run();

    // 桌面端走原有桌面壳。
    #[cfg(not(target_os = "android"))]
    copher_desktop_lib::run();
}
