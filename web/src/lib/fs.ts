import { api } from "./api";
import { sidParam } from "./media";
import { useStore } from "@/store/useStore";

// 右键"在本地目录中显示"：由服务端调系统文件管理器（macOS open -R / Windows
// explorer /select,），浏览器与桌面壳都能用。路径边界与其余 fs 路由同一套（fsTarget）。
export async function revealPath(path: string, root?: string): Promise<void> {
  try {
    await api(`/api/fs/reveal?path=${encodeURIComponent(path)}${sidParam(undefined, root)}`, { method: "POST" });
  } catch (e) {
    useStore.getState().toast(String((e as Error)?.message || e), "error");
  }
}

// 点一个路径要看它所在的目录树时，树根与定位目标怎么取：工作区内的路径（相对的，或
// 绝对但落在 workdir 下）以项目根为树根；工作区外的绝对路径只能以它所在目录为根 ——
// 项目根里列不出它。预览面板的「在目录树中显示」与聊天里的路径链接共用这一份。
export function treeTarget(path: string, workdir: string): { root: string; focus: string } {
  const dirOf = (p: string) => {
    const i = p.lastIndexOf("/");
    return i < 0 ? "" : p.slice(0, i);
  };
  if (!path.startsWith("/") && !path.startsWith("~")) return { root: "", focus: path };
  if (workdir && path.startsWith(workdir + "/")) return { root: "", focus: path.slice(workdir.length + 1) };
  return { root: dirOf(path), focus: path };
}