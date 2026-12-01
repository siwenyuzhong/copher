"use client";

// FreeTokens 面板：把 free_tokens 项目的网关/密钥/模型/签到/登录授权/设置
// 颜色全部引用 copher 的主题令牌（--c-*，在 globals.css 按 data-theme 切换），
// 五套主题（dark/light/beige/monokai/pink）下自动跟随，不再用固定色。
import { useEffect, useState } from "react";
import Gateway from "./Gateway";
import Keys from "./Keys";
import Models from "./Models";
import Checkin from "./Checkin";
import Login from "./Login";
import Settings from "./Settings";
import { health, useAdminBase } from "./api";

const TABS = [
  { key: "gateway", label: "网关", el: Gateway },
  { key: "keys", label: "密钥", el: Keys },
  { key: "models", label: "模型", el: Models },
  { key: "checkin", label: "签到", el: Checkin },
  { key: "login", label: "登录授权", el: Login },
  { key: "settings", label: "设置", el: Settings },
];

const CSS = `
.ft-root{--ft-canvas:var(--c-canvas);--ft-panel:var(--c-surface);--ft-raised:var(--c-raised);--ft-line:var(--c-line);--ft-line-strong:var(--c-line-strong);--ft-text:var(--c-fg);--ft-muted:var(--c-muted);--ft-accent:var(--c-accent);--ft-accent-hover:var(--c-accent-hover);--ft-accent-fg:var(--c-accent-fg);--ft-accent-soft:var(--c-accent-soft);--ft-ok:var(--c-ok);--ft-err:var(--c-err);--ft-warn:var(--c-warn);box-sizing:border-box;color:var(--ft-text);font:13px/1.5 -apple-system,BlinkMacSystemFont,"SF Pro Text","PingFang SC","Microsoft YaHei",sans-serif}
.ft-root *,.ft-root *::before,.ft-root *::after{box-sizing:border-box}
.ft-tabs{display:flex;gap:4px;flex-wrap:wrap;margin-bottom:14px;border-bottom:1px solid var(--ft-line);padding-bottom:8px}
.ft-tab{border:0;background:none;padding:6px 12px;border-radius:6px;font-size:13px;font-weight:600;color:var(--ft-muted);cursor:pointer}
.ft-tab:hover{color:var(--ft-text)}
.ft-tab.active{background:var(--ft-accent-soft);color:var(--ft-accent)}
.ft-card{background:var(--ft-panel);border:1px solid var(--ft-line);border-radius:8px;padding:16px;margin-bottom:16px}
.ft-card h3{font-size:15px;margin-bottom:10px;font-weight:600}
.ft-card.pin{position:sticky;top:0;z-index:3}
.ft-row{display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:8px}
.ft-muted{color:var(--ft-muted)}
.ft-ok{color:var(--ft-ok)}
.ft-errtext{color:var(--ft-err)}
.ft-mono{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px}
.ft-errorbox{background:var(--c-err-soft);border:1px solid color-mix(in srgb,var(--ft-err) 35%,transparent);color:var(--ft-err);padding:8px 12px;border-radius:6px;margin-bottom:10px}
.ft-toast{position:fixed;bottom:20px;left:50%;transform:translateX(-50%);background:var(--ft-text);color:var(--ft-canvas);padding:9px 18px;border-radius:8px;z-index:9999}
.ft-dot{width:9px;height:9px;border-radius:50%;display:inline-block}
.ft-dot.ok{background:var(--ft-ok)}
.ft-dot.err{background:var(--ft-err)}
.ft-btn{background:var(--ft-accent);color:var(--ft-accent-fg);border:0;border-radius:6px;padding:7px 14px;font-size:13px;cursor:pointer;white-space:nowrap}
.ft-btn:hover:not(:disabled){background:var(--ft-accent-hover)}
.ft-btn:disabled{opacity:.5;cursor:default}
.ft-btn.secondary{background:var(--ft-panel);color:var(--ft-text);border:1px solid var(--ft-line)}
.ft-btn.secondary:hover:not(:disabled){background:var(--ft-raised)}
.ft-btn.danger{background:var(--ft-err);color:var(--ft-accent-fg)}
.ft-btn.danger:disabled,.ft-btn.danger.off{opacity:.4;cursor:default;filter:grayscale(1)}
.ft-btn.small{padding:3px 9px;font-size:12px}
.ft-btn.danger:hover:not(:disabled){background:color-mix(in srgb,var(--ft-err) 85%,#000)}
[data-theme="monokai"] .ft-root .ft-btn{color:#fff}
[data-theme="monokai"] .ft-root .ft-btn:not(.secondary):not(.danger){background:color-mix(in srgb,var(--ft-accent) 50%,var(--ft-panel))}
[data-theme="monokai"] .ft-root .ft-btn:hover:not(:disabled):not(.secondary):not(.danger){background:color-mix(in srgb,var(--ft-accent) 62%,var(--ft-panel))}
.ft-field{border:1px solid var(--ft-line);border-radius:6px;padding:7px 10px;font-size:13px;background:var(--ft-panel);color:var(--ft-text)}
.ft-field:focus{outline:2px solid color-mix(in srgb,var(--ft-accent) 40%,transparent);outline-offset:0;border-color:var(--ft-accent)}
.ft-select{position:relative;display:inline-flex}
.ft-select select{appearance:none;-webkit-appearance:none;min-width:150px;padding:7px 30px 7px 10px;cursor:pointer}
.ft-select::after{content:"";position:absolute;right:11px;top:50%;width:7px;height:7px;border-right:1.5px solid var(--ft-muted);border-bottom:1.5px solid var(--ft-muted);transform:translateY(-70%) rotate(45deg);pointer-events:none}
.ft-select:hover::after{border-color:var(--ft-text)}
.ft-config{display:block;width:100%;min-height:280px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px;resize:vertical;margin:8px 0}
.ft-pill{display:inline-flex;align-items:center;padding:3px 9px;border-radius:6px;font-size:12px;font-weight:600;border:1px solid var(--ft-line);background:var(--ft-raised);color:var(--ft-muted)}
.ft-pill.ok{color:var(--ft-ok);background:var(--c-ok-soft);border-color:color-mix(in srgb,var(--ft-ok) 40%,transparent)}
.ft-pill.warn{color:var(--ft-warn);background:color-mix(in srgb,var(--ft-warn) 12%,transparent);border-color:color-mix(in srgb,var(--ft-warn) 40%,transparent)}
.ft-pill.err{color:var(--ft-err);background:var(--c-err-soft);border-color:color-mix(in srgb,var(--ft-err) 40%,transparent)}
.ft-pill.idle{background:var(--ft-raised);color:var(--ft-muted);border:0;padding:6px 11px;font-size:13px}
.ft-tag{display:inline-block;padding:1px 7px;border-radius:999px;font-size:11px;border:1px solid transparent}
.ft-log,.ft-logline{background:var(--ft-raised);border:1px solid var(--ft-line);border-radius:6px;padding:8px 12px;overflow:auto;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:11px;white-space:pre-wrap;word-break:break-all;max-height:240px;margin:0}
.ft-root table{width:100%;border-collapse:collapse}
.ft-root th,.ft-root td{text-align:left;padding:7px 10px;border-bottom:1px solid var(--ft-line);vertical-align:top}
.ft-root th{color:var(--ft-muted);font-weight:500;font-size:12px}
.ft-root thead th{position:sticky;top:0;z-index:2;background:var(--ft-panel);box-shadow:inset 0 -1px 0 var(--ft-line)}
.ft-root tr:last-child td{border-bottom:0}
.ft-root table.ft-detail-table{table-layout:fixed}
.ft-root td.ft-detail-cell{white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
/* 密钥表：固定布局，sk 列留足宽且逐字换行，展开后不会把右侧面板撑破。 */
.ft-root table.ft-keys-table{table-layout:fixed}
.ft-root td.ft-secret-cell{overflow-wrap:anywhere;word-break:break-all}
.ft-root td.ft-secret-cell .ft-mono{display:inline-block;max-width:100%;overflow-wrap:anywhere;vertical-align:top}
/* 显示/复制只留图标：正方形按钮，居中放图标。 */
.ft-root .ft-icon-btn{padding:2px 5px;line-height:1;display:inline-flex;align-items:center;justify-content:center;vertical-align:middle}
/* 使用量不换行；吊销列右对齐并留出间距，避免图标盖住像 9692.1w 这样的长数字。 */
.ft-root td.ft-usage-cell{white-space:nowrap}
.ft-root td.ft-revoke-cell{text-align:right;padding-left:18px}
.ft-bal-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(190px,1fr));gap:12px}
.ft-bal{border:1px solid var(--ft-line);border-radius:8px;padding:10px 14px;min-width:0}
.ft-bal-head{display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:6px}
.ft-bal-head span:last-child{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.ft-bar{height:6px;background:var(--ft-canvas);border:1px solid var(--ft-line);border-radius:999px;margin-top:6px;overflow:hidden}
.ft-bar>div{height:100%;background:var(--ft-accent)}
`;

