package mcpsrv

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"copher/internal/id"
)

// HTTPHandler serves the same server over the streamable HTTP transport: POST for
// requests, GET for the notification stream, DELETE to hang up. It is what lets a
// remote client — including Copher's own mcp client — talk to a running Copher.
func (s *Server) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleHTTP)
	return mux
}

// stream is one open GET connection: the only way to tell a client that something
// changed without waiting to be asked.
type stream struct {
	notes chan rpcNotify
	done  chan struct{}
	once  sync.Once
}

// sessions is the set of ids this server minted. A stream is optional, so the two
// are tracked apart: a POST-only client still has to present an id it was given.
type sessionSet struct {
	mu      sync.Mutex
	live    map[string]bool
	streams map[string]*stream
}

func (ss *sessionSet) know(sid string) bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.live[sid]
}

func (ss *sessionSet) add(sid string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.live == nil {
		ss.live = map[string]bool{}
	}
	ss.live[sid] = true
}

func (ss *sessionSet) drop(sid string) *stream {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	delete(ss.live, sid)
	st := ss.streams[sid]
	delete(ss.streams, sid)
	return st
}

func (ss *sessionSet) open(sid string, st *stream) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.streams == nil {
		ss.streams = map[string]*stream{}
	}
	if ss.live == nil {
		ss.live = map[string]bool{}
	}
	ss.streams[sid] = st
	ss.live[sid] = true
}

func (ss *sessionSet) close(sid string) *stream {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	st := ss.streams[sid]
	delete(ss.streams, sid)
	return st
}

func (ss *sessionSet) allStreams() []*stream {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	out := make([]*stream, 0, len(ss.streams))
	for _, st := range ss.streams {
		out = append(out, st)
	}
	return out
}

func (s *Server) handleHTTP(w http.ResponseWriter, r *http.Request) {
	sid := r.Header.Get("Mcp-Session-Id")
	if sid == "" {
		sid = r.URL.Query().Get("sessionId")
	}
	switch r.Method {
	case http.MethodGet:
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			http.Error(w, "expected an event stream", http.StatusNotAcceptable)
			return
		}
		s.openStream(w, r, sid)
	case http.MethodDelete:
		if st := s.sessions.drop(sid); st != nil {
			st.once.Do(func() { close(st.done) })
		}
		w.WriteHeader(http.StatusAccepted)
	case http.MethodPost:
		s.post(w, r, sid)
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) post(w http.ResponseWriter, r *http.Request, sid string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	trimmed := trimSpace(body)
	if len(trimmed) == 0 {
		http.Error(w, "empty body", http.StatusBadRequest)
		return
	}
	// An unknown id means the client is talking to a server that never handed it
	// one: refusing is the only way to keep two processes from sharing a session.
	if sid != "" && !s.sessions.know(sid) {
		http.Error(w, "unknown mcp session", http.StatusNotFound)
		return
	}
	replies, isBatch := s.dispatch(r.Context(), trimmed)
	if len(replies) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if sid == "" {
		// The handshake is the only request that may arrive without an id, and the
		// id it gets back is what every later request has to present.
		sid = "mcp-" + id.New("sess")
		s.sessions.add(sid)
		w.Header().Set("Mcp-Session-Id", sid)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	var payload any = replies
	if !isBatch && len(replies) == 1 {
		payload = replies[0]
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		s.log.Warn("mcp http write failed", "err", err)
	}
}

// dispatch answers a body, which is either one request or a JSON array of them.
// The bool reports the batch case, because a batch must come back as an array even
// when only one of its requests deserved a reply.
func (s *Server) dispatch(ctx context.Context, body []byte) ([]rpcReply, bool) {
	if body[0] == '[' {
		var reqs []rpcRequest
		if err := json.Unmarshal(body, &reqs); err != nil {
			return []rpcReply{{JSONRPC: "2.0", Error: newError(codeParseError, err.Error())}}, true
		}
		var out []rpcReply
		for _, req := range reqs {
			if rep, ok := s.serve(ctx, req); ok {
				out = append(out, rep)
			}
		}
		return out, true
	}
	req, err := parseOne(body)
	if err != nil {
		return []rpcReply{{JSONRPC: "2.0", Error: newError(codeParseError, err.Error())}}, false
	}
	rep, ok := s.serve(ctx, req)
	if !ok {
		return nil, false
	}
	return []rpcReply{rep}, false
}

func (s *Server) openStream(w http.ResponseWriter, r *http.Request, sid string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported here", http.StatusNotImplemented)
		return
	}
	if sid == "" {
		sid = "mcp-" + id.New("sess")
	}
	st := &stream{notes: make(chan rpcNotify, 32), done: make(chan struct{})}
	s.sessions.open(sid, st)
	defer s.sessions.close(sid)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Mcp-Session-Id", sid)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-st.done:
			return
		case note := <-st.notes:
			data, err := json.Marshal(note)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
			flusher.Flush()
		case <-ticker.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// Announce pushes a server-initiated notification to every open stream. A client
// that only ever asks questions ignores it; a client listening for
// notifications/tools/list_changed re-reads the tool list because of it.
func (s *Server) Announce(method string, params map[string]any) {
	n := rpcNotify{JSONRPC: "2.0", Method: method, Params: params}
	for _, st := range s.sessions.allStreams() {
		select {
		case st.notes <- n:
		default:
			// A stream nobody is reading must not stall the others.
		}
	}
	// A stdio client gets the same push: it is one process on the other end of a
	// pipe, and re-asking for a list it was told might change is the only
	// alternative, which is polling.
	s.mu.Lock()
	sink := s.push
	s.mu.Unlock()
	if sink != nil {
		select {
		case sink <- n:
		default:
		}
	}
}
