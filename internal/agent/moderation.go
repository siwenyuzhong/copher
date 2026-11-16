package agent

import "copher/internal/provider"

// providerFinish 问一句"网关自己说它是为什么停的"。不是每家都肯回答，答不上就是空串。
func providerFinish(st provider.Stream) string {
	if f, ok := st.(provider.Finisher); ok {
		return f.Finish()
	}
	return ""
}
