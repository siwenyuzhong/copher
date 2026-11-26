"use client";

import { memo, useCallback, useRef, useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import rehypeHighlight from "rehype-highlight";
import { common } from "lowlight";
import apache from "highlight.js/lib/languages/apache";
import clojure from "highlight.js/lib/languages/clojure";
import cmake from "highlight.js/lib/languages/cmake";
import dart from "highlight.js/lib/languages/dart";
import dos from "highlight.js/lib/languages/dos";
import dockerfile from "highlight.js/lib/languages/dockerfile";
import elixir from "highlight.js/lib/languages/elixir";
import erlang from "highlight.js/lib/languages/erlang";
import glsl from "highlight.js/lib/languages/glsl";
import gradle from "highlight.js/lib/languages/gradle";
import groovy from "highlight.js/lib/languages/groovy";
import haskell from "highlight.js/lib/languages/haskell";
import julia from "highlight.js/lib/languages/julia";
import matlab from "highlight.js/lib/languages/matlab";
import properties from "highlight.js/lib/languages/properties";
import protobuf from "highlight.js/lib/languages/protobuf";
import puppet from "highlight.js/lib/languages/puppet";
import scala from "highlight.js/lib/languages/scala";
import vim from "highlight.js/lib/languages/vim";
import nginx from "highlight.js/lib/languages/nginx";
import { Check, Copy } from "lucide-react";
import { cn } from "./ui";
import { revealPath } from "@/lib/fs";
import { useStore } from "@/store/useStore";

// 只注册 common 那三十七种时，模型写 ```dockerfile / ```properties / ```nginx 这类块会被
// 整块跳过高亮（v7 把"不认识的语言名"咽下去不报错），而没写语言名的块反而靠嗅探有色 —— 于
// 是同一条回复里一块有颜色一块纯黑，看着像坏了。补上常见的二十种，代价是压缩前约 200KB。
const EXTRA_LANGUAGES = {
  apache, clojure, cmake, dart, dos, dockerfile, elixir, erlang, glsl, gradle,
  groovy, haskell, julia, matlab, nginx, properties, protobuf, puppet, scala, vim,
};

// 别名同理：模型报不出规范名（golang/rs/py），以前也是一律不上色。
const LANGUAGE_ALIASES = {
  docker: ["dockerfile"],
  golang: ["go"],
  yml: ["yaml"],
  md: ["markdown"],
  htm: ["html"],
  h: ["c"],
  hpp: ["cpp"],
  hh: ["cpp"],
  rs: ["rust"],
  py: ["python"],
  sh: ["bash"],
  zsh: ["bash"],
  fish: ["bash"],
  ts: ["typescript"],
  js: ["javascript"],
  cjs: ["javascript"],
  mjs: ["javascript"],
  json5: ["json"],
  jsonl: ["json"],
  kt: ["kotlin"],
  psql: ["sql"],
  plsql: ["sql"],
};

// 正文里出现的本机文件路径（回复常说的"保存在 /Users/…/x.md。"）要能点了就预览。
// react-markdown 会把自定义 scheme 的链接洗掉，所以不造 <a>：rehype 插件在文本节点里
// 插一个 filelink 元素，组件表里再把它接到 openPreview 上。
// 绝对路径（/ 或 ~/ 开头）与带目录的相对路径（desktop/src-tauri/…/Copher.app，结论里
// 报产物路径最常见的写法）都认；扩展名收尾，中文句读（。，；、）天然截断匹配。
// 相对路径要求至少一层目录：裸文件名（package.json）在散文里太容易是泛指而非引用。
const PATH_SOURCE =
  String.raw`(?:~?\/)[^\s'"<>,;()（）【】\[\]{}，。；、！？：；\\]*\.[A-Za-z][A-Za-z0-9]{0,7}` +
  String.raw`|(?:\.\/)?(?!\.\.\/)[A-Za-z0-9_@.\-]+(?:\/[A-Za-z0-9_@.\-]+)+\.[A-Za-z][A-Za-z0-9]{0,7}`;
// 匹配起点前如果是字母数字或 : / . - 等，说明它在别的词或 URL 里（http://x/a.png），丢弃
const BAD_PREV = /[A-Za-z0-9:_.\-/~]/;
// 围栏代码块与既有链接不动。行内 code 单独判：模型几乎都写成 `/path/to/x.md`，
// 把 code 整类跳过，就等于把最常见的路径排除在可点击之外。
const SKIP_TAGS = new Set(["pre", "a", "filelink"]);

function splitPaths(value: string): any[] | null {
  const re = new RegExp(PATH_SOURCE, "g");
  const out: any[] = [];
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = re.exec(value))) {
    const prev = m.index > 0 ? value[m.index - 1] : "";
    if (prev && BAD_PREV.test(prev)) continue;
    const path = m[0];
    // 扩展名必须落在最后一个 / 之后：/a.b/c 这种"点在中段"的路径不算文件引用
    if (path.lastIndexOf(".") < path.lastIndexOf("/") + 1) continue;
    if (m.index > last) out.push({ type: "text", value: value.slice(last, m.index) });
    out.push({
      type: "element",
      tagName: "filelink",
      properties: { filepath: path },
      children: [{ type: "text", value: path }],
    });
    last = m.index + path.length;
  }
  if (!out.length) return null;
  if (last < value.length) out.push({ type: "text", value: value.slice(last) });
  return out;
}

