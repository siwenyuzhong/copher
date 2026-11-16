package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"copher/internal/update"
	"copher/internal/version"
)

// The update endpoints exist for the desktop Settings page: the sidecar checks
// the release manifest and replaces its own binary, then the shell restarts the
// app. The manifest address is the server's own configuration, never a field of
// the request — a client that could name the URL could name any binary to
// download and run.
var updateApplyMu sync.Mutex

func (s *Server) updateCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	c, err := update.CheckManifest(ctx, version.Version, update.ManifestURL())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// updateApply streams NDJSON: one {"progress":{"done":n,"total":m}} line per
// downloaded chunk while the artifact streams in, then a final
// {"updated":true,"version":...} or {"error":...}. A plain JSON answer would
// leave the Settings page staring at a button for the whole download; the
// lines land as they happen, so the page can draw a bar from them.
func (s *Server) updateApply(w http.ResponseWriter, r *http.Request) {
	if !updateApplyMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "更新已在进行中"})
		return
	}
	defer updateApplyMu.Unlock()

	flusher, ok := w.(http.Flusher)
	if !ok {
		s.fail(w, errNotFlusher)
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	// send writes one line and pushes it out at once; a chunk held in a buffer
	// would be a progress bar that moves in pages.
	send := func(v map[string]any) {
		_ = json.NewEncoder(w).Encode(v)
		flusher.Flush()
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	c, err := update.CheckManifest(ctx, version.Version, update.ManifestURL())
	if err != nil {
		send(map[string]any{"error": err.Error()})
		return
	}
	if !c.Newer {
		send(map[string]any{"updated": false, "version": c.Current})
		return
	}
	err = update.ApplyProgress(ctx, c, "",
		nil,
		func(p update.Progress) {
			send(map[string]any{"progress": map[string]any{"done": p.Done, "total": p.Total}})
		},
	)
	if err != nil {
		send(map[string]any{"error": err.Error()})
		return
	}
	// The running process keeps its old inode until it exits; the new binary
	// answers on the next launch. The caller's job is to restart.
	send(map[string]any{"updated": true, "version": c.Latest})
}

// errNotFlusher marks a ResponseWriter that cannot stream; the http server
// always provides one, so this is a guard, not a case a client can trigger.
var errNotFlusher = errNotFlusherType{}

type errNotFlusherType struct{}

func (errNotFlusherType) Error() string { return "streaming unsupported" }
