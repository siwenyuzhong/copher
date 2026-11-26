"use strict";
var __create = Object.create;
var __defProp = Object.defineProperty;
var __getOwnPropDesc = Object.getOwnPropertyDescriptor;
var __getOwnPropNames = Object.getOwnPropertyNames;
var __getProtoOf = Object.getPrototypeOf;
var __hasOwnProp = Object.prototype.hasOwnProperty;
var __export = (target, all) => {
  for (var name in all)
    __defProp(target, name, { get: all[name], enumerable: true });
};
var __copyProps = (to, from, except, desc) => {
  if (from && typeof from === "object" || typeof from === "function") {
    for (let key of __getOwnPropNames(from))
      if (!__hasOwnProp.call(to, key) && key !== except)
        __defProp(to, key, { get: () => from[key], enumerable: !(desc = __getOwnPropDesc(from, key)) || desc.enumerable });
  }
  return to;
};
var __toESM = (mod, isNodeMode, target) => (target = mod != null ? __create(__getProtoOf(mod)) : {}, __copyProps(
  // If the importer is in node compatibility mode or this is not an ESM
  // file that has been converted to a CommonJS file using a Babel-
  // compatible transform (i.e. "__esModule" has not been set), then set
  // "default" to the CommonJS "module.exports" for node compatibility.
  isNodeMode || !mod || !mod.__esModule ? __defProp(target, "default", { value: mod, enumerable: true }) : target,
  mod
));
var __toCommonJS = (mod) => __copyProps(__defProp({}, "__esModule", { value: true }), mod);

// src/store/useStore.ts
var useStore_exports = {};
__export(useStore_exports, {
  COLLAPSED_KEY: () => COLLAPSED_KEY,
  fetchAllTenants: () => fetchAllTenants,
  inflightList: () => inflightList,
  readJSON: () => readJSON,
  showsAllTenants: () => showsAllTenants,
  useStore: () => useStore2
});
module.exports = __toCommonJS(useStore_exports);

// node_modules/zustand/esm/vanilla.mjs
var createStoreImpl = (createState) => {
  let state;
  const listeners = /* @__PURE__ */ new Set();
  const setState = (partial, replace) => {
    const nextState = typeof partial === "function" ? partial(state) : partial;
    if (!Object.is(nextState, state)) {
      const previousState = state;
      state = (replace != null ? replace : typeof nextState !== "object" || nextState === null) ? nextState : Object.assign({}, state, nextState);
      listeners.forEach((listener) => listener(state, previousState));
    }
  };
  const getState = () => state;
  const getInitialState = () => initialState;
  const subscribe = (listener) => {
    listeners.add(listener);
    return () => listeners.delete(listener);
  };
  const api2 = { setState, getState, getInitialState, subscribe };
  const initialState = state = createState(setState, getState, api2);
  return api2;
};
var createStore = ((createState) => createState ? createStoreImpl(createState) : createStoreImpl);

// node_modules/zustand/esm/react.mjs
var import_react = __toESM(require("react"), 1);
var identity = (arg) => arg;
function useStore(api2, selector = identity) {
  const slice = import_react.default.useSyncExternalStore(
    api2.subscribe,
    import_react.default.useCallback(() => selector(api2.getState()), [api2, selector]),
    () => selector(api2.getInitialState())
  );
  import_react.default.useDebugValue(slice);
  return slice;
}
var createImpl = (createState) => {
  const api2 = createStore(createState);
  const useBoundStore = (selector) => useStore(api2, selector);
  Object.assign(useBoundStore, api2);
  return useBoundStore;
};
var create = ((createState) => createState ? createImpl(createState) : createImpl);

// src/lib/api.ts
var TOKEN_KEY = "copher_token";
var token = typeof localStorage !== "undefined" ? localStorage.getItem(TOKEN_KEY) || "" : "";
function urlToken(url) {
  const query = url.searchParams.get("token");
  if (query) return query;
  const fragment = url.hash.replace(/^#/, "");
  const inside = fragment.includes("?") ? fragment.slice(fragment.indexOf("?") + 1) : fragment;
  return new URLSearchParams(inside).get("token") || "";
}
function scrubToken(url) {
  if (!urlToken(url)) return false;
  url.searchParams.delete("token");
  if (url.hash.startsWith("#token=")) url.hash = "";
  return true;
}
if (typeof location !== "undefined") {
  const url = new URL(location.href);
  const fromURL = urlToken(url);
  if (fromURL) {
    token = fromURL;
    localStorage.setItem(TOKEN_KEY, fromURL);
    if (scrubToken(url)) history.replaceState(null, "", url.toString());
  }
}
var onUnauthorized = null;
function getToken() {
  return token;
}
function setToken(t) {
  token = t;
  if (typeof localStorage !== "undefined") localStorage.setItem(TOKEN_KEY, t);
}
function setUnauthorizedHandler(fn) {
  onUnauthorized = fn;
}
function headers(json) {
  const h = {};
  if (json) h["Content-Type"] = "application/json";
  if (token) h["Authorization"] = "Bearer " + token;
  return h;
}
var ApiError = class extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
};
async function api(path, opts = {}) {
  const res = await fetch(path, {
    method: opts.method || "GET",
    headers: headers(opts.body !== void 0),
    body: opts.body !== void 0 ? JSON.stringify(opts.body) : void 0
  });
  if (res.status === 401) {
    if (onUnauthorized) onUnauthorized();
    throw new ApiError(401, "unauthorized");
  }
  if (!res.ok) {
    const text = await res.text();
    let message = text || res.statusText;
    try {
      const parsed = JSON.parse(text);
      if (parsed && typeof parsed.error === "string") message = parsed.error;
    } catch {
    }
    throw new ApiError(res.status, message);
  }
  if (res.status === 204) return void 0;
  const ct = res.headers.get("content-type") || "";
  if (ct.includes("json")) return await res.json();
  return await res.text();
}
function eventStreamURL(sessionID, after) {
  const url = new URL(`/api/sessions/${sessionID}/event`, location.origin);
  if (token) url.searchParams.set("token", token);
  if (after && after > 0) url.searchParams.set("after", String(after));
  return url.toString();
}

// src/lib/stream.ts
function reduceEvent(msgs, ev) {
  const d = ev.data || {};
  switch (ev.type) {
    case "message.updated": {
      const m = d;
      if (!m || !m.id) return msgs;
      return upsertMessage(msgs, m);
    }
    case "message.part.delta": {
      if (!d.messageID || !d.partID || typeof d.delta !== "string") return msgs;
      const field = d.field === "reasoning" ? "reasoning" : "text";
      return mutateMessage(msgs, d.messageID, (m) => {
        const parts = m.parts ? [...m.parts] : [];
        const i = parts.findIndex((p) => p && p.id === d.partID);
        if (i >= 0) {
          parts[i] = { ...parts[i], text: (parts[i].text || "") + d.delta };
        } else {
          parts.push({ id: d.partID, type: field, text: d.delta, state: "streaming" });
        }
        return { ...m, parts };
      });
    }
    case "tool.delta": {
      if (!d.messageID || !d.partID) return msgs;
      return mutateMessage(msgs, d.messageID, (m) => {
        const parts = m.parts ? [...m.parts] : [];
        const i = parts.findIndex((p) => p && p.id === d.partID);
        if (i >= 0) {
          const p = parts[i];
          const tool = { ...p.tool || {} };
          if (typeof d.delta === "string") {
            tool.rawInput = (tool.rawInput || "") + d.delta;
          }
          if (d.state) tool.state = d.state;
          if (d.tool) tool.name = d.tool;
          if (d.callID) tool.callID = d.callID;
          return { ...m, parts: [...parts.slice(0, i), { ...p, type: "tool", tool }, ...parts.slice(i + 1)] };
        }
        const created = {
          id: d.partID,
          type: "tool",
          state: d.state || "streaming",
          tool: {
            callID: d.callID || "",
            name: d.tool || "tool",
            state: d.state || "streaming"
          }
        };
        return { ...m, parts: [...parts, created] };
      });
    }
    default:
      return msgs;
  }
}
function upsertMessage(msgs, m) {
  const i = msgs.findIndex((x) => x.id === m.id);
  if (i < 0) return [...msgs, m];
  const next = [...msgs];
  next[i] = m;
  return next;
}
function mutateMessage(msgs, id, fn) {
  const i = msgs.findIndex((m) => m.id === id);
  if (i < 0) {
    const stub = {
      id,
      sessionID: "",
      role: "assistant",
      parts: [],
      createdAt: (/* @__PURE__ */ new Date()).toISOString()
    };
    return [...msgs, fn(stub)];
  }
  const next = [...msgs];
  next[i] = fn(msgs[i]);
  return next;
}

