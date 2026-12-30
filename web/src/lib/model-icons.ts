// 模型图标库：图标取自 OpenRouter 官网的厂商图标（/images/icons/brands/），
// 已统一转为纯黑透明底，放在 web/public/model-icons/，静态导出下走绝对路径。
// 用户可为一条模型指定内置图标，或上传一张图片（转成 data URL 存在本地浏览器）。
// 这份映射在 MyGo 壳里会额外镜像到壳的状态文件，见 syncModelIcons。

import { syncModelIcons } from "@/lib/desktop";

export interface ModelIconOption {
  id: string;
  label: string;
  src: string;
}

const BUILTIN: ModelIconOption[] = [
  // 国内主流
  { id: "deepseek", label: "DeepSeek", src: "/model-icons/deepseek.svg" },
  { id: "moonshotai", label: "月之暗面 Kimi", src: "/model-icons/moonshotai.svg" },
  { id: "tencent", label: "腾讯混元", src: "/model-icons/tencent.svg" },
  { id: "minimax", label: "MiniMax", src: "/model-icons/minimax.svg" },
  { id: "alibaba", label: "阿里通义", src: "/model-icons/alibaba.svg" },
  { id: "qwen", label: "Qwen", src: "/model-icons/qwen.svg" },
  { id: "z-ai", label: "智谱 GLM", src: "/model-icons/z-ai.svg" },
  { id: "xiaomi", label: "小米 MiMo", src: "/model-icons/xiaomi.svg" },
  { id: "baidu", label: "百度文心", src: "/model-icons/baidu.svg" },
  { id: "bytedance", label: "字节豆包", src: "/model-icons/bytedance.svg" },
  { id: "stepfun", label: "阶跃星辰", src: "/model-icons/stepfun.svg" },
  { id: "01-ai", label: "百川智能", src: "/model-icons/01-ai.svg" },
  { id: "siliconflow", label: "硅基流动", src: "/model-icons/siliconflow.svg" },
  { id: "scnet", label: "SCNet 超算", src: "/model-icons/scnet.png" },
  { id: "teleai", label: "TeleAI 星辰", src: "/model-icons/teleai.png" },
  { id: "unisound", label: "云知声 UniSound", src: "/model-icons/unisound.png" },
  // 国外主流
  { id: "openai", label: "OpenAI", src: "/model-icons/openai.svg" },
  { id: "anthropic", label: "Anthropic / Claude", src: "/model-icons/anthropic.svg" },
  { id: "google", label: "Google / Gemini", src: "/model-icons/google.svg" },
  { id: "meta", label: "Meta / Llama", src: "/model-icons/meta.svg" },
  { id: "mistral", label: "Mistral AI", src: "/model-icons/mistral.svg" },
  { id: "xai", label: "xAI / Grok", src: "/model-icons/xai.svg" },
  { id: "perplexity", label: "Perplexity", src: "/model-icons/perplexity.svg" },
  { id: "nvidia", label: "NVIDIA", src: "/model-icons/nvidia.svg" },
  { id: "cohere", label: "Cohere", src: "/model-icons/cohere.svg" },
  { id: "amazon", label: "Amazon", src: "/model-icons/amazon.svg" },
  { id: "microsoft", label: "Microsoft", src: "/model-icons/microsoft.svg" },
  { id: "azure", label: "Azure", src: "/model-icons/azure.svg" },
  { id: "huggingface", label: "Hugging Face", src: "/model-icons/huggingface.svg" },
  { id: "openrouter", label: "OpenRouter", src: "/model-icons/openrouter.svg" },
  { id: "fireworks", label: "Fireworks", src: "/model-icons/fireworks.svg" },
  { id: "groq", label: "Groq", src: "/model-icons/groq.svg" },
  { id: "together", label: "Together", src: "/model-icons/together.svg" },
  { id: "novita", label: "Novita", src: "/model-icons/novita.svg" },
  { id: "cloudflare", label: "Cloudflare", src: "/model-icons/cloudflare.svg" },
];

export const MODEL_ICONS = BUILTIN;
export const MODEL_ICON_BY_ID = Object.fromEntries(BUILTIN.map((i) => [i.id, i])) as Record<string, ModelIconOption>;

