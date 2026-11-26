import { useCallback, useEffect, useRef, useState } from "react";
import { api, apiStream } from "./api";
import { ErrorBox, msg, provStyle } from "./ui";
import type { BalanceRow, CheckinRow, ConfigResp } from "./types";

export default function Checkin() {
  const [providers, setProviders] = useState<string[]>([]);
  const [only, setOnly] = useState("");
  const [force, setForce] = useState(false);
  const [rows, setRows] = useState<CheckinRow[] | null>(null);
  const [running, setRunning] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [bal, setBal] = useState<BalanceRow[]>([]);
  const [balLoading, setBalLoading] = useState(false);
  const [balErr, setBalErr] = useState<string | null>(null);

  useEffect(() => {
    api<ConfigResp>("GET", "/admin/config")
      .then((c) => {
        try {
          const ids: string[] = (JSON.parse(c.raw).providers ?? []).map((p: { id: string }) => p.id);
          setProviders(ids);
        } catch {
          /* 配置坏了由设置页处理 */
        }
      })
      .catch(() => {});
  }, []);

  // GET /admin/balance/stream：后端每查完一个 (provider, account) 就推一行 NDJSON，
  // 这里逐行 setBal，做到先查到的先显示，不再等最慢的上游（原来单点 15s 超时拖住整批）。
  // 能查余额的上游走 provider.Usageer 实时查询，不能的退化为最近一次签到结果，
  // 所以签到结束后也顺带刷新一次。旧请求的行用 generation 丢弃，避免刷新竞态叠加。
  const balGen = useRef(0);
  const refreshBalance = useCallback(() => {
    const gen = ++balGen.current;
    setBalLoading(true);
    setBalErr(null);
    setBal([]);
    apiStream("/admin/balance/stream")
      .then(async (resp) => {
        const reader = resp.body!.getReader();
        const dec = new TextDecoder();
        let carry = "";
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          carry += dec.decode(value, { stream: true });
          let nl: number;
          while ((nl = carry.indexOf("\n")) >= 0) {
            const line = carry.slice(0, nl).trim();
            carry = carry.slice(nl + 1);
            if (!line) continue;
            try {
              const row = JSON.parse(line) as BalanceRow;
              if (gen === balGen.current) setBal((prev) => [...prev, row]);
            } catch {
              /* 坏行跳过 */
            }
          }
        }
      })
      .catch((e) => {
        if (gen === balGen.current) setBalErr(msg(e));
      })
      .finally(() => {
        if (gen === balGen.current) setBalLoading(false);
      });
  }, []);

  useEffect(() => {
    refreshBalance();
  }, [refreshBalance]);

  const run = async () => {
    setRunning(true);
    setErr(null);
    setRows(null);
    try {
      setRows(await api<CheckinRow[]>("POST", "/admin/checkin", { provider: only, force }));
    } catch (e) {
      setErr(msg(e));
    } finally {
      setRunning(false);
      refreshBalance();
    }
  };

  const color = (s: string) => (s === "ok" ? "ft-ok" : s === "skip" ? "ft-muted" : "ft-errtext");

  const pct = (b: BalanceRow) => (b.total > 0 ? Math.round((b.used / b.total) * 100) : 0);

  return (
    <>
      <div className="ft-card">
        <div className="ft-row" style={{ justifyContent: "space-between" }}>
          <h3 style={{ margin: 0 }}>Provider 积分剩余</h3>
          <button className="ft-btn small secondary" disabled={balLoading} onClick={refreshBalance}>
            {balLoading ? "查询中…" : "刷新"}
          </button>
        </div>
        <ErrorBox err={balErr} />
        {bal.length === 0 ? (
          <span className="ft-muted">{balLoading ? "查询中…" : "暂无 provider"}</span>
        ) : (
          <div className="ft-bal-grid">
            {bal.map((b) => (
              <div className="ft-bal" key={b.provider + "/" + b.account}>
                <div className="ft-bal-head">
                  <span className="ft-tag" style={provStyle(b.provider)}>{b.provider}</span>
                  <span className="ft-muted" style={{ fontSize: 12 }}>{b.account}</span>
                </div>
                {b.state === "ok" ? (
                  <>
                    <div style={{ fontSize: 20, fontWeight: 700 }}>
                      {Math.round(b.remaining)}
                      <span className="ft-muted" style={{ fontSize: 13, fontWeight: 400 }}>
                        {" "}/ {Math.round(b.total)} {b.unit}
                      </span>
                    </div>
                    <div className="ft-bar">
                      <div style={{ width: `${b.total > 0 ? Math.min(100, (b.used / b.total) * 100) : 0}%` }} />
                    </div>
                    <div className="ft-muted" style={{ fontSize: 12, marginTop: 4 }}>
                      已用 {Math.round(b.used)}（{pct(b)}%）{b.detail ? ` · ${b.detail}` : ""}
                    </div>
                  </>
                ) : b.state === "error" ? (
                  <div className="ft-errtext" style={{ fontSize: 13 }} title={b.detail}>查询失败：{b.detail}</div>
                ) : (
                  <div className="ft-muted" style={{ fontSize: 13 }}>{b.detail || "该上游未开放余额查询接口"}</div>
                )}
              </div>
            ))}
          </div>
        )}
      </div>

      <div className="ft-card">
        <h3>手动签到</h3>
        <ErrorBox err={err} />
        <div className="ft-row">
          <span className="ft-select">
            <select className="ft-field" value={only} onChange={(e) => setOnly(e.target.value)}>
              <option value="">全部 provider</option>
              {providers.map((p) => <option key={p} value={p}>{p}</option>)}
            </select>
          </span>
          <label className="ft-muted">
            <input type="checkbox" checked={force} onChange={(e) => setForce(e.target.checked)} /> force（今日已签也重新查询）
          </label>
          <button className="ft-btn small" disabled={running} onClick={run}>
            {running ? "签到中…" : "执行签到"}
          </button>
        </div>
        <div className="ft-muted">
          网关每 30 分钟也会自动签到；这里只是立即触发一轮。验证码类签到不会自动破解，失败请去官方页面手动完成。
        </div>
      </div>

      {rows && (
        <div className="ft-card">
          <h3>结果</h3>
          {rows.length === 0 ? (
            <span className="ft-muted">没有匹配的账号（provider id 是否正确？）</span>
          ) : (
            <table className="ft-detail-table">
              <colgroup>
                <col style={{ width: "19%" }} />
                <col style={{ width: "15%" }} />
                <col style={{ width: "10%" }} />
                <col style={{ width: "56%" }} />
              </colgroup>
              <thead>
                <tr><th>Provider</th><th>账号</th><th>状态</th><th>明细</th></tr>
              </thead>
              <tbody>
                {rows.map((r, i) => (
                  <tr key={i}>
                    <td>{r.provider}</td>
                    <td>{r.account}</td>
                    <td className={color(r.status)}>{r.status}</td>
                    <td className="ft-muted ft-detail-cell" title={r.detail}>{r.detail}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
    </>
  )
}