// src/lib/i18n.ts
var LANG_KEY = "copher_lang";
var zh = {
  "app.name": "copher",
  "app.subtitle": "\u7F16\u7801\u667A\u80FD\u4F53\u670D\u52A1",
  "auth.title": "\u8FDE\u63A5 copher",
  "auth.body": "\u8FD9\u4E2A\u670D\u52A1\u5F00\u542F\u4E86 token \u9274\u6743\u3002\u8F93\u5165 API Token \u540E\u5373\u53EF\u4F7F\u7528\uFF1Btoken \u53EA\u4FDD\u5B58\u5728\u672C\u673A\u6D4F\u89C8\u5668\u3002",
  "auth.placeholder": "API Token",
  "auth.submit": "\u8FDB\u5165",
  "auth.clear": "\u6E05\u9664 token",
  "auth.invalid": "token \u65E0\u6548\uFF0C\u8BF7\u91CD\u8BD5",
  "nav.chat": "\u4EFB\u52A1",
  "nav.models": "\u6A21\u578B",
  "nav.skills": "Skills",
  "nav.tools": "\u5DE5\u5177",
  "nav.mcp": "MCP",
  "nav.jobs": "\u5B9A\u65F6\u4EFB\u52A1",
  "nav.audit": "\u5BA1\u8BA1",
  "nav.files": "\u6587\u4EF6",
  "nav.vcs": "Git",
  "nav.terminal": "\u7EC8\u7AEF",
  "nav.changeWorkspace": "\u66F4\u6362\u5DE5\u4F5C\u76EE\u5F55\u2026",
  "nav.toggleSidebar": "\u6536\u8D77/\u5C55\u5F00\u4EFB\u52A1\u680F",
  "session.new": "\u65B0\u5EFA\u4EFB\u52A1",
  "session.search": "\u641C\u7D22\u4EFB\u52A1\u2026",
  "session.empty": "\u8FD8\u6CA1\u6709\u4EFB\u52A1",
  "session.untitled": "\u672A\u547D\u540D\u4EFB\u52A1",
  // 这一条卡在一个人身上：问题已经问出去了，回答还没回来。
  "session.awaiting": "\u5728\u7B49\u4F60\u56DE\u7B54",
  "session.rename": "\u91CD\u547D\u540D",
  "session.delete": "\u5220\u9664",
  "session.fork": "Fork \u4EFB\u52A1",
  "session.forkFrom": "\u4ECE\u6B64\u5904\u5206\u652F",
  "session.confirmDelete": "\u5220\u9664\u8FD9\u4E2A\u4EFB\u52A1\uFF1F\u6B64\u64CD\u4F5C\u4E0D\u53EF\u64A4\u9500\u3002",
  "session.deleted": "\u4EFB\u52A1\u5DF2\u5220\u9664",
  "session.deleteGroup": "\u5220\u9664\u8BE5\u5206\u7C7B\u4E0B\u6240\u6709\u4EFB\u52A1",
  "session.confirmDeleteGroup": "\u5220\u9664\u300C{label}\u300D\u4E0B\u7684\u5168\u90E8 {n} \u6761\u4EFB\u52A1\uFF1F\u6B64\u64CD\u4F5C\u4E0D\u53EF\u64A4\u9500\u3002",
  "session.groupDeleted": "\u5DF2\u5220\u9664 {n} \u6761\u4EFB\u52A1",
  "session.pin": "\u7F6E\u9876",
  "session.unpin": "\u53D6\u6D88\u7F6E\u9876",
  "session.pinned": "\u7F6E\u9876",
  "session.archive": "\u5F52\u6863",
  "session.unarchive": "\u53D6\u6D88\u5F52\u6863",
  "session.archived": "\u5DF2\u5F52\u6863",
  "chat.greeting": "\u6211\u53EF\u4EE5\u4E3A\u4F60\u505A\u70B9\u4EC0\u4E48\uFF1F",
  "status.idle": "\u7A7A\u95F2",
  "status.running": "\u8FD0\u884C\u4E2D",
  "status.waiting": "\u7B49\u5F85\u4E2D",
  "status.error": "\u51FA\u9519",
  "composer.placeholder": "\u7ED9 copher \u4E0B\u8FBE\u4EFB\u52A1\u2026\uFF08Enter \u53D1\u9001\uFF0CShift+Enter \u6362\u884C\uFF09",
  "composer.placeholderRunning": "\u672C\u8F6E\u8FDB\u884C\u4E2D \u2014\u2014 \u53EF\u7EE7\u7EED\u8F93\u5165\uFF0C\u9009\u62E9\u6392\u961F\u6216\u63D2\u8BDD",
  "composer.send": "\u53D1\u9001",
  "composer.queue": "\u6392\u961F",
  "composer.steer": "\u63D2\u8BDD",
  "composer.interrupt": "\u4E2D\u65AD",
  "composer.wait": "\u7B49\u5F85\u5B8C\u6210",
  // 插话和排队是两条不同的路，计数就不能共用一句“排队中”：插话已经交给当前回合，
  // 只等下一个步骤边界读入；排队的那条要等这一回合结束，另起一回合。
  "composer.steerPending": "\u63D2\u8BDD\u5F85\u8BFB {n}",
  "composer.queuedCount": "\u6392\u961F {n}",
  "composer.steerHint": "\u5DF2\u4EA4\u7ED9\u5F53\u524D\u56DE\u5408\uFF0C\u4F1A\u5728\u4E0B\u4E00\u4E2A\u6B65\u9AA4\u8FB9\u754C\u8BFB\u5165\uFF1B\u7B49\u8FC7\u5F3A\u5236\u7A97\u53E3\u4F1A\u88AB\u6253\u65AD\u540E\u8BFB\u5165",
  "composer.queueHint": "\u6392\u5728\u5F53\u524D\u56DE\u5408\u4E4B\u540E\uFF0C\u5404\u81EA\u5F00\u4E00\u56DE\u5408\u6267\u884C",
  "composer.steerForce": "\u7ACB\u5373",
  "composer.steerForceHint": "\u7ACB\u523B\u6253\u65AD\u5F53\u524D\u6321\u8DEF\u7684\u6B65\u9AA4\uFF0C\u9A6C\u4E0A\u91C7\u7EB3\u8FD9\u6761\u63D2\u8BDD\uFF08\u4E0D\u7B49\u5F3A\u5236\u7A97\u53E3\uFF09\uFF1B\u56DE\u5408\u7EE7\u7EED",
  "composer.pendingToggle": "\u5F85\u5904\u7406\u6D88\u606F",
  "composer.cancelQueued": "\u53D6\u6D88\u8FD9\u6761\u6392\u961F\u6D88\u606F",
  "composer.attach": "\u6DFB\u52A0\u9644\u4EF6\uFF08\u4E5F\u53EF\u7C98\u8D34\u6216\u62D6\u5165\u6587\u4EF6\uFF09",
  "composer.dropHint": "\u677E\u5F00\u4EE5\u6DFB\u52A0\u9644\u4EF6",
  "composer.attachmentText": "\u6587\u672C",
  "composer.attachmentImage": "\u56FE\u7247",
  "composer.attachmentFile": "\u6587\u4EF6\u8DEF\u5F84",
  "composer.removeAttachment": "\u79FB\u9664",
  "composer.mode": "\u6743\u9650\u6A21\u5F0F",
  "composer.model": "\u6A21\u578B",
  "composer.agent": "\u667A\u80FD\u4F53",
  "composer.pickModel": "\u5148\u9009\u4E00\u4E2A\u6A21\u578B",
  "composer.noModel": "\u8FD8\u6CA1\u6709\u53EF\u7528\u6A21\u578B\uFF1A\u5728\u3010\u6A21\u578B\u3011\u9875\u9762\u6DFB\u52A0\u4E00\u4E2A\u771F\u5B9E\u6A21\u578B",
  "composer.foreignWorkspace": "\u8FD9\u6761\u4EFB\u52A1\u5C5E\u4E8E\u522B\u7684\u5DE5\u4F5C\u533A\uFF0C\u6D88\u606F\u4F1A\u5199\u8FDB\u5B83\u81EA\u5DF1\u7684\u76EE\u5F55",
  "composer.skills": "\u6280\u80FD",
  "composer.skillsKeys": "\u2191\u2193 \u9009\u62E9 \xB7 Enter/Tab \u63D2\u5165 \xB7 Esc \u5173\u95ED",
  "composer.skillNoMatch": "\u6CA1\u6709 id \u5339\u914D\u7684\u6280\u80FD\uFF1A\u521A\u88C5\u7684\u8BF7\u70B9\u3010\u6280\u80FD\u3011\u9875\u5237\u65B0",
  "composer.mentionHint": "\u8F93\u5165 @ \u53EF\u76F4\u63A5\u6307\u5B9A\u6280\u80FD\uFF0C\u672C\u8F6E\u7ACB\u5373\u52A0\u8F7D\uFF0C\u4E0D\u7528\u7B49\u6A21\u578B\u81EA\u5DF1\u6311",
  "composer.quoteOf": "\u5F15\u7528 {name}",
  "composer.removeQuote": "\u79FB\u9664\u5F15\u7528",
  "composer.quoteTruncated": "\u2026\uFF08\u5F15\u7528\u8FC7\u957F\uFF0C\u5DF2\u622A\u65AD\uFF09",
  "mode.default": "\u9ED8\u8BA4",
  "mode.acceptEdits": "\u81EA\u52A8\u63A5\u53D7\u7F16\u8F91",
  "mode.plan": "\u89C4\u5212",
  "mode.bypassPermissions": "\u8DF3\u8FC7\u5BA1\u6279",
  "usage.input": "\u8F93\u5165",
  "usage.output": "\u8F93\u51FA",
  "usage.cache": "\u7F13\u5B58",
  "usage.cost": "\u6210\u672C",
  "usage.context": "\u4E0A\u4E0B\u6587",
  "usage.compacting": "\u538B\u7F29\u4E2D\u2026",
  // 强制采纳：插话等了 limits.steerForceAfter 还没被读到，回合被打断了。
  // 这句要说清"是被插话打断的"，否则界面里看到的只是一次莫名中断。
  "steer.forced": "\u63D2\u8BDD\u5DF2\u5F3A\u5236\u91C7\u7EB3\uFF08\u7B49\u4E86 {waited}\uFF09",
  "steer.forcedPlain": "\u63D2\u8BDD\u5DF2\u5F3A\u5236\u91C7\u7EB3",
  "usage.compacted": "\u5DF2\u538B\u7F29 {n} \u6761\u6D88\u606F",
  "usage.compactFold": "\u6298\u53E0 {n} \u6761\u6D88\u606F",
  "usage.compactSummary": "\u6458\u8981 {n} tokens",
  "usage.window": "\u7A97\u53E3 {used} / {max}",
  "turn.duration": "{ms}ms",
  // 用户按了中止，弹出来的那句不能是 Go 的 "context canceled"
  "turn.cancelled": "\u4EFB\u52A1\u5DF2\u88AB\u53D6\u6D88",
  "process.messages": "{n} \u6761\u6D88\u606F",
  "process.tools": "{n} \u6B21\u5DE5\u5177\u8C03\u7528",
  "process.moreLines": "\u2026 \u8FD8\u6709 {n} \u884C\uFF08\u70B9\u51FB\u67E5\u770B\u5B8C\u6574\u94FE\u8DEF\uFF09",
  "chain.title": "\u56DE\u5408\u8BE6\u60C5",
  "chain.tabAnswer": "\u7ED3\u8BBA",
  "chain.noAnswer": "\u8FD9\u4E00\u8F6E\u8FD8\u6CA1\u6709\u7ED3\u8BBA",
  "chain.noProcess": "\u8FD9\u4E00\u8F6E\u8FD8\u6CA1\u6709\u8FC7\u7A0B",
  "chain.tabSystem": "\u7CFB\u7EDF\u6D88\u606F",
  "chain.noSystem": "\u8FD9\u4E00\u8F6E\u6CA1\u6709\u7CFB\u7EDF\u6D88\u606F",
  "chain.systemShort": "\u7CFB\u7EDF",
  "chain.export": "\u5BFC\u51FA\u4E3A Markdown",
  "chain.exported": "\u5DF2\u5BFC\u51FA {name}",
  // 按钮落在「结论」：跑完之后点它多半是想把那段回复看大一点（第 3 项），过程就在隔壁格。
  "chain.open": "\u67E5\u770B\u8FD9\u4E00\u8F6E\u7684\u601D\u8003\u8FC7\u7A0B",
  // 注入给模型的 [系统] 长文（engine.go 的验证门与复核回退、截断续写、压缩摘要）
  // 不再铺在对话里：对话只讲实施思考与结论，这些全文收在回合详情的「系统消息」tab。
  "notice.verify": "\u8981\u6C42\u9A8C\u8BC1\u6539\u52A8",
  "notice.review": "\u590D\u6838\u672A\u901A\u8FC7",
  "notice.reviewPass": "\u590D\u6838\u5DF2\u901A\u8FC7",
  "notice.system": "\u7CFB\u7EDF\u63D0\u793A",
  "notice.cancelled": "\u4EFB\u52A1\u5DF2\u88AB\u7528\u6237\u4E2D\u6B62",
  "notify.done": "\u4E00\u8F6E\u4EFB\u52A1\u5DF2\u5B8C\u6210",
  "notify.failed": "\u4E00\u8F6E\u4EFB\u52A1\u5931\u8D25\u4E86",
  // 这一处标题同时是那颗按钮、进行中的行标题和折叠卡的标题，改一处全线一致。
  "reasoning.title": "\u601D\u8003\u8FC7\u7A0B",
  // 进行中那一行不再带结尾的省略号：它前面有一颗和会话标题同款的旋转图标，
  // "转起来了"和"…"说的是同一件事，两个都留著是重复。
  "run.waiting": "\u7B49\u5F85\u6A21\u578B\u54CD\u5E94",
  "run.thinking": "\u6B63\u5728\u601D\u8003",
  "run.generating": "\u6B63\u5728\u8F93\u51FA\u56DE\u7B54",
  "run.tool": "\u6B63\u5728\u6267\u884C {tool}",
  "run.args": "\u6B63\u5728\u751F\u6210 {tool} \u7684\u53C2\u6570",
  "run.approval": "\u7B49\u5F85\u4F60\u7684\u6279\u51C6",
  "run.reviewing": "\u590D\u6838\u667A\u80FD\u4F53\u6B63\u5728\u68C0\u67E5\u672C\u56DE\u5408\u7684\u6539\u52A8",
  // 同一批里有好几个调用时，说清"几个并行、几个在跑"。分开两条而不是拼字符串：
  // 词的顺序属于语言本身，中英在这句里排列相反，让代码去接会接错。
  "run.parallel": "\u5E76\u884C {n} \xB7 {m} \u6267\u884C\u4E2D",
  "run.parallelQueued": "\u5E76\u884C {n} \xB7 {m} \u6267\u884C\u4E2D \xB7 {q} \u5F85\u6267\u884C",
  "run.queued": "\u7B49\u5F85\u6267\u884C {tool}",
  // 孩子停在等人上：是谁在等、等什么，都得说出口 ——「执行工具中」在这种时候是假话。
  "run.childApproval": "{agent} \u6B63\u5728\u7B49\u4F60\u6279\u51C6",
  "run.childQuestion": "{agent} \u6B63\u5728\u7B49\u4F60\u56DE\u7B54",
  "agents.header": "{n} \u4E2A\u667A\u80FD\u4F53\uFF08{m} \u8FD0\u884C\u4E2D\uFF09",
  // 一个子代理同一批里并发几个调用时，那一行报最新那条，其余的用计数说清。
  "agents.more": "\u8FD8\u6709 {n} \u6761 \xB7 {m} \u6267\u884C\u4E2D",
  "agents.expand": "\u70B9\u51FB\u5C55\u5F00\u59D4\u6D3E\u4E2D\u7684\u667A\u80FD\u4F53",
  "agents.collapse": "\u70B9\u51FB\u6536\u8D77",
  "agents.working": "\u5DE5\u4F5C\u4E2D\u2026",
  "agents.waitApproval": "\u5728\u7B49\u4F60\u6279\u51C6",
  "agents.waitQuestion": "\u5728\u7B49\u4F60\u56DE\u7B54",
  "agents.gotoAnswer": "\u6253\u5F00\u8FD9\u4E2A\u5B50\u4EFB\u52A1\u6765\u56DE\u7B54\u5B83",
  "agents.done": "\u5DF2\u5B8C\u6210",
  "preview.title": "\u6587\u4EF6\u9884\u89C8",
  "preview.openExternal": "\u5728\u7CFB\u7EDF\u6D4F\u89C8\u5668\u6253\u5F00",
  "preview.copyText": "\u590D\u5236\u6B63\u6587",
  "preview.downloadStarted": "\u5DF2\u5F00\u59CB\u4E0B\u8F7D {name}",
  "preview.noFile": "\u6CA1\u6709\u6B63\u5728\u9884\u89C8\u7684\u6587\u4EF6",
  "preview.openInPanel": "\u5728\u53F3\u4FA7\u9884\u89C8",
  "preview.showTree": "\u5728\u76EE\u5F55\u6811\u4E2D\u663E\u793A",
  "preview.upDir": "\u8FD4\u56DE\u4E0A\u4E00\u7EA7\u76EE\u5F55",
  "preview.imageFailed": "\u8FD9\u5F20\u56FE\u53D6\u4E0D\u56DE\u6765\u4E86",
  "preview.written": "\u521A\u5199\u5165",
  "preview.download": "\u4E0B\u8F7D",
  "preview.fullscreen": "\u5168\u5C4F\u67E5\u770B",
  "preview.exitFullscreen": "\u9000\u51FA\u5168\u5C4F",
  "preview.slide": "\u7B2C {n} \u9875",
  "preview.emptySlide": "\uFF08\u672C\u9875\u6CA1\u6709\u6587\u5B57\uFF09",
  "tool.input": "\u53C2\u6570",
  "tool.output": "\u8F93\u51FA",
  "tool.error": "\u9519\u8BEF",
  "tool.running": "\u6267\u884C\u4E2D",
  "tool.queued": "\u5F85\u6267\u884C",
  "tool.kill": "\u7ED3\u675F\u8FD9\u6B21\u8C03\u7528",
  "tool.killSent": "\u5DF2\u53D1\u9001\u7ED3\u675F\uFF0C\u8FD9\u4E00\u6761\u4F1A\u505C\u4E0B",
  "tool.killGone": "\u8FD9\u4E00\u6761\u8C03\u7528\u5DF2\u7ECF\u7ED3\u675F\u4E86",
  "tool.done": "\u5B8C\u6210",
  "tool.streaming": "\u751F\u6210\u53C2\u6570",
  "tool.errorState": "\u5931\u8D25",
  "subagent.title": "\u5B50\u667A\u80FD\u4F53 {agent}",
  "task.title": "\u4EFB\u52A1\u6E05\u5355",
  "task.blocked": "\u7B49\u5F85 {n} \u9879",
  "todo.title": "\u5F85\u529E",
  "permission.title": "\u9700\u8981\u4F60\u7684\u6279\u51C6",
  "permission.once": "\u5141\u8BB8\u4E00\u6B21",
  "permission.always": "\u59CB\u7EC8\u5141\u8BB8",
  "permission.reject": "\u62D2\u7EDD",
  "permission.resources": "\u6D89\u53CA\u8D44\u6E90",
  "permission.pending": "{n} \u9879\u5F85\u5BA1\u6279",
  "form.submit": "\u63D0\u4EA4\u7B54\u6848",
  "form.cancel": "\u53D6\u6D88",
  "form.skip": "\u8DF3\u8FC7",
  "panel.close": "\u5173\u95ED",
  "panel.loading": "\u52A0\u8F7D\u4E2D\u2026",
  "panel.retry": "\u91CD\u8BD5",
  "panel.empty": "\u6682\u65E0\u6570\u636E",
  "panel.filter": "\u7B5B\u9009\u2026",
  "panel.skills.builtin": "\u81EA\u5E26",
  "models.ref": "\u6807\u8BC6",
  "models.context": "\u4E0A\u4E0B\u6587",
  "models.maxOutput": "\u6700\u5927\u8F93\u51FA",
  "models.reasoning": "\u63A8\u7406",
  "models.vision": "\u89C6\u89C9",
  "models.free": "\u514D\u8D39",
  "models.inCost": "\u8F93\u5165 $/M",
  "models.outCost": "\u8F93\u51FA $/M",
  "models.setDefault": "\u8BBE\u4E3A\u5F53\u524D\u4EFB\u52A1\u6A21\u578B",
  "models.inUse": "\u4F7F\u7528\u4E2D",
  "models.inUseHint": "\u5F53\u524D\u4EFB\u52A1\u6B63\u5728\u4F7F\u7528\u8FD9\u4E2A\u6A21\u578B",
  "models.new": "\u65B0\u589E\u6A21\u578B",
  "models.provider": "Provider",
  "models.baseURL": "Base URL",
  "models.apiKey": "API Key",
  "models.modelID": "Model ID",
  "models.add": "\u6DFB\u52A0",
  "models.delete": "\u5220\u9664\u6A21\u578B",
  "models.deleteHint": "\u53EA\u5220\u5168\u5C40\u914D\u7F6E\u6587\u4EF6\u91CC\u7684\u6761\u76EE\uFF1B\u6765\u81EA .jsonc\u3001\u9879\u76EE\u914D\u7F6E\u6216\u73AF\u5883\u53D8\u91CF\u7684\u6A21\u578B\u9700\u8981\u624B\u52A8\u5220\u9664",
  "models.optional": "\u53EF\u7559\u7A7A",
  "models.globalHint": "\u5199\u5165 ~/.config/copher/copher.json\uFF0C\u4E0E\u7EC8\u7AEF\u91CC\u7684 /connect \u662F\u540C\u4E00\u4E2A\u6587\u4EF6\uFF1B\u5BC6\u94A5\u5BC6\u5C01\u540E\u4FDD\u5B58",
  "models.added": "\u6A21\u578B\u5DF2\u65B0\u589E",
  "models.deleted": "\u6A21\u578B\u5DF2\u5220\u9664",
  "models.edited": "\u6A21\u578B\u5DF2\u7F16\u8F91",
  "models.edit": "\u7F16\u8F91\u6A21\u578B",
  "models.editHint": "\u53EA\u7F16\u8F91\u5168\u5C40\u914D\u7F6E\u6587\u4EF6\u91CC\u7684\u6761\u76EE\uFF1B\u6765\u81EA .jsonc\u3001\u9879\u76EE\u914D\u7F6E\u6216\u73AF\u5883\u53D8\u91CF\u7684\u6A21\u578B\u9700\u8981\u624B\u52A8\u7F16\u8F91",
  "models.defaultLocked": "\u9ED8\u8BA4\u6A21\u578B\u4E0D\u53EF\u5220\u9664",
  "skills.name": "\u540D\u79F0",
  "skills.description": "\u8BF4\u660E",
  "tools.name": "\u5DE5\u5177",
  "tools.mutating": "\u5199\u64CD\u4F5C",
  "mcp.name": "\u670D\u52A1",
  "mcp.status": "\u72B6\u6001",
  "mcp.tools": "\u5DE5\u5177\u6570",
  "mcp.hint": "MCP \u6388\u6743\u8BF7\u7528 CLI\uFF1Acopher mcp auth <server>",
  "jobs.new": "\u65B0\u5EFA\u4EFB\u52A1",
  "jobs.cron": "Cron \u8868\u8FBE\u5F0F",
  "jobs.prompt": "\u63D0\u793A\u8BCD",
  "jobs.session": "\u76EE\u6807\u4EFB\u52A1\uFF08\u7559\u7A7A\u5219\u6BCF\u6B21\u65B0\u5EFA\uFF09",
  "jobs.enabled": "\u542F\u7528",
  "jobs.run": "\u7ACB\u5373\u8FD0\u884C",
  "jobs.next": "\u4E0B\u6B21\u8FD0\u884C",
  "jobs.last": "\u4E0A\u6B21",
  "jobs.result": "\u7ED3\u679C",
  "jobs.save": "\u4FDD\u5B58",
  "jobs.add": "\u6DFB\u52A0",
  "jobs.delete": "\u5220\u9664",
  "jobs.empty": "\u6240\u6709\u5DE5\u4F5C\u533A\u90FD\u6CA1\u6709\u5B9A\u65F6\u4EFB\u52A1",
  "jobs.emptyCurrent": "\u5F53\u524D\u5DE5\u4F5C\u533A\u6CA1\u6709\u5B9A\u65F6\u4EFB\u52A1",
  "jobs.workspace": "\u5DE5\u4F5C\u533A",
  "jobs.scopeCurrent": "\u6B64\u5BC6\u94A5\u53EA\u80FD\u770B\u5230\u5F53\u524D\u5DE5\u4F5C\u533A\u7684\u5B9A\u65F6\u4EFB\u52A1",
  "jobs.catchUp": "\u9519\u8FC7\u8865\u8DD1",
  "jobs.maxMissed": "\u6700\u591A\u8865\u8DD1\u6B21\u6570",
  "jobs.fixedAtCreate": "\u76EE\u6807\u4EFB\u52A1 / \u667A\u80FD\u4F53 / \u6A21\u5F0F / \u6A21\u578B\u5728\u521B\u5EFA\u65F6\u5B9A\u4E0B\uFF0C\u4E4B\u540E\u4E0D\u53EF\u6539",
  "jobs.createdByAgent": "\u4EFB\u52A1\u91CC\u5EFA\u4E86\u4E00\u6761\u5B9A\u65F6\u4EFB\u52A1",
  "jobs.updatedByAgent": "\u4EFB\u52A1\u91CC\u6539\u4E86\u4E00\u6761\u5B9A\u65F6\u4EFB\u52A1",
  "jobs.removedByAgent": "\u4EFB\u52A1\u91CC\u5220\u4E86\u4E00\u6761\u5B9A\u65F6\u4EFB\u52A1",
  "audit.action": "\u52A8\u4F5C",
  "audit.decision": "\u51B3\u5B9A",
  "audit.origin": "\u6765\u6E90",
  "audit.session": "\u4EFB\u52A1",
  "audit.time": "\u65F6\u95F4",
  "audit.clear": "\u6E05\u7406\u5386\u53F2",
  "audit.clearDays": "\u4FDD\u7559\u6700\u8FD1\uFF08\u5929\uFF09",
  "audit.clearDaysHint": "\u5220\u9664\u65E9\u4E8E\u8FD9\u4E2A\u5929\u6570\u7684\u8BB0\u5F55\uFF1B\u586B 0 \u8868\u793A\u5168\u90E8\u5220\u9664",
  "audit.confirmAll": "\u518D\u70B9\u4E00\u6B21\u786E\u8BA4\u5168\u5220",
  "audit.noneDeleted": "\u6CA1\u6709\u65E9\u4E8E {n} \u5929\u7684\u8BB0\u5F55",
  "audit.cleared": "\u5DF2\u6E05\u7406 {n} \u6761",
  "files.title": "\u9879\u76EE\u6587\u4EF6",
  "files.refresh": "\u5237\u65B0",
  "files.empty": "\u7A7A\u76EE\u5F55",
  "files.up": "\u4E0A\u7EA7",
  "files.binary": "\u4E8C\u8FDB\u5236\u6587\u4EF6\uFF0C\u65E0\u6CD5\u9884\u89C8",
  "files.truncated": "\u6587\u4EF6\u8F83\u5927\uFF0C\u4EC5\u663E\u793A\u524D {n} \u884C",
  "files.copyPath": "\u590D\u5236\u8DEF\u5F84",
  "tree.title": "\u76EE\u5F55\u6811",
  "tree.hint": "\u5DE6\u952E\u76EE\u5F55\u5C55\u5F00/\u6536\u8D77\u3001\u6587\u4EF6\u9884\u89C8\uFF1B\u53F3\u952E\u5728\u672C\u5730\u76EE\u5F55\u4E2D\u663E\u793A",
  "tree.openExternal": "\u7528\u7CFB\u7EDF\u9ED8\u8BA4\u7A0B\u5E8F\u6253\u5F00",
  "flow.title": "\u6267\u884C\u6D41\u6C34\u7EBF",
  "flow.empty": "\u8FD9\u4E2A\u4F1A\u8BDD\u8FD8\u6CA1\u6709\u4EFB\u52A1\u6E05\u5355\uFF1A\u8BA9 copher \u6392\u4E00\u6B65\u8BA1\u5212\uFF0C\u8FD9\u91CC\u5C31\u6709\u4E1C\u897F\u53EF\u770B",
  "flow.hint": "\u53EA\u8BFB\u7684\u4E00\u5C42\u5C55\u793A \u2014\u2014 \u4EFB\u52A1\u7167\u539F\u6765\u7684\u6837\u5B50\u8DD1\uFF0C\u5173\u6389\u8FD9\u4E00\u5217\u4E0D\u5F71\u54CD\u4EFB\u4F55\u4E1C\u897F",
  "flow.running": "\u6B63\u5728\u6267\u884C",
  "flow.idle": "\u5F53\u524D\u6CA1\u6709\u5728\u8DD1",
  "flow.onIt": "\u5728\u8DD1",
  "flow.delegated": "\u59D4\u6D3E\u4E2D\u7684\u667A\u80FD\u4F53",
  "flow.flat": "\u6B63\u89C6",
  "flow.tilt": "\u659C\u4FEF\u89C6",
  "flow.full": "\u5168\u5C4F\u770B\u8FD9\u5F20\u56FE",
  "flow.exitFull": "\u9000\u51FA\u5168\u5C4F",
  "terminal.new": "\u65B0\u5EFA\u7EC8\u7AEF",
  "terminal.kill": "\u7ED3\u675F\u8FD9\u4E2A\u7EC8\u7AEF",
  "terminal.unavailable": "\u8FD9\u4E2A\u670D\u52A1\u6CA1\u6709\u5F00\u653E\u6D4F\u89C8\u5668\u7EC8\u7AEF\uFF1A\u53EA\u6709\u684C\u9762\u7AEF\u4F1A\u5E26\u4E0A -terminals",
  "terminal.dropped": "\u65AD\u7EBF\u671F\u95F4\u4E22\u4E86 {n} \u5B57\u8282\u8F93\u51FA",
  "terminal.exited": "\u8FDB\u7A0B\u5DF2\u9000\u51FA",
  "terminal.gone": "\u8FDE\u63A5\u5DF2\u65AD\u5F00",
  "terminal.reload": "\u91CD\u65B0\u5217\u51FA\u7EC8\u7AEF",
  "terminal.fromSession": "\u4EFB\u52A1",
  "terminal.refused": "\u63A5\u4E0D\u4E0A\u8FD9\u4E00\u53F0\uFF1A\u770B\u522B\u4EBA\u90A3\u4E2A\u4EFB\u52A1\u7684\u8FDC\u7A0B shell \u9700\u8981\u90A3\u6761\u4E3B\u673A\u7684\u4E00\u6B21\u6279\u51C6\uFF0C\u6216\u8005\u8FD9\u4E2A\u670D\u52A1\u6839\u672C\u6CA1\u5F00\u653E\u7EC8\u7AEF",
  "terminal.watching": "\u8FD9\u662F {host} \u4E0A\u4E00\u4E2A\u6B63\u5728\u8FD0\u884C\u7684\u4EFB\u52A1\uFF0C\u7531 {owner} \u5F00\u7740\u3002\u4ECE\u8FD9\u91CC\u6572\u8FDB\u53BB\u7684\u6309\u952E\u4E0D\u4F1A\u7ECF\u8FC7\u6743\u9650\u5F15\u64CE\u95EE\u4E00\u53E5\uFF0C\u6240\u4EE5\u8FD9\u4E00\u5217\u53EA\u8BFB\u3002",
  "terminal.take": "\u63A5\u7BA1\u952E\u76D8",
  "terminal.takeHint": "\u5148\u6253\u65AD\u90A3\u4E2A\u4EFB\u52A1\u7684\u56DE\u5408\uFF0C\u518D\u628A\u6309\u952E\u7ED9\u8FD9\u4E00\u9875",
  "terminal.handBack": "\u4EA4\u8FD8\u7ED9\u4EFB\u52A1",
  "terminal.filtered": "\u5DF2\u8FC7\u6EE4",
  "terminal.filteredHint": "\u8FDC\u7AEF\u53D1\u6765\u7684 OSC \u4E0E\u8BBE\u5907\u5E94\u7B54\u5E8F\u5217\u5DF2\u53BB\u6389\uFF08\u989C\u8272\u3001\u5149\u6807\u79FB\u52A8\u3001\u6E05\u5C4F\u7559\u7740\uFF09",
  "terminal.section": "\u7EC8\u7AEF",
  "terminal.id": "\u7EC8\u7AEF {id}",
  "terminal.range": "{from}\u2013{to} \u5B57\u8282",
  "terminal.openIn": "\u5728\u7EC8\u7AEF\u9875\u6253\u5F00",
  "terminal.joined": "\u7EC8\u7AEF {id}",
  "terminal.tmuxHint": "\u8FDC\u7AEF\u7528 tmux \u4F1A\u8BDD {session} \u7559\u4F4F\u8FD9\u4E2A shell\uFF1A\u5173\u6389\u8FD9\u4E00\u9875\u5B83\u4E5F\u4E0D\u4F1A\u88AB\u6740\uFF0C\u4F60\u53EF\u4EE5\u81EA\u5DF1 attach \u4E0A\u53BB",
  "host.local": "\u672C\u673A",
  "host.localHint": "\u8FD9\u53F0\u673A\u5668\u4E0A\u7684\u7A0B\u5E8F\uFF0C\u4E0D\u662F\u8FDC\u7A0B\u670D\u52A1\u5668",
  "host.state": "\u8FDB\u7A0B\u72B6\u6001\uFF1A{state}",
  "host.keptAlive": "\u8FDC\u7AEF tmux \u4F1A\u8BDD {session} \u8FD8\u6D3B\u7740",
  "host.keepaliveMode": "\u8FD9\u53F0\u673A\u5668\u7684 shell \u7528 tmux \u7559\u4F4F",
  "host.driveAgent": "\u952E\u76D8\u5728\u90A3\u4E2A\u4EFB\u52A1\u624B\u91CC\uFF08\u7ECF\u8FC7\u6743\u9650\u5F15\u64CE\uFF09",
  "host.driveAgentShort": "\u4EFB\u52A1",
  "host.drivePage": "\u952E\u76D8\u88AB\u4F60\u63A5\u7BA1\u4E86\uFF1Aagent \u7684\u6309\u952E\u6B63\u88AB\u62D2",
  "host.drivePageShort": "\u4F60",
  "nav.remote": "\u670D\u52A1\u5668",
  "remote.hostCount": "{n} \u53F0\u5DF2\u58F0\u660E\u7684\u673A\u5668",
  "remote.agentWithSocket": "ssh agent\uFF1A{n} \u628A\u8EAB\u4EFD",
  "remote.noAgent": "\u6CA1\u6709\u5728\u8DD1\u7684 ssh agent\uFF1A\u5BC6\u94A5\u8981\u5728\u8FD9\u91CC\u9010\u4E2A\u58F0\u660E",
  "remote.notLoaded": "\u62FF\u4E0D\u5230\u670D\u52A1\u5668\u6E05\u5355",
  "remote.noneConfigured": "\u914D\u7F6E\u91CC\u6CA1\u58F0\u660E\u4EFB\u4F55\u8FDC\u7A0B\u673A\u5668\uFF08remote.hosts\uFF09",
  "remote.floor": "\u8FDC\u7A0B\u52A8\u4F5C\u7684\u9ED8\u8BA4\u5E95\u7EBF",
  "remote.sessionMode": "\u4EFB\u52A1\u4FDD\u6301",
  "remote.sessionModeShort": "{mode}",
  "remote.snapshot": "\u5199\u524D\u5FEB\u7167",
  "remote.sshBin": "ssh",
  "remote.connectTimeout": "\u8FDE\u63A5\u8D85\u65F6",
  "remote.auditLog": "\u843D\u76D8\u7559\u75D5",
  "remote.allowUnlisted": "\u5141\u8BB8\u6E05\u5355\u5916",
  "remote.live": "{n} \u4E2A\u5B9E\u65F6 shell",
  "remote.liveHint": "\u8FD9\u4E00\u53F0\u6B64\u523B\u6B63\u88AB\u90A3\u4E2A\u4EFB\u52A1\u5F00\u7740\uFF1A\u5230\u3010\u7EC8\u7AEF\u3011\u90A3\u4E00\u5217\u770B\u5B83",
  "remote.snapshotCount": "{n} \u4EFD\u53EF\u56DE\u9000\u7684\u62F7\u8D1D",
  "remote.snapshotCountHint": "\u53EA\u770B\u8FD9\u53F0\u673A\u5668\u7559\u4E0B\u7684\u5199\u524D\u62F7\u8D1D",
  "remote.audit": "\u770B\u7559\u75D5",
  "remote.check": "\u8FDE\u901A\u6027\u68C0\u67E5",
  "remote.reached": "\u7B54\u4E86",
  "remote.unreached": "\u6CA1\u7B54",
  "remote.noTmux": "\u65E0 tmux",
  "remote.snapshotsOf": "{host} \u7684\u5199\u524D\u62F7\u8D1D",
  "remote.snapshotsAll": "\u5168\u90E8\u5199\u524D\u62F7\u8D1D",
  "remote.noSnapshots": "\u8FD8\u6CA1\u6709\u7559\u4E0B\u53EF\u56DE\u9000\u7684\u62F7\u8D1D",
  "remote.restoreable": "\u53EF\u8FD8\u539F",
  "remote.notRestoreable": "\u53E5\u67C4\u4E0D\u5B8C\u6574",
  "remote.restore": "\u8FD8\u539F",
  "remote.restoreHint": "\u628A\u8FD9\u53F0\u673A\u5668\u5199\u56DE\u90A3\u4EFD\u62F7\u8D1D\uFF1A\u8FD9\u662F\u8FD9\u4E00\u5217\u552F\u4E00\u4F1A\u52A8\u90A3\u53F0\u670D\u52A1\u5668\u7684\u6309\u94AE",
  "remote.confirmRestore": "\u786E\u8BA4\u8FD8\u539F {host} \xB7 {hash}",
  "remote.restored": "\u5DF2\u628A {host} \u8FD8\u539F\u5230\u62F7\u8D1D {hash}",
  "remote.restoreNeeds": "\u3002\u8981\u653E\u884C\u5B83\uFF0C\u9700\u8981\u4E00\u6761 {action} \xB7 {host}:* \u7684\u6279\u51C6",
  "remote.add": "\u6DFB\u52A0\u670D\u52A1\u5668",
  "remote.newHost": "\u58F0\u660E\u4E00\u53F0\u65B0\u673A\u5668",
  "remote.editHost": "\u7F16\u8F91 {alias}",
  "remote.editHint": "\u6539\u8FD9\u53F0\u673A\u5668\u7684\u58F0\u660E",
  "remote.deleteHint": "\u4ECE\u914D\u7F6E\u91CC\u5220\u9664\u8FD9\u53F0\u673A\u5668\uFF08\u8981\u6309\u4E24\u4E0B\uFF09",
  "remote.alias": "\u522B\u540D",
  "remote.aliasLocked": "\u522B\u540D\u662F\u6743\u9650\u89C4\u5219\u548C\u5BA1\u8BA1\u884C\u8BA4\u7684\u540D\u5B57\uFF0C\u4E0D\u80FD\u6539 \u2014 \u8981\u6539\u540D\u5C31\u5220\u4E86\u91CD\u5EFA",
  "remote.aliasRequired": "\u522B\u540D\u4E0D\u80FD\u4E3A\u7A7A",
  "remote.address": "\u5730\u5740",
  "remote.addressHint": "\u7559\u7A7A\u5C31\u628A\u522B\u540D\u4EA4\u7ED9 ssh\uFF0C\u7528\u5B83\u89E3\u6790 ~/.ssh/config",
  "remote.user": "\u7528\u6237",
  "remote.port": "\u7AEF\u53E3",
  "remote.env": "\u73AF\u5883",
  "remote.envHint": "prod / staging / lab \u2014 \u786E\u8BA4\u5F39\u7A97\u91CC\u6700\u91CD\u7684\u4E00\u4E2A\u8BCD",
  "remote.desc": "\u8BF4\u660E",
  "remote.descPlaceholder": "\u8FD9\u53F0\u673A\u5668\u662F\u5E72\u4EC0\u4E48\u7684",
  "remote.key": "\u5BC6\u94A5\u8DEF\u5F84",
  "remote.keyHint": "\u901A\u5E38\u7559\u7A7A\uFF1Assh \u81EA\u5DF1\u4F1A\u4ECE ~/.ssh/config \u6216 agent \u91CC\u6311",
  "remote.passphrase": "\u5BC6\u94A5\u5BC6\u7801",
  "remote.keepPassphrase": "\u7559\u7A7A = \u4FDD\u7559\u5DF2\u5B58\u7684",
  "remote.clearPassphrase": "\u6E05\u9664\u5DF2\u5B58\u7684\u5BC6\u7801",
  "remote.saved": "\u5DF2\u4FDD\u5B58\u5230 {path}",
  "remote.deleted": "\u5DF2\u5220\u9664 {alias}\uFF08{path}\uFF09",
  "remote.saveNote": "\u5199\u5165\u672C\u7A0B\u5E8F\u6301\u6709\u7684\u5168\u5C40\u914D\u7F6E\u6587\u4EF6\uFF1B\u9875\u9762\u548C\u8FDE\u901A\u6027\u68C0\u67E5\u7ACB\u523B\u53CD\u6620\u65B0\u6E05\u5355\uFF0C\u6743\u9650\u95E8\u8981\u5230\u91CD\u542F\u540E\u624D\u6309\u65B0\u6E05\u5355\u5224\u65AD",
  "audit.onlyHost": "\u53EA\u770B {host}",
  "audit.allHosts": "\u770B\u6240\u6709\u673A\u5668",
  "common.yes": "\u662F",
  "common.no": "\u5426",
  "vcs.notGit": "\u5F53\u524D\u9879\u76EE\u4E0D\u662F Git \u4ED3\u5E93",
  "vcs.status": "\u53D8\u66F4",
  "vcs.diff": "\u5DEE\u5F02",
  "vcs.log": "\u63D0\u4EA4\u5386\u53F2",
  "vcs.snapshot": "\u521B\u5EFA\u5FEB\u7167",
  "vcs.snapshotLabel": "\u5FEB\u7167\u6807\u7B7E",
  "vcs.snapshotDone": "\u5FEB\u7167 {hash}",
  "vcs.clean": "\u5DE5\u4F5C\u533A\u5E72\u51C0",
  "vcs.undo": "\u64A4\u9500\u4E0A\u4E00\u8F6E",
  "vcs.redo": "\u91CD\u505A",
  "vcs.force": "\u5F3A\u5236\u6267\u884C",
  "vcs.forceHint": "\u6587\u4EF6\u5728\u522B\u5904\u88AB\u6539\u8FC7\uFF1B\u786E\u8BA4\u8981\u5F3A\u5236{action}\uFF1F",
  "vcs.noChanges": "\u6CA1\u6709\u53D8\u66F4",
  "vcs.staged": "\u5DF2\u6682\u5B58",
  "settings.title": "\u8BBE\u7F6E",
  "settings.theme": "\u4E3B\u9898",
  "settings.light": "\u6D45\u8272",
  "settings.dark": "\u6DF1\u8272",
  // 中文叫「护眼」，英文保留编辑器里的原名 Monokai。
  "settings.monokai": "\u62A4\u773C",
  "settings.beige": "\u7C73\u8272",
  "settings.language": "\u8BED\u8A00",
  "settings.sound": "\u5B8C\u6210\u63D0\u793A\u97F3",
  "settings.splash": "\u5F00\u5C4F\u52A8\u753B",
  "settings.on": "\u5F00",
  "settings.off": "\u5173",
  "settings.checkUpdate": "\u68C0\u67E5\u7248\u672C",
  "settings.updateChecking": "\u6B63\u5728\u68C0\u67E5\u2026",
  "settings.updateLatest": "\u5DF2\u662F\u6700\u65B0\u7248\u672C",
  "settings.updateFound": "\u53D1\u73B0\u65B0\u7248\u672C",
  "settings.updateNow": "\u4E00\u952E\u66F4\u65B0",
  "settings.updateInstalling": "\u6B63\u5728\u4E0B\u8F7D\u5E76\u5B89\u88C5\u2026",
  "settings.updateDone": "\u66F4\u65B0\u5DF2\u5B89\u88C5\uFF0C\u91CD\u542F\u540E\u751F\u6548",
  "settings.updateRestart": "\u91CD\u542F\u5E94\u7528",
  "settings.updateRestartServer": "\u8BF7\u91CD\u542F copher \u670D\u52A1\u4EE5\u5B8C\u6210\u66F4\u65B0",
  "settings.updateFailed": "\u66F4\u65B0\u5931\u8D25",
  "settings.usageToday": "\u4ECA\u65E5 Tokens",
  "settings.usageInput": "\u8F93\u5165",
  "settings.usageOutput": "\u8F93\u51FA",
  "settings.usageCache": "\u7F13\u5B58",
  "settings.usageTotal": "\u603B\u8BA1",
  "settings.usageLoading": "\u7EDF\u8BA1\u4E2D\u2026",
  "nav.welcome": "\u6B22\u8FCE",
  "welcome.greeting": "\u6B22\u8FCE\u4F7F\u7528 Copher",
  "welcome.tagline": "Copher brings AI power, Empowering you.",
  "splash.skip": "\u70B9\u51FB\u8DF3\u8FC7",
  "splash.tagline": "Copher \u5C06AI\u4E4B\u529B\uFF0C\u8D4B\u80FD\u4E8E\u4F60\u3002",
  "common.copy": "\u590D\u5236",
  "common.copied": "\u5DF2\u590D\u5236",
  "common.quote": "\u5F15\u7528",
  "common.close": "\u5173\u95ED",
  "common.cancel": "\u53D6\u6D88",
  "common.save": "\u4FDD\u5B58",
  "common.delete": "\u5220\u9664",
  "common.edit": "\u7F16\u8F91",
  "common.expand": "\u5C55\u5F00",
  "common.collapse": "\u6536\u8D77",
  "common.workdir": "\u5DE5\u4F5C\u76EE\u5F55",
  "common.version": "\u7248\u672C",
  "common.connected": "\u5DF2\u8FDE\u63A5",
  "common.offlineHint": "\u65E0\u6CD5\u8FDE\u63A5\u670D\u52A1\uFF0C\u8BF7\u786E\u8BA4 `copher serve` \u5DF2\u542F\u52A8",
  "common.error": "\u51FA\u9519\u4E86"
};
var en = {
  "app.name": "copher",
  "app.subtitle": "coding agent server",
  "auth.title": "Connect to copher",
  "auth.body": "This server requires a token. It is stored only in this browser.",
  "auth.placeholder": "API Token",
  "auth.submit": "Enter",
  "auth.clear": "clear token",
  "auth.invalid": "invalid token, try again",
  "nav.chat": "Tasks",
  "nav.models": "Models",
  "nav.skills": "Skills",
  "nav.tools": "Tools",
  "nav.mcp": "MCP",
  "nav.jobs": "Jobs",
  "nav.audit": "Audit",
  "nav.files": "Files",
  "nav.vcs": "Git",
  "nav.terminal": "Terminal",
  "nav.changeWorkspace": "Change workspace\u2026",
  "nav.toggleSidebar": "Collapse/expand tasks",
  "session.new": "New task",
  "session.search": "Search tasks\u2026",
  "session.empty": "No tasks yet",
  "session.untitled": "Untitled task",
  "session.awaiting": "Waiting for you",
  "session.rename": "Rename",
  "session.delete": "Delete",
  "session.fork": "Fork task",
  "session.forkFrom": "Branch from here",
  "session.confirmDelete": "Delete this task? This cannot be undone.",
  "session.deleted": "Task deleted",
  "session.deleteGroup": "Delete all tasks in this group",
  "session.confirmDeleteGroup": "Delete all {n} tasks in \u201C{label}\u201D? This cannot be undone.",
  "session.groupDeleted": "Deleted {n} tasks",
  "session.pin": "Pin",
  "session.unpin": "Unpin",
  "session.pinned": "Pinned",
  "session.archive": "Archive",
  "session.unarchive": "Unarchive",
  "session.archived": "Archived",
  "chat.greeting": "What can I do for you?",
  "status.idle": "idle",
  "status.running": "running",
  "status.waiting": "waiting",
  "status.error": "error",
  "composer.placeholder": "Ask copher to do something\u2026 (Enter to send, Shift+Enter for newline)",
  "composer.placeholderRunning": "Turn in progress \u2014 queue it or steer",
  "composer.send": "Send",
  "composer.queue": "Queue",
  "composer.steer": "Steer",
  "composer.interrupt": "Interrupt",
  "composer.wait": "Wait",
  "composer.steerPending": "steer pending: {n}",
  "composer.queuedCount": "queued: {n}",
  "composer.steerHint": "Handed to the running turn; read at the next step boundary",
  "composer.queueHint": "Waits behind the current turn; each starts its own turn",
  "composer.steerForce": "Now",
  "composer.steerForceHint": "Interrupt the blocking step and adopt this steer immediately (skip the force window); the turn keeps going",
  "composer.pendingToggle": "Pending messages",
  "composer.cancelQueued": "Cancel this queued message",
  "composer.attach": "Attach (paste or drop files too)",
  "composer.dropHint": "Drop to attach",
  "composer.attachmentText": "Text",
  "composer.attachmentImage": "Image",
  "composer.attachmentFile": "File path",
  "composer.removeAttachment": "Remove",
  "composer.mode": "Permission mode",
  "composer.model": "Model",
  "composer.agent": "Agent",
  "composer.pickModel": "Pick a model first",
  "composer.noModel": "No model available \u2014 add a real one on the Models page",
  "composer.foreignWorkspace": "This task belongs to another workspace; your message goes to its own directory",
  "composer.skills": "Skills",
  "composer.skillsKeys": "\u2191\u2193 pick \xB7 Enter/Tab insert \xB7 Esc close",
  "composer.skillNoMatch": "No skill matches that id \u2014 reload the Skills page after installing one",
  "composer.mentionHint": "Typing @ picks a skill explicitly: it loads for this turn instead of waiting for the model to choose",
  "composer.quoteOf": "Quoting {name}",
  "composer.removeQuote": "Remove quote",
  "composer.quoteTruncated": "\u2026 (quote truncated)",
  "mode.default": "default",
  "mode.acceptEdits": "accept edits",
  "mode.plan": "plan",
  "mode.bypassPermissions": "bypass",
  "usage.input": "in",
  "usage.output": "out",
  "usage.cache": "cache",
  "usage.cost": "cost",
  "usage.context": "context",
  "usage.compacting": "compacting\u2026",
  "steer.forced": "steer adopted by force (waited {waited})",
  "steer.forcedPlain": "steer adopted by force",
  "usage.compacted": "compacted {n} messages",
  "usage.compactFold": "folding {n} messages",
  "usage.compactSummary": "summary {n} tokens",
  "usage.window": "window {used} / {max}",
  "turn.duration": "{ms}ms",
  "turn.cancelled": "Task cancelled",
  "process.messages": "{n} messages",
  "process.tools": "{n} tool calls",
  "process.moreLines": "\u2026 {n} more lines (click to open the full chain)",
  "chain.title": "Turn detail",
  "chain.tabAnswer": "Answer",
  "chain.noAnswer": "No answer for this turn yet",
  "chain.noProcess": "No process for this turn yet",
  "chain.tabSystem": "System",
  "chain.noSystem": "No system messages for this turn",
  "chain.systemShort": "sys",
  "chain.export": "Export as Markdown",
  "chain.exported": "Exported \xB7 {name}",
  "chain.open": "Thoughts and tool chain for this turn",
  "notice.verify": "verification requested",
  "notice.review": "review did not pass",
  "notice.reviewPass": "review passed",
  "notice.system": "system notice",
  "notice.cancelled": "Stopped by user",
  "notify.done": "a turn has finished",
  "notify.failed": "a turn failed",
  "reasoning.title": "Thinking",
  "run.waiting": "waiting for the model",
  "run.reviewing": "the review agent is checking this turn's changes",
  "run.thinking": "thinking",
  "run.generating": "writing the answer",
  "run.tool": "running {tool}",
  "run.args": "writing {tool} arguments",
  "run.approval": "waiting for your approval",
  "run.parallel": "{n} in parallel \xB7 {m} running",
  "run.parallelQueued": "{n} in parallel \xB7 {m} running \xB7 {q} queued",
  "run.queued": "queued: {tool}",
  "run.childApproval": "{agent} is waiting for your approval",
  "run.childQuestion": "{agent} is waiting for your answer",
  "agents.header": "{n} Agents ({m} running)\u2026",
  "agents.more": "+{n} more \xB7 {m} running",
  "agents.expand": "click to expand delegated agents",
  "agents.collapse": "click to collapse",
  "agents.working": "working\u2026",
  "agents.waitApproval": "waiting for your approval",
  "agents.waitQuestion": "waiting for your answer",
  "agents.gotoAnswer": "open that subagent task to answer it",
  "agents.done": "finished",
  "preview.title": "File preview",
  "preview.openExternal": "Open in system browser",
  "preview.copyText": "Copy text",
  "preview.downloadStarted": "Download started \xB7 {name}",
  "preview.noFile": "No file to preview",
  "preview.openInPanel": "Preview in the panel",
  "preview.showTree": "Show in directory tree",
  "preview.upDir": "Back to parent directory",
  "preview.imageFailed": "this image could not be fetched",
  "preview.written": "just written",
  "preview.download": "Download",
  "preview.fullscreen": "Fullscreen",
  "preview.exitFullscreen": "Exit fullscreen",
  "preview.slide": "Slide {n}",
  "preview.emptySlide": "(no text on this slide)",
  "tool.input": "Input",
  "tool.output": "Output",
  "tool.error": "Error",
  "tool.running": "running",
  "tool.queued": "queued",
  "tool.kill": "End this call",
  "tool.killSent": "Stop sent \u2014 this call is ending",
  "tool.killGone": "That call had already finished",
  "tool.done": "done",
  "tool.streaming": "writing args",
  "tool.errorState": "failed",
  "subagent.title": "Subagent {agent}",
  "task.title": "Tasks",
  "task.blocked": "waiting on {n}",
  "todo.title": "Todo",
  "permission.title": "Approval needed",
  "permission.once": "Allow once",
  "permission.always": "Always allow",
  "permission.reject": "Reject",
  "permission.resources": "Resources",
  "permission.pending": "{n} pending",
  "form.submit": "Submit",
  "form.cancel": "Cancel",
  "form.skip": "Skip",
  "panel.close": "Close",
  "panel.loading": "Loading\u2026",
  "panel.retry": "Retry",
  "panel.empty": "Nothing here",
  "panel.filter": "Filter\u2026",
  "panel.skills.builtin": "Bundled",
  "models.ref": "Reference",
  "models.context": "Context",
  "models.maxOutput": "Max output",
  "models.reasoning": "reasoning",
  "models.vision": "vision",
  "models.free": "free",
  "models.inCost": "in $/M",
  "models.outCost": "out $/M",
  "models.setDefault": "Use in this task",
  "models.inUse": "in use",
  "models.inUseHint": "This is the model the current task uses",
  "models.new": "Add a model",
  "models.provider": "Provider",
  "models.baseURL": "Base URL",
  "models.apiKey": "API key",
  "models.modelID": "Model ID",
  "models.add": "Add",
  "models.delete": "Delete model",
  "models.deleteHint": "Only entries in the global config file are removed; a model from a .jsonc, a project config or the environment has to be deleted by hand",
  "models.optional": "optional",
  "models.globalHint": "Written to ~/.config/copher/copher.json \u2014 the same file /connect uses; the key is sealed before it is saved",
  "models.added": "Model added",
  "models.deleted": "Model deleted",
  "models.edited": "Model updated",
  "models.edit": "Edit model",
  "models.editHint": "Only entries in the global config can be edited here; models from .jsonc, project config or environment variables must be edited manually",
  "models.defaultLocked": "The default model cannot be deleted",
  "skills.name": "Name",
  "skills.description": "Description",
  "tools.name": "Tool",
  "tools.mutating": "mutating",
  "mcp.name": "Server",
  "mcp.status": "Status",
  "mcp.tools": "tools",
  "mcp.hint": "For MCP auth use the CLI: copher mcp auth <server>",
  "jobs.new": "New job",
  "jobs.cron": "Cron expression",
  "jobs.prompt": "Prompt",
  "jobs.session": "Target task (blank starts a new one)",
  "jobs.enabled": "Enabled",
  "jobs.run": "Run now",
  "jobs.next": "Next run",
  "jobs.last": "Last",
  "jobs.result": "Result",
  "jobs.save": "Save",
  "jobs.add": "Add",
  "jobs.delete": "Delete",
  "jobs.empty": "No scheduled jobs in any workspace",
  "jobs.emptyCurrent": "No scheduled jobs in this workspace",
  "jobs.workspace": "Workspace",
  "jobs.scopeCurrent": "This key only reaches this workspace's jobs",
  "jobs.catchUp": "Catch-up",
  "jobs.maxMissed": "Max missed",
  "jobs.fixedAtCreate": "Target task, agent, mode and model are fixed at creation",
  "jobs.createdByAgent": "The task created a scheduled job",
  "jobs.updatedByAgent": "The task updated a scheduled job",
  "jobs.removedByAgent": "The task deleted a scheduled job",
  "audit.action": "Action",
  "audit.decision": "Decision",
  "audit.origin": "Origin",
  "audit.session": "Task",
  "audit.time": "Time",
  "audit.clear": "Clear history",
  "audit.clearDays": "Keep last (days)",
  "audit.clearDaysHint": "Deletes rows older than this many days; 0 deletes everything",
  "audit.confirmAll": "Click again to delete all",
  "audit.noneDeleted": "No rows older than {n} days",
  "audit.cleared": "cleared {n} rows",
  "files.title": "Project files",
  "files.refresh": "Refresh",
  "files.empty": "Empty directory",
  "files.up": "Up",
  "files.binary": "Binary file, no preview",
  "files.truncated": "Large file \u2014 showing first {n} lines",
  "files.copyPath": "Copy path",
  "tree.title": "Directory tree",
  "tree.hint": "Left-click expands/collapses folders / previews files; right-click reveals in the local file manager",
  "tree.openExternal": "Open with the system default app",
  "flow.title": "Execution pipeline",
  "flow.empty": "No task list in this session yet \u2014 ask copher to lay out a plan and there will be something to watch",
  "flow.hint": "A read-only layer: tasks run exactly as before, and closing this panel changes nothing",
  "flow.running": "running",
  "flow.idle": "nothing running now",
  "flow.onIt": "on it",
  "flow.delegated": "Delegated agents",
  "flow.flat": "flat",
  "flow.tilt": "tilted",
  "flow.full": "View this graph full screen",
  "flow.exitFull": "Exit full screen",
  "terminal.new": "New terminal",
  "terminal.kill": "Close this terminal",
  "terminal.unavailable": "This server does not expose browser terminals \u2014 only the desktop shell passes -terminals",
  "terminal.dropped": "{n} bytes of output were dropped while disconnected",
  "terminal.exited": "process exited",
  "terminal.gone": "connection lost",
  "terminal.reload": "Re-list terminals",
  "terminal.fromSession": "task",
  "terminal.refused": "Could not attach: watching another task's remote shell needs an approval for that host, or this server does not expose terminals at all",
  "terminal.watching": "This is a live task on {host}, opened by {owner}. Keystrokes typed here would not be asked about by the permission engine, so this view is read-only.",
  "terminal.take": "Take the keyboard",
  "terminal.takeHint": "Interrupts that task's turn first, then hands the keystrokes to this page",
  "terminal.handBack": "Hand it back",
  "terminal.filtered": "filtered",
  "terminal.filteredHint": "OSC and device-response sequences from the far side were removed (colour, cursor movement and erasure kept)",
  "terminal.section": "Terminal",
  "terminal.id": "terminal {id}",
  "terminal.range": "bytes {from}\u2013{to}",
  "terminal.openIn": "Open in terminal",
  "terminal.joined": "terminal {id}",
  "terminal.tmuxHint": "The far machine holds this shell in tmux session {session}: closing this page does not kill it, and you can attach yourself",
  "host.local": "this machine",
  "host.localHint": "A program on this machine, not a remote server",
  "host.state": "process state: {state}",
  "host.keptAlive": "held open by tmux session {session} on the far machine",
  "host.keepaliveMode": "shells on this machine are held open with tmux",
  "host.driveAgent": "the task holds the keyboard (through the permission engine)",
  "host.driveAgentShort": "agent",
  "host.drivePage": "you took the keyboard: the agent's keystrokes are refused",
  "host.drivePageShort": "you",
  "nav.remote": "Servers",
  "remote.hostCount": "{n} declared machines",
  "remote.agentWithSocket": "ssh agent: {n} identities",
  "remote.noAgent": "no ssh agent running: keys have to be named here one by one",
  "remote.notLoaded": "The server inventory could not be read",
  "remote.noneConfigured": "No remote machines are declared (remote.hosts)",
  "remote.floor": "Default floor for remote actions",
  "remote.sessionMode": "shell kept by",
  "remote.sessionModeShort": "{mode}",
  "remote.snapshot": "pre-write snapshot",
  "remote.sshBin": "ssh",
  "remote.connectTimeout": "connect timeout",
  "remote.auditLog": "on-disk trail",
  "remote.allowUnlisted": "allow unlisted",
  "remote.live": "{n} live shells",
  "remote.liveHint": "This machine has a shell open right now, driven by that task \u2014 see the terminal column",
  "remote.snapshotCount": "{n} restorable copies",
  "remote.snapshotCountHint": "Only the copies this machine left behind",
  "remote.audit": "trail",
  "remote.check": "Reachability check",
  "remote.reached": "answered",
  "remote.unreached": "did not answer",
  "remote.noTmux": "no tmux",
  "remote.snapshotsOf": "Copies taken on {host}",
  "remote.snapshotsAll": "All copies",
  "remote.noSnapshots": "No restorable copy yet",
  "remote.restoreable": "restorable",
  "remote.notRestoreable": "incomplete handle",
  "remote.restore": "Restore",
  "remote.restoreHint": "Writes that machine back to the copy \u2014 the only button in this column that touches the server",
  "remote.confirmRestore": "Confirm restore {host} \xB7 {hash}",
  "remote.restored": "restored {host} to copy {hash}",
  "remote.restoreNeeds": ". To allow it, an approval for {action} \xB7 {host}:* is needed",
  "remote.add": "Add server",
  "remote.newHost": "Declare a new machine",
  "remote.editHost": "Edit {alias}",
  "remote.editHint": "Change what this machine declares",
  "remote.deleteHint": "Remove this machine from the config (press twice)",
  "remote.alias": "Alias",
  "remote.aliasLocked": "The alias is the name permission rules and audit rows recognize \u2014 it cannot change; delete and re-add to rename",
  "remote.aliasRequired": "The alias cannot be empty",
  "remote.address": "Address",
  "remote.addressHint": "Leave empty to hand the alias to ssh and let it resolve ~/.ssh/config",
  "remote.user": "User",
  "remote.port": "Port",
  "remote.env": "Environment",
  "remote.envHint": "prod / staging / lab \u2014 the single most load-bearing word in the confirmation dialog",
  "remote.desc": "Description",
  "remote.descPlaceholder": "What this machine is for",
  "remote.key": "Key path",
  "remote.keyHint": "Usually leave it empty: ssh picks the key from ~/.ssh/config or the agent",
  "remote.passphrase": "Key passphrase",
  "remote.keepPassphrase": "empty = keep the stored one",
  "remote.clearPassphrase": "Clear the stored passphrase",
  "remote.saved": "Saved to {path}",
  "remote.deleted": "Removed {alias} ({path})",
  "remote.saveNote": "This writes the global config file the program owns; the page and the reachability check reflect it at once, while the permission gate judges against the new list only after a restart",
  "audit.onlyHost": "only {host}",
  "audit.allHosts": "all machines",
  "common.yes": "yes",
  "common.no": "no",
  "vcs.notGit": "Not a git repository",
  "vcs.status": "Changes",
  "vcs.diff": "Diff",
  "vcs.log": "History",
  "vcs.snapshot": "Snapshot",
  "vcs.snapshotLabel": "Snapshot label",
  "vcs.snapshotDone": "snapshot {hash}",
  "vcs.clean": "Working tree clean",
  "vcs.undo": "Undo last turn",
  "vcs.redo": "Redo",
  "vcs.force": "Force",
  "vcs.forceHint": "Files changed outside the journal. Force {action} anyway?",
  "vcs.noChanges": "No changes",
  "vcs.staged": "staged",
  "settings.title": "Settings",
  "settings.theme": "Theme",
  "settings.light": "Light",
  "settings.dark": "Dark",
  "settings.monokai": "Monokai",
  "settings.beige": "Beige",
  "settings.language": "Language",
  "settings.sound": "Completion sound",
  "settings.splash": "Splash animation",
  "settings.on": "on",
  "settings.off": "off",
  "settings.checkUpdate": "Check for updates",
  "settings.updateChecking": "Checking\u2026",
  "settings.updateLatest": "Up to date",
  "settings.updateFound": "New version available",
  "settings.updateNow": "Update now",
  "settings.updateInstalling": "Downloading and installing\u2026",
  "settings.updateDone": "Installed. Restart to apply.",
  "settings.updateRestart": "Restart app",
  "settings.updateRestartServer": "Restart the copher server to finish updating",
  "settings.updateFailed": "Update failed",
  "settings.usageToday": "Today's Tokens",
  "settings.usageInput": "Input",
  "settings.usageOutput": "Output",
  "settings.usageCache": "Cache",
  "settings.usageTotal": "Total",
  "settings.usageLoading": "Loading\u2026",
  "nav.welcome": "Welcome",
  "welcome.greeting": "Welcome to Copher",
  "welcome.tagline": "Copher brings AI power, Empowering you.",
  "splash.skip": "Click to skip",
  "splash.tagline": "Copher brings AI power, Empowering you.",
  "common.copy": "Copy",
  "common.copied": "Copied",
  "common.quote": "Quote",
  "common.close": "Close",
  "common.cancel": "Cancel",
  "common.save": "Save",
  "common.delete": "Delete",
  "common.edit": "Edit",
  "common.expand": "Expand",
  "common.collapse": "Collapse",
  "common.workdir": "Workdir",
  "common.version": "Version",
  "common.connected": "Connected",
  "common.offlineHint": "Cannot reach the server \u2014 is `copher serve` running?",
  "common.error": "Something went wrong"
};
var dictionaries = { zh, en };
function detectLang() {
  if (typeof localStorage !== "undefined") {
    const saved = localStorage.getItem(LANG_KEY);
    if (saved === "zh" || saved === "en") return saved;
  }
  if (typeof navigator !== "undefined" && navigator.language && navigator.language.startsWith("zh")) return "zh";
  return "en";
}
function translate(lang, key, vars) {
  const table = dictionaries[lang] || zh;
  let out = table[key] ?? zh[key] ?? key;
  if (vars) {
    for (const [k, v] of Object.entries(vars)) out = out.replaceAll(`{${k}}`, String(v));
  }
  return out;
}

