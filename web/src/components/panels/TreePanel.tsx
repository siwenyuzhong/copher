"use client";

import { useCallback, useEffect, useState } from "react";
import { ArrowUp, ChevronRight, ExternalLink, File, Folder, FolderOpen, Link2, RefreshCw } from "lucide-react";
import { btnGhost, cn, EmptyState, Spinner } from "../ui";
import { ErrorRow } from "../FileRender";
import { api } from "@/lib/api";
import { sidParam } from "@/lib/media";
import { openFile } from "@/lib/desktop";
import { revealPath } from "@/lib/fs";
import { useFetch } from "@/lib/useFetch";
import { useStore } from "@/store/useStore";
import type { FsEntry } from "@/lib/types";

// 点聊天里的结论路径后，右侧展开的树形目录：工作区内的路径以根为树根、沿路径自动
// 展开到被点的那一个文件并高亮（"路径的结构"），工作区外的以其所在目录为根。目录按
// 层级懒加载：只有展开过的目录才会向服务端取它的条目，与文件抽屉同策 —— 一棵深树不
// 意味着要把整个仓库搬回来。左键文件是预览内容、目录是展开/收起；行悬停时那颗小箭头
// 用系统默认程序打开；右键在本地目录中显示。

interface TreeNode {
  entry: FsEntry;
  // 子节点懒加载：null 表示还没展开过，数组表示已取到。
  children: TreeNode[] | null;
  loadError: string | null;
  // 展开后条目还在路上：画一个转环而不是"空目录"，那是一句假话。
  loading?: boolean;
}

const asNodes = (entries: FsEntry[]): TreeNode[] =>
  entries.map((e) => ({ entry: e, children: null, loadError: null }));

async function fetchChildren(path: string): Promise<TreeNode[]> {
  const data = await api<{ entries: FsEntry[] }>(`/api/fs?path=${encodeURIComponent(path)}${sidParam()}`);
  return asNodes(data.entries);
}

// 按路径递归改一个节点。不能用对象同一性（n === node）：占位更新一替换对象，
// 异步回填拿着的还是旧引用，永远匹配不上 —— 目录于是停在"空"上；嵌套节点更是
// 从头到尾不在顶层 map 的视野里。路径是服务端给的稳定键，两层问题一起解。
function patchNode(list: TreeNode[], path: string, fn: (n: TreeNode) => TreeNode): TreeNode[] {
  return list.map((n) => {
    if (n.entry.path === path) return fn(n);
    if (n.children) return { ...n, children: patchNode(n.children, path, fn) };
    return n;
  });
}

