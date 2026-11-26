import { useEffect, useState } from "react";
import { api, importConfig, restart, useAdminAddr } from "./api";
import { ErrorBox, msg, useToast } from "./ui";
import type { ConfigResp } from "./types";

export default function Settings() {
  const [cfg, setCfg] = useState<ConfigResp | null>(null);
  const [raw, setRaw] = useState("");
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const addr = useAdminAddr();
  const { toast, node } = useToast();

  const refresh = () =>
    api<ConfigResp>("GET", "/admin/config")
      .then((c) => {
        setCfg(c);
        setRaw(c.raw);
      })
      .catch((e) => setErr(msg(e)));

  useEffect(() => {
    refresh();
  }, []);

  const save = async () => {
    setErr(null);
    setBusy(true);
    try {
      await api("PUT", "/admin/config", { raw });
      toast("已保存，重启网关后生效");
    } catch (e) {
      setErr(msg(e));
    } finally {
      setBusy(false);
    }
  };

  const doRestart = async () => {
    setErr(null);
    setBusy(true);
    try {
      await restart();
      toast("网关已重启");
      setTimeout(refresh, 1500);
    } catch (e) {
      setErr(msg(e));
    } finally {
      setBusy(false);
    }
  };

  const [src, setSrc] = useState("");
  const doImport = async () => {
    if (!src.trim()) return;
    setErr(null);
    setBusy(true);
    try {
      const path = await importConfig(src.trim());
      toast(`已导入到 ${path}，正在重启网关…`);
      await restart();
      setTimeout(refresh, 1800);
    } catch (e) {
      setErr(msg(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <div className="ft-card">
        <h3>config.json</h3>
        <ErrorBox err={err} />
        <div className="ft-muted" style={{ marginBottom: 4 }}>文件位置</div>
        {/* 只读输入框：路径只占一行，超长部分靠横向滚动查看，不再把卡片撑宽挤乱版面 */}
        <input
          className="ft-field ft-mono"
          style={{ display: "block", width: "100%", overflowX: "auto", textOverflow: "clip" }}
          value={cfg?.path ?? ""}
          readOnly
          onFocus={(e) => e.currentTarget.select()}
          spellCheck={false}
          title={cfg?.path ?? ""}
        />
        {cfg && (
          <div className="ft-muted" style={{ margin: "6px 0 0", fontSize: 12 }}>
            修改于 {new Date(cfg.mtime).toLocaleString()}
          </div>
        )}
        <textarea className="ft-field ft-config" value={raw} onChange={(e) => setRaw(e.target.value)} spellCheck={false} />
        <div className="ft-row" style={{ marginTop: 12 }}>
          <button className="ft-btn small" disabled={busy || raw === cfg?.raw} onClick={save}>保存配置</button>
          <button className="ft-btn small secondary" disabled={busy} onClick={doRestart}>重启网关</button>
        </div>
        <div className="ft-muted">
          保存前会做结构校验（provider id/kind 非空、无重复 id），非法内容会被拒绝、不会损坏原文件。PAT、api_key 等凭据都填在这里。
        </div>
      </div>

      <div className="ft-card">
        <h3>从 CLI 导入</h3>
        <div className="ft-row">
          <input className="ft-field" style={{ flex: 1 }} placeholder="本机 config.json 的完整路径" value={src} onChange={(e) => setSrc(e.target.value)} />
          <button className="ft-btn secondary" disabled={busy || !src.trim()} onClick={doImport}>导入并重启</button>
        </div>
        <div className="ft-muted">
          会把该 config.json 与同目录的 SQLite 数据库（sk、签到史、WorkBuddy/Qoder 票据）复制到应用数据目录并接管。导入后网关按配置里的 listen 监听（当前 {addr || "读取中…"}）；若该端口已被其他 App 占用，改一下 listen 再导入即可。
        </div>
      </div>
      {node}
    </>
  );
}
