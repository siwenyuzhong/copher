package httpapi_test

import (
	"net/http"
	"strings"
	"testing"

	"copher/internal/core"
)

// The per-call stop button is always visible, but it must not always claim to
// have worked: a callID with nothing running behind it answers as a refusal,
// or the person trusts a click that stopped nothing.
func TestEndingACallThatIsNotRunningSaysSo(t *testing.T) {
	a := newJobAPI(t, nil)
	var meta core.Session
	a.must(http.MethodPost, "/api/sessions", a.owner, map[string]any{"title": "kill"}, &meta)
	code, data := a.call(http.MethodPost, "/api/sessions/"+meta.ID+"/tools/call_nope/interrupt", a.owner, nil)
	if code != http.StatusNotFound {
		t.Fatalf("ending a call that never ran -> %d: %s", code, data)
	}
	if !strings.Contains(string(data), "not running") {
		t.Fatalf("the refusal must say the call is not running: %s", data)
	}
}