// 按 provider / model ref 猜测默认图标：关键字按更具体的在前。
const PATTERNS: [RegExp, string][] = [
  [/deepseek/i, "deepseek"],
  [/moonshot|kimi/i, "moonshotai"],
  [/hunyuan|tencent/i, "tencent"],
  [/minimax|abab/i, "minimax"],
  [/qwen|tongyi|dashscope|alibaba|aliyun|bailian/i, "qwen"],
  [/glm|zhipu|bigmodel|z-ai|zai/i, "z-ai"],
  [/mimo|xiaomi/i, "xiaomi"],
  [/ernie|wenxin|baidu/i, "baidu"],
  [/doubao|seed|bytedance|volc/i, "bytedance"],
  [/stepfun|step-?\d/i, "stepfun"],
  [/baichuan|01-ai/i, "01-ai"],
  [/siliconflow/i, "siliconflow"],
  [/scnet/i, "scnet"],
  [/teleai|tele-ai/i, "teleai"],
  [/unisound|usound/i, "unisound"],
  [/openai|gpt-|o[134](-|\b)|codex/i, "openai"],
  [/claude|anthropic/i, "anthropic"],
  [/gemini|google|vertex/i, "google"],
  [/llama|meta/i, "meta"],
  [/mistral|codestral|mixtral/i, "mistral"],
  [/grok|x-ai/i, "xai"],
  [/perplexity|sonar/i, "perplexity"],
  [/nvidia|nemotron/i, "nvidia"],
  [/cohere|command-/i, "cohere"],
  [/amazon|nova/i, "amazon"],
  [/microsoft-mai|phi-|microsoft/i, "microsoft"],
  [/azure/i, "azure"],
  [/huggingface|hf:/i, "huggingface"],
  [/openrouter/i, "openrouter"],
  [/fireworks/i, "fireworks"],
  [/groq/i, "groq"],
  [/together/i, "together"],
  [/novita/i, "novita"],
  [/cloudflare|workers-ai/i, "cloudflare"],
];

export function guessModelIcon(ref: string): string {
  for (const [re, id] of PATTERNS) {
    if (re.test(ref)) return id;
  }
  return "";
}

const STORE_KEY = "copher_model_icons";

export function loadModelIcons(): Record<string, string> {
  try {
    const raw = localStorage.getItem(STORE_KEY);
    if (!raw) return {};
    const v = JSON.parse(raw);
    if (v && typeof v === "object" && !Array.isArray(v)) {
      return Object.fromEntries(Object.entries(v).filter(([, s]) => typeof s === "string")) as Record<string, string>;
    }
  } catch {
    // 忽略损坏的本地存储
  }
  return {};
}

export function saveModelIcons(map: Record<string, string>) {
  try {
    localStorage.setItem(STORE_KEY, JSON.stringify(map));
  } catch {
    // 配额满时静默忽略，下一次仍能从内置图标自动识别
  }
  // MyGo 壳把这份映射镜像到自己的状态文件：更新 App 后 WebView 换了 origin，
  // localStorage 会整个消失，配置过的图标就退回默认图标。镜像让它们活下来。
  syncModelIcons(map);
}

// 模型的 ref 在不同地方写法可能不一致：模型页存的是 `provider/model`，
// 会话消息里记录的可能是网关路由后的上游 `other/model`，大小写也可能不同。
// 先精确匹配，再忽略大小写，最后按模型 id（最后一段）匹配，保证对话里显示的
// 图标与【模型】页面配置的一致，而不是退回默认/占位图标。
function pickConfiguredIcon(ref: string, map: Record<string, string>): string {
  if (map[ref]) return map[ref];
  const lower = ref.toLowerCase();
  for (const [k, v] of Object.entries(map)) {
    if (k.toLowerCase() === lower) return v;
  }
  const modelID = (s: string) => {
    const parts = s.split("/").filter(Boolean);
    return (parts[parts.length - 1] || s).toLowerCase();
  };
  const want = modelID(ref);
  if (!want) return "";
  for (const [k, v] of Object.entries(map)) {
    if (modelID(k) === want) return v;
  }
  return "";
}

// 取一条模型最终要显示的图标：显式配置 > 按 ref 自动识别 > 无
export function resolveModelIcon(ref: string, map: Record<string, string>): ModelIconOption | null {
  const chosen = pickConfiguredIcon(ref, map);
  if (chosen) {
    if (chosen.startsWith("data:") || chosen.startsWith("http")) return { id: chosen, label: "自定义图标", src: chosen };
    const built = MODEL_ICON_BY_ID[chosen];
    if (built) return built;
  }
  const guessed = guessModelIcon(ref);
  return guessed ? MODEL_ICON_BY_ID[guessed] ?? null : null;
}

// 上传的图片缩到 48x48 的 PNG data URL，避免 localStorage 被大图塞满
export function readIconFile(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onerror = () => reject(new Error("读取图片失败"));
    reader.onload = () => {
      const src = String(reader.result || "");
      const img = new Image();
      img.onerror = () => reject(new Error("图片解析失败"));
      img.onload = () => {
        const size = 48;
        const canvas = document.createElement("canvas");
        canvas.width = size;
        canvas.height = size;
        const ctx = canvas.getContext("2d");
        if (!ctx) {
          resolve(src);
          return;
        }
        const side = Math.min(img.width, img.height);
        ctx.drawImage(img, (img.width - side) / 2, (img.height - side) / 2, side, side, 0, 0, size, size);
        resolve(canvas.toDataURL("image/png"));
      };
      img.src = src;
    };
    reader.readAsDataURL(file);
  });
}
