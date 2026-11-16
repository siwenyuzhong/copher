package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/tool"
)

func TestReadLoopDispatchesNotifications(t *testing.T) {
	c := &stdioClient{wait: map[int64]chan rpcResponse{}}
	var (
		mu  sync.Mutex
		got []string
		wg  sync.WaitGroup
	)
	wg.Add(2)
	c.setNotifier(func(method string) {
		mu.Lock()
		got = append(got, method)
		mu.Unlock()
		wg.Done()
	})
	in := `{"jsonrpc":"2.0","method":"notifications/message","params":{}}
{"jsonrpc":"2.0","method":"notifications/tools/list_changed","params":{}}
{"jsonrpc":"2.0","id":7,"result":{}}
`
	go c.readLoop(strings.NewReader(in))

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("notifications were not dispatched: %v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, ",") != "notifications/message,notifications/tools/list_changed" {
		t.Fatalf("dispatched: %v", got)
	}
}

func TestNotifierIsOptional(t *testing.T) {
	// A response with no registered callback must still be delivered, and a
	// notification must not block the loop or panic.
	c := &stdioClient{wait: map[int64]chan rpcResponse{}}
	ch := make(chan rpcResponse, 1)
	c.wait[3] = ch
	go c.readLoop(strings.NewReader(
		"{\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n" +
			"{\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{\"ok\":true}}\n"))
	select {
	case resp := <-ch:
		if resp.ID != 3 {
			t.Fatalf("response id: %+v", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a notification stopped the response from arriving")
	}
}

// A Streamable HTTP server pushes the same notification on its GET stream. Nothing
// else tells a client that the tool list moved, so this is the whole hot-update
// story for remote servers.
func TestHTTPStreamPushReachesTheNotifier(t *testing.T) {
	got := make(chan string, 4)
	accepted := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			// A frame that is a response to something else must be ignored, so the
			// stream carries one of each.
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":9,\"result\":{}}\n\n")
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
			if fl != nil {
				fl.Flush()
			}
			close(accepted)
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}`)
	}))
	defer ts.Close()

	c := newHTTPClient(config.MCPServer{Type: "remote", URL: ts.URL, Timeout: 2 * time.Second}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.setNotifier("remote-test", discardLog(), ctx, func(method string) { got <- method })

	select {
	case <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("the server never saw the stream request")
	}
	select {
	case method := <-got:
		if method != "notifications/tools/list_changed" {
			t.Fatalf("dispatched %q", method)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the pushed notification never reached the notifier")
	}
	c.Close()
}

// The pushed notification is only worth having if the tool set the agent can
// actually call moves with it: refreshTools re-reads the list and ReplacePrefix
// swaps it in, so a tool the server dropped stops being offered.
func TestHTTPListChangedRebuildsTheRegistry(t *testing.T) {
	var (
		mu       sync.Mutex
		messages []string
		changed  bool
		push     = make(chan struct{})
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-push:
				io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
				if fl != nil {
					fl.Flush()
				}
				<-r.Context().Done()
			case <-r.Context().Done():
			}
			return
		}
		var req rpcRequest
		data, _ := io.ReadAll(r.Body)
		json.Unmarshal(data, &req)
		mu.Lock()
		messages = append(messages, req.Method)
		mu.Unlock()
		result := `{"protocolVersion":"2024-11-05"}`
		switch req.Method {
		case "tools/list":
			mu.Lock()
			if changed {
				result = `{"tools":[{"name":"beta","description":"the new one"}]}`
			} else {
				result = `{"tools":[{"name":"alpha","description":"the old one"},{"name":"beta","description":"not offered yet"}]}`
			}
			mu.Unlock()
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, req.ID, result)
	}))
	defer ts.Close()

	cfg := &config.Config{}
	cfg.MCP.Servers = map[string]config.MCPServer{
		"demo": {Type: "remote", URL: ts.URL, Timeout: 3 * time.Second},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := Start(ctx, cfg, discardLog(), t.TempDir())
	defer m.Close()
	reg := tool.NewRegistry()
	m.Register(reg)
	if _, ok := reg.Get("demo_alpha"); !ok {
		t.Fatalf("the first tool list never reached the registry: %v", reg.Names())
	}

	// The server drops alpha and keeps beta; only the push tells the client.
	mu.Lock()
	changed = true
	mu.Unlock()
	close(push)
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		got := append([]string(nil), messages...)
		mu.Unlock()
		if _, ok := reg.Get("demo_alpha"); ok {
			if time.Now().After(deadline) {
				t.Fatalf("a dropped tool is still offered after the push: %v (rpc %v)", reg.Names(), got)
			}
		} else {
			if _, ok := reg.Get("demo_beta"); !ok {
				t.Fatalf("the surviving tool disappeared: %v", reg.Names())
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The manager's own view has to agree, or the next turn would advertise the
	// list the server no longer has.
	var names []string
	for _, tl := range m.Tools() {
		names = append(names, tl.Name())
	}
	if strings.Join(names, ",") != "demo_beta" {
		t.Fatalf("manager tools after the refresh: %v", names)
	}
}

// A server that answers 405 to GET simply has no push channel: the client must
// stop trying instead of reopening the stream forever. The check has to cross the
// one second reconnect interval, because a loop that only stops on its first pass
// looks identical for a moment.
func TestHTTPStreamIsOptional(t *testing.T) {
	var gets atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gets.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer ts.Close()

	c := newHTTPClient(config.MCPServer{Type: "remote", URL: ts.URL, Timeout: 2 * time.Second}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.setNotifier("remote-test", discardLog(), ctx, func(string) {})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && gets.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if gets.Load() == 0 {
		t.Fatal("no stream request was ever attempted")
	}
	time.Sleep(1500 * time.Millisecond)
	if n := gets.Load(); n != 1 {
		t.Fatalf("a server without a push channel was polled %d times", n)
	}
	c.Close()
}