// src/lib/format.ts
function fmtDur(ms) {
  if (!Number.isFinite(ms) || ms <= 0) return "";
  return ms < 1e3 ? `${ms}ms` : `${(ms / 1e3).toFixed(1)}s`;
}
function extOf(p) {
  const base = p.split("/").pop() || "";
  const i = base.lastIndexOf(".");
  return i > 0 ? base.slice(i + 1).toLowerCase() : "";
}

// src/lib/filekind.ts
var IMAGE_EXT = ["png", "jpg", "jpeg", "gif", "webp", "svg", "avif"];
var AUDIO_EXT = ["mp3", "wav", "ogg", "oga", "opus", "flac"];
var VIDEO_EXT = ["mp4", "webm", "mov", "m4v", "ogv"];
var AUTO_PREVIEW_EXT = [
  "md",
  "mdx",
  "txt",
  "log",
  "html",
  "htm",
  "pdf",
  "docx",
  "xlsx",
  "xls",
  "csv",
  "pptx",
  ...IMAGE_EXT,
  ...AUDIO_EXT,
  ...VIDEO_EXT
];
function autoPreviewable(path) {
  return AUTO_PREVIEW_EXT.includes(extOf(path));
}

// src/lib/desktop.ts
function invoke() {
  const tauri = window.__TAURI__;
  return typeof tauri?.core?.invoke === "function" ? tauri.core.invoke : null;
}
var permission = null;
function granted(call) {
  if (permission === null) {
    permission = (async () => {
      try {
        if (await call("plugin:notification|is_permission_granted")) return true;
        return await call("plugin:notification|request_permission") === "granted";
      } catch {
        return false;
      }
    })();
  }
  return permission;
}
async function notify(title, body) {
  const call = invoke();
  if (!call) return;
  try {
    if (!await granted(call)) return;
    await call("plugin:notification|notify", { options: { title, body } });
  } catch {
  }
}

