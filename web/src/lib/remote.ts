"use client";

// 远程服务器的清单与它的"回退"：这些接口都是给人按的按钮，不是给模型的调用。
// 任何一份响应里都不会有 passphrase —— 屏幕最多只能知道"哪套凭证安排在用"。

import { api } from "./api";

export interface RemoteHostInfo {
  alias: string;
  // label 是把这台机器说成一个决定的样子：别名、环境、地址、说明。
  label: string;
  address?: string;
  user?: string;
  port?: number;
  env?: string;
  description?: string;
  // credential 说的是认证怎么走的，不说密钥本身："identity"、"identity+passphrase"。
  credential: string;
  // key 是声明的身份文件路径。路径说的是 ssh 去哪儿看，不是它付什么；
  // passphrase 依旧不可见，只有它的"在不在"经由 credential 说出来。
  key?: string;
  credentialNote?: string;
  // sessionMode 是在这台机器上开终端会怎么把 shell 留住：tmux、raw、auto。
  sessionMode: string;
  hasSnapshots: boolean;
  snapshotCount?: number;
  liveTerminals: number;
}

export interface RemoteAgent {
  socket?: string;
  // keys 是能用的身份数；-1 是说"点了名字但没答上来"，那是个死 socket，不是空的钱包。
  keys: number;
  note?: string;
}

export interface RemoteSettings {
  sshBin?: string;
  sessionMode: string;
  hostAuditLog: boolean;
  auditLogPath?: string;
  snapshot: string;
  snapshotMaxBytes: number;
  connectTimeout?: string;
  controlPersistMinutes: number;
  terminalCols: number;
  terminalRows: number;
  // allowUnlisted 是"清单外的机器也照样送 ssh"，也就是"这些是全部的机器"和
  // "这些是机器，外加你 ~/.ssh/config 里能解析出来的任何东西"之间的区别。
  allowUnlisted: boolean;
}

export interface RemoteHostsPayload {
  hosts: RemoteHostInfo[];
  agent: RemoteAgent;
  // policy 是每条远程动作的底线：allow / ask / deny。
  policy: Record<string, string>;
  remote: RemoteSettings;
}

export interface RemoteSnapshot {
  hash: string;
  host: string;
  sessionID: string;
  projectID: string;
  command: string;
  decision: string;
  note?: string;
  terminalID?: string;
  exitCode?: number;
  createdAt: string;
  restoreable: boolean;
}

export interface HostProbe {
  reached: boolean;
  exitCode: number;
  tmux: boolean;
  output?: string;
  note?: string;
  error?: string;
}

export function fetchRemoteHosts(): Promise<RemoteHostsPayload> {
  return api<RemoteHostsPayload>("/api/remote/hosts");
}

// RemoteHostForm 是"添加/编辑服务器"表单的样子，也是发给服务端的那份 JSON。
// passphrase 只进不出：清单里永远读不回它，所以编辑时空着的意思是"保留现有的"，
// 清掉只有 clearPassphrase 一条路 —— 一个看不见密码的屏幕不该被迫重打一遍。
// 别名不能改：它是别的权限规则、审计行认的名字，改名只能是"删除＋新建"两个动作。
export interface RemoteHostForm {
  alias: string;
  address: string;
  user: string;
  port: number;
  env: string;
  description: string;
  key: string;
  sessionMode: string;
  passphrase: string;
  clearPassphrase: boolean;
}

export interface RemoteHostWriteResult {
  alias: string;
  path: string;
  note: string;
}

// 新建走 POST（别名撞了会 409，而不是悄悄覆盖别人的一台机器）；
// 编辑走 PUT /{alias}（清单里没有就 404，打错的别名不会变成新机器）。
export function createRemoteHost(form: RemoteHostForm): Promise<RemoteHostWriteResult> {
  return api<RemoteHostWriteResult>("/api/remote/hosts", { method: "POST", body: form });
}

export function updateRemoteHost(
  alias: string,
  form: Omit<RemoteHostForm, "alias">,
): Promise<RemoteHostWriteResult> {
  return api<RemoteHostWriteResult>(`/api/remote/hosts/${encodeURIComponent(alias)}`, {
    method: "PUT",
    body: form,
  });
}

// 删不掉的会说明为什么：主机可能来自手写的 .jsonc 或项目配置，那里面有别人的注释，
// 程序不会替人重写那些文件 —— 服务端的 409 文案会指出该编辑哪个文件。
export function deleteRemoteHost(alias: string): Promise<RemoteHostWriteResult> {
  return api<RemoteHostWriteResult>(`/api/remote/hosts/${encodeURIComponent(alias)}`, {
    method: "DELETE",
  });
}

export function checkRemoteHost(alias: string): Promise<{ host: string; probe: HostProbe }> {
  return api(`/api/remote/hosts/${encodeURIComponent(alias)}/check`, { method: "POST" });
}

export function fetchRemoteSnapshots(host?: string): Promise<RemoteSnapshot[]> {
  const q = host ? `?host=${encodeURIComponent(host)}` : "";
  return api<{ snapshots: RemoteSnapshot[] }>(`/api/remote/snapshots${q}`).then((r) => r.snapshots || []);
}

export interface RestoreResult {
  restored: string;
  host: string;
  sessionID: string;
  decision: string;
  note: string;
}

// 还原是把那台机器写回去，所以它一定会被问一次。被拒时服务端给出 403 和 needs：
// 那句话说的是"要放行它，得给哪条动作、哪个资源一个批准"。
export function restoreRemoteSnapshot(
  hash: string,
): Promise<RestoreResult> {
  return api<RestoreResult>(`/api/remote/snapshots/${encodeURIComponent(hash)}/restore`, { method: "POST" });
}
