package httpapi

import (
	"bufio"
	"compress/gzip"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// 手机通过 frp 走的是家宽上行，而 UI 的静态产物（Next 导出的几个 chunk 加一份
// 样式表）未压缩时是 1.2MB 上下，一条会话首屏的 messages 又是几百 KB 的 JSON。
// 同一份字节 gzip 之后只剩三成左右，所以压缩这一层是"点了代理以后手机页面特别慢"
// 最直接的那一半答案：服务端本身（本机回环）每个 API 都是亚毫秒级。
//
// 只压确定是文本的响应：HTML/JS/CSS/JSON。图片、字体、下载的文件本来就压过，
// 再套一层只是徒增 CPU。SSE 与终端字节流不压——它们要的是逐条 flush，套上 gzip
// 会攒包，而一整条长连接挂在压缩器上也没有任何收益。

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "gzip" && name != "*" {
			continue
		}
		// "gzip;q=0" 与 "gzip;q=0.0" 都是明确拒绝，别把不需要的字节硬塞过去。
		if i := strings.Index(params, "q="); i >= 0 {
			if v, err := strconv.ParseFloat(strings.TrimSpace(params[i+2:]), 64); err == nil && v <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

// compressibleContentType 回答"这份字节压了有意义吗"。没写 Content-Type 的
// 响应一律不压：不知道是什么就不能保证接收端还认得它。
func compressibleContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	switch ct {
	case "text/html", "text/css", "text/plain",
		"text/javascript", "application/javascript", "application/json",
		"application/manifest+json", "image/svg+xml", "application/xml", "text/xml":
		return true
	}
	return false
}

// gzipWriter 是响应体的压缩出口。它在第一次写出时才看 Content-Type 决定压不压，
// 因为 Content-Type 可能在 WriteHeader 之前或之后才被设上。
//
// 三个方法必须原样转出去，否则用到它们的功能会安静地坏掉：
//   - Flush：SSE 与终端靠它把一条事件推出去，ResponseController 也靠 Unwrap 找到底层
//   - Hijack：应用内终端要升级成 WebSocket
type gzipWriter struct {
	http.ResponseWriter
	gz     *gzip.Writer
	skip   bool
	listed bool
	active bool
}

var gzipPool = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func (g *gzipWriter) decide() {
	if g.listed {
		return
	}
	g.listed = true
	if !compressibleContentType(g.Header().Get("Content-Type")) {
		g.skip = true
	}
}

func (g *gzipWriter) WriteHeader(code int) {
	g.decide()
	if !g.skip && code != http.StatusNoContent && code != http.StatusNotModified {
		h := g.Header()
		// 压缩后长度不再等于原文件，交给 Go 分块传输。
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		// 同一个 URL 对带不带 gzip 的客户端给的是不同字节，中间代理要按这个键分流。
		h.Add("Vary", "Accept-Encoding")
		g.active = true
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	g.decide()
	if g.skip {
		return g.ResponseWriter.Write(b)
	}
	if !g.active {
		g.WriteHeader(http.StatusOK)
	}
	return g.gz.Write(b)
}

func (g *gzipWriter) Flush() {
	if g.active {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// Hijack 原样转给底层：终端 WebSocket 升级走的是它。这里不写一条只返回错的假
// 实现，那样升级会失败而不是"没被包装过"。
func (g *gzipWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := g.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("httpapi: underlying writer cannot be hijacked")
	}
	return h.Hijack()
}

// compress 是压缩中间件。落在流式路径和 HEAD 上的请求原样透传。
func (s *Server) compress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r.Header.Get("Accept-Encoding")) || isStreamPath(r.URL.Path) || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		gz := gzipPool.Get().(*gzip.Writer)
		gz.Reset(w)
		g := &gzipWriter{ResponseWriter: w, gz: gz}
		defer func() {
			// 没压的响应上 gz 还指着 w，Close 会往本文没写过的
			// 地方补一段 gzip 尾巴。
			if g.active {
				_ = gz.Close()
			}
			gz.Reset(io.Discard)
			gzipPool.Put(gz)
		}()
		next.ServeHTTP(g, r)
	})
}
