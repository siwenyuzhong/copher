"use client";

import { useRef, useState } from "react";
import { KeyRound, Loader, Server } from "lucide-react";
import { cn, inputCls, Spin } from "./ui";
import { useStore } from "@/store/useStore";

// bootError 是 store 里的一段文字，来源有两类：服务端明确说了 unauthorized，或者
// 请求压根没到（fetch 抛错、超时、scheme 不对）。后者不是 token 的问题，不能让用户
// 反复重敲一串本来没错的 token。
function diagnosis(bootError: string): "auth" | "network" {
  if (/unauthorized|401/i.test(bootError)) return "auth";
  if (/fetch|network|failed|timeout|超时|not found|404/i.test(bootError)) return "network";
  return "auth";
}

export function TokenGate() {
  const t = useStore((s) => s.t);
  const lang = useStore((s) => s.lang);
  const submit = useStore((s) => s.submitToken);
  const connectRemote = useStore((s) => s.connectRemote);
  const connectionBase = useStore((s) => s.connectionBase);
  const bootError = useStore((s) => s.bootError);
  const [value, setValue] = useState("");
  const [base, setBase] = useState(connectionBase);
  const [busy, setBusy] = useState(false);
  const [localError, setLocalError] = useState<"token" | "address" | "">("");
  // 输入框里真正显示的字符。手机上的粘贴、密码管理器的自动填充、输入法的
  // composition，都可能让字符进了 DOM 却没走 onChange —— 那样 `value` 是空的，
  // 按钮一直是灰的，而屏幕上明明写着 token。提交时以 DOM 为准，状态只负责渲染。
  const baseRef = useRef<HTMLInputElement>(null);
  const tokenRef = useRef<HTMLInputElement>(null);

  // 地址漏了 scheme 时，fetch 会把它当成相对路径打回本页（拼成
  // http://host:port/45.1.2.3:8421/api/...），结果是 404 或 401 —— 看起来就是
  // "token 无效"。这里在本地先说清楚，不让它变成一次误导人的往返。
  const ADDRESS_OK = /^https?:\/\//i;

  async function go() {
    const typed = tokenRef.current?.value ?? value;
    const addr = (baseRef.current?.value ?? base).trim();
    if (!typed.trim()) {
      setLocalError("token");
      return;
    }
    // 提交时检查而非失焦时：失焦依赖 React 的事件委托与键盘收起时机，
    // 手机上不一定触发；而提交这一次无论如何都要走，是唯一靠得住的时机。
    if (addr && !ADDRESS_OK.test(addr)) {
      setLocalError("address");
      return;
    }
    setLocalError("");
    setBusy(true);
    try {
      if (addr.trim()) {
        await connectRemote(addr, typed);
      } else {
        await submit(typed);
      }
    } catch {
      // boot 失败时 connectRemote/submitToken 不抛，错误在 store 的 bootError 里；
      // 这里只负责在异常时收起忙态。
    } finally {
      setBusy(false);
    }
  }

  // 一句提示只能有一个原因。过去这里无论失败为何都先写"token 无效"，于是地址少了
  // scheme、服务连不上，都被告知是 token 的问题 —— 真实的错因就在 bootError 里，
  // 该读它而不是盖住它。
  // 按钮的禁用只看"忙不忙"，不看 value：value 可能因粘贴/自动填充而落空，
  // 那样用户看着框里明明有字，按钮却是灰的，点了也什么都不发生。真正的
  // 空值由 go() 自己拒绝并给出理由。
  const message = localError
    ? t(localError === "address" ? "auth.addressError" : "auth.tokenError")
    : bootError
      ? diagnosis(bootError) === "network"
        ? t("auth.remoteError")
        : `${t("auth.invalid")} · ${bootError}`
      : "";

  return (
    <div className="flex min-h-screen items-center justify-center bg-canvas px-4">
      <div className="anim-rise w-full max-w-[400px] rounded-panel border border-line bg-surface p-6 shadow-pop">
        <div className="mb-4 flex items-center gap-2.5">
          <span className="flex h-9 w-9 items-center justify-center rounded-xl bg-accent-soft">
            <KeyRound size={16} className="text-accent" />
          </span>
          <div>
            <h1 className="text-[15px] font-semibold leading-tight">copher</h1>
            <p className="text-[11.5px] text-faint">{t("app.subtitle")}</p>
          </div>
        </div>

        <p className="mb-4 text-[12.5px] leading-relaxed text-muted">{t("auth.body")}</p>

        <div className="space-y-2">
          <div>
            <label className="mb-1 block text-[11.5px] text-faint">{t("auth.remoteLabel")}</label>
            <div className="relative">
              <Server size={14} className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-faint" />
              <input
                ref={baseRef}
                type="text"
                value={base}
                onChange={(e) => {
                  setBase(e.target.value);
                  if (localError) setLocalError("");
                }}
                placeholder={t("auth.remotePlaceholder")}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                inputMode="url"
                className={cn(inputCls, "h-9 pl-9 font-mono")}
              />
            </div>
          </div>
          <input
            ref={tokenRef}
            autoFocus
            type="password"
            value={value}
            onChange={(e) => {
              setValue(e.target.value);
              if (localError) setLocalError("");
            }}
            onKeyDown={(e) => e.key === "Enter" && void go()}
            placeholder={t("auth.placeholder")}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            className={cn(inputCls, "h-9 font-mono")}
          />
          <button
            onClick={() => void go()}
            disabled={busy}
            className="flex h-9 w-full items-center justify-center gap-1.5 rounded-lg bg-accent text-[13px] font-medium text-accent-fg transition-colors hover:bg-accent-hover disabled:opacity-40"
          >
            {busy ? <Spin><Loader size={13} /></Spin> : null}
            {busy ? t("auth.connecting") : t("auth.submit")}
          </button>
        </div>

        {message ? <p className="mt-3 text-[11.5px] text-err">{message}</p> : null}

        <p className="mt-4 text-[11px] leading-relaxed text-faint">
          {base.trim() ? t("auth.remoteHint") : (lang === "zh"
            ? "提示：token 由启动服务时的 COPHER_TOKEN 提供，只保存在本机浏览器。"
            : "The token is the COPHER_TOKEN the server was started with. It stays in this browser.")}
        </p>
      </div>
    </div>
  );
}
