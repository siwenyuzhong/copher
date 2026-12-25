"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowUp, ChevronDown, ChevronUp, CircleAlert, Cpu, Loader, Minimize2, Paperclip, Quote, Sparkles, Square, Timer, X, Zap } from "lucide-react";
import { createPortal } from "react-dom";
import { cn, inputCls, Pill, Spin } from "./ui";
import { UsageBar } from "./UsageBar";
import { api } from "@/lib/api";
import { chooseWorkspace, isDesktopNative, isMyGoShell } from "@/lib/desktop";
import { buildMentionBrief, groupDialogFor, mentionHandle, mentionedMembers, type MemberRole } from "@/lib/workgroup";
import { gatewayModelSources } from "@/components/freetokens/api";
import { loadModelIcons, resolveModelIcon } from "@/lib/model-icons";
import { ModelIconBadge } from "./ModelIconPicker";
import { useStore } from "@/store/useStore";
import type { AttachmentDraft, SkillInfo } from "@/lib/types";

const MODES = ["default", "acceptEdits", "plan", "bypassPermissions", "fullAccess"] as const;

// A skill ID is what the server scans after an @: letters, digits, dot, dash and
// underscore. Keeping the same set here means the popup closes exactly where the
// server would stop reading a mention.
const SKILL_ID_CHAR = /[A-Za-z0-9._-]/;

// 输入框长高的上限（8 行左右）。写法与下面 textarea 的 max-h-[188px] 是一对：
// 这里给 JS 量出来的 height，那里是 CSS 的兜底，两处别再各说各的。
const MAX_INPUT_H = 188;

// mentionAt finds the @token the caret is inside. The character before @ must not
// be an identifier, or an email address would open the popup and a skill nobody
// asked for would load.
function mentionAt(text: string, caret: number): { start: number; query: string } | null {
  let i = caret - 1;
  while (i >= 0 && SKILL_ID_CHAR.test(text[i])) i--;
  if (i < 0 || text[i] !== "@") return null;
  if (i > 0 && SKILL_ID_CHAR.test(text[i - 1])) return null;
  return { start: i, query: text.slice(i + 1, caret) };
}

function toBase64(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf);
  let bin = "";
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    bin += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return btoa(bin);
}

