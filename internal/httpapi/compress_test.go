package httpapi

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 手机经 frp 拉 UI 时，静态产物未压缩是 1.2MB 上下。这些用例把"哪些响应该压、
// 哪些一点都不能碰"钉住：压错了是页面白屏，漏压了是手机端继续慢。

func compressedServer(t *testing.T, body http.HandlerFunc) http.Handler {
	t.Helper()
	s := &Server{}
	return s.compress(body)
}

func readGzip(t *testing.T, body io.Reader) string {
	t.Helper()
	zr, err := gzip.NewReader(body)
	if err != nil {
		t.Fatalf("response is not gzip: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("reading gzip body: %v", err)
	}
	return string(out)
}

func TestCompressGzipsJSON(t *testing.T) {
	payload := `{"messages":[{"id":"m1","text":"` + `x` + strings.Repeat(`重复的正文`, 200) + `"}]}`
	h := compressedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	})
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/s1/messages", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := readGzip(t, rec.Body); got != payload {
		t.Fatalf("body round-trip mismatch: got %d bytes", len(got))
	}
	if rec.Body.Len() >= len(payload) {
		t.Fatalf("compressed body (%d) is not smaller than the payload (%d)", rec.Body.Len(), len(payload))
	}
}

func TestCompressGzipsStaticAssets(t *testing.T) {
	h := compressedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = w.Write([]byte(strings.Repeat("var a=1;", 100)))
	})
	req := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/x.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("a hashed js chunk should be compressed")
	}
	// 分块传输靠删掉 Content-Length 实现，留着它就是错的长度。
	if cl := rec.Header().Get("Content-Length"); cl != "" {
		t.Fatalf("Content-Length should be dropped when compressing, got %q", cl)
	}
	if v := rec.Header().Get("Vary"); !strings.Contains(strings.ToLower(v), "accept-encoding") {
		t.Fatalf("Vary must name Accept-Encoding so proxies key on it, got %q", v)
	}
}

func TestCompressLeavesBinaryAndStreamsAlone(t *testing.T) {
	cases := []struct {
		name   string
		path   string
		ctype  string
		header map[string]string
	}{
		{name: "png", path: "/icon-512.png", ctype: "image/png"},
		{name: "zip download", path: "/api/files/download", ctype: "application/zip"},
		{name: "sse", path: "/api/sessions/s1/event", ctype: "text/event-stream"},
		{name: "mobile stream", path: "/api/mobile/events", ctype: "application/json"},
		{name: "unknown type", path: "/x", ctype: ""},
		{name: "client said no", path: "/_next/static/chunks/x.js", ctype: "text/javascript", header: map[string]string{"Accept-Encoding": "gzip;q=0"}},
		{name: "no accept-encoding", path: "/_next/static/chunks/x.js", ctype: "text/javascript", header: map[string]string{"Accept-Encoding": ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := compressedServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.ctype != "" {
					w.Header().Set("Content-Type", tc.ctype)
				}
				_, _ = w.Write([]byte("raw bytes"))
			})
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.header == nil {
				req.Header.Set("Accept-Encoding", "gzip")
			}
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if enc := rec.Header().Get("Content-Encoding"); enc != "" {
				t.Fatalf("must not compress, got Content-Encoding %q", enc)
			}
			if got := rec.Body.String(); got != "raw bytes" {
				t.Fatalf("body altered: %q", got)
			}
		})
	}
}

func TestCompressEmptyStatuses(t *testing.T) {
	// 204 没有响应体，加上 Content-Encoding 会让一些客户端等一个永远不来的结尾。
	h := compressedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/s1/permissions/p1", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("204 carries no body, got Content-Encoding %q", enc)
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"":                    false,
		"identity":            false,
		"gzip":                true,
		"gzip, deflate, br":   true,
		"deflate, gzip;q=0.5": true,
		"gzip;q=0":            false,
		"br, gzip;q=0.0":      false,
		"*":                   true,
	} {
		if got := acceptsGzip(header); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}
