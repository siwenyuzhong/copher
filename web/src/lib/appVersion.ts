// 构建时注入的版本号。设置页在「未配置连接地址」时用它兜底：
// 桌面壳同源加载、尚未连到服务端时，/healthz 拿不到版本，至少让人看得见这版是哪一版。
// next build 会把 NEXT_PUBLIC_APP_VERSION 内联进来；本地 dev 缺省时回落空串，渲染为「—」。
export const APP_VERSION: string = process.env.NEXT_PUBLIC_APP_VERSION || "";
