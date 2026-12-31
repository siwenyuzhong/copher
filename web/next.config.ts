import type { NextConfig } from "next";
import pkg from "./package.json";

const nextConfig: NextConfig = {
  output: "export",
  images: { unoptimized: true },
  trailingSlash: false,
  // static export 产物里不要带构建相关的额外标记，保持内容可重定位
  generateBuildId: async () => "copher",
  env: {
    // dev 模式下把 API 代理到本机 copher serve
    NEXT_PUBLIC_API_PROXY: process.env.COPHER_API_PROXY || "http://127.0.0.1:4096",
    // 设置页「未配置连接地址」时显示的版本号，由 package.json 注入
    NEXT_PUBLIC_APP_VERSION: process.env.NEXT_PUBLIC_APP_VERSION || pkg.version,
  },
  async rewrites() {
    // 仅 next dev 生效；export 构建忽略 rewrites
    const proxy = process.env.COPHER_API_PROXY || "http://127.0.0.1:4096";
    return [
      { source: "/api/:path*", destination: `${proxy}/api/:path*` },
      { source: "/healthz", destination: `${proxy}/healthz` },
    ];
  },
};

export default nextConfig;
