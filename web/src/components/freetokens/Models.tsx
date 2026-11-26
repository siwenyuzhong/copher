import { useCallback, useEffect, useRef, useState } from "react";
import { api, apiStream, restart } from "./api";
import { ErrorBox, copy, msg, provStyle, useToast } from "./ui";
import type { ModelRow } from "./types";

export default function Models() {
  const [rows, setRows] = useState<ModelRow[]>([]);
  const [err, setErr] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [q, setQ] = useState("");
  // 每有一批回答就 +1：表格边收边画，用户看到的进度是「还有几个模型商没回来」。
  const [answered, setAnswered] = useState(0);
  const { toast, node } = useToast();

  // 刷新会重启网关，旧请求的行不能再混进来；generation 丢掉迟到的响应。
  const gen = useRef(0);

  // GET /admin/models/stream：网关对每个模型商并发查询，谁先答完就推谁的行。
  // 这里逐行 setRows，所以先答的模型商先出现在表里，不必等最慢的那一家
  // （原来是等整批 Describe 返回，一个慢上游就把整张表拖住）。
  const load = useCallback(() => {
    const my = ++gen.current;
    setLoading(true);
    setErr(null);
    setRows([]);
    setAnswered(0);
    apiStream("/admin/models/stream")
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
              const row = JSON.parse(line) as ModelRow;
              if (my !== gen.current) continue;
              setRows((prev) => [...prev, row]);
              setAnswered((n) => n + 1);
            } catch {
              /* 坏行跳过 */
            }
          }
        }
      })
      .catch((e) => {
        if (my === gen.current) setErr(msg(e));
      })
      .finally(() => {
        if (my === gen.current) setLoading(false);
      });
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  // 网关的模型池只在进程启动时构建：登录授权换了新模型商后，单纯重新 GET
  // /admin/models 拿到的仍是旧池子。所以刷新先重启网关，等它起来后再开流。
  // 探活只用一次普通的 GET：开一条流再丢掉会在网关侧留下一个白跑的查询。
  async function refresh() {
    setRefreshing(true);
    setErr(null);
    try {
      await restart();
      const deadline = Date.now() + 30000;
      let up = false;
      while (Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 700));
        up = await api<ModelRow[]>("GET", "/admin/models").then(
          () => true,
          () => false,
        );
        if (up) break;
      }
      if (!up) throw new Error("网关重启后仍未就绪，请稍后重试");
      load();
    } catch (e) {
      setErr(msg(e));
    } finally {
      setRefreshing(false);
    }
  }

  const shown = rows.filter(
    (r) => !q || r.model.includes(q) || r.provider.includes(q) || (r.display_name ?? "").includes(q),
  );
  const providers = new Set(rows.map((r) => r.provider)).size;

  return (
    <>
      <div className="ft-card ft-pin">
        <h3>
          可路由模型（{rows.length}）
          {rows.length > 0 && (
            <span className="ft-muted" style={{ fontWeight: 400, fontSize: 12 }}>
              {" "}
              · {providers} 个 provider
            </span>
          )}
        </h3>
        <ErrorBox err={err} />
        <div className="ft-row" style={{ marginBottom: 0 }}>
          <input
            className="ft-field"
            style={{ flex: 1, minWidth: 0 }}
            placeholder="过滤模型名 / provider"
            value={q}
            onChange={(e) => setQ(e.target.value)}
          />
          <button
            className="ft-btn secondary"
            disabled={refreshing}
            onClick={refresh}
            title="重启网关并重新发现模型：在「登录授权」里认证了新的模型商后点这里"
          >
            {refreshing ? "刷新中…" : "刷新"}
          </button>
        </div>
      </div>
      <div className="ft-card">
        {loading && rows.length === 0 ? (
          <span className="ft-muted">正在向上游发现模型…</span>
        ) : rows.length === 0 ? (
          <span className="ft-muted">{err ? "没有可路由的模型" : "正在向上游发现模型…"}</span>
        ) : (
          <>
            {loading ? (
              <div className="ft-muted" style={{ marginBottom: 8 }}>
                已收到 {answered} 条，其余模型商还在查询…
              </div>
            ) : null}
            <table>
              <thead>
                <tr><th>模型名（客户端填写）</th><th>Provider</th><th>上游显示名</th></tr>
              </thead>
              <tbody>
                {shown.map((r) => (
                  <tr key={r.provider + "/" + r.model}>
                    <td>
                      <span className="ft-mono">{r.model}</span>{" "}
                      {(r.free || /(^|[/\-_:])free([/\-_:]|$)/i.test(r.model)) && (
                        <span className="ft-tag" style={{ color: "light-dark(#15803d, #86efac)" }}>免费</span>
                      )}{" "}
                      <button className="ft-btn small secondary" onClick={() => copy(r.model, toast)}>复制</button>
                    </td>
                    <td><span className="ft-tag" style={provStyle(r.provider)}>{r.provider}</span></td>
                    <td className="ft-muted">{r.display_name}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </>
        )}
      </div>
      {node}
    </>
  );
}