// src/lib/remote.ts
function fetchRemoteHosts() {
  return api("/api/remote/hosts");
}

// src/store/useStore.ts
var asTheme = (v) => v === "dark" || v === "monokai" || v === "beige" ? v : "light";
function inflightList(feed) {
  return Object.entries(feed.inflight || {}).map(([callID, c]) => ({ callID, ...c }));
}
function touch(map, callID, value) {
  const rest = {};
  for (const k of Object.keys(map)) if (k !== callID) rest[k] = map[k];
  rest[callID] = value;
  return rest;
}
var blankDraft = { agent: "", model: "", mode: "default", location: "" };
var es = null;
var pending = [];
var rafId = 0;
var batchTimer = 0;
var esRetryTimer = null;
var subscribedID = null;
var frags = /* @__PURE__ */ new Map();
var SMOOTH_CHUNK = 48;
var busyTimer = null;
var busyEvery = 0;
var busyPollEvery = 4e3;
var idlePollEvery = 6e3;
function isBusy(s) {
  return s.status === "running" || s.status === "waiting";
}
var MD_WRITE_TOOLS = ["write", "edit", "multi_edit"];
function rawPathOf(rawInput) {
  if (!rawInput) return null;
  const m = /"path"\s*:\s*"((?:[^"\\]|\\.)*)"/.exec(rawInput);
  if (!m) return null;
  try {
    return JSON.parse(`"${m[1]}"`);
  } catch {
    return m[1];
  }
}
function previewWritePath(tool) {
  if (!MD_WRITE_TOOLS.includes(tool.name)) return null;
  const p = typeof tool.input?.path === "string" ? tool.input.path : rawPathOf(tool.rawInput);
  return p && autoPreviewable(p) ? p : null;
}
var previewedCalls = /* @__PURE__ */ new Set();
var remoteFetching = false;
var THEMED = "copher_theme";
var SOUND_KEY = "copher_sound";
var SPLASH_KEY = "copher_splash";
var SIDEBAR_KEY = "copher_sidebar";
var COLLAPSED_KEY = "copher_collapsed_projects";
function readJSON(key, fallback) {
  if (typeof localStorage === "undefined") return fallback;
  const raw = localStorage.getItem(key);
  if (!raw) return fallback;
  try {
    return JSON.parse(raw);
  } catch {
    return fallback;
  }
}
function agentList(raw) {
  const entries = Array.isArray(raw) ? raw.map((a) => [String(a.name), a]) : Object.entries(raw || {});
  return entries.filter(([, v]) => v.mode !== "internal").map(([name, v]) => ({ ...v, name })).sort((a, b) => a.name.localeCompare(b.name));
}
var audioCtx = null;
function audio() {
  if (audioCtx) return audioCtx;
  try {
    const Ctor = window.AudioContext || window.webkitAudioContext;
    if (!Ctor) return null;
    audioCtx = new Ctor();
  } catch {
    audioCtx = null;
  }
  return audioCtx;
}
function unlockAudio() {
  window.removeEventListener("pointerdown", unlockAudio);
  window.removeEventListener("keydown", unlockAudio);
  const ctx = audio();
  if (ctx && ctx.state !== "running") void ctx.resume();
}
function beep() {
  try {
    const ctx = audio();
    if (!ctx) return;
    if (ctx.state === "suspended") void ctx.resume();
    const osc = ctx.createOscillator();
    const gain = ctx.createGain();
    osc.type = "sine";
    osc.frequency.value = 660;
    gain.gain.setValueAtTime(1e-4, ctx.currentTime);
    gain.gain.exponentialRampToValueAtTime(0.08, ctx.currentTime + 0.02);
    gain.gain.exponentialRampToValueAtTime(1e-4, ctx.currentTime + 0.35);
    osc.connect(gain).connect(ctx.destination);
    osc.start();
    osc.stop(ctx.currentTime + 0.36);
    osc.onended = () => {
      osc.disconnect();
      gain.disconnect();
    };
  } catch {
  }
}
function cueTurnEnd(sound, failed, t) {
  if (sound) beep();
  void notify("Copher", t(failed ? "notify.failed" : "notify.done"));
}
var useStore2 = create((set, get) => {
  function applyBatch() {
    rafId = 0;
    if (batchTimer) {
      clearTimeout(batchTimer);
      batchTimer = 0;
    }
    const batch = pending;
    pending = [];
    if (!batch.length && !frags.size) return;
    const st = get();
    let messages = st.messages;
    const patch = {};
    let tasks = st.tasks;
    let permissions = st.permissions;
    let forms = st.forms;
    let inbox = st.inbox;
    let subagents = st.subagents;
    let compaction = st.compaction;
    let sessions = st.sessions;
    let current = st.current;
    let lastSeq = st.lastSeq;
    let jobsRev = st.jobsRev;
    let autoPreview = null;
    const notices = [];
    for (const ev of batch) {
      const d = ev.data || {};
      if (typeof ev.seq === "number" && ev.seq > lastSeq) lastSeq = ev.seq;
      switch (ev.type) {
        case "message.part.delta": {
          if (typeof d.delta === "string" && d.partID && d.messageID && d.delta) {
            const queued = frags.get(d.partID);
            if (queued) {
              queued.messageID = d.messageID;
              queued.rest += d.delta;
              break;
            }
            if (d.delta.length > SMOOTH_CHUNK) {
              const field = d.field === "reasoning" ? "reasoning" : "text";
              messages = reduceEvent(messages, { ...ev, data: { ...d, delta: d.delta.slice(0, SMOOTH_CHUNK) } });
              frags.set(d.partID, { messageID: d.messageID, field, rest: d.delta.slice(SMOOTH_CHUNK) });
              break;
            }
          }
          messages = reduceEvent(messages, ev);
          break;
        }
        case "message.updated": {
          const snap = d;
          if (frags.size && snap && Array.isArray(snap.parts)) {
            for (const p of snap.parts) {
              if (!p || !p.id || !frags.has(p.id)) continue;
              if ((p.type === "text" || p.type === "reasoning") && p.state === "streaming") {
                const full = p.text || "";
                const shown = Math.min((messages.find((m) => m.id === snap.id)?.parts?.find((q) => q && q.id === p.id)?.text || "").length, full.length);
                p.text = full.slice(0, shown);
                frags.set(p.id, { messageID: snap.id, field: p.type, rest: full.slice(shown) });
              } else {
                frags.delete(p.id);
              }
            }
          }
          messages = reduceEvent(messages, ev);
          break;
        }
        case "tool.delta": {
          messages = reduceEvent(messages, ev);
          if (d.state === "done" && d.messageID && d.partID) {
            const msg = messages.find((m) => m.id === d.messageID);
            const part = (msg?.parts || []).find((p) => p && p.id === d.partID);
            const path = part?.tool ? previewWritePath(part.tool) : null;
            if (path) {
              const mark = `${d.messageID}:${d.partID}`;
              if (!previewedCalls.has(mark)) {
                previewedCalls.add(mark);
                autoPreview = path;
              }
            }
          }
          break;
        }
        case "subagent.delta": {
          const key = d.sessionID || d.rootCallID;
          if (!key) break;
          const payload = d.payload || {};
          const prev = subagents[key] || {
            agent: d.agent || "subagent",
            rootCallID: d.rootCallID || "",
            sessionID: key,
            text: "",
            trail: [],
            inflight: {}
          };
          const next = { ...prev, agent: d.agent || prev.agent, rootCallID: d.rootCallID || prev.rootCallID };
          const callID = typeof payload.callID === "string" && payload.callID ? payload.callID : "_";
          if (d.kind === "text" && typeof payload.delta === "string") {
            next.text = (prev.text + payload.delta).slice(-6e3);
          } else if (d.kind === "tool") {
            const state = typeof payload.state === "string" ? payload.state : "";
            const mine = prev.inflight[callID];
            if (state === "done" || state === "error") {
              const argCut = (mine?.args || "").replace(/\s+/g, " ").slice(0, 90);
              const toolName = payload.tool || mine?.tool || "tool";
              next.trail = [...prev.trail, `${toolName}${argCut ? " \xB7 " + argCut : ""} \xB7 ${state}`].slice(-40);
              const rest = {};
              for (const k of Object.keys(prev.inflight)) if (k !== callID) rest[k] = prev.inflight[k];
              next.inflight = rest;
            } else if (state) {
              next.inflight = touch(prev.inflight, callID, {
                tool: payload.tool || mine?.tool || "tool",
                args: mine?.args || "",
                state
              });
            } else if (typeof payload.delta === "string") {
              next.inflight = touch(prev.inflight, callID, {
                tool: mine?.tool || payload.tool || "tool",
                args: ((mine?.args || "") + payload.delta).slice(-400),
                state: mine?.state || "streaming"
              });
            }
          } else if (d.kind === "state") {
            if (payload.state === "done" || payload.state === "idle") next.finished = true;
            next.inflight = {};
          } else if (d.kind === "waiting") {
            next.waiting = {
              kind: typeof payload.kind === "string" ? payload.kind : "wait",
              requestID: typeof payload.requestID === "string" ? payload.requestID : "",
              summary: typeof payload.summary === "string" ? payload.summary : ""
            };
          } else if (d.kind === "resumed") {
            next.waiting = void 0;
          }
          subagents = { ...subagents, [key]: next };
          break;
        }
        case "session.created":
        case "session.updated": {
          const s = d;
          if (!s || !s.id) break;
          sessions = mergeSession(sessions, s);
          if (s.id === st.currentID) current = s;
          break;
        }
        case "session.deleted": {
          const id = d.sessionID || d.id;
          sessions = sessions.filter((s) => s.id !== id);
          if (id === st.currentID) {
            patch.currentID = null;
            patch.messages = [];
            closeStream();
          }
          break;
        }
        case "permission.requested": {
          const p = d;
          if (p && p.id && !permissions.some((x) => x.id === p.id)) permissions = [...permissions, p];
          break;
        }
        case "permission.replied": {
          permissions = permissions.filter((p) => p.id !== d.requestID && p.id !== d.id);
          break;
        }
        case "form.created": {
          const f = d;
          if (f && f.id && !forms.some((x) => x.id === f.id)) forms = [...forms, f];
          break;
        }
        case "form.replied": {
          forms = forms.filter((f) => f.id !== d.formID && f.id !== d.id);
          break;
        }
        case "task.updated": {
          const t = d.task;
          if (t && t.id) tasks = upsertTask(tasks, t);
          break;
        }
        case "job.updated": {
          jobsRev++;
          const j = d.job || {};
          const verb = d.action === "delete" ? get().t("jobs.removedByAgent") : d.action === "update" ? get().t("jobs.updatedByAgent") : get().t("jobs.createdByAgent");
          notices.push({ level: "info", text: `${verb} \xB7 ${j.cron || ""}${j.prompt ? ` \xB7 ${j.prompt}` : ""}` });
          break;
        }
        case "inbox.enqueued":
        case "inbox.steered": {
          if (d.cancelled) {
            inbox = inbox.filter((x) => x.promptID !== d.promptID);
            break;
          }
          const p = d.prompt || {};
          const item = { promptID: d.promptID || p.id || "", text: p.text || "", delivery: ev.type === "inbox.steered" ? "steer" : p.delivery || "queue" };
          if (item.promptID && !inbox.some((x) => x.promptID === item.promptID)) inbox = [...inbox, item];
          break;
        }
        case "inbox.consumed": {
          inbox = inbox.filter((x) => x.promptID !== d.promptID);
          break;
        }
        case "inbox.injected": {
          const ids = Array.isArray(d.promptIDs) ? d.promptIDs : [];
          const gone = new Set([...ids, d.promptID].filter(Boolean));
          if (gone.size) inbox = inbox.filter((x) => !gone.has(x.promptID));
          break;
        }
        case "steer.forced": {
          const waited = typeof d.waitedMS === "number" && d.waitedMS > 0 ? fmtDur(d.waitedMS) : "";
          notices.push({ level: "info", text: waited ? get().t("steer.forced", { waited }) : get().t("steer.forcedPlain") });
          break;
        }
        case "compaction.started": {
          compaction = { active: true, startedAt: Date.now(), messages: d.messages || 0, received: 0, last: compaction.last };
          notices.push({ level: "info", text: get().t("usage.compacting") });
          break;
        }
        case "compaction.progress": {
          if (compaction.active) {
            compaction = {
              ...compaction,
              messages: d.messages || compaction.messages,
              received: typeof d.summaryTokens === "number" ? d.summaryTokens : compaction.received
            };
          }
          break;
        }
        case "compaction.completed": {
          compaction = {
            active: false,
            last: {
              tokens: d.tokens || 0,
              contextTokens: d.contextTokens || 0,
              window: d.window || 0,
              summaryOf: d.summaryOf || 0
            }
          };
          notices.push({ level: "info", text: get().t("usage.compacted", { n: d.messages || d.summaryOf || 0 }) });
          break;
        }
        case "turn.started": {
          subagents = {};
          break;
        }
        case "turn.failed": {
          const raw = String(d.error || "");
          const failed = raw.replace(/^\s*context canceled\s*$/, get().t("turn.cancelled"));
          notices.push({ level: "warn", text: failed || "turn failed" });
          break;
        }
        case "session.idle": {
          if (current) current = { ...current, status: "idle" };
          sessions = sessions.map((s) => s.id === st.currentID ? { ...s, status: "idle" } : s);
          break;
        }
        case "session.notice": {
          const text = d.message || d.text || "";
          if (text) notices.push({ level: d.level || "info", text });
          break;
        }
        case "session.resync": {
          void resync(st.currentID);
          break;
        }
        default:
          break;
      }
    }
    if (frags.size) {
      for (const [partID, f] of [...frags]) {
        if (!f.rest) {
          frags.delete(partID);
          continue;
        }
        const step = Math.max(6, Math.ceil(f.rest.length / 12));
        const take = f.rest.slice(0, step);
        f.rest = f.rest.slice(step);
        messages = reduceEvent(messages, {
          type: "message.part.delta",
          data: { messageID: f.messageID, partID, field: f.field, delta: take }
        });
      }
    }
    patch.messages = messages;
    patch.tasks = tasks;
    patch.permissions = permissions;
    patch.forms = forms;
    patch.inbox = inbox;
    patch.subagents = subagents;
    patch.compaction = compaction;
    patch.sessions = sessions;
    patch.current = current;
    patch.lastSeq = lastSeq;
    if (jobsRev !== st.jobsRev) patch.jobsRev = jobsRev;
    if (autoPreview) {
      patch.panel = "preview";
      patch.previewFile = autoPreview;
      patch.previewMime = null;
    }
    set(patch);
    for (const n of notices) get().toast(n.text, n.level === "warn" || n.level === "error" ? "error" : "info");
    syncPoller();
    if (frags.size) {
      if (!rafId) rafId = requestAnimationFrame(applyBatch);
      if (!batchTimer) batchTimer = window.setTimeout(applyBatch, 160);
    }
  }
  function schedule(ev) {
    if (ev.type === "turn.finished" || ev.type === "turn.failed") {
      const { sound, t } = get();
      cueTurnEnd(sound, ev.type === "turn.failed", t);
    }
    pending.push(ev);
    if (!rafId) rafId = requestAnimationFrame(applyBatch);
    if (!batchTimer) batchTimer = window.setTimeout(applyBatch, 160);
  }
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) applyBatch();
    });
  }
  async function refreshMeta(id) {
    try {
      const meta = await api(`/api/sessions/${id}`);
      set({ current: meta, sessions: mergeSession(get().sessions, meta) });
    } catch {
    }
  }
  async function resync(id) {
    if (!id) return;
    try {
      const [msgs, perms, formsRes, inboxRes, tasksRes, eventsRes] = await Promise.all([
        api(`/api/sessions/${id}/messages`),
        api(`/api/sessions/${id}/permissions`),
        api(`/api/sessions/${id}/forms`),
        api(`/api/sessions/${id}/inbox`).catch(() => ({ prompts: [] })),
        // 任务清单读存储里的当前状态（和 CLI 同一个来源）。之前这里回放
        // events?after=0&limit=1000 的 task.updated：事件按 seq 升序取，长会话里
        // 只有最早一千条，后面的计划更新全落在窗口外——桌面画的是旧计划的残影，
        // CLI 画的却是完成的新计划，同一个会话两边对不上。
        api(`/api/sessions/${id}/tasks`).catch(() => ({ tasks: [] })),
        // 事件窗只要 lastSeq：SSE 从这里续读，一条增量都不会漏。
        api(`/api/sessions/${id}/events?after=0&limit=1`).catch(() => ({ events: [], lastSeq: 0 }))
      ]);
      frags.clear();
      set({
        messages: msgs.messages || [],
        permissions: perms.permissions || [],
        forms: formsRes.forms || [],
        inbox: (inboxRes.prompts || []).map((p) => ({ promptID: p.id || "", text: p.text || "", delivery: p.delivery || "queue" })),
        tasks: tasksRes.tasks || [],
        lastSeq: eventsRes.lastSeq || get().lastSeq
      });
    } catch (e) {
      if (e?.status !== 401) get().toast(String(e?.message || e), "error");
    }
  }
  function openStream(id) {
    closeStream();
    subscribedID = id;
    const connect = () => {
      if (subscribedID !== id) return;
      const source = new EventSource(eventStreamURL(id, get().lastSeq));
      es = source;
      source.onmessage = (e) => {
        try {
          schedule(JSON.parse(e.data));
        } catch {
        }
      };
      source.onerror = () => {
        source.close();
        es = null;
        if (subscribedID !== id) return;
        set({ serverUp: false });
        if (esRetryTimer) return;
        esRetryTimer = setTimeout(() => {
          esRetryTimer = null;
          set({ serverUp: true });
          connect();
        }, 2e3);
      };
    };
    connect();
  }
  function closeStream() {
    if (es) {
      es.close();
      es = null;
    }
    subscribedID = null;
    if (esRetryTimer) {
      clearTimeout(esRetryTimer);
      esRetryTimer = null;
    }
    if (rafId) {
      cancelAnimationFrame(rafId);
      rafId = 0;
    }
    pending = [];
    frags.clear();
  }
  function syncPoller() {
    if (!get().authed) return;
    const { sessions, currentID } = get();
    const busy = sessions.some((s) => s.id !== currentID && isBusy(s));
    const every = busy ? busyPollEvery : idlePollEvery;
    if (busyTimer && busyEvery <= every) return;
    if (busyTimer) clearTimeout(busyTimer);
    busyEvery = every;
    busyTimer = setTimeout(pollBackground, every);
  }
  async function pollBackground() {
    busyTimer = null;
    await Promise.all([get().refreshSessions(), get().refreshAwaiting()]);
    syncPoller();
  }
  let toastSeq = 1;
  return {
    authed: !!getToken(),
    needsToken: false,
    serverUp: true,
    version: "",
    workdir: "",
    project: "",
    bootError: "",
    models: [],
    agents: [],
    defaultAgent: "",
    configModel: "",
    sessions: [],
    jobsRev: 0,
    views: {},
    remote: null,
    currentID: null,
    current: null,
    drafting: false,
    draft: blankDraft,
    messages: [],
    tasks: [],
    permissions: [],
    forms: [],
    inbox: [],
    subagents: {},
    compaction: { active: false },
    lastSeq: 0,
    awaiting: {},
    // 初值写死，不读 localStorage：静态产物是构建时渲染的，客户端首帧必须逐字一致，
    // 否则 hydration 会对不上整棵文本树。真实偏好在 syncPrefs 里一次性补上。
    theme: "light",
    lang: "zh",
    sound: true,
    splashEnabled: true,
    panel: null,
    chainTurn: null,
    chainTab: "answer",
    previewFile: null,
    previewMime: null,
    treeRoot: null,
    treeFocus: null,
    scrollHold: false,
    terminalFocus: null,
    auditHost: null,
    quote: null,
    sidebarOpen: true,
    splash: true,
    toasts: [],
    t: (k, vars) => translate(get().lang, k, vars),
    async boot() {
      window.addEventListener("pointerdown", unlockAudio, { capture: true });
      window.addEventListener("keydown", unlockAudio, { capture: true });
      setUnauthorizedHandler(() => set({ needsToken: true, authed: false }));
      try {
        const health = await api("/healthz");
        set({ version: health.version, serverUp: true });
        const [config, models, agents, all, views] = await Promise.all([
          api("/api/config"),
          api("/api/models"),
          api("/api/agents"),
          fetchSessions(),
          apiAllTenants("/api/session-views")
        ]);
        set({
          models: models.models || [],
          // 服务端的 agents 是以名字为键的对象，不是数组；name 字段要自己补
          agents: agentList(agents.agents),
          defaultAgent: agents.default || "",
          configModel: config.model || "",
          workdir: config.workdir || "",
          project: config.project || "",
          sessions: all,
          views: Object.fromEntries((views.views || []).map((v) => [v.sessionID, v])),
          authed: true,
          needsToken: false,
          bootError: ""
        });
        const urlSession = new URLSearchParams(location.search).get("session");
        const ofProject = (id) => id && all.some((s) => s.id === id && (!config.project || s.projectID === config.project));
        const mine = all.find((s) => !config.project || s.projectID === config.project);
        const target = (ofProject(urlSession) ? urlSession : void 0) || mine?.id || null;
        if (target) await get().openSession(target);
        else get().beginDraft();
        syncPoller();
        void get().refreshAwaiting();
        if (get().panel === null && !get().splash) set({ panel: "welcome" });
      } catch (e) {
        if (e?.status === 401) {
          set({ needsToken: true, authed: false });
          return;
        }
        set({ bootError: String(e?.message || e), serverUp: false });
      }
    },
    // 开屏缩往右侧收完：这时才把舞台交给右侧欢迎页，aside 自带的 anim-slide
    // 接管"右侧出现"那一半，开屏不必管欢迎页的入场。
    endSplash() {
      if (!get().splash) return;
      set({ splash: false });
      if (get().panel === null) set({ panel: "welcome" });
    },
    // 壳在同一 origin 上换好了工作目录：整页导航会白一下并丢掉窗口里的一切，所以这里只把
    // 会话态清掉再走一遍 boot()。数据是新 sidecar 的，窗口、地址和已滚到的位置都不动。
    async reloadWorkspace() {
      get().beginDraft();
      await get().boot();
    },
    async submitToken(t) {
      setToken(t.trim());
      set({ authed: true, needsToken: false });
      await get().boot();
    },
    clearToken() {
      setToken("");
      set({ authed: false, needsToken: true });
    },
    // 只刷新后台会话。当前会话那一条由还开着的流负责，轮询回来的快照可能比刚收到的事件
    // 更旧，覆盖回去会让界面在 running 和 idle 之间来回跳。
    async refreshSessions() {
      const currentID = get().currentID;
      try {
        const res = await fetchSessionPage();
        const others = (res.sessions || []).filter((s) => s && s.id !== currentID);
        if (!others.length) return;
        set({ sessions: others.reduce((acc, s) => mergeSession(acc, s), get().sessions) });
      } catch {
      }
    },
    // 谁在等人回答。这一份不进开机那一串请求：侧栏那颗标记晚到几秒没关系，而它问的是
    // 此刻的状态，开机时那份立刻就会被下一次心跳换掉。
    async refreshAwaiting() {
      try {
        const res = await api("/api/pending");
        const next = {};
        for (const w of res.waiting || []) {
          if (w && w.sessionID) next[w.sessionID] = w;
        }
        set({ awaiting: next });
      } catch {
      }
    },
    // 输入框下方的模型下拉读 store 这份列表，面板读它自己的 useFetch：增删成功后两边都要刷。
    async refreshModels() {
      try {
        const res = await api("/api/models");
        set({ models: res.models || [] });
      } catch {
      }
    },
    async openSession(id) {
      if (get().currentID === id) return;
      if (get().drafting) set({ drafting: false, draft: blankDraft });
      const listed = get().sessions.find((x) => x.id === id) || null;
      if (get().panel === "chain" || get().panel === "preview" || get().panel === "welcome") {
        set({ panel: null, chainTurn: null, previewFile: null, previewMime: null });
      }
      previewedCalls.clear();
      set({
        currentID: id,
        current: listed,
        terminalFocus: null,
        scrollHold: false,
        quote: null,
        messages: [],
        tasks: [],
        permissions: [],
        forms: [],
        inbox: [],
        compaction: { active: false },
        lastSeq: 0
      });
      history.replaceState(null, "", `/?session=${encodeURIComponent(id)}`);
      await Promise.all([refreshMeta(id), resync(id)]);
      openStream(id);
      syncPoller();
    },
    // 「新建会话」不落库，只开本地草稿。带 location 时草稿钉在那个工作区（侧栏哪个组的
    // 「+」被点，就落哪个目录）；不带则首次发送时按后端此刻的 serve -dir 落。
    beginDraft(location2) {
      closeStream();
      const { defaultAgent, configModel, models } = get();
      const usable = models.filter((m) => m.ref && !m.hidden);
      const first = [...usable].sort((a, b) => a.ref.localeCompare(b.ref))[0];
      const model = configModel || first?.ref || "";
      set({
        drafting: true,
        draft: { agent: defaultAgent || "", model, mode: "default", location: location2 || "" },
        currentID: null,
        current: null,
        messages: [],
        tasks: [],
        permissions: [],
        forms: [],
        inbox: [],
        compaction: { active: false },
        lastSeq: 0,
        panel: null,
        chainTurn: null,
        previewFile: null,
        previewMime: null,
        scrollHold: false,
        quote: null
      });
      history.replaceState(null, "", "/");
      syncPoller();
    },
    patchDraft(p) {
      set({ draft: { ...get().draft, ...p } });
    },
    async patchSession(id, body) {
      try {
        const s = await api(`/api/sessions/${id}`, { method: "PATCH", body });
        set({ sessions: mergeSession(get().sessions, s) });
        if (get().currentID === id) set({ current: s });
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    async deleteSession(id) {
      try {
        await api(`/api/sessions/${id}`, { method: "DELETE" });
        const views = { ...get().views };
        delete views[id];
        set({ sessions: get().sessions.filter((s) => s.id !== id), views });
        if (get().currentID === id) {
          closeStream();
          set({ currentID: null, current: null, messages: [], permissions: [], forms: [], tasks: [] });
          history.replaceState(null, "", "/");
          const project = get().project;
          const next = get().sessions.find((s) => !project || s.projectID === project);
          if (next) await get().openSession(next.id);
          else get().beginDraft();
        }
        syncPoller();
        get().toast(get().t("session.deleted"), "success");
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    // 分类头上那颗删除按钮走这里：逐条 DELETE 与单删同一条路，但状态只落一次、
    // 口播只报一条总数——几十条任务各弹一句"任务已删除"会把提示区淹掉。
    async deleteSessions(ids) {
      const gone = /* @__PURE__ */ new Set();
      for (const id of ids) {
        try {
          await api(`/api/sessions/${id}`, { method: "DELETE" });
          gone.add(id);
        } catch (e) {
          get().toast(String(e?.message || e), "error");
        }
      }
      if (!gone.size) return;
      const views = { ...get().views };
      for (const id of gone) delete views[id];
      set({ sessions: get().sessions.filter((s) => !gone.has(s.id)), views });
      const cur = get().currentID;
      if (cur && gone.has(cur)) {
        closeStream();
        set({ currentID: null, current: null, messages: [], permissions: [], forms: [], tasks: [] });
        history.replaceState(null, "", "/");
        const project = get().project;
        const next = get().sessions.find((s) => !project || s.projectID === project);
        if (next) await get().openSession(next.id);
        else get().beginDraft();
      }
      syncPoller();
      get().toast(get().t("session.groupDeleted", { n: gone.size }), "success");
    },
    async forkSession(id, messageID, title) {
      try {
        const s = await api(`/api/sessions/${id}/fork`, { method: "POST", body: { messageID, title } });
        set({ sessions: [s, ...get().sessions] });
        set({ currentID: null });
        await get().openSession(s.id);
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    // 置顶/归档：先照着要点的那颗按钮改界面，服务端不认再退回来。侧栏一长就在滚动列表里
    // 点，等一个来回再动会把手感做成"点了没反应"。
    async setView(id, flags) {
      const before = get().views[id];
      const next = {
        sessionID: id,
        pinned: flags.pinned ?? before?.pinned ?? false,
        archived: flags.archived ?? before?.archived ?? false,
        updatedAt: (/* @__PURE__ */ new Date()).toISOString()
      };
      set({ views: { ...get().views, [id]: next } });
      try {
        const saved = await api(`/api/sessions/${id}/view`, {
          method: "PATCH",
          body: { pinned: flags.pinned, archived: flags.archived }
        });
        set({ views: { ...get().views, [id]: saved } });
      } catch (e) {
        const views = { ...get().views };
        if (before) views[id] = before;
        else delete views[id];
        set({ views });
        get().toast(String(e?.message || e), "error");
      }
    },
    // 返回"这条消息发出去了没有"：正文和附件是用户唯一输过的东西，发送失败时调用方要
    // 把它们放回输入框，而不是让一次网络抖动吞掉整段草稿。
    async sendPrompt(text, attachments, delivery) {
      let id = get().currentID;
      if (!id) {
        if (!get().drafting) return false;
        const { draft } = get();
        let s;
        try {
          s = await api("/api/sessions", {
            method: "POST",
            body: {
              agent: draft.agent || void 0,
              model: draft.model || void 0,
              mode: draft.mode || void 0,
              location: draft.location || void 0
            }
          });
        } catch (e) {
          get().toast(String(e?.message || e), "error");
          return false;
        }
        set({ sessions: [s, ...get().sessions] });
        await get().openSession(s.id);
        id = s.id;
      }
      try {
        await api(`/api/sessions/${id}/prompt`, {
          method: "POST",
          body: { text, attachments: attachments?.length ? attachments : void 0, delivery }
        });
      } catch (e) {
        if (e?.status === 409) get().toast("busy", "error");
        else get().toast(String(e?.message || e), "error");
        return false;
      }
      return true;
    },
    async cancelQueued(promptID) {
      const id = get().currentID;
      if (!id || !promptID) return;
      try {
        await api(`/api/sessions/${id}/inbox/${encodeURIComponent(promptID)}`, { method: "DELETE" });
        set({ inbox: get().inbox.filter((x) => x.promptID !== promptID) });
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    async interrupt() {
      const id = get().currentID;
      if (!id) return;
      try {
        await api(`/api/sessions/${id}/interrupt`, { method: "POST" });
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    // 立即采纳插话：掐断当前挡路的步骤、马上把插话读进回合，不等强制窗口。
    // 回合继续（不是 interrupt 的终结），采纳后 steer.forced 事件会清掉待读计数。
    async forceSteer() {
      const id = get().currentID;
      if (!id) return;
      try {
        await api(`/api/sessions/${id}/steer/force`, { method: "POST" });
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    // 掐断一次调用、不掐整个回合：模型看见的是这一条没了，对话继续。
    async killTool(callID) {
      const id = get().currentID;
      if (!id || !callID) return;
      try {
        await api(`/api/sessions/${id}/tools/${callID}/interrupt`, { method: "POST" });
        get().toast(get().t("tool.killSent"), "info");
      } catch (e) {
        if (e?.status === 404) get().toast(get().t("tool.killGone"), "info");
        else get().toast(String(e?.message || e), "error");
      }
    },
    async wait() {
      const id = get().currentID;
      if (!id) return;
      try {
        await api(`/api/sessions/${id}/wait?timeout=10m`, { method: "POST" });
        await resync(id);
      } catch (e) {
        if (e?.status !== 504) get().toast(String(e?.message || e), "error");
      }
    },
    async compact() {
      const id = get().currentID;
      if (!id) return;
      try {
        await api(`/api/sessions/${id}/compact`, { method: "POST" });
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    async replyPermission(requestID, decision) {
      const id = get().currentID;
      if (!id) return;
      set({ permissions: get().permissions.filter((p) => p.id !== requestID) });
      try {
        await api(`/api/sessions/${id}/permissions/${requestID}`, { method: "POST", body: { decision } });
        void get().refreshAwaiting();
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    async replyForm(formID, answers) {
      const id = get().currentID;
      if (!id) return;
      set({ forms: get().forms.filter((f) => f.id !== formID) });
      try {
        await api(`/api/sessions/${id}/forms/${formID}`, { method: "POST", body: { answers } });
        void get().refreshAwaiting();
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    // 显式换面板或关掉，回合 key、预览文件、终端定位都要跟着清：不然切到别的面板那一帧，
    // 链路列会拿着上一轮的 key 渲出旧内容，预览列会闪一下上一份文件，终端列会去接上一台。
    setPanel(p) {
      set({
        panel: p,
        chainTurn: null,
        previewFile: p === "preview" ? get().previewFile : null,
        previewMime: p === "preview" ? get().previewMime : null,
        terminalFocus: p === "terminal" ? get().terminalFocus : null,
        auditHost: p === "audit" ? get().auditHost : null,
        treeRoot: p === "tree" ? get().treeRoot : null,
        treeFocus: p === "tree" ? get().treeFocus : null
      });
    },
    // 开链路列要走这一步：panel 与 key 必须同一帧生效。同一回合、同一格再点一次是关掉
    // —— 这颗按钮是开关，不是单向的"查看"；换一格（结论↔思考过程）才是切过去。
    openChain(turnKey, tab = "answer") {
      const { panel, chainTurn, chainTab } = get();
      if (panel === "chain" && chainTurn === turnKey && chainTab === tab) {
        set({ panel: null, chainTurn: null });
      } else {
        set({ panel: "chain", chainTurn: turnKey, chainTab: tab });
      }
    },
    setChainTab(tab) {
      set({ chainTab: tab });
    },
    // mime 是给无扩展名的那份（图片字节落在 blobs 目录里，文件名是 sha256）用的类型提示，
    // 有扩展名的文件不传它，kindOf 自己判。
    openPreview(path, mime) {
      set({ panel: "preview", previewFile: path, previewMime: mime || null });
    },
    // 点聊天里的结论路径：右侧展开树形目录并定位到该文件。工作区内的路径以根为树根、
    // 沿路径展开；工作区外的绝对路径以其所在目录为根（那里才是能列出它的地方）。
    openTree(root, focus = null) {
      set({ panel: "tree", treeRoot: root, treeFocus: focus, chainTurn: null, previewFile: null, previewMime: null, terminalFocus: null });
    },
    setScrollHold(v) {
      if (get().scrollHold !== v) set({ scrollHold: v });
    },
    // 聊天里的一次工具调用把人带到终端页的那一台终端上。定位是"接着这一轮读"：能回放
    // 就从那一次的起点开始放，环形缓冲已经挤掉了那段，服务端会在流里说一声丢了几个字节。
    focusTerminal(focus) {
      set({ panel: "terminal", chainTurn: null, previewFile: null, previewMime: null, terminalFocus: focus, treeRoot: null, treeFocus: null });
    },
    clearTerminalFocus() {
      set({ terminalFocus: null });
    },
    async refreshRemote() {
      try {
        set({ remote: await fetchRemoteHosts() });
      } catch (e) {
        get().toast(String(e?.message || e), "error");
      }
    },
    // 徽标和【服务器】那一列都要这份清单，而它不像模型列表那样非取不可：拿它是本机跑一次
    // ssh-add -l。所以只在第一次有人要看时取，进程内不重复；取失败留着 null，下次再试。
    async ensureRemote() {
      if (get().remote || remoteFetching) return;
      remoteFetching = true;
      try {
        set({ remote: await fetchRemoteHosts() });
      } catch {
      } finally {
        remoteFetching = false;
      }
    },
    openAuditHost(host) {
      set({ panel: "audit", chainTurn: null, previewFile: null, previewMime: null, terminalFocus: null, auditHost: host, treeRoot: null, treeFocus: null });
    },
    setAuditHost(host) {
      set({ auditHost: host });
    },
    setQuote(q) {
      set({ quote: q });
    },
    // 只读不回写：用户没手动选过语言/主题时，不该替他把它钉死在存储里
    syncPrefs() {
      const splashOn = readJSON(SPLASH_KEY, true);
      set({
        // asTheme 而不是直接把存储里的值当主题：认不出的值必须回到浅色，让 store 和首屏
        // 那段 boot 脚本白名单同一套规矩，否则界面渲成一个 data-theme 里没有的名字。
        theme: asTheme(readJSON(THEMED, "light")),
        lang: detectLang(),
        sound: readJSON(SOUND_KEY, true),
        sidebarOpen: readJSON(SIDEBAR_KEY, true),
        splashEnabled: splashOn,
        // 关着开屏时首帧就撤掉它：水合前那段脚本已用 data-splash-off 把 .splash
        // 藏住，这里补上状态，欢迎页照旧由 boot 接手，用户一眼开屏都看不见
        ...splashOn ? null : { splash: false }
      });
    },
    setTheme(v) {
      set({ theme: v });
      localStorage.setItem(THEMED, JSON.stringify(v));
      document.documentElement.dataset.theme = v;
    },
    setLang(v) {
      set({ lang: v });
      localStorage.setItem(LANG_KEY, v);
      document.documentElement.lang = v === "zh" ? "zh-CN" : "en";
    },
    setSound(v) {
      set({ sound: v });
      localStorage.setItem(SOUND_KEY, JSON.stringify(v));
    },
    // 只影响下次启动：这一屏已经放过了就不再补放，关掉也不把正在放的掐断
    setSplashEnabled(v) {
      set({ splashEnabled: v });
      localStorage.setItem(SPLASH_KEY, JSON.stringify(v));
      if (v) delete document.documentElement.dataset.splashOff;
      else document.documentElement.dataset.splashOff = "1";
    },
    // 收起与否是布局偏好，不是这一页的选择：存起来，下次开窗口还在原位
    setSidebarOpen(open) {
      set({ sidebarOpen: open });
      localStorage.setItem(SIDEBAR_KEY, JSON.stringify(open));
    },
    toast(text, kind = "info") {
      if (/^\s*context canceled\s*$/.test(text)) text = translate(get().lang, "turn.cancelled");
      const id = toastSeq++;
      set({ toasts: [...get().toasts, { id, kind, text }] });
      setTimeout(() => get().dismissToast(id), 4200);
    },
    dismissToast(id) {
      set({ toasts: get().toasts.filter((t) => t.id !== id) });
    }
  };
});
var wildcard = true;
function withAllTenants(path) {
  return path + (path.includes("?") ? "&" : "?") + "projectID=*";
}
async function apiAllTenants(path) {
  if (!wildcard) return api(path);
  try {
    return await api(withAllTenants(path));
  } catch (e) {
    if (e?.status !== 403) throw e;
    wildcard = false;
    return api(path);
  }
}
function fetchAllTenants(path) {
  return apiAllTenants(path);
}
function showsAllTenants() {
  return wildcard;
}
var SESSION_PAGE_SIZE = 200;
var SESSION_MAX_PAGES = 10;
async function fetchSessionPage(cursor = "") {
  const q = new URLSearchParams({ limit: String(SESSION_PAGE_SIZE) });
  if (cursor) q.set("cursor", cursor);
  return apiAllTenants(`/api/sessions?${q}`);
}
async function fetchSessions() {
  const out = [];
  let cursor = "";
  for (let page = 0; page < SESSION_MAX_PAGES; page++) {
    const res = await fetchSessionPage(cursor);
    out.push(...res.sessions || []);
    if (!res.next) break;
    cursor = res.next;
  }
  return out;
}
function mergeSession(list, s) {
  const i = list.findIndex((x) => x.id === s.id);
  if (i < 0) return [s, ...list];
  const next = [...list];
  next[i] = { ...next[i], ...s };
  return next;
}
function upsertTask(tasks, t) {
  const i = tasks.findIndex((x) => x.id === t.id);
  let next;
  if (i < 0) next = [...tasks, t];
  else {
    next = [...tasks];
    next[i] = t;
  }
  return next.sort((a, b) => (a.position ?? 0) - (b.position ?? 0));
}
// Annotate the CommonJS export names for ESM import in node:
0 && (module.exports = {
  COLLAPSED_KEY,
  fetchAllTenants,
  inflightList,
  readJSON,
  showsAllTenants,
  useStore
});
