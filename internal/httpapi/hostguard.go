package httpapi

import (
	"net/http"
	"net/url"
	"strings"

	"copher/internal/core"
)

// hostGuard is the answer to a server that is only reachable from this machine but is
// addressed by name from somewhere else: DNS rebinding. A page on a domain the
// attacker controls is loaded in the victim's browser, its record is re-pointed at
// 127.0.0.1, and the browser then sends same-origin requests — token included, if any
// request ever carried one — to the local API. The path and the credentials look
// legitimate; only the Host says otherwise, so this middleware reads the Host.
//
// It is installed only where a token exists. A server with no token has nothing for a
// rebinding page to steal, and refusing unnamed hosts there would break the test
// suite's httptest requests, which arrive with Host: example.com by default.
func (s *Server) hostGuard(next http.Handler) http.Handler {
	token := strings.TrimSpace(s.d.Cfg.Server.Token)
	if token == "" && len(s.d.Cfg.Server.Keys) == 0 {
		return next
	}
	allowed := s.d.Cfg.Server.AllowedHosts
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := core.SplitHost(r.Host)
		// An address cannot be re-pointed by DNS, so every IP literal this server
		// actually answered — loopback, a LAN address, a container's bridge — is the
		// operator's own choice and passes.
		if !core.IsIPLiteral(host) && !strings.EqualFold(host, "localhost") && !matchHost(allowed, host) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "the host " + r.Host + " is not served by this server; if it is a name you own, " +
					"add it to server.allowedHosts",
			})
			return
		}
		// The second layer: a request that reached the right host still announces
		// where the page driving it came from, and a page from elsewhere has no
		// business calling this API with the user's token. A request with no Origin
		// header is a command line, a health probe, or another server, and is left to
		// the token check alone.
		if origin := r.Header.Get("Origin"); origin != "" && !sameSite(origin, host, allowed, s.d.Cfg.Server.CORS) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "the origin " + origin + " is not allowed to reach this server",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sameSite reports whether an Origin header may drive this server: the page it comes
// from is on the very host being addressed, or that origin was listed by the
// operator — as a host we serve, or as a cross-origin client.
func sameSite(origin, host string, allowedHosts, cors []string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	oh := core.SplitHost(u.Host)
	if strings.EqualFold(oh, host) {
		return true
	}
	return matchHost(allowedHosts, oh) || matchOrigin(cors, origin)
}

// matchHost reports whether a bare hostname is listed. Entries are names, optionally
// with a leading "*." for a domain's subdomains; "*." does not match the apex itself,
// which is a different host with a different right to be served.
func matchHost(allowed []string, host string) bool {
	h := strings.ToLower(host)
	for _, a := range allowed {
		a = strings.ToLower(strings.TrimSpace(a))
		switch {
		case a == "":
			continue
		case a == "*":
			return true
		case strings.HasPrefix(a, "*."):
			if strings.HasSuffix(h, a[1:]) && h != a[2:] {
				return true
			}
		default:
			if h == a {
				return true
			}
		}
	}
	return false
}
