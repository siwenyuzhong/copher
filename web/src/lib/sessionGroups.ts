// 会话分组的共享逻辑：桌面侧栏和手机任务列表用的是同一套“项目/置顶/归档”分组，
// 以及同一个按分类新建的目录规则。放在这里避免两处各写一份、目录语义慢慢漂移。

import { baseName, commonAncestor, shortRef } from "@/lib/format";
import type { Session, SessionView } from "@/lib/types";

export const ARCHIVED = "archived";
export const AMBIENT_WAKE_GROUP = "ambient:wake";

export interface ShownGroup {
  key: string;
  label: string;
  title: string;
  // 这组会话所在的工作目录：组头「+」新建时把草稿钉在这里，而不是当前 serve 的目录。
  dir: string;
  list: Session[];
}

export function byNewest(a: Session, b: Session): number {
  // 运行中的会话用 createdAt 固定排序：并发执行时 updatedAt 被事件流不断刷新，
  // 两条任务会因此来回换位。用创建时间排序后，开始早的始终在上面，位置不再跳动。
  const aRun = a.status === "running" || a.status === "waiting";
  const bRun = b.status === "running" || b.status === "waiting";
  if (aRun && bRun) {
    return b.createdAt > a.createdAt ? 1 : b.createdAt < a.createdAt ? -1 : 0;
  }
  return b.updatedAt > a.updatedAt ? 1 : b.updatedAt < a.updatedAt ? -1 : 0;
}

// label/title 来自 t()，由调用方传入，避免这个纯函数依赖 store。
export function buildSessionGroups(opts: {
  sessions: Session[];
  views: Record<string, SessionView>;
  workdir: string;
  query: string;
  pinnedLabel: string;
  archivedLabel: string;
  ambientLabel?: string;
}): ShownGroup[] {
  const { sessions, views, workdir, query, pinnedLabel, archivedLabel } = opts;
  const ambientLabel = opts.ambientLabel || "唤醒模式";
  const q = query.trim().toLowerCase();
  const filtered = q
    ? sessions.filter(
        (s) =>
          (s.title || "").toLowerCase().includes(q) ||
          s.id.toLowerCase().includes(q) ||
          (s.model || "").toLowerCase().includes(q),
      )
    : sessions;

  const pinned: Session[] = [];
  const archived: Session[] = [];
  const ambient: Session[] = [];
  // 归档优先于置顶：一条被收起来的会话同时出现在顶上那摞里，等于没归档。
  const byProject = new Map<string, Session[]>();
  for (const s of filtered) {
    const v = views[s.id];
    if (v?.archived) {
      archived.push(s);
      continue;
    }
    if (v?.pinned) {
      pinned.push(s);
      continue;
    }
    if (s.groupID?.startsWith("ambient:") || /^\[wake\]/.test(s.title || "")) {
      ambient.push(s);
      continue;
    }
    const key = s.groupID || s.projectID || s.location || "default";
    const list = byProject.get(key);
    if (list) list.push(s);
    else byProject.set(key, [s]);
  }

  // 组名要让人看出是哪个项目，而 projectID 是一串哈希：优先用会话自带的目录，
  // 一个项目横跨几个子目录时命名到它们共同的祖先上。
  function nameOf(key: string, list: Session[]): { label: string; title: string } {
    const ancestor = commonAncestor(list.map((s) => s.location));
    if (ancestor) return { label: baseName(ancestor) || ancestor, title: ancestor };
    if (workdir) return { label: baseName(workdir), title: workdir };
    return { label: shortRef(key) || key, title: key };
  }

  const projects: ShownGroup[] = [];
  for (const [key, list] of byProject) {
    list.sort(byNewest);
    const dir = commonAncestor(list.map((s) => s.location)) || workdir;
    projects.push({ key, list, dir, ...nameOf(key, list) });
  }
  // 组之间也按最新一条倒排，不然刚聊过的项目会卡在列表中间。
  projects.sort((a, b) => byNewest(a.list[0], b.list[0]));

  const out: ShownGroup[] = [];
  if (pinned.length) {
    pinned.sort(byNewest);
    out.push({ key: "pinned", label: pinnedLabel, title: "", dir: workdir, list: pinned });
  }
  out.push(...projects);
  if (ambient.length) {
    ambient.sort(byNewest);
    const dir = commonAncestor(ambient.map((s) => s.location)) || workdir;
    out.push({
      key: AMBIENT_WAKE_GROUP,
      label: ambientLabel,
      title: ambientLabel,
      dir,
      list: ambient,
    });
  }
  // 归档这一摞始终只有一个头：点开是它自己展开，平时收着只显示条数。
  if (archived.length) {
    archived.sort(byNewest);
    out.push({ key: ARCHIVED, label: archivedLabel, title: "", dir: workdir, list: archived });
  }
  return out;
}
