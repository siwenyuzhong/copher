import { Fragment, useEffect, useState } from "react";
import { Ban, Copy, Eye, EyeOff } from "lucide-react";
import { api, useAdminBase } from "./api";
import { ErrorBox, copy, maskSecret, msg, useToast } from "./ui";
import type { APIKey } from "./types";

const fmtTokens = (n: number) => (n >= 10000 ? `${(n / 10000).toFixed(1)}w` : String(n));

export default function Keys() {
  const [keys, setKeys] = useState<APIKey[]>([]);
  const base = useAdminBase();
  const [used, setUsed] = useState<Record<string, number>>({});
  const [reveal, setReveal] = useState<Record<number, boolean>>({});
  const [err, setErr] = useState<string | null>(null);
  const [name, setName] = useState("me");
  const [daily, setDaily] = useState("");
  const [newSecret, setNewSecret] = useState<string | null>(null);
  // 壳里的 WKWebView 不出 window.confirm，吊销改成行内二次确认。
  const [armed, setArmed] = useState<number | null>(null);
  const [revoking, setRevoking] = useState<number | null>(null);
  const { toast, node } = useToast();

  const refresh = () =>
    Promise.all([
      api<APIKey[]>("GET", "/admin/keys"),
      api<{ keys: { secret: string; used_today: number }[] }>("GET", "/admin/usage"),
    ])
      .then(([ks, u]) => {
        setKeys(ks ?? []);
        setUsed(Object.fromEntries((u?.keys ?? []).map((k) => [k.secret, k.used_today])));
      })
      .catch((e) => setErr(msg(e)));

  useEffect(() => {
    refresh();
  }, []);

  const add = async () => {
    setErr(null);
    try {
      const k = await api<APIKey>("POST", "/admin/keys", {
        name,
        daily_token_limit: daily ? Number(daily) : 0,
      });
      setNewSecret(k.secret);
      refresh();
    } catch (e) {
      setErr(msg(e));
    }
  };

  const revoke = async (id: number) => {
    setErr(null);
    setRevoking(id);
    try {
      await api("DELETE", `/admin/keys/${id}`);
      setArmed(null);
      refresh();
    } catch (e) {
      setErr(msg(e));
    } finally {
      setRevoking(null);
    }
  };

  return (
    <>
      <div className="ft-card ft-pin">
        <h3>发放新 sk</h3>
        <ErrorBox err={err} />
        <div className="ft-row">
          <input className="ft-field" value={name} onChange={(e) => setName(e.target.value)} placeholder="名称" />
          <input
            className="ft-field"
            style={{ width: 160 }}
            value={daily}
            onChange={(e) => setDaily(e.target.value.replace(/\D/g, ""))}
            placeholder="每日 token 预算，留空不限"
          />
          <button className="ft-btn small" onClick={add}>生成</button>
        </div>
        {newSecret && (
          <div className="ft-row">
            <span className="ft-mono">{newSecret}</span>
            <button className="ft-btn small secondary" onClick={() => copy(newSecret, toast)}>复制 sk</button>
            <button
              className="ft-btn small secondary"
              disabled={!base}
              onClick={() => copy(`OPENAI_BASE_URL=${base}/v1\nOPENAI_API_KEY=${newSecret}`, toast)}
            >
              复制客户端环境变量
            </button>
          </div>
        )}
      </div>

      <div className="ft-card">
        <h3>已有密钥</h3>
        <table className="ft-keys-table">
          <colgroup>
            <col style={{ width: "7%" }} />
            <col style={{ width: "17%" }} />
            <col style={{ width: "34%" }} />
            <col style={{ width: "13%" }} />
            <col style={{ width: "17%" }} />
            <col style={{ width: "12%" }} />
          </colgroup>
          <thead>
            <tr><th>#</th><th>名称</th><th>sk</th><th>预算</th><th>今日</th><th></th></tr>
          </thead>
          <tbody>
            {keys.map((k) => (
              <Fragment key={k.id}>
                <tr>
                  <td>{k.id}</td>
                  <td>{k.name}</td>
                  <td className="ft-secret-cell">
                    {/* 显示时完整 sk 可能很长，限定列宽 + 逐字换行，绝不撑破右侧面板。 */}
                    <span className="ft-mono" title={k.secret}>{reveal[k.id] ? k.secret : maskSecret(k.secret)}</span>{" "}
                    <button
                      className="ft-btn small secondary ft-icon-btn"
                      onClick={() => setReveal({ ...reveal, [k.id]: !reveal[k.id] })}
                      title={reveal[k.id] ? "隐藏" : "显示"}
                      aria-label={reveal[k.id] ? "隐藏" : "显示"}
                    >
                      {reveal[k.id] ? <EyeOff size={12} /> : <Eye size={12} />}
                    </button>{" "}
                    <button
                      className="ft-btn small secondary ft-icon-btn"
                      onClick={() => copy(k.secret, toast)}
                      title="复制"
                      aria-label="复制"
                    >
                      <Copy size={12} />
                    </button>
                  </td>
                  <td>{k.daily_token_limit ? fmtTokens(k.daily_token_limit) : "不限"}</td>
                  <td className="ft-usage-cell">{fmtTokens(used[k.secret] ?? 0)}</td>
                  <td className="ft-revoke-cell">
                    <button
                      className="ft-btn small danger ft-icon-btn"
                      onClick={() => setArmed(armed === k.id ? null : k.id)}
                      title="吊销（需确认）"
                      aria-label="吊销"
                    >
                      <Ban size={12} />
                    </button>
                  </td>
                </tr>
                {armed === k.id ? (
                  <tr>
                    <td colSpan={6} style={{ background: "var(--c-err-soft)" }}>
                      <div className="ft-row anim-rise" style={{ marginBottom: 0, justifyContent: "flex-end" }}>
                        <span className="ft-errtext" style={{ fontSize: 12 }}>
                          确定吊销密钥 #{k.id}
                          {k.name ? `（${k.name}）` : ""}？使用该 sk 的客户端会立即失效。
                        </span>
                        <button className="ft-btn small secondary" onClick={() => setArmed(null)}>取消</button>
                        <button className="ft-btn small danger" disabled={revoking === k.id} onClick={() => revoke(k.id)}>
                          {revoking === k.id ? "吊销中…" : "确认吊销"}
                        </button>
                      </div>
                    </td>
                  </tr>
                ) : null}
              </Fragment>
            ))}
            {keys.length === 0 && (
              <tr><td colSpan={6} className="ft-muted">还没有 sk，用上面的表单生成一个</td></tr>
            )}
          </tbody>
        </table>
      </div>

      <div className="ft-card">
        <h3>如何对接 FreeTokens</h3>
        <div className="ft-muted" style={{ marginBottom: 10 }}>
          模型名：填「模型」页里任意一个（如 <span className="ft-mono">auto</span>、<span className="ft-mono">free/big-pickle</span>），sk 用上面生成的。
        </div>
        {base ? (
          <>
            <Snippet title="OpenAI 协议客户端（Cursor / opencode / 脚本）" text={`export OPENAI_BASE_URL=${base}/v1\nexport OPENAI_API_KEY=sk-ft-xxxx（换成你的 sk）`} toast={toast} />
            <Snippet title="Claude Code（Anthropic 协议）" text={`export ANTHROPIC_BASE_URL=${base}\nexport ANTHROPIC_AUTH_TOKEN=sk-ft-xxxx（换成你的 sk）\nexport ANTHROPIC_MODEL=<模型名>`} toast={toast} />
            <Snippet title="curl 快速验证" text={`curl -s ${base}/v1/chat/completions \\\n  -H "Authorization: Bearer sk-ft-xxxx" -H "Content-Type: application/json" \\\n  -d '{"model":"auto","messages":[{"role":"user","content":"你好"}],"stream":true}'`} toast={toast} />
          </>
        ) : (
          <div className="ft-muted">正在读取网关地址…</div>
        )}
      </div>
      {node}
    </>
  );
}

function Snippet({ title, text, toast }: { title: string; text: string; toast: (m: string) => void }) {
  return (
    <div style={{ marginBottom: 12 }}>
      <div className="ft-row" style={{ marginBottom: 4, justifyContent: "space-between" }}>
        <span style={{ fontWeight: 600 }}>{title}</span>
        <button className="ft-btn small secondary" onClick={() => copy(text, toast)}>复制</button>
      </div>
      <pre className="ft-logline">{text}</pre>
    </div>
  );
}
