// 把网关/上游抛回来的原始错误收敛成一句人话。
//
// 网关的错误体常常是三层嵌套的 JSON（provider returned 502: {"error":{"message":"..."}}），
// 直接塞进 toast 或消息气泡就是一大串没人想读的字符。这里先按已知的失败类型翻成短提示，
// 原文仍可展开查看——诊断需要细节，但默认不该用它糊人一脸。

export type ShortError = {
  /** 一句话提示，可直接显示 */
  brief: string;
  /** 原始错误（有精简发生时保留），用于折叠详情 */
  detail?: string;
};

const CANCEL_RE = /^\s*context canceled\s*$/i;

// 顺序有意义：越具体的模式越靠前。排队里同时含 RESOURCE_LIMIT 与 waitTime，
// 得先判排队，否则会被限流/额度规则抢走。
const RULES: Array<{ re: RegExp; zh: string; en: string }> = [
  {
    re: /10605|isQueued|queueCount|qoder is busy\/queued|qoder model queued|排队|队列|queued/i,
    zh: "模型正在排队，稍后重试或换个模型即可",
    en: "The model is queued — retry later or switch models",
  },
  {
    re: /insufficient_quota|usage limit reached|quota|额度|余额不足|out of credit|RESOURCE_LIMIT/i,
    zh: "额度已用尽，换个模型或稍后再试",
    en: "Quota exhausted — switch models or try again later",
  },
  {
    re: /rate.?limit|tpm|rpm|too many requests|429|限流|请求过于频繁/i,
    zh: "请求太频繁，稍等片刻再试",
    en: "Rate limited — wait a moment and retry",
  },
  {
    re: /sign-in lapsed|login expired|invalid api key|api[_ -]?key_expired|401|403|account_unavailable|登录态已失效|鉴权|unauthoriz/i,
    zh: "登录态已失效，请重新登录该模型账号",
    en: "Sign-in expired — sign in to the model account again",
  },
  {
    re: /account suspension|account_suspended|账号已停用|账号已暂停/i,
    zh: "账号已被平台停用（欠费或违规），需先在平台充值或联系客服",
    en: "The account is suspended by the platform — top up or contact support",
  },
  {
    re: /provider returned 5\d\d|upstream_error|all accounts failed|provider server error|上游|服务暂时不可用/i,
    zh: "上游服务暂时不可用，稍后重试",
    en: "Upstream is temporarily unavailable — retry later",
  },
  {
    re: /provider returned 4\d\d|provider error|model not found|unknown model/i,
    zh: "模型或请求不可用，请检查模型配置",
    en: "Model or request unavailable — check the model settings",
  },
];

// 从嵌套 JSON 里尽量抠出最深层的那一句 message，作为分类依据。
function deepestMessage(raw: string): string {
  let s = raw;
  for (let i = 0; i < 6; i++) {
    const m = s.match(/"message"\s*:\s*"((?:\\.|[^"\\])*)"/);
    if (!m) break;
    try {
      const next = JSON.parse(`"${m[1]}"`);
      if (typeof next !== "string" || next === s) break;
      s = next;
    } catch {
      break;
    }
  }
  return s;
}

/** 把错误原文压成短提示；没有已知类型时只截短。 */
export function shortError(raw: unknown, lang = "zh"): ShortError {
  let text = raw == null ? "" : String(raw);
  if (CANCEL_RE.test(text)) return { brief: lang === "zh" ? "任务已被取消" : "Task cancelled" };
  if (!text) return { brief: lang === "zh" ? "出错了" : "Something went wrong" };

  const haystack = `${text} ${deepestMessage(text)}`;
  for (const rule of RULES) {
    if (!rule.re.test(haystack)) continue;
    const brief = lang === "zh" ? rule.zh : rule.en;
    return { brief, detail: text };
  }
  // 未知错误：不猜类型，只把过长的原文收短，进入详情。
  if (text.length > 200) {
    return { brief: `${text.slice(0, 160)}…`, detail: text };
  }
  return { brief: text };
}
