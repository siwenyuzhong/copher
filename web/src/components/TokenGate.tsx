"use client";

import { useRef, useState, type CSSProperties } from "react";
import { Loader, Server } from "lucide-react";
import { cn, inputCls, Spin } from "./ui";
import { useStore } from "@/store/useStore";

// bootError 是 store 里的一段文字，来源有两类：服务端明确说了 unauthorized，或者
// 请求压根没到（fetch 抛错、超时、scheme 不对）。后者不是 token 的问题，不能让用户
// 反复重敲一串本来没错的 token。
// 账号登录/注册失败时，服务端把原因写在 401/400/409 的 JSON error 里（英文）。
// 把它翻成当前界面语言：未识别的理由原样显示，不假装看懂。
function accountMessage(raw: string, lang: string): string {
  const s = raw.trim();
  if (/invalid username or password/i.test(s)) return lang === "zh" ? "用户名或密码错误" : "Incorrect username or password";
  if (/username already exists/i.test(s)) return lang === "zh" ? "用户名已存在，换一个或直接登录" : "That username already exists — pick another or sign in";
  if (/username must be/i.test(s)) return lang === "zh" ? "用户名需 2-32 个字符，且不能含空格" : "Username must be 2-32 characters without spaces";
  if (/password must be/i.test(s)) return lang === "zh" ? "密码至少 6 位" : "Password must be at least 6 characters";
  return s;
}

function diagnosis(bootError: string): "auth" | "network" {
  if (/unauthorized|401/i.test(bootError)) return "auth";
  if (/fetch|network|failed|timeout|超时|not found|404/i.test(bootError)) return "network";
  return "auth";
}

