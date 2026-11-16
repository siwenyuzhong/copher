"use client";

// 主机徽标：一条标签说清"这一列字节是谁的、从哪儿来的、进程还在不在"。
//
// 终端页的标签、聊天里的工具卡、【服务器】那一列都读它，因为"这是 prod-web 的 shell"
// 这句话在三处必须是同一句 —— 三处各写一份措辞，迟早有一处把环境说错。

import { useEffect } from "react";
import { Cloud, Home, RefreshCw } from "lucide-react";
import { cn, Pill } from "./ui";
import { useStore } from "@/store/useStore";
import type { RemoteHostInfo } from "@/lib/remote";

// 环境的底色就是"错了要谁来收拾"：prod 用错误色，staging 用警示色，其余中性。
// 这一层颜色不是装饰 —— 一个人连着打字时，红色那枚是唯一的提醒说这不是本机。
function envTone(env: string): "err" | "warn" | "muted" {
  const e = env.toLowerCase();
  if (e.includes("prod") || e.includes("production") || e.includes("线上")) return "err";
  if (e.includes("stag") || e.includes("pre") || e.includes("灰度")) return "warn";
  return "muted";
}

export function useHostInfo(alias?: string): RemoteHostInfo | null {
  const hosts = useStore((s) => s.remote?.hosts);
  const ensureRemote = useStore((s) => s.ensureRemote);
  useEffect(() => {
    if (alias) void ensureRemote();
  }, [alias, ensureRemote]);
  if (!alias || !hosts) return null;
  return hosts.find((h) => h.alias === alias) || null;
}

export function TerminalHostBadge({
  host,
  state,
  drive,
  remoteSession,
  keepalive,
  className,
}: {
  // host 空 = 这台机器上的程序；有值 = 一个活着的 ssh 会话连着的那台服务器。
  host?: string;
  // state 是一台终端自己的：idle / running / exited。主机清单上没有"这一台的状态"这么
  // 一个东西，所以那里不传 —— 不传就不画那颗点，而不是画一颗恒绿的。
  state?: string;
  drive?: string; // agent | page | ""
  // remoteSession 是远端保住这个 shell 的 tmux 会话名：有它，关掉这一页程序也不会被杀。
  remoteSession?: string;
  // keepalive 说的是"这台机器上的 shell 会用 tmux 留住"，没有具体会话名时的说法。
  keepalive?: boolean;
  className?: string;
}) {
  const t = useStore((s) => s.t);
  const info = useHostInfo(host);
  const tone = envTone(info?.env || "");

  if (!host) {
    return (
      <span className={cn("inline-flex shrink-0 items-center gap-1 text-[10.5px] text-faint", className)} title={t("host.localHint")}>
        <Home size={10} />
        {t("host.local")}
      </span>
    );
  }

  const alive = state !== "exited";
  return (
    <span className={cn("inline-flex min-w-0 shrink-0 items-center gap-1", className)}>
      <Pill tone={tone} className="max-w-[9rem]">
        <Cloud size={10} className="shrink-0" />
        <span className="truncate">{host}</span>
        {info?.env ? <span className="shrink-0 opacity-70">· {info.env}</span> : null}
      </Pill>
      {/* 进程状态：跑着的那一颗会呼吸，退出的是死的字。没有状态可说时这一颗不画。 */}
      {state ? (
        <span
          className={cn(
            "h-1.5 w-1.5 shrink-0 rounded-full",
            !alive ? "bg-line-strong" : state === "running" ? "animate-pulse bg-accent" : "bg-ok",
          )}
          title={t("host.state", { state })}
        />
      ) : null}
      {remoteSession || keepalive ? (
        <span
          className="shrink-0"
          title={remoteSession ? t("host.keptAlive", { session: remoteSession }) : t("host.keepaliveMode")}
        >
          <RefreshCw size={10} className="text-faint" />
        </span>
      ) : null}
      {drive === "agent" ? (
        <span className="shrink-0 font-mono text-[10px] text-accent" title={t("host.driveAgent")}>
          {t("host.driveAgentShort")}
        </span>
      ) : drive === "page" ? (
        <span className="shrink-0 font-mono text-[10px] text-warn" title={t("host.drivePage")}>
          {t("host.drivePageShort")}
        </span>
      ) : null}
    </span>
  );
}
