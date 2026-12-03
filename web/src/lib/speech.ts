// Web Speech API 的最小封装。只在桌面原生壳里用：Tauri 的 WKWebView 支持
// webkitSpeechRecognition，浏览器/手机壳由 Composer 用 isDesktopNative() 挡掉。
//
// 两个关键行为（都是为了"说话就能看到字"）：
//   1. interimResults=true，onText 实时拿到「已确认 + 正在说」的合成文本；
//      调用方用它替换本轮临时文本，输入框边说边出字，不用等结束。
//   2. WKWebView 里 continuous=true 说完一句仍会自行 end。只要用户没主动停，
//      就在 onend 里重启引擎接着听，否则说第二句时没人听了。
// recognition 实例每次 start 都重建：同一个实例连续 start/stop 在某些 WebView
// 里会卡在 listening 状态，重建最稳。

type RecognitionResult = {
  isFinal: boolean;
  transcript: string;
};

type RecognitionEvent = {
  resultIndex: number;
  results: ArrayLike<RecognitionResult>;
};

type RecognitionErrorEvent = {
  error: string;
};

type Recognition = {
  lang: string;
  continuous: boolean;
  interimResults: boolean;
  maxAlternatives: number;
  start(): void;
  stop(): void;
  abort(): void;
  onresult: ((event: RecognitionEvent) => void) | null;
  onerror: ((event: RecognitionErrorEvent) => void) | null;
  onend: (() => void) | null;
};

type RecognitionCtor = new () => Recognition;

function recognitionCtor(): RecognitionCtor | null {
  if (typeof window === "undefined") return null;
  const w = window as unknown as {
    SpeechRecognition?: RecognitionCtor;
    webkitSpeechRecognition?: RecognitionCtor;
  };
  return w.SpeechRecognition ?? w.webkitSpeechRecognition ?? null;
}

export function speechSupported(): boolean {
  return recognitionCtor() !== null;
}

export type SpeechSession = {
  // 用户主动结束：把已确认文本交回后收尾。
  stop: () => void;
  // 立即丢弃这一轮（例如组件卸载）：不把听写结果写回输入框。
  cancel: () => void;
};

// startDictation 返回 null 表示这台设备不支持听写；调用方据此提示。
// onText(text, final) 每次结果回调触发：text 是本轮累积文本，final 表示这一句
// 是否已经确认。调用方把 text 作为临时文本展示；final 时可把它固化。
// onError 收到 'not-allowed' / 'audio-capture' 等错误码，给 UI 展示提示。
// onEnd 只在用户主动 stop 后触发一次，调用方据此复位录音状态。
export function startDictation(
  lang: string,
  onText: (text: string, final: boolean) => void,
  onError: (code: string) => void,
  onEnd: () => void,
): SpeechSession | null {
  const Ctor = recognitionCtor();
  if (!Ctor) return null;

  let rec: Recognition | null = null;
  let finalParts: string[] = [];
  let interim = "";
  let stopped = false;
  let settled = false;

  const combined = () => `${finalParts.join("")}${interim}`.trim();

  const makeRecognition = () => {
    const next = new Ctor();
    next.lang = lang;
    next.continuous = true;
    next.interimResults = true;
    next.maxAlternatives = 1;

    next.onresult = (event: RecognitionEvent) => {
      // Web Speech 每次回调会带上自 resultIndex 起的整段结果，重算一遍即可，
      // 不依赖上次回调留下的状态。
      const finals: string[] = [];
      let interimText = "";
      for (let i = 0; i < event.results.length; i++) {
        const result = event.results[i];
        if (result.isFinal) finals.push(result.transcript);
        else interimText += result.transcript;
      }
      finalParts = finals;
      interim = interimText;
      onText(combined(), finals.length > 0);
    };
    next.onerror = (event: RecognitionErrorEvent) => {
      // no-speech / aborted 属正常收尾；其它错误（权限、无麦克风）直接报给 UI。
      if (event.error !== "no-speech" && event.error !== "aborted") onError(event.error);
    };
    next.onend = () => {
      if (settled) return;
      if (stopped) {
        // 用户点了停止：把这一轮文本固化后收尾。
        settled = true;
        const text = combined();
        if (text) onText(text, true);
        onEnd();
        return;
      }
      // 引擎说完一句自己 end 了：保留已确认文本，重建实例接着听下一句。
      finalParts = combined() ? [combined()] : [];
      interim = "";
      try {
        rec = makeRecognition();
        rec.start();
      } catch {
        settled = true;
        onEnd();
      }
    };
    return next;
  };

  try {
    rec = makeRecognition();
    rec.start();
  } catch {
    return null;
  }

  return {
    stop() {
      if (settled) return;
      stopped = true;
      try {
        rec?.stop();
      } catch {
        // end 可能已经发生，忽略。
      }
    },
    cancel() {
      if (settled) return;
      stopped = true;
      settled = true;
      try {
        rec?.abort();
      } catch {
        // 忽略：abort 失败也只是让引擎自然结束。
      }
    },
  };
}