export function TokenGate() {
  const t = useStore((s) => s.t);
  const tagline = useStore((s) => s.tagline);
  const lang = useStore((s) => s.lang);
  const submit = useStore((s) => s.submitToken);
  const registerUser = useStore((s) => s.registerUser);
  const loginUser = useStore((s) => s.loginUser);
  const authAccounts = useStore((s) => s.authAccounts);
  const connectRemote = useStore((s) => s.connectRemote);
  const connectionBase = useStore((s) => s.connectionBase);
  const bootError = useStore((s) => s.bootError);
  const authAccountError = useStore((s) => s.authAccountError);
  const [value, setValue] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [mode, setMode] = useState<"login" | "register">("login");
  // 账号模式：服务端有账号体系时默认走用户名登录；用户仍可切回 token 卡片。
  const [useToken, setUseToken] = useState(false);
  const useAccounts = authAccounts && !useToken;
  // 用户已经点过一次提交（账号或 token 都一样）。首次打开登录页、什么都没填时，
  // 服务端回的那句 unauthorized 不该直接亮给用户看；只有用户自己提交后失败，才显示原因。
  const [attempted, setAttempted] = useState(false);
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
    setAttempted(true);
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

  async function accountGo() {
    const name = username.trim();
    const pw = password;
    if (!name || !pw) {
      setLocalError("token");
      return;
    }
    setLocalError("");
    setAttempted(true);
    setBusy(true);
    try {
      if (mode === "register") await registerUser(name, pw);
      else await loginUser(name, pw);
    } catch {
      // bootError 里已经有服务端的拒绝理由，这里只管收起忙态。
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
  // 账号模式的错误：loginUser/registerUser 在 catch 里把服务端的真实理由写入
  // authAccountError（「invalid username or password」「username already exists」……）。
  // bootError 在这条路径上会被 401 分支写成笼统的 unauthorized，所以两条都要看。
  const accountRaw = authAccountError || (/unauthorized/i.test(bootError) ? "" : bootError);
  // 首次进入登录页时（两种模式都一样）服务端回的 unauthorized 只是「没凭据」的
  // 回声，不是用户失败；只有本次提交过（attempted）才把它当作错误显示出来。
  const raw = localError
    ? t(localError === "address" ? "auth.addressError" : "auth.tokenError")
    : useAccounts
      ? attempted
        ? accountMessage(accountRaw, lang)
        : ""
      : !attempted
        ? ""
        : bootError
          ? diagnosis(bootError) === "network"
            ? t("auth.remoteError")
            : `${t("auth.invalid")} · ${bootError}`
          : "";

  // 登录页整屏是可拖动区（桌面壳的空白处可以拖窗口）：mygo 壳看 CSS 自定义属性
  // --app-region 决定哪块能拖，写在根上后代元素继承它；输入框/按钮在 mygo 的
  // 交互名单里，不会因为继承了 drag 而失去点击。
  const dragRegion = { ["--app-region" as string]: "drag" } as CSSProperties;

  return (
    <div className="flex min-h-screen items-center justify-center bg-canvas px-4" style={dragRegion}>
      <div className="anim-rise w-full max-w-[400px] rounded-panel border border-line bg-surface p-6 shadow-pop">
        <div className="mb-6 flex flex-col items-center gap-2.5 text-center">
          {/* 图标用产品自己的图标（icon.svg），不用通用的钥匙图标：登录页是这只号的
              第一屏，顶上摆的是品牌标识。 */}
          <img src="/icon.svg" alt="Copher" className="h-12 w-12 shrink-0 rounded-2xl" />
          <h1 className="text-[26px] font-semibold leading-tight tracking-tight">Copher</h1>
          {/* 副标题就是品牌标语：设置页填过什么这里就显示什么，留空回落到默认
              那句（与欢迎页、开屏同一份文案）。登录页是第一个屏幕，别写死旧文案。 */}
          <p className="text-[12.5px] text-faint">{tagline.trim() || t("welcome.tagline")}</p>
        </div>


        {useAccounts ? (
          <div className="space-y-2">
            <div className="flex items-center gap-1 rounded-lg border border-line bg-raised p-0.5">
              {(["login", "register"] as const).map((m) => (
                <button
                  key={m}
                  type="button"
                  onClick={() => {
                    setMode(m);
                    setLocalError("");
                    setAttempted(false);
                  }}
                  className={cn(
                    "flex h-7 flex-1 items-center justify-center rounded-md text-[12px] font-medium transition-colors",
                    mode === m ? "bg-surface text-fg shadow-sm" : "text-muted hover:text-fg",
                  )}
                >
                  {m === "login" ? t("auth.loginTab") : t("auth.registerTab")}
                </button>
              ))}
            </div>
            <input
              type="text"
              value={username}
              onChange={(e) => {
                setUsername(e.target.value);
                if (localError) setLocalError("");
              }}
              placeholder={t("auth.username")}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete="username"
              className={cn(inputCls, "h-9")}
            />
            <input
              type="password"
              value={password}
              onChange={(e) => {
                setPassword(e.target.value);
                if (localError) setLocalError("");
              }}
              onKeyDown={(e) => e.key === "Enter" && void accountGo()}
              placeholder={t("auth.password")}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete={mode === "register" ? "new-password" : "current-password"}
              className={cn(inputCls, "h-9")}
            />
            <button
              onClick={() => void accountGo()}
              disabled={busy}
              className="flex h-9 w-full items-center justify-center gap-1.5 rounded-lg bg-accent text-[13px] font-medium text-accent-fg transition-colors hover:bg-accent-hover disabled:opacity-40"
            >
              {busy ? <Spin><Loader size={13} /></Spin> : null}
              {busy
                ? t("auth.connecting")
                : mode === "register"
                  ? t("auth.registerSubmit")
                  : t("auth.loginSubmit")}
            </button>
            <button
              type="button"
              onClick={() => {
                setMode("login");
                setUseToken(true);
              }}
              className="w-full text-center text-[11px] text-faint hover:text-muted"
            >
              {t("auth.useToken")}
            </button>
          </div>
        ) : (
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
          {authAccounts ? (
            <button
              type="button"
              onClick={() => setUseToken(false)}
              className="w-full text-center text-[11px] text-faint hover:text-muted"
            >
              {t("auth.useAccount")}
            </button>
          ) : null}
        </div>
        )}

        {raw ? <p className="mt-3 text-[12px] text-err">{raw}</p> : null}

      </div>
    </div>
  );
}
