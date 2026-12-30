"use client";

import { useMemo, useState } from "react";
import { Check, Download, GitBranch, Info, Maximize2, Minimize2 } from "lucide-react";
import { ProcessTimeline, SystemNotices } from "../MessageItem";
import { ProcessRows } from "../ProcessRows";
import { EmptyState, cn } from "../ui";
import { FullscreenOverlay, useFullscreenPreview } from "../FullscreenPreview";
import { fmtDur } from "@/lib/format";
import { FULL_ROWS, liveRows } from "@/lib/process";
import { findTurn, splitTurn, turnDuration } from "@/lib/turns";
import { exportTurn, type ExportSection } from "@/lib/export";
import { useStore, type ChainTab } from "@/store/useStore";

// ChainPanel 是一整轮的完整链路，分三格看：「结论」就是对话气泡里那一份正文，「思考过程」
// 是思考与工具调用按发生顺序自上而下平铺 —— 而且和对话里跑动那一列是同一份行渲染
// （ProcessRows）、同一套顺序，只是这里不裁正文与输出行。「系统消息」收这一轮里注入给
// 模型的 [系统] 长文与压缩摘要：对话里只留一颗小胶囊，全文在这里读。旧的那种"每步一张
// 卡片、点了才铺开"的样式废弃了：两处讲同一段过程，只有一种讲法才不会看着像两回事。
//
// 两格都能全屏：正文在 440px 那一列里读起来太窄，全屏是为了把一段长结论或一长列过程
// 摊开看，而不是把人困在侧栏里。
export function ChainPanel() {
  const t = useStore((s) => s.t);
  const lang = useStore((s) => s.lang);
  const messages = useStore((s) => s.messages);
  const key = useStore((s) => s.chainTurn);
  const tab = useStore((s) => s.chainTab);
  const setTab = useStore((s) => s.setChainTab);
  const block = useMemo(() => findTurn(messages, key), [messages, key]);
  const { full, toggle } = useFullscreenPreview(key);
  const toast = useStore((s) => s.toast);
  const [exported, setExported] = useState(false);

  if (!block) return <EmptyState icon={<GitBranch size={22} className="text-line-strong" />} text={t("panel.empty")} />;

  const { process, answer, stray, steps, tools } = splitTurn(block);
  const dur = fmtDur(turnDuration(block));
  const counts = `${t("process.messages", { n: steps })} · ${t("process.tools", { n: tools })}${dur ? ` · ${dur}` : ""}`;

  const tabs: { value: ChainTab; label: string }[] = [
    { value: "answer", label: t("chain.tabAnswer") },
    { value: "process", label: t("chain.tabReasoning") },
    { value: "system", label: t("chain.tabSystem") },
  ];

  // 一键导出：拿的是当前 tab 那一格的同一份数据（结论/思考过程/系统消息），浏览器
  // 走锚点下载、壳里弹原生「另存为」。这一轮确实什么都没有时按钮放上去也无事可做。
  const canExport =
    (tab === "answer" && answer.length > 0) ||
    (tab === "process" && process.length > 0) ||
    (tab === "system" && stray.length > 0);
  // 整轮（思考过程 + 结论）有内容时，「下载思考过程+结论」才有东西可拿。
  const canExportFull = process.length > 0 || answer.length > 0;

  const doExport = async (section: ExportSection) => {
    try {
      const name = await exportTurn(block, section);
      toast(t("chain.exported", { name }), "success");
      setExported(true);
      setTimeout(() => setExported(false), 1400);
    } catch (e) {
      toast(String((e as Error)?.message || e), "error");
    }
  };

  const bar = (
    <div className="flex items-center gap-2">
      <div className="inline-flex rounded-lg border border-line bg-sunken p-0.5">
        {tabs.map((o) => (
          <button
            key={o.value}
            onClick={() => setTab(o.value)}
            className={cn(
              "rounded-[7px] px-2.5 py-1 text-[12px] transition-colors",
              o.value === tab ? "bg-raised text-fg shadow-raise" : "text-faint hover:text-muted",
            )}
          >
            {o.label}
          </button>
        ))}
      </div>
      {canExport ? (
        <button
          onClick={() => void doExport(tab)}
          title={t("chain.export")}
          className="rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
        >
          {exported ? <Check size={14} className="text-ok" /> : <Download size={14} />}
        </button>
      ) : null}
      {/* 紧跟「导出为 Markdown」：一键下载整轮思考过程 + 结论。 */}
      {canExportFull ? (
        <button
          onClick={() => void doExport("full")}
          title={t("chain.exportFull")}
          className="flex items-center gap-1 rounded-lg border border-line bg-sunken px-2 py-1 text-[11.5px] text-muted transition-colors hover:bg-raised hover:text-fg"
        >
          {exported ? <Check size={12} className="text-ok" /> : <Download size={12} />}
          {t("chain.exportFull")}
        </button>
      ) : null}
      <button
        onClick={toggle}
        title={full ? t("preview.exitFullscreen") : t("preview.fullscreen")}
        className="ml-auto rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
      >
        {full ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
      </button>
    </div>
  );

  const body =
    tab === "answer" ? (
      answer.length ? (
        <ProcessTimeline nodes={answer} live={false} />
      ) : (
        // 一轮以工具收尾、或还没说到话时，结论那一格确实没有内容可摆
        <EmptyState icon={<GitBranch size={18} className="text-line-strong" />} text={t("chain.noAnswer")} />
      )
    ) : tab === "system" ? (
      stray.length ? (
        <div className="flex h-full min-h-0 flex-col">
          <SystemNotices msgs={stray} fill roomy />
        </div>
      ) : (
        <EmptyState icon={<Info size={18} className="text-line-strong" />} text={t("chain.noSystem")} />
      )
    ) : (
      <div className="space-y-1.5">
        <div className="font-mono text-[11px] text-faint">{counts}</div>
        {/* 与对话里那一列同一份行渲染，只是不裁：FULL_ROWS 给的是每一行输出、完整正文。
            字体外形也照搬那一列（等宽、行高 1.7），这样"同一段过程"在两处认得出是同一件东西。 */}
        {process.length ? (
          <div className="rounded-[10px] border border-line/70 bg-sunken/70 px-3 py-2 font-mono text-[11.5px] leading-[1.7]">
            <ProcessRows rows={liveRows(process, FULL_ROWS, lang)} blockKey={block.key} />
          </div>
        ) : (
          <EmptyState icon={<GitBranch size={18} className="text-line-strong" />} text={t("chain.noProcess")} />
        )}
      </div>
    );

  // 系统消息那一格要贴着右侧列铺满整列高度：外层改成 flex 列、body 拿 flex-1，
  // 其它 tab 仍是原来的紧凑排布。bar 自己 shrink-0，不被内容挤压。
  //
  // 全屏那一支不要 flex：卡片在侧栏里靠 flex-1 撑满 440px 那条窄列是对的，到了整窗高度
  // 就变成「一条卡片占满 800px、正文在里面自己滚」，长系统消息看着始终只看得到一小条。
  // 全屏改成普通块流，由外层 overflow-y-auto 整段滚，内容多高就多高。
  if (!full) {
    return (
      <div className={cn("anim-fade", tab === "system" ? "flex h-full min-h-0 flex-col gap-2" : "space-y-2")}>
        <div className="shrink-0">{bar}</div>
        <div className={cn(tab === "system" && "min-h-0 flex-1")}>{body}</div>
      </div>
    );
  }

  // 全屏铺满整个应用窗口：遮罩必须 portal 到 body，这一列的 <aside> 带着 transform，
  // 会把里面的 position:fixed 圈在 440px 那一列里（FullscreenPreview.tsx）。
  // 这一支只返回遮罩本身：侧栏那一格空着没关系，遮罩本来就盖住整个窗口。
  //
  // 内容跟着窗口一起变宽，不再收一条居中的窄栏：人点全屏要的就是"这一列 440px 装不下的
  // 东西摊开看"，铺满之后还给它立一根 880px 的柱子，等于把同一个毛病换了个地方。
  return (
    <FullscreenOverlay>
      {bar}
      <div className={cn("min-h-0 flex-1 overflow-y-auto")}>
        <div className={cn(tab === "system" ? "pb-2" : "pb-6")}>{body}</div>
      </div>
    </FullscreenOverlay>
  );
}
