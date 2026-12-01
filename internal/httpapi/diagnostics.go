package httpapi

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// 「开唤醒模式之后切会话要好几秒」这类问题，第一步要分清的只有一件事：
// 是请求本身就慢，还是请求根本没发出去（页面主线程被占着 / 被系统降频）。
// 页面卡住时控制台没人看得到，所以两侧各留一条证据：
//
//   - 服务端：只记录慢请求（>250ms）与 5xx，常速请求一条不写，日志不会被淹。
//   - 客户端：切会话超过 400ms 时把各阶段耗时 POST 到 /api/client-log，
//     落到同一条日志里。两条时间线一对，慢在哪一段就没有第二种解释。
//
// 正常使用时两边都是静默的：这两条日志只在这类"偶尔慢"的现场才有内容。

// statusRecorder 记下状态码，其余行为全部透传到底层 ResponseWriter。
//
// Unwrap 与 Hijack 都必须有：SSE 要 Flush（ResponseController 靠 Unwrap 找到底层
// writer），应用内终端要 Hijack 才能升级成 WebSocket，少了它们这两个功能会直接坏掉。
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status = code
		r.wrote = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// 升级下载这类接口自己会断言 w.(http.Flusher) 来做进度推送，少了这一个方法它们
// 会直接判成"这个 ResponseWriter 不支持流式"并报 500。
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := r.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("httpapi: underlying writer cannot be hijacked")
}

// slowThreshold 之下不落日志。本地回环上正常请求都是毫秒级，超过这个数就是异常现场。
const slowThreshold = 250 * time.Millisecond

func (s *Server) slowRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 长连接（事件流、终端字节流、手机通道）本来就不会很快结束，它们不属于"慢"。
		if isStreamPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		took := time.Since(start)
		if took < slowThreshold && rec.status < 500 {
			return
		}
		s.d.Log.Warn("slow request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"took", took.Round(time.Millisecond).String(),
		)
	})
}

func isStreamPath(path string) bool {
	switch {
	case strings.HasSuffix(path, "/event"), strings.HasSuffix(path, "/events"):
		return true
	case path == "/api/mobile/events", path == "/api/terminals/stream":
		return true
	case strings.HasPrefix(path, "/api/terminals/") && strings.HasSuffix(path, "/ws"):
		return true
	}
	return false
}

// clientLog 收下页面自己报的"这次切换花了多久、卡在哪一段"。
//
// 它不是通用日志接口：只认 {event, ...} 形状的小对象，超过 8KB 直接拒。页面只在
// 明显变慢（>400ms）时才发，所以它不会成为常态流量。
func (s *Server) clientLog(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "reading the report: " + err.Error()})
		return
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "body is not a JSON object"})
		return
	}
	event, _ := body["event"].(string)
	event = strings.TrimSpace(event)
	if event == "" {
		event = "client"
	}
	kv := make([]any, 0, len(body)*2)
	for k, v := range body {
		if k == "event" {
			continue
		}
		switch t := v.(type) {
		case string, float64, bool, nil:
			kv = append(kv, k, t)
		default:
			// 嵌套结构压成一行 JSON，日志里仍然可读，但不展开成字段。
			if b, err := json.Marshal(t); err == nil {
				kv = append(kv, k, string(b))
			}
		}
	}
	s.d.Log.Warn("client: "+event, kv...)
	w.WriteHeader(http.StatusNoContent)
}
