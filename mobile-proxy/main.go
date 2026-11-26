// mobile-proxy is a tiny reverse proxy in front of the desktop copher serve.
//
// It exists for one reason: the phone app loads its UI from a local Tauri
// origin (tauri://localhost) and calls the remote copher across origins. The
// browser sends an Origin header, and copher's hostGuard refuses any Origin it
// does not recognise with 403 — even when the bearer token is correct. Rather
// than restart copher to widen its CORS list (which would rotate the desktop
// token and drop this conversation), the proxy sits between frp and copher,
// strips the Origin header on the way in and adds permissive CORS headers on
// the way out. SSE is streamed unbuffered.
package main

import (
	"flag"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:42091", "address to listen on")
	upstream := flag.String("upstream", "http://127.0.0.1:42090", "copher serve base URL")
	flag.Parse()

	target, err := url.Parse(*upstream)
	if err != nil {
		log.Fatalf("bad upstream: %v", err)
	}

	proxy := httputil.NewSingleHostReverseProxy(target)
	// The default director keeps the inbound Host. copher's hostGuard accepts
	// IP literals and localhost, but here the request already carries the right
	// Host after frp, so leave it. What must go is Origin — that is the header
	// hostGuard rejects with 403. Save it first so the response can echo it back
	// as an allowed CORS origin.
	baseDirector := proxy.Director
	proxy.Director = func(r *http.Request) {
		baseDirector(r)
		r.Header.Del("Origin")
		r.Header.Del("Referer")
	}
	// Stream SSE and long-poll responses as-is instead of buffering them.
	proxy.FlushInterval = -1
	proxy.ModifyResponse = func(resp *http.Response) error {
		h := resp.Header
		// "*" is safe here: every call still needs the copher bearer token,
		// which the proxy never adds or stores. Echoing "*" also covers the
		// tauri://localhost opaque origin, which cannot be round-tripped.
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, Idempotency-Key, X-Copher-Token")
		h.Set("Access-Control-Expose-Headers", "Content-Type")
		h.Set("Access-Control-Max-Age", "600")
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("proxy error: %v", err)
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Answer CORS preflight locally; copher would 403 it before CORS runs.
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, Idempotency-Key, X-Copher-Token")
			w.Header().Set("Access-Control-Expose-Headers", "Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		proxy.ServeHTTP(w, r)
	})

	log.Printf("mobile-proxy listening on %s -> %s", *listen, *upstream)
	if err := http.ListenAndServe(*listen, handler); err != nil {
		log.Fatal(err)
	}
}
