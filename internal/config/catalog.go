package config

import "strings"

// The two numbers a model needs before anyone writes them down: how much it can
// be shown, and how much it may answer with. Both used to be a single guess —
// 128000 over 8192 — applied to every model on earth, which is wrong twice over:
// a 1M context model compacted its transcript a hundred thousand tokens early,
// and a legacy 8k model was told it had 16 times the room it had, so the request
// failed instead of the history folding.
const (
	// DefaultContextWindow is the last resort for a model nobody recognizes.
	DefaultContextWindow = 128000
	// DefaultOutputWindow is deliberately small: a max_tokens above what a server
	// accepts is a 400, while one below it only costs a resumed truncation.
	DefaultOutputWindow = 8192
)

// modelWindows maps a model id prefix to the context window its vendor publishes.
// The rule for every entry is the same as the rule for a missing one: take the
// smaller reading of the vendor's number, because too small costs an early
// compaction while too large costs a rejected request.
//
// An id is matched on its longest prefix, so gpt-4.1-mini is gpt-4.1,
// gpt-4-1106-preview is gpt-4-1106 and only a bare gpt-4-0613 falls to gpt-4.
// Anything uncertain is left out of the table on purpose: the default is the
// honest answer for a model copher has not verified, and config always overrides
// both.
var modelWindows = []struct {
	prefix  string
	context int
}{
	{"gpt-5", 400000},
	{"gpt-4.1", 1047576},
	{"gpt-4.5", 128000},
	{"gpt-4o", 128000},
	{"gpt-4-turbo", 128000},
	{"gpt-4-1106", 128000},
	{"gpt-4-0125", 128000},
	{"gpt-4-32k", 32768},
	{"gpt-4", 8192},
	{"gpt-3.5-turbo-0125", 4096},
	{"gpt-3.5", 16385},
	{"o3", 200000},
	{"o4-mini", 200000},
	{"claude-2", 100000},
	{"claude", 200000},
	{"gemini-2.5", 1048576},
	{"gemini-2.0", 1048576},
	{"gemini-1.5", 1048576},
	{"deepseek-chat", 64000},
	{"deepseek-reasoner", 64000},
	// DeepSeek V4 (official docs: 1M context, 384K max output). The legacy
	// deepseek-chat/reasoner rows above keep their smaller window: a retired
	// model name deserves the number it was served with.
	{"deepseek-v4", 1048576},
	// Zhipu GLM-5 family (official docs: 200K context, 128K max output).
	{"glm-5", 200000},
	{"qwen-long", 1000000},
	{"moonshot-v1-8k", 8000},
	{"moonshot-v1-32k", 32000},
	{"moonshot-v1-128k", 128000},
	// Xiaomi MiMo (v2 and later). Only the window is recorded here; whether it sees
	// pictures is what visionIDs below answers, and config overrides both.
	{"mimo-v2", 131072},
	{"grok-4", 256000},
	{"mistral-large", 128000},
	{"llama-3.1", 128000},
	{"llama-3.2", 128000},
	{"llama-3.3", 128000},
}

// ContextWindow returns the published context window for a model id, and reports
// whether the model is known at all. The argument may be a bare id, a
// provider/model reference, or a namespaced aggregator id such as
// openrouter/anthropic/claude-sonnet-4.5: whatever leads up to the last slash is
// namespace, not model.
func ContextWindow(id string) (int, bool) {
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		id = id[i+1:]
	}
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return 0, false
	}
	best, bestLen := 0, 0
	for _, w := range modelWindows {
		if strings.HasPrefix(id, w.prefix) && len(w.prefix) > bestLen {
			best, bestLen = w.context, len(w.prefix)
		}
	}
	if best == 0 {
		return 0, false
	}
	return best, true
}

// visionIDs lists the model prefixes a vendor publishes as taking pictures. It
// exists because vision is one bool with no "nobody said": a model written into
// config as {"id": ..., "name": ...} decodes to Vision:false, and a multimodal model
// added by hand then has every picture stripped out of its request — a Xiaomi MiMo
// named in config is exactly that case.
//
// So the answer is three-valued, and VisionFor orders the three. Longest prefix
// wins, after the namespace up to the last slash is dropped: an aggregator id such as
// xiaomi/xiaomi/mimo-v2.6-pro is matched on mimo-v2.6-pro.
var visionIDs = []struct{ prefix, until string }{
	{"gpt-4o", ""},
	{"gpt-4.1", ""},
	{"gpt-4.5", ""},
	{"gpt-5", ""},
	{"o3", ""},
	{"o4-mini", ""},
	{"claude-3", ""},
	{"claude-4", ""},
	{"claude-sonnet", ""},
	{"claude-opus", ""},
	{"claude-haiku", ""},
	{"gemini-1.5", ""},
	{"gemini-2.0", ""},
	{"gemini-2.5", ""},
	{"gemini-3", ""},
	// MiMo: every version from 2 on is multimodal; v1 and its vl sibling are not.
	{"mimo-v2", ""},
	{"qwen-vl", ""},
	{"qwen2-vl", ""},
	{"qwen2.5-vl", ""},
	{"qvq", ""},
	{"glm-4v", ""},
	{"glm-4.5v", ""},
	{"deepseek-vl", ""},
	{"llava", ""},
	{"grok-4", ""},
	{"pixtral", ""},
	{"internvl", ""},
	{"llama-3.2", "-vision"},
}

// publishedVision reports whether a vendor publishes pictures for this model id.
func publishedVision(id string) bool {
	core := id
	if i := strings.LastIndexByte(core, '/'); i >= 0 {
		core = core[i+1:]
	}
	core = strings.ToLower(strings.TrimSpace(core))
	if core == "" {
		return false
	}
	best, bestLen := false, 0
	for _, v := range visionIDs {
		if !strings.HasPrefix(core, v.prefix) || len(v.prefix) <= bestLen {
			continue
		}
		if v.until != "" && !strings.Contains(core[len(v.prefix):], v.until) {
			continue
		}
		best, bestLen = true, len(v.prefix)
	}
	return best
}

// VisionFor orders what the file says against what the vendor publishes. configured
// is the file's own answer and written says whether the file answers at all: a model
// written as {"id": ...} alone has written=false, while one an operator set to false
// has written=true and stays blind — no table gets to override somebody who just
// said they know this model cannot see. With no answer in the file, a model the
// table does not know stays text-only: guessing vision is how a whole turn dies on an
// endpoint that rejects the image part, while a stripped image costs one sentence.
// A gateway that refuses a model the table lists is taken care of by the automatic
// reading an unsupported picture gets anyway.
func VisionFor(id string, configured, written bool) bool {
	return configured || (!written && publishedVision(id))
}
