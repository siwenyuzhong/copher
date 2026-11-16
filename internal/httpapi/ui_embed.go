package httpapi

import (
	"embed"
	"io/fs"
)

// ui/ 是 web/ 的构建产物（Next.js static export），先 `cd web && npm run build`
// 再 go build。用 all: 而不是 ui/* 是因为产物根下有 _next/ 目录，而 embed 的通配
// 模式会跳过以 "_" 和 "." 开头的名字 —— 少了 all: 前缀，整个前端资源都不会进二进制。
//
//go:embed all:ui
var uiFS embed.FS

func uiSubFS() (fs.FS, error) {
	return fs.Sub(uiFS, "ui")
}