function hastText(node: any): string {
  if (node == null) return "";
  if (typeof node === "string") return node;
  if (node.type === "text") return node.value || "";
  return (node.children || []).map(hastText).join("");
}

// 整段行内 code 恰好就是一个路径时（`/a/b.md`）换成链接；夹着别的内容的照旧是代码。
function inlineCodePath(node: any): string {
  const text = hastText(node).trim();
  if (!text || text.includes("\n")) return "";
  const split = splitPaths(text);
  if (!split || split.length !== 1 || split[0].type !== "element") return "";
  return split[0].properties.filepath;
}

function walkHast(node: any): void {
  const children = node.children;
  if (!Array.isArray(children)) return;
  const next: any[] = [];
  for (const child of children) {
    if (child.type === "text") {
      const split = splitPaths(child.value);
      if (split) next.push(...split);
      else next.push(child);
      continue;
    }
    if (child.type === "element" && child.tagName === "code") {
      const path = inlineCodePath(child);
      if (path) {
        next.push({
          type: "element",
          tagName: "filelink",
          properties: { filepath: path, code: true },
          children: [{ type: "text", value: path }],
        });
        continue;
      }
      next.push(child);
      continue;
    }
    if (child.type === "element" && SKIP_TAGS.has(child.tagName)) {
      next.push(child);
      continue;
    }
    walkHast(child);
    next.push(child);
  }
  node.children = next;
}

function rehypeFileLinks() {
  return (tree: any) => walkHast(tree);
}

// 点正文里的路径：直接在右侧预览这份文件的内容（markdown 渲染、代码高亮、图片……
// 与文件抽屉共用 FileRender）。要看它周围的文件，预览面板上有「在目录树中显示」；
// 右键仍然是在本地目录中显示。
function FileLink({ path, code, children }: { path: string; code?: boolean; children?: React.ReactNode }) {
  const openPreview = useStore((s) => s.openPreview);
  const open = () => openPreview(path);
  return (
    <span
      role="link"
      tabIndex={0}
      title={path}
      onClick={open}
      onContextMenu={(e) => {
        e.preventDefault();
        void revealPath(path);
      }}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          open();
        }
      }}
      className={cn(
        "cursor-pointer break-all text-accent underline decoration-accent/40 underline-offset-2 hover:decoration-accent",
        // 从行内 code 变来的要留住代码的外观（等宽 + 底色），否则回复里的路径和正文混成一片
        code && "rounded-[5px] border border-line bg-sunken px-1 py-[1px] font-mono text-[12.5px]",
      )}
    >
      {children}
    </span>
  );
}

function extractText(node: any): string {
  if (node == null || typeof node === "boolean") return "";
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(extractText).join("");
  if (node.props) return extractText(node.props.children);
  return "";
}

function CodeBlock({ lang, text, children }: { lang: string; text: string; children: React.ReactNode }) {
  const [copied, setCopied] = useState(false);
  const copy = useCallback(() => {
    navigator.clipboard.writeText(text).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 1400);
    });
  }, [text]);
  return (
    <div className="group/mycode relative my-3 overflow-hidden rounded-[10px] border border-line bg-sunken">
      <div className="flex items-center justify-between border-b border-line/70 bg-surface/40 px-3 py-1.5">
        <span className="font-mono text-[11px] tracking-wide text-faint">{lang || "code"}</span>
        <button
          onClick={copy}
          className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
          aria-label="copy code"
        >
          {copied ? <Check size={12} className="text-ok" /> : <Copy size={12} />}
          {copied ? "copied" : lang || "copy"}
        </button>
      </div>
      <pre className="!m-0 !rounded-none !border-0 overflow-x-auto px-3.5 py-3 text-[12.5px] leading-[1.55]">
        {children}
      </pre>
    </div>
  );
}

/**
 * Agent 输出的 markdown。rehype-highlight 会给围栏代码块的 code 打上 hljs 类，
 * 据此区分块级与行内代码，比让 react-markdown 猜 parent 更可靠。
 */
export const Markdown = memo(function Markdown({ text }: { text: string }) {
  if (!text) return null;
  return (
    <div className="md text-[13.5px]">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        rehypePlugins={[[rehypeHighlight, { languages: { ...common, ...EXTRA_LANGUAGES }, aliases: LANGUAGE_ALIASES, detect: true }], rehypeFileLinks]}
        components={
          {
            // Agent 输出的链接一律新窗口 + noopener，避免本页被会话内容劫持
            a: (props: any) => <a {...props} target="_blank" rel="noreferrer noopener" />,
            filelink: ({ node, children }: any) => (
              <FileLink path={node?.properties?.filepath || ""} code={!!node?.properties?.code}>
                {children}
              </FileLink>
            ),
            pre: ({ children }: any) => {
              const arr = Array.isArray(children) ? children : [children];
              const codeEl = arr.find((c: any) => c && c.props);
              const cls: string = codeEl?.props?.className || "";
              const lang = /language-([\w-]+)/.exec(cls)?.[1] || "";
              return <CodeBlock lang={lang} text={extractText(codeEl)}>{children}</CodeBlock>;
            },
            table: ({ children }: any) => (
              // 表格自带网格线，包裹层不再加一圈 border+rounded：两层的框
              // 把表格包成一块展板，而用户要读的是表格本身。globals 的
              // .md table 已经有 display:block + overflow-x-auto，不需要壳。
              <table>{children}</table>
            ),
          } as any
        }
      >
        {text}
      </ReactMarkdown>
    </div>
  );
});
