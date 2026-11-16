package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"copher/internal/config"
)

// noticeRe matches a whole truncation notice, blank lines included, and captures
// the byte count it claims.
var noticeRe = regexp.MustCompile("\n\n" + `\.\.\. (\d+) bytes truncated(?:; full output: \S+)? \.\.\.` + "\n\n")

// spillEnv records what the shell handed over for safekeeping.
type spillEnv struct {
	Env
	saved []string
}

func newSpillEnv(t *testing.T) *spillEnv {
	t.Helper()
	dir := t.TempDir()
	e := &spillEnv{}
	e.Config = &config.Config{Limits: config.Limits{ToolOutputBytes: 2000}}
	e.SpillFile = func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("read spilled file: %v", err)
			return ""
		}
		dest := filepath.Join(dir, fmt.Sprintf("blob-%d", len(e.saved)))
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			t.Error(err)
			return ""
		}
		e.saved = append(e.saved, dest)
		return dest
	}
	return e
}

func shellOut(t *testing.T, e *spillEnv, command string) (string, error) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	res, err := (Shell{}).Execute(context.Background(), &e.Env, raw)
	return res.Output, err
}

func TestLongCommandOutputSpillsTheFullBytes(t *testing.T) {
	e := newSpillEnv(t)
	want := 200 * len("line 000\n")
	out, err := shellOut(t, e, `for i in $(seq -w 0 199); do echo "line $i"; done`)
	if err != nil {
		t.Fatalf("Execute: %v (output %q)", err, out)
	}
	if len(e.saved) != 1 {
		t.Fatalf("spills = %v, want exactly one", e.saved)
	}
	data, err := os.ReadFile(e.saved[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != want {
		t.Fatalf("spilled %d bytes, the command printed %d", len(data), want)
	}
	if !strings.Contains(out, "full output: "+e.saved[0]) {
		t.Fatalf("notice does not name the file: %q", out)
	}
	// The count has to describe this preview rather than the configured budget:
	// the dropped bytes are whatever the head and tail did not keep.
	loc := noticeRe.FindStringIndex(out)
	if loc == nil {
		t.Fatalf("no truncation notice in %q", out)
	}
	dropped, err := strconv.Atoi(noticeRe.FindStringSubmatch(out)[1])
	if err != nil {
		t.Fatalf("unreadable notice %q", out[loc[0]:loc[1]])
	}
	if kept := len(out) - (loc[1] - loc[0]); kept+dropped != len(data) {
		t.Fatalf("notice says %d dropped and the preview keeps %d, but the output was %d",
			dropped, kept, len(data))
	}
	if len(out) > e.Config.Limits.ToolOutputBytes {
		t.Fatalf("preview of %d bytes crosses the %d byte limit",
			len(out), e.Config.Limits.ToolOutputBytes)
	}
}

func TestShortCommandOutputIsNotSpilled(t *testing.T) {
	e := newSpillEnv(t)
	out, err := shellOut(t, e, "printf 'hello\\n'")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.saved) != 0 {
		t.Fatalf("a short output spilled %v", e.saved)
	}
	if strings.Contains(out, "truncated") {
		t.Fatalf("short output carries a notice: %q", out)
	}
}

func TestFailingCommandStillSpills(t *testing.T) {
	e := newSpillEnv(t)
	out, err := shellOut(t, e, "for i in $(seq 0 2000); do echo x; done; exit 3")
	if err == nil {
		t.Fatal("a failing command must report the failure")
	}
	if len(e.saved) != 1 {
		t.Fatalf("spills = %v, want one", e.saved)
	}
	if !strings.Contains(out, "full output: ") {
		t.Fatalf("error output lost the path: %q", out)
	}
}

func TestCappedBufferNoticeCountsKeptBytes(t *testing.T) {
	b := newCappedBuffer(100)
	full := strings.Repeat("a", 40) + strings.Repeat("b", 300)
	if _, err := b.Write([]byte(full)); err != nil {
		t.Fatal(err)
	}
	if !b.over() {
		t.Fatal("340 bytes did not overflow a 100 byte budget")
	}
	got := b.render("/state/blob/x")
	if !strings.HasPrefix(got, strings.Repeat("a", 40)) {
		t.Fatalf("head lost: %q", got)
	}
	if !strings.HasSuffix(got, "b") {
		t.Fatalf("tail lost: %q", got[len(got)-40:])
	}
	// 40 bytes of head and 60 of tail were kept, so 240 are gone: counting the
	// budget instead of the kept bytes would overstate what the reader missed.
	if !strings.Contains(got, "240 bytes truncated; full output: /state/blob/x") {
		t.Fatalf("notice is wrong: %q", got)
	}
	if !b.over() || newCappedBuffer(100).over() {
		t.Fatal("over() disagrees with the byte counts")
	}
}
