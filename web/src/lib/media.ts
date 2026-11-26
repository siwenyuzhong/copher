import { getToken, apiURL } from "./api";
import { extOf } from "./format";
import { useStore } from "@/store/useStore";

// <img> / <a download> 带不上 Authorization 头，只能和 SSE 一样走 ?token=。
// 这是既有约定（README 已声明 token 出现在 URL 的取舍），仅适用于本机端口。
//
// 第二参是 part 自己带的 mime，只在路径没有后缀时才用：图片字节落在 blobs 目录里、文件名
// 是 sha256，服务端从 URL 上读不出它是 image/png 还是截断的文本溢出，只能靠 ?name= 补一个
// 后缀告诉它。这个参数不参与拼路径，所以伪造不出别的文件。data: 开头那份已经是内联字节。
//
// 第三参是会话 id：项目根之外的路径，服务端只放行"这条会话的记录里出现过"的那些（见
// handlers.go 的 fsTarget）。没带 sid 就等于放弃这条边界，项目外的文件一律读不到。这里
// 直接读 store 的当前会话，是为了让 <img> 这类没法传 props 的调用点也自动带上——它不需要
// 响应式，取一次即可。
export function rawURL(path: string, mime?: string, sid?: string): string {
  if (path.startsWith("data:")) return path;
  const u = new URL(apiURL("/api/fs/raw"), location.origin);
  u.searchParams.set("path", path);
  const name = nameOf(path, mime);
  if (name !== path.split("/").pop()) u.searchParams.set("name", name);
  const t = getToken();
  if (t) u.searchParams.set("token", t);
  const s = sid ?? currentSid();
  if (s) u.searchParams.set("sid", s);
  return u.toString();
}

// 当前会话 id：草稿还没落库时是 null，此时不带 sid，服务端只认各个根目录之内的路径。
export function currentSid(): string {
  return useStore.getState().currentID || "";
}

// 给 /api/fs* 的查询串补一段 &sid=…，写法与 rawURL 一致；空 id 就什么都不加。
export function sidParam(sid?: string): string {
  const s = sid ?? currentSid();
  return s ? `&sid=${encodeURIComponent(s)}` : "";
}

// 有后缀的照原样，没后缀的按 mime 补一个（image/svg+xml 的后缀是 svg，不是 svg+xml）。
export function nameOf(path: string, mime?: string): string {
  const base = path.split("/").pop() || path;
  if (extOf(base)) return base;
  const sub = (mime || "").split("/")[1];
  return sub ? `${base}.${sub.split("+")[0]}` : base;
}
