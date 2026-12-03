// FreeTokens 面板专用的 API 层：freetokens 作为第二个 sidecar 运行，后端逻辑
// 全部复用 free_tokens 项目，这里只做 fetch + bearer token 封装。
// 端口不写死：以应用数据目录 config.json 的 listen 为准，经
// `freetokens_admin_addr` 从 Rust 侧读回，与 sidecar 实际绑定保持一致。
import { useEffect, useState } from "react";

function invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
  const call = (window as any).__TAURI__?.core?.invoke;
  if (typeof call !== "function") return Promise.reject(new Error("需要桌面版才能使用 FreeTokens"));
  return call(cmd, args);
}

let baseP: Promise<string> | null = null;
export const adminBase = () =>
  (baseP ??= invoke<string>("freetokens_admin_addr").then((a) => `http://${a}`));

// 页面展示地址用：首帧还不知道 listen，就返回空串让调用方显示占位，
// 而不是先拿一个写死的端口去渲染完再跳变。
export function useAdminBase(): string {
  const [base, setBase] = useState("");
  useEffect(() => {
    let alive = true;
    adminBase()
      .then((b) => {
        if (alive) setBase(b);
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, []);
  return base;
}

// 形如 "127.0.0.1:<listen 端口>" 的展示文案（网关页、设置页用）。
export function useAdminAddr(): string {
  return useAdminBase().replace(/^http:\/\//, "");
}

let tokenP: Promise<string> | null = null;
export const adminToken = () =>
  (tokenP ??= invoke<string>("freetokens_admin_token"));

export async function api<T>(method: string, path: string, body?: unknown): Promise<T> {
  const base = await adminBase();
  const headers: Record<string, string> = {
    Authorization: `Bearer ${await adminToken()}`,
  };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  let resp: Response;
  try {
    resp = await fetch(base + path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new Error(`FreeTokens 网关未运行（${base.replace(/^http:\/\//, "")} 连不上），请到「网关」页启动。`);
  }
  const text = await resp.text();
  if (!resp.ok) {
    let m = text;
    try {
      m = JSON.parse(text).error?.message ?? text;
    } catch {
      /* plain body */
    }
    if (/bad admin token/.test(m)) {
      m = `${base.replace(/^http:\/\//, "")} 端口被另一个进程占用，本 App 的 FreeTokens sidecar 没能启动。请先停掉占用进程，再点「重启网关」。`;
    }
    throw new Error(m || `HTTP ${resp.status}`);
  }
  return (text ? JSON.parse(text) : null) as T;
}

// NDJSON 流式 GET：服务端每查完一项就写一行并 flush，这里把 Response 交还调用方
// 自己按行读取，做到「先查到的先显示」，不用等最慢的上游。
export async function apiStream(path: string): Promise<Response> {
  const base = await adminBase();
  const headers: Record<string, string> = {
    Authorization: `Bearer ${await adminToken()}`,
  };
  let resp: Response;
  try {
    resp = await fetch(base + path, { method: "GET", headers });
  } catch {
    throw new Error(`FreeTokens 网关未运行（${base.replace(/^http:\/\//, "")} 连不上），请到「网关」页启动。`);
  }
  if (!resp.ok || !resp.body) {
    const text = await resp.text();
    let m = text;
    try {
      m = JSON.parse(text).error?.message ?? text;
    } catch {
      /* plain body */
    }
    throw new Error(m || `HTTP ${resp.status}`);
  }
  return resp;
}

export async function health(): Promise<boolean> {
  try {
    return (await fetch((await adminBase()) + "/healthz")).ok;
  } catch {
    return false;
  }
}

// 网关常驻后台：页面可手动启停，Rust 侧负责探活/复用，避免重复拉起去请求上游。
export const gatewayStatus = () => invoke<boolean>("freetokens_status");
export const startGateway = () => invoke<void>("freetokens_start");
export const stopGateway = () => invoke<void>("freetokens_stop");

export interface GatewayModel {
  model: string;
  /// 网关这条路由的 provider；同一模型被多个 provider 暴露时用逗号连接。
  provider: string;
}

export interface GatewayKey {
  secret: string;
  name: string;
}

export interface GatewayDefaults {
  /// Base URL to hand a copher model entry: the configured listen address + /v1.
  base: string;
  /// Model names the gateway can route right now, for the Model ID picker.
  models: GatewayModel[];
  /// Usable sk from the Keys tab, for pre-filling the new model's API key.
  keys: GatewayKey[];
}

/// What the M panel's gateway would contribute to a new copher model: its
/// listen address, routable models and issued keys. Null when the gateway has
/// no providers configured (seeded empty config) or cannot be reached —
/// callers keep the plain form in that case.
export async function gatewayDefaults(): Promise<GatewayDefaults | null> {
  try {
    const base = await adminBase();
    const cfg = await api<{ raw: string }>("GET", "/admin/config");
    const providers = JSON.parse(cfg?.raw || "{}")?.providers;
    if (!Array.isArray(providers) || providers.length === 0) return null;
    let models: GatewayModel[] = [];
    try {
      const rows = await api<{ model: string; provider?: string }[]>("GET", "/admin/models");
      const byModel = new Map<string, Set<string>>();
      for (const r of rows ?? []) {
        const id = (r?.model || "").trim();
        if (!id) continue;
        const provs = byModel.get(id) ?? new Set<string>();
        if (r.provider) provs.add(r.provider);
        byModel.set(id, provs);
      }
      models = [...byModel.entries()]
        .sort((a, b) => a[0].localeCompare(b[0]))
        .map(([model, provs]) => ({ model, provider: [...provs].sort().join(", ") }));
    } catch {
      /* 上游模型发现失败不该挡掉 Base URL 默认值 */
    }
    let keys: GatewayKey[] = [];
    try {
      const rows = await api<{ secret: string; name?: string; disabled?: boolean }[]>("GET", "/admin/keys");
      keys = (rows ?? [])
        .filter((k) => k?.secret && !k.disabled)
        .map((k) => ({ secret: k.secret, name: (k.name || "").trim() }));
    } catch {
      /* 密钥列表取不到时只是少一个便利，不影响其它默认值 */
    }
    return { base: `${base}/v1`, models, keys };
  } catch {
    return null;
  }
}

export const restart = () => invoke<void>("freetokens_restart");
export const importConfig = (src: string) =>
  invoke<string>("freetokens_import_config", { src });

// copher 模型的真实上游：model id → 网关路由的 provider（多个上游时逗号连接）。
// 输入框那颗模型芯片用它把 "copher/xxx" 报成 "copher/xxx · 上游"。失败时清掉缓存
// 让下次调用重试，本次先按空表渲染（只显示 ref，不影响选择）。
// force 用于重试/刷新：壳启动时网关 sidecar 可能还没起监听，第一次查询落空后
// 调用方要能强制再问，而不是整会话抱着空表。
let modelSrcP: Promise<Record<string, string>> | null = null;
export function gatewayModelSources(force = false): Promise<Record<string, string>> {
  if (force) modelSrcP = null;
  modelSrcP ??= (async () => {
    const rows = await api<{ model: string; provider?: string }[]>("GET", "/admin/models");
    const byModel = new Map<string, Set<string>>();
    for (const r of rows ?? []) {
      const id = (r?.model || "").trim();
      if (!id) continue;
      const provs = byModel.get(id) ?? new Set<string>();
      if (r.provider) provs.add(r.provider);
      byModel.set(id, provs);
    }
    return Object.fromEntries(
      [...byModel.entries()].map(([model, provs]) => [model, [...provs].sort().join(", ")]),
    );
  })().catch(() => {
    modelSrcP = null;
    return {};
  });
  return modelSrcP;
}