// 顶部 M 按钮前的呼吸绿点：网关进程活着才亮。轮询放在这里而不是 TopBar 里，
// 是因为全应用只有这一处知道 sidecar 的地址与 /healthz；面板关掉时不轮询。
const GATEWAY_POLL_MS = 5000;
export function useGatewayUp(active: boolean): boolean {
  const base = useAdminBase();
  const [up, setUp] = useState(false);
  useEffect(() => {
    if (!active || !base) {
      setUp(false);
      return;
    }
    let alive = true;
    const tick = () => health().then((ok) => alive && setUp(ok));
    tick();
    const t = setInterval(tick, GATEWAY_POLL_MS);
    return () => {
      alive = false;
      clearInterval(t);
    };
  }, [active, base]);
  return up;
}

export function FreeTokensPanel() {
  const [tab, setTab] = useState("gateway");
  const Cur = TABS.find((t) => t.key === tab)!.el;
  return (
    <div className="ft-root" style={{ height: "100%", overflow: "auto", padding: 4 }}>
      <style>{CSS}</style>
      <div className="ft-tabs">
        {TABS.map((t) => (
          <button
            key={t.key}
            className={"ft-tab" + (tab === t.key ? " active" : "")}
            onClick={() => setTab(t.key)}
          >
            {t.label}
          </button>
        ))}
      </div>
      <Cur />
    </div>
  );
}