export function TreePanel() {
  const t = useStore((s) => s.t);
  const openPreview = useStore((s) => s.openPreview);
  // 树的根与定位目标由 store 传入（点哪个路径就以哪里为根、定位到哪个文件）。
  const initialRoot = useStore((s) => s.treeRoot) || "";
  const initialFocus = useStore((s) => s.treeFocus) || "";
  const [dir, setDir] = useState(initialRoot);
  const [filter, setFilter] = useState("");
  const [nodes, setNodes] = useState<TreeNode[]>([]);
  const [focusPath, setFocusPath] = useState<string | null>(null);

  // useFetch 把空串当"没有目标"跳过请求，而工作区内的树根正是 ""：传完整 URL，
  // 空路径由服务端解释为项目根。
  const list = useFetch<{ path: string; entries: FsEntry[] }>(`/api/fs?path=${encodeURIComponent(dir)}${sidParam()}`);

  useEffect(() => {
    setDir(initialRoot);
    setFilter("");
  }, [initialRoot]);

  // 根目录的条目填进来；带定位目标时沿路径逐层展开，把目标那一行高亮出来。
  useEffect(() => {
    if (!list.data) return;
    const base = asNodes(list.data.entries ?? []);
    setNodes(base);
    setFocusPath(null);
    if (!initialFocus) return;
    const rel = dir && initialFocus.startsWith(dir + "/") ? initialFocus.slice(dir.length + 1) : initialFocus;
    const segs = rel.split("/").filter(Boolean);
    if (!segs.length) return;
    // 只沿命中的一条链取子目录，其余兄弟节点原样保留（不展开、不请求）。
    const revealIn = async (level: TreeNode[], segs: string[]): Promise<TreeNode[]> => {
      const [head, ...rest] = segs;
      return Promise.all(
        level.map(async (n) => {
          if (n.entry.name !== head) return n;
          if (rest.length === 0) {
            setFocusPath(n.entry.path);
            return n;
          }
          if (!n.entry.dir) return n;
          const kids = n.children ?? (await fetchChildren(n.entry.path));
          return { ...n, children: await revealIn(kids, rest) };
        }),
      );
    };
    void revealIn(base, segs).then(setNodes).catch(() => {});
  }, [list.data, initialFocus, dir]);

  // 展开一个目录：取它的条目，填进该节点的 children。
  const expand = useCallback(async (node: TreeNode) => {
    if (node.children !== null) return;
    const path = node.entry.path;
    // 先置为空数组占位，避免重复点击时重复请求
    setNodes((prev) => patchNode(prev, path, (n) => ({ ...n, children: [], loading: true, loadError: null })));
    try {
      const children = await fetchChildren(path);
      // 请求还在路上时人可能已经收起了这一格：收起的不再被回填顶开。
      setNodes((prev) => patchNode(prev, path, (n) => (n.children === null ? n : { ...n, children, loading: false })));
    } catch (e) {
      setNodes((prev) =>
        patchNode(prev, path, (n) =>
          n.children === null ? n : { ...n, loading: false, loadError: String((e as Error)?.message || e) },
        ),
      );
    }
  }, []);

  const toggle = (node: TreeNode) => {
    if (!node.entry.dir) return;
    if (node.children !== null) {
      setNodes((prev) => patchNode(prev, node.entry.path, (n) => ({ ...n, children: null, loading: false })));
    } else {
      void expand(node);
    }
  };

  const goUp = () => {
    if (!dir) return;
    const i = dir.lastIndexOf("/");
    setDir(i < 0 ? "" : dir.slice(0, i));
    setFilter("");
  };

  // 行悬停那颗小箭头：用系统默认程序打开。需要绝对路径，向服务端 resolve 后再交给壳。
  const openWithDefault = (node: TreeNode) => {
    if (node.entry.dir) return;
    void api<{ path: string }>(`/api/fs/resolve?path=${encodeURIComponent(node.entry.path)}${sidParam()}`)
      .then((data) => openFile(data.path))
      .catch(() => {});
  };

  // 定位到的那一行滚进视野：callback ref 只挂在高亮行上，展开链落地时触发一次。
  const focusRef = useCallback((el: HTMLDivElement | null) => {
    el?.scrollIntoView({ block: "nearest" });
  }, []);

  const needle = filter.trim().toLowerCase();
  const match = (n: TreeNode) => !needle || n.entry.name.toLowerCase().includes(needle);

  const renderNode = (node: TreeNode, depth: number) => {
    const hasChildren = node.entry.dir;
    const isOpen = node.children !== null;
    const shown = node.children ? node.children.filter(match) : [];
    return (
      <li key={node.entry.path}>
        <div
          ref={focusPath === node.entry.path ? focusRef : undefined}
          onContextMenu={(e) => {
            e.preventDefault();
            void revealPath(node.entry.path);
          }}
          className={cn(
            "group/row flex items-center gap-1.5 rounded-[8px] py-[3px] pr-2 text-[12px] transition-colors hover:bg-raised",
            focusPath === node.entry.path && "bg-accent-soft",
          )}
          style={{ paddingLeft: depth * 12 + 4 }}
        >
          <button
            onClick={() => toggle(node)}
            className="shrink-0 text-faint hover:text-fg"
            title={hasChildren ? (isOpen ? "收起" : "展开") : undefined}
          >
            {hasChildren ? (isOpen ? <ChevronRight size={12} className="rotate-90" /> : <ChevronRight size={12} />) : null}
          </button>
          {hasChildren ? <FolderOpen size={12} className="shrink-0 text-accent" /> : <File size={12} className="shrink-0 text-faint" />}
          <button
            onClick={() => (hasChildren ? toggle(node) : openPreview(node.entry.path))}
            className="min-w-0 flex-1 truncate text-left text-muted hover:text-fg"
            title={node.entry.name}
          >
            {node.entry.name}
          </button>
          {node.entry.symlink ? <Link2 size={10} className="shrink-0 text-faint" /> : null}
          {!hasChildren ? (
            <button
              onClick={() => openWithDefault(node)}
              title={t("tree.openExternal")}
              className="shrink-0 text-faint opacity-0 transition-opacity hover:text-fg group-hover/row:opacity-100"
            >
              <ExternalLink size={11} />
            </button>
          ) : null}
        </div>
        {isOpen && node.entry.dir ? (
          node.loadError ? (
            <div className="px-2 text-[11px] text-err" style={{ paddingLeft: (depth + 1) * 12 + 4 }}>{node.loadError}</div>
          ) : node.loading ? (
            <div className="flex items-center gap-1.5 px-2 py-0.5 text-[11px] text-faint" style={{ paddingLeft: (depth + 1) * 12 + 4 }}>
              <Spinner />
              {t("panel.loading")}
            </div>
          ) : shown && shown.length === 0 ? (
            <div className="px-2 text-[11px] text-faint" style={{ paddingLeft: (depth + 1) * 12 + 4 }}>{t("files.empty")}</div>
          ) : (
            <ul className="space-y-px">{shown.map((c) => renderNode(c, depth + 1))}</ul>
          )
        ) : null}
      </li>
    );
  };

  const shown = nodes.filter(match);

  return (
    <div className="anim-fade space-y-2">
      <div className={cn("flex flex-wrap items-center gap-1.5 rounded-[10px] border border-line bg-sunken px-1.5 py-1")}>
        <button onClick={goUp} disabled={!dir} className={cn(btnGhost, "px-1.5 disabled:opacity-30")} title={t("files.up")}>
          <ArrowUp size={12} />
        </button>
        <span className="min-w-[5rem] flex-1 truncate font-mono text-[11.5px] text-muted" title={dir || "."}>{dir || "/"}</span>
        <button onClick={list.reload} className={cn(btnGhost, "px-1.5")} title={t("files.refresh")}>
          <RefreshCw size={12} className={list.loading ? "anim-spin" : undefined} />
        </button>
      </div>

      <div className="relative">
        <input
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          placeholder={t("panel.filter")}
          className="h-8 w-full rounded-lg border border-line bg-sunken pl-2.5 pr-2 text-[12px] outline-none focus:border-accent"
        />
      </div>

      {list.loading ? (
        <div className="flex items-center justify-center gap-2 py-8 text-[12px] text-faint"><Spinner />{t("panel.loading")}</div>
      ) : list.error ? (
        <ErrorRow message={list.error} onRetry={list.reload} retryLabel={t("panel.retry")} />
      ) : nodes.length === 0 ? (
        <EmptyState icon={<Folder size={18} className="text-line-strong" />} text={t("files.empty")} />
      ) : (
        <ul className="space-y-px">
          {shown.length === 0 ? (
            <EmptyState icon={<File size={18} />} text={t("panel.empty")} />
          ) : (
            shown.map((n) => renderNode(n, 0))
          )}
        </ul>
      )}

      <p className="rounded-[10px] border border-line bg-sunken px-2.5 py-1.5 text-[11px] leading-snug text-faint">{t("tree.hint")}</p>
    </div>
  );
}
