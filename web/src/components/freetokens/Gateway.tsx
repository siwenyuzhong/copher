import { useEffect, useState } from "react";
import { api, health, restart, startGateway, stopGateway, useAdminAddr } from "./api";
import { ErrorBox, msg } from "./ui";
import type { PoolRow } from "./types";

export default function Gateway() {
  const [pool, setPool] = useState<PoolRow[]>([]);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [log, setLog] = useState<string[]>([]);
  const [up, setUp] = useState<boolean | null>(null);
  const addr = useAdminAddr();

  const refresh = () =>
    api<PoolRow[]>("GET", "/admin/pool")
      .then((d) => setPool(d ?? []))
      .catch((e) => setErr(msg(e)));

  useEffect(() => {
    refresh();
    const tick = () => health().then(setUp);
    tick();
    const t = setInterval(() => {
      refresh();
      tick();
    }, 5000);
    return () => clearInterval(t);
  }, []);

  useEffect(() => {
    const listen = (window as any).__TAURI__?.event?.listen;
    if (typeof listen !== "function") return;
    let disposed = false;
    let u1: (() => void) | null = null;
    let u2: (() => void) | null = null;
    listen("freetokens://log", (e: any) => {
      const line = String(e?.payload?.line ?? "").trimEnd();
      if (line) setLog((l) => [...l.slice(-299), line]);
    }).then((f: () => void) => (disposed ? f() : (u1 = f)));
    listen("freetokens://down", () => {
      setLog((l) => [...l, "—— 网关进程已退出 ——"]);
      refresh();
    }).then((f: () => void) => (disposed ? f() : (u2 = f)));
    return () => {
      disposed = true;
      u1?.();
      u2?.();
    };
  }, []);

  const run = async (fn: () => Promise<unknown>) => {
    setBusy(true);
    setErr(null);
    try {
      await fn();
      setTimeout(refresh, 1500);
    } catch (e) {
      setErr(msg(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <div className="ft-card">
        <h3>网关进程</h3>
        <ErrorBox err={err} />
        <div className="ft-row">
          <span className={"ft-dot " + (up ? "ok" : "err")} />
          <span className="ft-muted">
            {up === null ? "连接中…" : up ? `运行中 · ${addr || "读取地址中…"}` : "网关未运行"}
          </span>
        </div>
        <div className="ft-row">
          <button className="ft-btn small" disabled={busy || up === false} onClick={() => run(restart)}>
            重启网关
          </button>
          <button
            className={"ft-btn small danger" + (up === false ? " off" : "")}
            disabled={busy || up === false}
            onClick={() => run(stopGateway)}
          >
            停止网关
          </button>
          <button
            className="ft-btn small"
            disabled={busy || up === true}
            onClick={() => run(startGateway)}
          >
            启动网关
          </button>
          <span className="ft-muted">网关常驻后台，停止后可用「启动网关」重新拉起；配置修改后需重启生效</span>
        </div>
      </div>

      <div className="ft-card">
        <h3>账号池状态</h3>
        <table>
          <thead>
            <tr><th>Provider</th><th>账号</th><th>状态</th></tr>
          </thead>
          <tbody>
            {pool.map((p) => (
              <tr key={p.provider + "/" + p.account}>
                <td>{p.provider}</td>
                <td>{p.account}</td>
                <td>
                  {p.cooldown_until ? (
                    <span className="ft-pill warn">冷却至 {new Date(p.cooldown_until).toLocaleTimeString()}</span>
                  ) : (
                    <span className="ft-ok">健康</span>
                  )}
                </td>
              </tr>
            ))}
            {pool.length === 0 && (
              <tr><td colSpan={3} className="ft-muted">没有可用的账号。到「登录授权」或「设置」添加凭据后重启网关。</td></tr>
            )}
          </tbody>
        </table>
      </div>

      {log.length > 0 && (
        <div className="ft-card">
          <h3>网关日志</h3>
          <pre className="ft-log">{log.slice(-80).join("\n")}</pre>
        </div>
      )}
    </>
  );
}