export function Composer({ onFloatingChange }: { onFloatingChange?: (v: boolean) => void }) {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const drafting = useStore((s) => s.drafting);
  const draft = useStore((s) => s.draft);
  const patchDraft = useStore((s) => s.patchDraft);
  const chooseDraftWorkspace = useStore((s) => s.chooseDraftWorkspace);
  const models = useStore((s) => s.models);
  const sendPrompt = useStore((s) => s.sendPrompt);
  const currentID = useStore((s) => s.currentID);
  const cancelQueued = useStore((s) => s.cancelQueued);
  const patchSession = useStore((s) => s.patchSession);
  const halt = useStore((s) => s.halt);
  const halting = useStore((s) => s.halting);
  const forceSteer = useStore((s) => s.forceSteer);
  const wait = useStore((s) => s.wait);
  const inbox = useStore((s) => s.inbox);
  const background = useStore((s) => s.background);
  const workdir = useStore((s) => s.workdir);
  const scratchWorkspace = useStore((s) => s.scratchWorkspace);
  const project = useStore((s) => s.project);
  const serverUp = useStore((s) => s.serverUp);
  const toast = useStore((s) => s.toast);
  const setPanel = useStore((s) => s.setPanel);
  const quote = useStore((s) => s.quote);
  const setQuote = useStore((s) => s.setQuote);

  // 换工作目录归桌面壳管：命令弹目录选择器、在新目录上重启 sidecar，起来后给本页发一个
  // workspace-changed，由 page.tsx 重新走一遍 boot() —— 地址不变、不重载，workdir 是
  // /api/config 带回的新的。浏览器里没这条路，所以不给入口。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopNative()), []);
  // 模型页配置的图标存在本地，切页返回输入框时按 ref 实时取最新图标
  const [iconMap, setIconMap] = useState<Record<string, string>>(() => loadModelIcons());
  const [modelMenu, setModelMenu] = useState<{ x: number; y: number } | null>(null);
  const modelMenuRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const sync = () => setIconMap(loadModelIcons());
    window.addEventListener("focus", sync);
    window.addEventListener("storage", sync);
    const id = window.setInterval(sync, 800);
    return () => {
      window.removeEventListener("focus", sync);
      window.removeEventListener("storage", sync);
      window.clearInterval(id);
    };
  }, []);
  useEffect(() => {
    if (!modelMenu) return;
    const close = (e: MouseEvent) => {
      if (modelMenuRef.current && !modelMenuRef.current.contains(e.target as Node)) setModelMenu(null);
    };
    document.addEventListener("mousedown", close);
    return () => document.removeEventListener("mousedown", close);
  }, [modelMenu]);
  // 草稿换的是这条任务的目录，不是整个 serve 的目录：换 sidecar 会把当前工作区、
  // 侧栏分组和所有在跑的会话一起搬走，而用户只是想让这一条任务写进别处。
  const changeWorkspace = () => {
    if (drafting) {
      void chooseDraftWorkspace().catch((e: unknown) =>
        toast(String((e as Error)?.message || e), "error"),
      );
      return;
    }
    void chooseWorkspace().catch((e: unknown) =>
      toast(String((e as Error)?.message || e), "error"),
    );
  };

  const [text, setText] = useState("");
  // 输入区收起：收起时只留一条矮条（正文摘要 + 展开按钮），对话区因此多出几十像素。
  // 手机上一屏本来就窄，这块空盒子占的比例比桌面上大得多。
  const [collapsed, setCollapsed] = useState(false);
  const [attachments, setAttachments] = useState<AttachmentDraft[]>([]);
  // 图片附件点开大图走全局灯箱；base64 已在草稿里，直接内联 data URL，
  // 不必走 objectURL，也不用自己维护一层会被输入条层叠上下文压住的 hover 浮层。
  const openLightbox = useStore((s) => s.openLightbox);
  const [delivery, setDelivery] = useState<"queue" | "steer">("queue");
  const [busy, setBusy] = useState(false);
  const [waiting, setWaiting] = useState(false);
  // 展开的那份待处理清单
  const [pendingOpen, setPendingOpen] = useState(false);
  // 后台任务在跑时占位提示会在「本轮进行中」和「查看后台任务」之间轮播。
  // 只在输入框为空且有后台任务时显示；一敲字就停，避免提示和正文打架。
  const [placeholderFollowup, setPlaceholderFollowup] = useState(false);
  const areaRef = useRef<HTMLTextAreaElement>(null);
  const fileRef = useRef<HTMLInputElement>(null);
  // 输入法组合态：WKWebView 里选词的那个回车到时既不带 isComposing 也可能带着
  // keyCode 229 进来，单靠 nativeEvent.isComposing 拦不住，误发送就是这么来的
  const composingRef = useRef(false);

  // @ 技能补全：技能清单只在第一次打 @ 时取一次，之后跟着面板一样是内存里的一份。
  // 索引失败不该拦住发送，所以只记下空表，弹层自己显示"没有匹配"。
  const [skillList, setSkillList] = useState<SkillInfo[] | null>(null);
  const [mention, setMention] = useState<{ start: number; query: string } | null>(null);
  const [mentionIndex, setMentionIndex] = useState(0);

  useEffect(() => {
    if (!mention || skillList) return;
    void api<{ skills: SkillInfo[] }>("/api/skills")
      .then((r) => setSkillList(r.skills || []))
      .catch(() => setSkillList([]));
  }, [mention, skillList]);

  // 只在光标落在一个 @token 里时才开弹层。空 @ 也算——那正是"我想看看有什么"的时候。
  const syncMention = (value: string, caret: number) => {
    const m = mentionAt(value, caret);
    setMention(m);
    setMentionIndex(0);
  };

  // 排序按"打 @ 的人在找什么"：id 开头最像他要打的字，其次显示名，最后才是描述里
  // 提到过的词。字母序会把 @hum 的 humanize-zh 埋在二十条第三方技能后面。
  const filteredSkills = useMemo(() => {
    const q = (mention?.query || "").toLowerCase();
    const scored: { s: SkillInfo; rank: number }[] = [];
    for (const s of skillList || []) {
      const id = (s.id || s.name).toLowerCase();
      const name = s.name.toLowerCase();
      let rank = -1;
      if (!q) rank = 0;
      else if (id.startsWith(q)) rank = 0;
      else if (name.startsWith(q)) rank = 1;
      else if (id.includes(q) || name.includes(q)) rank = 2;
      else if ((s.description || "").toLowerCase().includes(q)) rank = 3;
      if (rank >= 0) scored.push({ s, rank });
    }
    scored.sort((a, b) => a.rank - b.rank || (a.s.id || a.s.name).localeCompare(b.s.id || b.s.name));
    return scored.slice(0, 8).map((x) => x.s);
  }, [skillList, mention]);

  // 刚装好的技能不在那份缓存里：这一段只在"打了字、一个都不匹配"时回源问一次，
  // 所以既给新技能一次机会，也不会每敲一个字都发一个请求。
  const refetchedFor = useRef<number | null>(null);
  useEffect(() => {
    if (!mention || !skillList?.length) return;
    if (!mention.query || filteredSkills.length || refetchedFor.current === mention.start) return;
    refetchedFor.current = mention.start;
    void api<{ skills: SkillInfo[] }>("/api/skills")
      .then((r) => setSkillList(r.skills || []))
      .catch(() => {});
  }, [mention, skillList, filteredSkills]);

  // 群里的人也能 @：成员和技能共用一个弹层，成员排在最前面——用户打 @ 时
  // 最想先看到的是同事，而不是一串技能。不是群任务时这一组就是空的。
  const mentionMembers = useMemo(() => {
    const q = (mention?.query || "").toLowerCase();
    const members = groupDialogFor(currentID)?.members ?? [];
    return members
      .map((m) => ({ m, handle: mentionHandle(m.name) || mentionHandle(m.botId) }))
      .filter((x) => !!x.handle && (!q || x.handle.toLowerCase().includes(q) || x.m.name.toLowerCase().includes(q)));
  }, [mention, currentID]);

  // 键盘只在真有候选时接管回车；没候选时回车照旧发送，那才是人想做的事。
  const mentionOpen = !!mention && !!skillList && filteredSkills.length + mentionMembers.length > 0;
  const mentionRowOpen = !!mention && skillList !== null;

  // pickMember 把人名插进正文。插的是 @名字（去掉了空格），和发送时
  // mentionedMembers 对得上的就是这一种写法。
  function pickMember(m: MemberRole, handle: string) {
    if (!mention) return;
    const caret = areaRef.current?.selectionStart ?? mention.start + mention.query.length + 1;
    const next = text.slice(0, mention.start) + `@${handle} ` + text.slice(caret);
    setText(next);
    setMention(null);
    const at = mention.start + handle.length + 2;
    requestAnimationFrame(() => {
      areaRef.current?.focus();
      areaRef.current?.setSelectionRange(at, at);
    });
  }

  function pickSkill(s: SkillInfo) {
    if (!mention) return;
    const caret = areaRef.current?.selectionStart ?? mention.start + mention.query.length + 1;
    const before = text.slice(0, mention.start);
    const after = text.slice(caret);
    // mentionAt 已经挡掉了紧贴 ASCII 标识符的 @，所以这里不需要补前导空格：
    // 能走到这一步，@ 前面一定是空白、标点或中文。
    const insert = `@${s.id || s.name} `;
    const next = before + insert + after;
    setText(next);
    setMention(null);
    const pos = before.length + insert.length;
    requestAnimationFrame(() => {
      const el = areaRef.current;
      if (!el) return;
      el.focus();
      el.setSelectionRange(pos, pos);
    });
  }

  // 三个控件在草稿态改的是本地 draft，落库后才是 PATCH 真会话；值的来源也得分两条，
  // 否则 draft 期 current 为 null，这些 current.xxx 的直接读法会当场崩。
  //
  // 这份可选项列表要自己算：服务端的目录是从 map 里遍历出来的，每次重启顺序都可能换，
  // 而一个 provider 配重了 ref 时同一条会出现两次。选不了的东西不该占一格，跳来跳去的
  // 顺序也不该让用户重新找一遍模型。
  const pickable = useMemo(() => {
    const byRef = new Map<string, (typeof models)[number]>();
    for (const m of models) if (m.ref && !m.hidden) byRef.set(m.ref, m);
    return [...byRef.values()].sort((a, b) => a.ref.localeCompare(b.ref));
  }, [models]);

  // 新建会话不该让人从"—"开始：默认挑下拉的第一项。这一步只能挂在这里，不能挪进
  // beginDraft() —— 开草稿那一刻 /api/models 常常还没回来，列表是晚到的。
  useEffect(() => {
    if (!current && drafting && !draft.model && pickable.length) patchDraft({ model: pickable[0].ref });
  }, [current, drafting, draft.model, pickable, patchDraft]);

  const modelVal = current ? current.model || "" : draft.model;
  const modeVal = (current ? current.mode : draft.mode) || "default";

  // copher 只是网关的入口名，真正答题的是它路由到的上游。芯片和下拉里把
  // "copher/xxx" 报成 "copher/xxx · 上游"，选人时不用再去 M 面板对一遍路由。
  const [modelSources, setModelSources] = useState<Record<string, string>>({});
  const hasCopher = useMemo(() => pickable.some((m) => m.ref.toLowerCase().startsWith("copher/")), [pickable]);
  useEffect(() => {
    if (!desktop || !hasCopher) return;
    let alive = true;
    let timer = 0;
    // 壳启动时网关 sidecar 可能还没起监听，首查落空不能整会话抱着空表：
    // 退避重试几轮，models 刷新（含 M 面板重启网关）后再从头查。
    const attempt = (delay: number, tries: number) => {
      void gatewayModelSources(tries > 0).then((m) => {
        if (!alive) return;
        if (Object.keys(m).length || tries >= 5) {
          setModelSources(m);
          return;
        }
        timer = window.setTimeout(() => attempt(delay * 2, tries + 1), delay);
      });
    };
    attempt(1200, 0);
    return () => {
      alive = false;
      window.clearTimeout(timer);
    };
  }, [desktop, hasCopher, models]);
  const modelLabel = (ref: string) => {
    const slash = ref.indexOf("/");
    if (slash > 0 && ref.slice(0, slash).toLowerCase() === "copher") {
      const src = modelSources[ref.slice(slash + 1)];
      if (src) return `${ref} · ${src}`;
    }
    return ref;
  };
  // 这条会话有没有一个真能用的模型。服务端不会把测试用的离线模型报进 models，所以
  // "不在列表里"就是"没配 / 已经删了 / 是老会话留下的假模型"这三种情况的并集 —— 此时
  // 发送只会让后端拿配置里的默认去回显一段没人写的东西，那比报错更糟，直接拦下来。
  const modelReady = pickable.some((m) => m.ref === modelVal);
  const noModelTip = pickable.length ? t("composer.pickModel") : t("composer.noModel");
  // 下拉里宁可不显示也不漏出列表外的 ref：老会话带着服务端不再报给客户端的模型时，
  // 原生 select 会把那个值当文字打出来。空值走那个占位选项。
  const shownModel = modelReady ? modelVal : "";
  const patch = (body: Partial<{ agent: string; model: string; mode: string }>) => {
    if (current) void patchSession(current.id, body);
    else patchDraft(body);
  };

  // 这条 chip 报的是"话会写进哪个目录"。它过去恒显示 sidecar 的 workdir，于是点开别的工作区
  // 的历史会话时标签写着 work、消息进了 test。projectID 是服务端的租户键，判归属最准。
  const foreign = !!current && !!project && current.projectID !== project;
  // foreign 已经含住"有 current"，但类型上看不出这层关系，所以这里再判一次才收窄。
  // 草稿带着目标目录（在别的工作区的「+」上开的）时也要报那个目录，不能报 serve 的。
  const shownDir = current && foreign ? current.location : (!current && draft.location) || workdir;
  // 不带 location 开的草稿（包括侧栏那个「新任务」）还没有自己的目录：旧代码在这里报
  // serve -dir，用户看到的就是"默认目录已经选好了"，而它其实只是后端此刻的 cwd。
  // 草稿态只报目标目录，没有就说没有，提醒人去加一个工作区。
  // MyGo 打包版首启可能还没建立草稿目录；这时若把输入框锁成只读，用户会看到
  // “输入框完全打不了字”。让 MyGo 下先能输入，发送时再兜底选/建工作区。
  const noWorkspace = !current && !draft.location && !isMyGoShell();
  // 草稿落在系统临时目录（后端没接到目录时自己也会落这里）：话写得进去，但那个目录
  // 不是用户挑的，所以状态点用警告色而不是绿色，鼠标悬停也把"用系统临时目录"说出来。
  const onScratch = !current && !!draft.location && !!scratchWorkspace && draft.location === scratchWorkspace;

  const running = current?.status === "running" || current?.status === "waiting";
  const runningBackground = background.some((task) => task.state === "running");
  // 插话和排队分开数。它们等到的东西不同：插话已经交给当前回合，只等下一个步骤边界
  // 读入；排队的那条要等这一回合结束、另起一回合。合成一个“排队中”就把插话说成了
  // 没生效，而那是错的。
  const steerCount = inbox.reduce((n, i) => (i.delivery === "steer" ? n + 1 : n), 0);
  const queueCount = inbox.length - steerCount;
  // 浮动态：新建任务、还没落成会话。输入框浮在对话区正中「我可以为你做点什么？」
  // 下方，直到用户按下发送 —— 那一刻草稿变成真会话（sendPrompt 里 openSession），
  // 输入框回到底部、恢复满宽。打字过程中它一直留在中间：这是一次提问的草稿，
  // 在按下发送之前都还算"还没开始"。
  const floating = drafting && !current;

  // 输入框随内容长高，长到 8 行封顶。以前这里是把 height 清空、只给 36px 一行，
  // 换行打出来的第二行就滚出框外看不见了；而框一长高并不会"压"掉对话区 ——
  // 输入卡浮在底部，上面那块内容区自己吸收变化（贴着底部时被遮住的内容本来就要滚上来）。
  // 封顶是为了让用户写超长提示词时，对话记录还剩得下一块看得见的地方。
  // 注意要把 floating 列进依赖：这个 effect 量的是输入框的 scrollHeight，而浮动/非浮动两态
  // 的 textarea 最小高度不同（MyGo 下初始浮动态 112px、普通会话 36px）。少了它，从历史
  // 任务切回来时 inline height 会停在初始态那一份高值，直到敲下第一个字才重新量、突然缩回。
  useEffect(() => {
    const el = areaRef.current;
    if (!el) return;
    // 先归零再量：不清零时 scrollHeight 会停在"清空之前的"那个值，删掉换行后不会缩回去
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, MAX_INPUT_H)}px`;
    // 光标永远在最后一行：不跟着滚，加满之后再敲字人就看不见自己在敲什么了
    el.scrollTop = el.scrollHeight > MAX_INPUT_H ? el.scrollHeight : 0;
    // 浮动态把卡片实际高度报给 CSS：卡片底边钉在 --composer-float-bottom 上，往上长，
    // 欢迎块要按「锚线 + 这个高度 + 间距」才能算出自己的底边，于是图标与标语随卡片
    // 一起上移。附件/引用那几行也会改变高度，所以量的是整个卡片而不是输入框。
    const card = el.closest<HTMLElement>("[data-composer-card]");
    if (card && el.closest(".composer-strip--float")) {
      document.documentElement.style.setProperty("--composer-float-h", `${card.offsetHeight}px`);
    } else {
      document.documentElement.style.removeProperty("--composer-float-h");
    }
  }, [text, attachments.length, quote, running, delivery, floating]);

  function insertFollowup() {
    if (!runningBackground || text.trim()) return;
    const value = t("composer.backgroundFollowupPrompt");
    setText(value);
    requestAnimationFrame(() => {
      const el = areaRef.current;
      if (!el) return;
      el.focus();
      el.setSelectionRange(value.length, value.length);
    });
  }

  useEffect(() => {
    if (!runningBackground || text.trim()) {
      setPlaceholderFollowup(false);
      return;
    }
    const timer = window.setInterval(() => setPlaceholderFollowup((v) => !v), 5000);
    return () => window.clearInterval(timer);
  }, [runningBackground, text]);

  useEffect(() => {
    if (!waiting) return;
    if (current?.status === "idle" || current?.status === "error") setWaiting(false);
  }, [current?.status, waiting]);

  // 队列清空后合上清单：留着它，下一轮开始时是展开的一格空位
  useEffect(() => {
    if (!inbox.length) setPendingOpen(false);
  }, [inbox.length]);

  // 挂上引用就把光标接进输入框：点「引用」的人下一步就是打字。收起状态下去打字
  // 而不展开输入区的话，用户看不到自己打的东西。
  useEffect(() => {
    if (!quote) return;
    setCollapsed(false);
    requestAnimationFrame(() => areaRef.current?.focus());
  }, [quote]);

  async function submit() {
    const body = text.trim();
    if (!body || busy || (!current && !drafting)) return;
    if (noWorkspace) {
      // MyGo 下允许先打字；真要发送时没有工作区就唤起选择，正文不丢。
      changeWorkspace();
      return;
    }
    if (!modelReady) {
      // 引导一句就够，正文留着：清掉了才叫把用户的输入吞了
      toast(noModelTip, "error");
      if (!pickable.length) setPanel("models");
      return;
    }
    setBusy(true);
    const atts = attachments.map((a) => ({ type: a.kind, name: a.name, mime: a.mime, data: a.data }));
    const prevAttachments = attachments;
    // 引用以 blockquote 前缀随正文发出：模型读得到被引的那段话，气泡里画成引文卡。
    // 超长引用截断 —— 一次引用不该把整轮上下文吃掉。
    let payload = body;
    if (quote) {
      const cut = quote.text.length > 8000;
      const quoted = (cut ? quote.text.slice(0, 8000) : quote.text).split("\n").map((l) => `> ${l}`).join("\n");
      payload = `> ${t("composer.quoteOf", { name: quote.name })}\n${quoted}${cut ? `\n> ${t("composer.quoteTruncated")}` : ""}\n\n${body}`;
    }
    // 群任务：建任务时只发了那句开工语，分工说明（成员、角色、工作区、输出要求）
    // 存在本地存档里，由 Composer 交给主 agent 一次。
    //
    // 它不进 payload：payload 就是用户的气泡，把工作目录和角色表拼在「查看天气」前面，
    // 用户看到的是自己说了一段系统提示词。上下文单独带下去，后端存成一条合成消息，
    // 只有模型看得到。
    const groupBrief = groupDialogFor(currentID)?.brief;
    // @ 点名：群里有人被 @ 到，就只派他干活。点名说明和分工说明走同一条通道
    // （context），都不进用户气泡——用户写的是「@OpenCode 看看天气」。
    let context = groupBrief;
    const dialog = groupDialogFor(currentID);
    if (dialog) {
      const picked = mentionedMembers(body, dialog.members);
      if (picked.length) {
        const extra = buildMentionBrief(picked);
        context = context ? `${context}\n\n${extra}` : extra;
      }
    }
    setText("");
    try {
      const sent = await sendPrompt(payload, atts, running ? delivery : undefined, context);
      // 没发出去（草稿落库失败、服务重启中）就把正文和附件放回输入框：清空只是乐观显示，
      // 不该变成"你这遍白打了"。引用同理，发出去了才摘掉。
      if (!sent) {
        setText(body);
        setAttachments(prevAttachments);
      } else {
        // 发出去了：附件已经随这一轮消息交给后端，输入框上方不该再留一份。
        // 以前这里只摘引用不清附件，文件标签就一直挂在输入框上，新建对话也跟着过去。
        setAttachments([]);
        if (quote) setQuote(null);
      }
    } finally {
      setBusy(false);
      areaRef.current?.focus();
    }
  }

  async function pickFiles(files: FileList | File[] | null) {
    if (!files || !files.length) return;
    const next: AttachmentDraft[] = [];
    for (const f of Array.from(files)) {
      if (f.size > 8 << 20) {
        useStore.getState().toast(`${f.name}: too large (max 8 MB)`, "error");
        continue;
      }
      const buf = await f.arrayBuffer();
      next.push({ kind: "file", name: f.name, mime: f.type || "application/octet-stream", data: toBase64(buf), size: f.size });
    }
    setAttachments((prev) => [...prev, ...next]);
    if (fileRef.current) fileRef.current.value = "";
  }

  // 拖拽进输入卡：dragenter/leave 在子元素间穿行时成对触发，用深度计数才不会
  // 每掠过一行字就把提示闪掉。只有真的带着文件（types 含 Files）才接管，
  // 选中文本的拖动照旧。
  const dragDepth = useRef(0);
  const [dragging, setDragging] = useState(false);
  const hasFiles = (e: React.DragEvent) => Array.from(e.dataTransfer.types).includes("Files");

  // 位置要由 ChatPanel 决定：输入条从底部文档流里挪走，最后一屏的高度才归对话区。
  // effect 里报上去，避免在渲染期间改别人的 state。
  const onFloat = onFloatingChange;
  useEffect(() => {
    onFloat?.(floating);
  }, [floating, onFloat]);

  if (!current && !drafting) return null;

  // 输入区收起时的高度：圆角 + 上下内边距 + 按钮 32px + 安全区，比展开时矮一截。
  // 手机上原先那块输入框连附件行约占掉一屏的 1/4。
  if (collapsed) {
    return (
      <>
        <button
          type="button"
          onClick={() => setCollapsed(false)}
          className="relative z-20 -mt-2 mb-1 flex h-7 w-14 shrink-0 items-center justify-center self-center rounded-full border border-line bg-surface text-muted shadow-raise transition-colors hover:text-fg active:bg-raised md:hidden"
          title={t("composer.hiddenHint")}
          aria-label={t("composer.hiddenHint")}
          aria-expanded={false}
        >
          <ChevronUp size={15} />
        </button>
        <div data-wallpaper-zone="b" className={cn("composer-strip wallpapered relative flex shrink-0 items-center gap-2 border-t border-line bg-surface px-3 pb-[max(0.5rem,env(safe-area-inset-bottom))] pt-2", floating && "composer-strip--float")}>
          <div className={cn("composer-column flex min-w-0 flex-1 items-center gap-2", floating && "composer-column--float")}>
            <button
              onClick={() => setCollapsed(false)}
              aria-expanded={false}
              title={t("composer.hiddenHint")}
              className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-panel border border-line bg-canvas px-2.5 text-left text-[13px] text-faint transition-colors hover:border-line-strong"
            >
              <ChevronUp size={13} className="shrink-0" />
              <span className="truncate">
                {text.trim() ? text.trim().replace(/\s+/g, " ").slice(0, 60) : t("composer.hidden")}
              </span>
              {attachments.length ? (
                <span className="shrink-0 rounded border border-line px-1 font-mono text-[10px] text-muted">
                  {attachments.length}
                </span>
              ) : null}
            </button>
            {running ? (
              <button
                onClick={() => void halt()}
                disabled={halting}
                className="flex h-8 shrink-0 items-center rounded-lg border border-line bg-surface px-2 text-err transition-colors hover:bg-err-soft disabled:cursor-not-allowed disabled:opacity-70"
                title={t("composer.interrupt")}
                aria-label={t("composer.interrupt")}
              >
                {halting ? <Spin><Loader size={11} /></Spin> : <Square size={11} fill="currentColor" />}
              </button>
            ) : null}
          </div>
        </div>
      </>
    );
  }

  // 输入框区在文档流里，背景是不透明的 surface：backdrop-blur 在这里既看不见效果，
  // 又逼 WebKit 每帧取背景快照，长会话切换的卡顿与「先模糊后清晰」都有它一份。
  return (
    <>
      <button
        type="button"
        onClick={() => {
          setCollapsed(true);
          areaRef.current?.blur();
        }}
        className="relative z-20 -mt-2 mb-1 flex h-7 w-14 shrink-0 items-center justify-center self-center rounded-full border border-line bg-surface text-muted shadow-raise transition-colors hover:text-fg active:bg-raised md:hidden"
        title={t("composer.hide")}
        aria-label={t("composer.hide")}
        aria-expanded={true}
      >
        <ChevronDown size={15} />
      </button>
      <div data-wallpaper-zone="b" className={cn("composer-strip wallpapered relative border-t border-line bg-surface px-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] pt-2.5", floating && "composer-strip--float")}>
      {/* 浮动态（新建任务、还没输入）下，这层收到 B+C 一半并浮到对话区正中；
          有内容后随外层回到文档流底部、恢复满宽（见 globals.css .composer-column--float）。 */}
      <div className={cn("composer-column", floating && "composer-column--float")}>
      {attachments.length ? (
        <div className="mb-2 flex flex-wrap gap-1.5">
          {attachments.map((a, i) => (
            <span
              key={`${a.name}-${i}`}
              className="flex items-center gap-1.5 rounded-md border border-line bg-raised px-2 py-1 text-[11.5px] text-muted"
            >
              {a.mime.startsWith("image/") ? (
                // 选完图给一眼"就是这张"，点一下用全局灯箱看完整大图。
                <button
                  type="button"
                  onClick={() => openLightbox(`data:${a.mime};base64,${a.data}`, a.mime, a.name)}
                  title={t("preview.clickToZoom")}
                  className="shrink-0"
                >
                  <img
                    src={`data:${a.mime};base64,${a.data}`}
                    alt={a.name}
                    className="h-7 w-7 cursor-zoom-in rounded-[5px] border border-line object-cover transition-colors hover:border-line-strong"
                  />
                </button>
              ) : null}
              <span className="max-w-[180px] truncate font-mono">{a.name}</span>
              <span className="text-faint">{(a.size ? (a.size / 1024).toFixed(0) + " KB" : "")}</span>
              <button
                onClick={() => setAttachments((prev) => prev.filter((_, j) => j !== i))}
                className="text-faint transition-colors hover:text-err"
                aria-label={t("composer.removeAttachment")}
              >
                <X size={11} />
              </button>
            </span>
          ))}
        </div>
      ) : null}

      {running && inbox.length ? (
        <div className="mb-1.5 flex items-center gap-2 text-[11px] text-faint">
          <button
            onClick={() => setPendingOpen((v) => !v)}
            title={t("composer.pendingToggle")}
            className="flex items-center gap-2 font-mono transition-colors hover:text-fg"
          >
            {steerCount ? (
              <span className="text-accent" title={t("composer.steerHint")}>
                {t("composer.steerPending", { n: steerCount })}
              </span>
            ) : null}
            {queueCount ? (
              <span className="text-muted" title={t("composer.queueHint")}>
                {t("composer.queuedCount", { n: queueCount })}
              </span>
            ) : null}
            <ChevronDown size={11} className={cn("text-faint transition-transform", pendingOpen && "rotate-180")} />
          </button>
          {/* 插话已交给回合，但一个长流式回答或子智能体可能一直够不到步骤边界。
              「立即」就在插话计数旁：点一下掐断当前挡路的步骤、马上采纳，不等强制窗口。
              只有确有插话待读时才出现——没有可采纳的东西时按钮不该在那里。 */}
          {steerCount ? (
            <button
              onClick={() => void forceSteer()}
              title={t("composer.steerForceHint")}
              className="flex items-center gap-1 rounded-md border border-accent/40 bg-accent-soft px-2 py-0.5 font-medium text-accent transition-colors hover:border-accent hover:bg-accent hover:text-accent-fg"
            >
              <Zap size={11} />
              {t("composer.steerForce")}
            </button>
          ) : null}
        </div>
      ) : null}

      {/* 那一格计数点开后的清单：只有数字的话，用户无法判断“插话”到底进了当前回合
          还是排在后面，而这两件事的等待时间差着一整个回合 */}
      {running && pendingOpen && inbox.length ? (
        <div className="mb-2 flex flex-col gap-1 rounded-panel border border-line bg-canvas px-2 py-1.5">
          {inbox.map((i) => (
            <div key={i.promptID} className="flex items-center gap-2 text-[11.5px]">
              <Pill tone={i.delivery === "steer" ? "accent" : "muted"} className="shrink-0">
                {t(i.delivery === "steer" ? "composer.steer" : "composer.queue")}
              </Pill>
              {/* 老记录里只有 id、没有文本（收件箱曾只持久 id）：那就报 id，
                  总好过显示一个空格，看着像渲染坏了 */}
              <span className="min-w-0 flex-1 truncate text-muted" title={i.text || i.promptID}>
                {i.text || i.promptID}
              </span>
              {/* 只有排队的那条能取消：插话已经交给正在跑的回合，
                  DELETE .../inbox/:promptID 找不到它 */}
              {i.delivery === "steer" ? null : (
                <button
                  onClick={() => void cancelQueued(i.promptID)}
                  title={t("composer.cancelQueued")}
                  className="shrink-0 text-faint transition-colors hover:text-err"
                >
                  <X size={11} />
                </button>
              )}
            </div>
          ))}
        </div>
      ) : null}

      {/* 输入卡两行：上行是纯文本，下行是左边工作区目录 + 附件 + 收起按钮、右边发送（和等待/中断）。
          附件按钮放在下行、收起按钮前面：首次打开时 C 区欢迎页把 B 区挤窄，附件若留在
          上行会掉到文本中间；挪到这行有固定宽度，不会再被挤跑。
          目录留在框内而不是挂到框外：右栏固定 440px 会把中间列整个挤窄，框外那排带
          flex-wrap 的（模型/agent/权限档位）容不下它，被挤到第二行的总是它；框内这行不
          wrap，路径只会截断 */}
      <div
        className={cn(
          // 输入卡用 surface 而不是 canvas：纸面（#ffffff）上它和四周同色、靠边框分开；
          // 深色主题下它是一块白卡，和上面那片白底对话区连成一体
          "relative rounded-panel border bg-surface px-2 py-1.5 transition-colors focus-within:border-line-strong",
          dragging ? "border-accent" : "border-line",
        )}
        data-composer-card=""
        onDragEnter={(e) => {
          if (!hasFiles(e)) return;
          e.preventDefault();
          dragDepth.current++;
          setDragging(true);
        }}
        onDragOver={(e) => {
          if (hasFiles(e)) e.preventDefault();
        }}
        onDragLeave={(e) => {
          if (!hasFiles(e)) return;
          dragDepth.current = Math.max(0, dragDepth.current - 1);
          if (dragDepth.current === 0) setDragging(false);
        }}
        onDrop={(e) => {
          if (!hasFiles(e)) return;
          e.preventDefault();
          dragDepth.current = 0;
          setDragging(false);
          void pickFiles(e.dataTransfer.files);
        }}
      >
        {/* 拖文件进来时整卡接管：虚线框 + 一句明确的话，松手前就知道会发生什么 */}
        {dragging ? (
          <div className="pointer-events-none absolute inset-0 z-30 flex items-center justify-center gap-2 rounded-panel border-2 border-dashed border-accent bg-canvas/95 text-[12.5px] font-medium text-accent">
            <Paperclip size={14} />
            {t("composer.dropHint")}
          </div>
        ) : null}
        {/* @ 一打出来就把能选的技能摊在输入框上方：让人看见"有哪些"，而不是
            记住一串 id。选中后正文由服务端加载，这里只负责把 @id 打进文本 */}
        {mentionRowOpen ? (
          <div className="absolute bottom-full left-0 right-0 z-20 mb-1.5 overflow-hidden rounded-panel border border-line bg-canvas shadow-raise">
            <div className="flex items-center justify-between border-b border-line px-2.5 py-1 text-[10.5px] text-faint">
              <span className="flex items-center gap-1.5">
                <Sparkles size={11} className="text-accent" />
                {t("composer.skills")}
              </span>
              <span className="font-mono">{mentionOpen ? t("composer.skillsKeys") : null}</span>
            </div>
            {!skillList ? (
              <div className="flex items-center gap-2 px-2.5 py-2 text-[11.5px] text-faint">
                <Spin><Loader size={12} /></Spin>
                {t("panel.loading")}
              </div>
            ) : filteredSkills.length || mentionMembers.length ? (
              <div className="max-h-[236px] overflow-y-auto py-1">
                {mentionMembers.map(({ m, handle }) => (
                  <button
                    key={`m-${m.botId}`}
                    title={t("composer.mentionMember", { name: m.name })}
                    onMouseDown={(e) => {
                      e.preventDefault();
                      pickMember(m, handle);
                    }}
                    className="flex w-full items-baseline gap-2 px-2.5 py-1.5 text-left transition-colors hover:bg-raised"
                  >
                    <span className="shrink-0 font-mono text-[12px] text-accent">@{handle}</span>
                    <span className="min-w-0 flex-1 truncate text-[11.5px] text-muted">{m.name}</span>
                  </button>
                ))}
                {filteredSkills.map((s, i) => {
                  const id = s.id || s.name;
                  return (
                    <button
                      key={`${id}-${s.name}`}
                      title={s.name === id ? s.description : `${s.name} — ${s.description || ""}`}
                      // onMouseDown 而不是 onClick：点选项时 textarea 先 blur，
                      // 而 blur 会关掉弹层，那一击就打在已经卸载的节点上
                      onMouseDown={(e) => {
                        e.preventDefault();
                        pickSkill(s);
                      }}
                      onMouseEnter={() => setMentionIndex(i)}
                      className={cn(
                        "flex w-full items-baseline gap-2 px-2.5 py-1.5 text-left transition-colors",
                        i === mentionIndex ? "bg-accent-soft" : "hover:bg-raised",
                      )}
                    >
                      <span
                        className={cn(
                          "shrink-0 font-mono text-[12px]",
                          i === mentionIndex ? "text-accent" : "text-fg",
                        )}
                      >
                        @{id}
                      </span>
                      <span className="min-w-0 flex-1 truncate text-[11.5px] text-muted">
                        {s.description || s.name}
                      </span>
                    </button>
                  );
                })}
              </div>
            ) : (
              // 没有匹配也要留一行：让人知道是"这个 id 不在目录里"，而不是弹层坏了
              <div className="px-2.5 py-2 text-[11.5px] text-faint">
                {mention?.query ? t("composer.skillNoMatch") : t("panel.empty")}
              </div>
            )}
          </div>
        ) : null}
        {/* 引用卡：点消息上的「引用」挂到这里，随下一条消息发出；叉掉即作废 */}
        {quote ? (
          <div className="anim-fade mb-1.5 flex items-start gap-2 rounded-lg border border-line bg-sunken/60 px-2.5 py-1.5">
            <Quote size={12} className="mt-0.5 shrink-0 text-accent" />
            <div className="min-w-0 flex-1">
              <div className="text-[10.5px] font-medium text-accent">{t("composer.quoteOf", { name: quote.name })}</div>
              <div className="line-clamp-2 whitespace-pre-wrap break-words text-[11.5px] leading-snug text-muted">{quote.text}</div>
            </div>
            <button
              onClick={() => setQuote(null)}
              title={t("composer.removeQuote")}
              className="shrink-0 rounded p-0.5 text-faint transition-colors hover:text-err"
            >
              <X size={12} />
            </button>
          </div>
        ) : null}
        <div className="flex items-end gap-2">
          <input ref={fileRef} type="file" multiple className="hidden" onChange={(e) => pickFiles(e.target.files)} />
          <textarea
            ref={areaRef}
            rows={1}
            value={text}
            readOnly={noWorkspace}
            aria-disabled={noWorkspace}
            onFocus={() => {
              // 软键盘弹出后把输入区顶进可视范围：Android WebView 里 resizes-content
              // 会收缩布局视口，但输入区若贴着底部仍可能被盖住，这里主动滚一下。
              window.setTimeout(() => {
                areaRef.current?.scrollIntoView({ block: "center", behavior: "smooth" });
              }, 250);
            }}
            onChange={(e) => {
              setText(e.target.value);
              syncMention(e.target.value, e.target.selectionStart ?? e.target.value.length);
            }}
            onClick={(e) => {
              // 没工作区时输入框只读：填了字也发不出去，点一下应当去选工作区，
              // 而不是给一个能敲却没有出处的框。
              if (noWorkspace) {
                changeWorkspace();
                return;
              }
              syncMention(text, e.currentTarget.selectionStart ?? text.length);
            }}
            onKeyUp={(e) => {
              // 方向键/Home/End 之后光标换了位置，@token 可能已经离开或进入。
              if (["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) {
                syncMention(text, e.currentTarget.selectionStart ?? text.length);
              }
            }}
            onBlur={() => setMention(null)}
            onPaste={(e) => {
              // 剪贴板里带着文件（截图、复制的文件）就收作附件；纯文本粘贴不拦。
              if (e.clipboardData?.files?.length) {
                e.preventDefault();
                void pickFiles(e.clipboardData.files);
              }
            }}
            onCompositionStart={() => {
              composingRef.current = true;
            }}
            onCompositionEnd={() => {
              // 有些引擎把 compositionend 排在选词 keydown 之前：延迟一帧，
              // 让那颗回车先看到还在组合的 ref
              setTimeout(() => {
                composingRef.current = false;
              }, 0);
            }}
            onKeyDown={(e) => {
              // Esc 先把弹层收掉：没有候选时它也得管用，否则@ 像卡在那里
              if (e.key === "Escape" && mention) {
                e.preventDefault();
                setMention(null);
                return;
              }
              // 弹层开着时，上下键和回车属于选择，不属于输入或发送。人数与技能
              // 共用一条下标序列：成员在前，技能在后。
              const optionCount = mentionMembers.length + filteredSkills.length;
              if (mentionOpen) {
                if (e.key === "ArrowDown") {
                  e.preventDefault();
                  setMentionIndex((i) => (i + 1) % optionCount);
                  return;
                }
                if (e.key === "ArrowUp") {
                  e.preventDefault();
                  setMentionIndex((i) => (i - 1 + optionCount) % optionCount);
                  return;
                }
                // Shift+Enter 还是换行：那颗键的分工在这套输入框里一直是"换行"
                if ((e.key === "Enter" && !e.shiftKey) || e.key === "Tab") {
                  if (composingRef.current || e.nativeEvent.isComposing) return;
                  e.preventDefault();
                  const at = Math.min(mentionIndex, optionCount - 1);
                  if (at < mentionMembers.length) {
                    const { m, handle } = mentionMembers[at];
                    pickMember(m, handle);
                  } else {
                    pickSkill(filteredSkills[at - mentionMembers.length]);
                  }
                  return;
                }
              }
              if (e.key === "Tab" && runningBackground && !text.trim()) {
                if (composingRef.current || e.nativeEvent.isComposing) return;
                e.preventDefault();
                insertFollowup();
                return;
              }
              if (e.key === "Enter" && !e.shiftKey) {
                if (composingRef.current || e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return;
                e.preventDefault();
                void submit();
              }
            }}
            placeholder={
              runningBackground && !text.trim() && placeholderFollowup
                ? t("composer.backgroundFollowupPlaceholder")
                : running
                  ? t("composer.placeholderRunning")
                  : t("composer.placeholder")
            }
            className="max-h-[188px] min-h-[36px] flex-1 resize-none overflow-y-auto bg-transparent py-1.5 text-[13.5px] leading-relaxed outline-none placeholder:text-faint"
          />

        </div>

        <div className="mt-1 flex items-end justify-between gap-2">
          <div className="flex min-w-0 items-center gap-1.5">
            <span
              role={desktop ? "button" : undefined}
              onClick={desktop ? changeWorkspace : undefined}
              title={
                noWorkspace
                  ? t("composer.pickWorkspace")
                  : foreign
                    ? `${t("composer.foreignWorkspace")} · ${shownDir}`
                    : desktop
                      ? `${onScratch ? t("composer.scratchWorkspace") + " · " : ""}${t("nav.changeWorkspace")}`
                      : onScratch
                        ? t("composer.scratchWorkspace")
                        : shownDir
              }
              className={cn(
                // 手机只操作电脑，不需要（也没有）在本机换工作目录：窄屏彻底隐藏这个
                // "选择工作区"的位置，桌面宽度仍保留状态点与点击换目录入口。
                // 草稿还没选工作区时整行就是那个入口本身，窄屏也得露出来 —— 否则点不到它、
                // 输入框又是只读的，手机上这条路就断了。
                "mygo-inline-directory min-w-0 max-w-[260px] items-center gap-1.5 rounded-md border px-1.5 py-0.5 text-[10.5px]",
                noWorkspace ? "flex" : "hidden md:flex",
                !serverUp ? "border-err/40 text-err" : noWorkspace ? "border-dashed border-err/40 text-err" : foreign || onScratch ? "border-warn/40 text-warn" : "border-line text-faint",
                desktop && "cursor-pointer transition-colors hover:border-line-strong hover:text-fg",
              )}
            >
              <span
                className={cn(
                  "h-1.5 w-1.5 rounded-full",
                  !serverUp ? "bg-err" : noWorkspace ? "bg-err" : foreign || onScratch ? "bg-warn" : running ? "bg-accent animate-pulse" : "bg-ok",
                )}
              />
              <span className={cn("min-w-0 truncate", !noWorkspace && "font-mono")}>
                {noWorkspace
                  ? t("composer.pickWorkspace")
                  : shownDir.split("/").filter(Boolean).slice(-2).join("/") || "/"}
              </span>
            </span>
            {/* 排队 / 插话：两格等宽的滑动开关。选中格的高亮底片是绝对定位的一块，
                切换时靠 transition-transform 滑过去（不改底色），两格文字同时变色。
                原先两格各自换底色，读起来像两个独立按钮，不像一个开关。
                高度与旁边的附件/收起按钮一致（h-6），排在添加附件之前。 */}
            {running ? (
              <div className="relative flex h-6 shrink-0 overflow-hidden rounded-md border border-line bg-surface text-[10.5px]" role="tablist">
                <span
                  aria-hidden
                  className={cn(
                    "pointer-events-none absolute inset-y-0 left-0 w-1/2 bg-accent-soft transition-transform duration-200 ease-out motion-reduce:transition-none",
                    delivery === "steer" ? "translate-x-full" : "translate-x-0",
                  )}
                />
                {(["queue", "steer"] as const).map((d) => (
                  <button
                    key={d}
                    onClick={() => setDelivery(d)}
                    role="tab"
                    aria-selected={delivery === d}
                    className={cn(
                      "relative z-10 flex h-full w-10 items-center justify-center transition-colors duration-200",
                      delivery === d ? "text-accent" : "text-muted hover:text-fg",
                    )}
                  >
                    {t(d === "queue" ? "composer.queue" : "composer.steer")}
                  </button>
                ))}
              </div>
            ) : null}
            <button
              type="button"
              onClick={() => fileRef.current?.click()}
              className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-faint transition-colors hover:bg-raised hover:text-fg"
              title={t("composer.attach")}
              aria-label={t("composer.attach")}
            >
              <Paperclip size={13} />
            </button>
            <button
              type="button"
              onClick={() => setCollapsed(true)}
              className="hidden h-6 w-6 shrink-0 items-center justify-center rounded-md text-faint transition-colors hover:bg-raised hover:text-fg md:flex"
              title={t("composer.hide")}
              aria-label={t("composer.hide")}
              aria-expanded={true}
            >
              <Minimize2 size={12} />
            </button>
          </div>
          {/* 等待/中断和发送归成一组贴右边：三个子元素摊在 justify-between 里会把
              等待/中断顶到整行中间，离发送按钮半个输入框远。工作区 chip 在手机端
              隐藏后这一组是行里唯一子元素，ml-auto 保证发送按钮仍贴最右。 */}
          <div className="ml-auto flex shrink-0 items-center gap-1.5">
            {/* MyGo 下模型芯片贴着发送按钮左侧（原来在输入框下方），发送/等待/中断仍是最右一组 */}
            <span className="mygo-send-model hidden" data-mygo-send-model="">
              {modelReady ? (
                <button
                  type="button"
                  onClick={(e) => {
                    const rect = e.currentTarget.getBoundingClientRect();
                    setModelMenu(modelMenu ? null : { x: rect.right, y: rect.top - 8 });
                    if (desktop && hasCopher) void gatewayModelSources(true).then(setModelSources);
                  }}
                  title={shownModel ? modelLabel(shownModel) : t("composer.model")}
                  className="mygo-model-select flex h-7 max-w-[220px] items-center gap-1.5 rounded-md px-1.5 text-[11.5px] text-fg transition-colors hover:bg-raised/60"
                >
                  <ModelIconBadge
                    src={shownModel ? resolveModelIcon(shownModel, iconMap)?.src : undefined}
                    alt={shownModel ? modelLabel(shownModel) : undefined}
                    size={14}
                  />
                  <span className="truncate">{shownModel ? modelLabel(shownModel) : "—"}</span>
                  <ChevronDown size={11} className="shrink-0 text-faint" />
                </button>
              ) : (
                <button
                  type="button"
                  onClick={(e) => {
                    if (!pickable.length) {
                      setPanel("models");
                      return;
                    }
                    const rect = e.currentTarget.getBoundingClientRect();
                    setModelMenu(modelMenu ? null : { x: rect.right, y: rect.top - 8 });
                    if (desktop && hasCopher) void gatewayModelSources(true).then(setModelSources);
                  }}
                  title={noModelTip}
                  className="mygo-model-select flex h-7 max-w-[220px] items-center gap-1.5 rounded-md px-1.5 text-[11.5px] text-warn transition-colors hover:bg-raised/60"
                >
                  <CircleAlert size={12} className="shrink-0" />
                  <span className="truncate">{noModelTip}</span>
                  <ChevronDown size={11} className="shrink-0 text-faint" />
                </button>
              )}
              {modelMenu && createPortal(
                <div
                  ref={modelMenuRef}
                  className="mygo-model-menu fixed z-[80] min-w-[220px] max-w-[380px] overflow-y-auto overscroll-contain rounded-lg border border-line bg-surface p-1 shadow-raise"
                  style={{
                    right: Math.max(8, window.innerWidth - modelMenu.x),
                    // 菜单贴着模型按钮向上展开，避免在窗口底部被输入框/屏幕边缘遮住。
                    bottom: Math.max(8, window.innerHeight - modelMenu.y),
                    maxHeight: Math.max(120, Math.min(320, modelMenu.y - 8)),
                  }}
                >
                  {pickable.map((m) => {
                    const icon = resolveModelIcon(m.ref, iconMap);
                    return (
                      <button
                        key={m.ref}
                        type="button"
                        onClick={() => {
                          patch({ model: m.ref });
                          setModelMenu(null);
                        }}
                        className={cn(
                          "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-[12px] transition-colors hover:bg-raised",
                          m.ref === shownModel ? "bg-accent-soft text-fg" : "text-fg",
                        )}
                      >
                        <ModelIconBadge src={icon?.src} alt={icon?.label} size={16} />
                        <span className="min-w-0 flex-1 truncate">{modelLabel(m.ref)}</span>
                      </button>
                    );
                  })}
                </div>,
                document.body,
              )}
            </span>
            {running ? (
              <>
                <button
                  onClick={async () => {
                    setWaiting(true);
                    await wait();
                  }}
                  disabled={waiting}
                  className={cn(inputCls, "h-8 w-auto border-line px-2.5 text-[12px]")}
                  title={t("composer.wait")}
                >
                  {waiting ? <Spin><Loader size={13} /></Spin> : <Timer size={13} />}
                </button>
                <button
                  onClick={() => void halt()}
                  disabled={halting}
                  className="flex h-8 items-center gap-1.5 rounded-lg border border-line bg-surface px-2.5 text-[12.5px] text-err transition-colors hover:bg-err-soft disabled:cursor-not-allowed disabled:opacity-70"
                  title={t("composer.interrupt")}
                >
                  {halting ? <Spin><Loader size={11} /></Spin> : <Square size={11} fill="currentColor" />}
                  {halting ? <span>{t("composer.interrupting")}</span> : null}
                </button>
              </>
            ) : null}
            <button
              onClick={() => void submit()}
              disabled={!text.trim() || busy || (!current && !drafting) || noWorkspace}
              className="composer-send flex h-8 shrink-0 items-center justify-center rounded-lg bg-accent px-3 text-[12.5px] font-medium text-[#fff] transition-colors hover:bg-accent-hover disabled:cursor-not-allowed disabled:bg-faint disabled:text-[#fff]"
              title={t("composer.send")}
              aria-label={t("composer.send")}
            >
              <span className="composer-send-label">{t("composer.send")}</span>
              <ArrowUp size={16} strokeWidth={2.4} className="composer-send-icon hidden" />
            </button>
          </div>
        </div>
      </div>

      <div className="mygo-composer-meta mt-1.5 flex flex-wrap items-center gap-1 text-[11.5px] lg:gap-2">
        <span className="mygo-directory-row hidden" data-mygo-directory-row="">
          <span
            role={desktop ? "button" : undefined}
            onClick={desktop ? changeWorkspace : undefined}
            title={
              noWorkspace
                ? t("composer.pickWorkspace")
                : foreign
                  ? `${t("composer.foreignWorkspace")} · ${shownDir}`
                  : desktop
                    ? `${onScratch ? t("composer.scratchWorkspace") + " · " : ""}${t("nav.changeWorkspace")}`
                    : onScratch
                      ? t("composer.scratchWorkspace")
                      : shownDir
            }
            className={cn(
              "mygo-directory-chip min-w-0 max-w-[360px] items-center gap-1.5 rounded-md border px-1.5 py-0.5 text-[10.5px]",
              noWorkspace ? "flex" : "hidden md:flex",
              !serverUp ? "border-err/40 text-err" : noWorkspace ? "border-dashed border-err/40 text-err" : foreign || onScratch ? "border-warn/40 text-warn" : "border-line text-faint",
              desktop && "cursor-pointer transition-colors hover:border-line-strong hover:text-fg",
            )}
          >
            <span
              className={cn(
                "h-1.5 w-1.5 rounded-full",
                !serverUp ? "bg-err" : noWorkspace ? "bg-err" : foreign || onScratch ? "bg-warn" : running ? "bg-accent animate-pulse" : "bg-ok",
              )}
            />
            <span className={cn("min-w-0 truncate", !noWorkspace && "font-mono")}>
              {noWorkspace
                ? t("composer.pickWorkspace")
                : shownDir.split("/").filter(Boolean).slice(-2).join("/") || "/"}
            </span>
          </span>
        </span>
        <span className="mygo-model-row" data-mygo-model-row="">
        <SelectChip
          icon={<Cpu size={11} />}
          value={shownModel}
          onChange={(v) => patch({ model: v })}
          title={shownModel ? modelLabel(shownModel) : t("composer.model")}
          onOpen={() => {
            if (desktop && hasCopher) void gatewayModelSources(true).then(setModelSources);
          }}
          className="min-w-0 flex-1 md:w-[148px] md:flex-none lg:w-[200px] xl:w-[232px]"
        >
          {!shownModel ? <option value="">—</option> : null}
          {pickable.map((m) => (
            <option key={m.ref} value={m.ref} title={modelLabel(m.ref)}>
              {modelLabel(m.ref)}
            </option>
          ))}
        </SelectChip>
        </span>

        {modelReady ? null : (
          <button
            onClick={() => setPanel("models")}
            title={noModelTip}
            className="mygo-model-tip-below flex shrink-0 items-center gap-1 rounded-md border border-warn/40 px-1.5 py-0.5 text-[11px] text-warn transition-colors hover:border-warn"
          >
            <CircleAlert size={11} />
            <span className="max-w-[260px] truncate">{noModelTip}</span>
          </button>
        )}

        {/* 没有 agent 下拉框：谁来干活是模型自己的决定（<subagents> 路由 + subagent
            工具委派），运行状态由 RunningHint 的智能体条实时展示。会话恒用默认
            primary agent（build），plan/explore/general/review 由模型按需调用 */}

        <SelectChip
          icon={<Zap size={11} />}
          value={modeVal}
          onChange={(m) => patch({ mode: m })}
          title={t("composer.mode")}
          className="mygo-mode-chip min-w-0 flex-1 md:w-[104px] md:flex-none lg:w-[124px] xl:w-[136px]"
          valueClassName={modeVal === "fullAccess" ? "text-err" : undefined}
        >
          {MODES.map((m) => (
            <option key={m} value={m} className={m === "fullAccess" ? "text-err" : "text-fg"}>
              {t(`mode.${m}` as never)}
            </option>
          ))}
        </SelectChip>

        <UsageBar inline />
      </div>
      </div>
      </div>
    </>
  );
}

/**
 * 原生 select 只有一层边框，在一排按钮里看着像没做完：给它一个图标位、一只箭头，
 * 高度与旁边的分段控件对齐。箭头是画的，所以 select 要 appearance-none。
 */
function SelectChip({
  icon,
  value,
  onChange,
  title,
  onOpen,
  className,
  valueClassName,
  children,
}: {
  icon: React.ReactNode;
  value: string;
  onChange: (v: string) => void;
  title: string;
  onOpen?: () => void;
  className?: string;
  valueClassName?: string;
  children: React.ReactNode;
}) {
  return (
    <span className={cn("relative flex h-6 items-center", className)}>
      <span className="pointer-events-none absolute left-1.5 flex text-faint">{icon}</span>
      <select
        value={value}
        onChange={(e) => onChange(e.target.value)}
        onFocus={onOpen}
        title={title}
        className={cn("h-full w-full appearance-none truncate rounded-md border border-line bg-surface pl-[22px] pr-5 text-[11.5px] outline-none transition-colors hover:border-line-strong focus:border-accent", valueClassName || "text-fg")}
      >
        {children}
      </select>
      <ChevronDown size={11} className="pointer-events-none absolute right-1.5 text-faint" />
    </span>
  );
}
