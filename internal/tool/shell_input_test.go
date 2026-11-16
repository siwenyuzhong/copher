package tool

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The model writes Python-flavoured JSON — background: "True" — and a strict
// decode used to fail the whole call over the spelling. The retry then reached
// for nohup and `&`, which leaves orphaned servers behind. The meaning of the
// value was never in doubt; only its JSON type was wrong.
func TestShellBackgroundAcceptsStringBooleans(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{`true`, true},
		{`false`, false},
		{`"True"`, true},
		{`"true"`, true},
		{`"FALSE"`, false},
		{`"1"`, true},
		{`"0"`, false},
		{`1`, true},
		{`0`, false},
		{`null`, false},
	}
	for _, tc := range cases {
		var in shellInput
		if err := json.Unmarshal([]byte(`{"command":"x","background":`+tc.raw+`}`), &in); err != nil {
			t.Fatalf("background=%s: %v", tc.raw, err)
		}
		if bool(in.Background) != tc.want {
			t.Fatalf("background=%s decoded to %v, want %v", tc.raw, in.Background, tc.want)
		}
	}
	var in shellInput
	if err := json.Unmarshal([]byte(`{"command":"x","background":"maybe"}`), &in); err == nil {
		t.Fatal(`background="maybe" should be refused, not guessed`)
	}
}

// The spelling has to work through the whole call, not just the decoder: this
// is the exact argument set whose failure sent the model down the nohup path.
func TestShellStringTrueStartsBackground(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	res, err := call(t, Shell{}, env, map[string]any{
		"command": "sleep 0.2; echo done", "background": "True",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Started background command") {
		t.Fatalf("background=\"True\" did not detach: %q", res.Output)
	}
}

// A foreground server pins the call until the deadline. The timeout error is
// the harness's one chance to say what the model should have done, so it names
// the alternative instead of leaving the retry to guess.
func TestShellTimeoutPointsAtBackground(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	_, err := call(t, Shell{}, env, map[string]any{
		"command": "sleep 5", "timeout": 200,
	})
	if err == nil {
		t.Fatal("sleep 5 under a 200ms budget should time out")
	}
	if !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "background=true") {
		t.Fatalf("the timeout should name the alternative: %v", err)
	}
}

// A foreground request above the per-tool ceiling is clamped, and the error has to
// report the deadline that actually fired plus the request it overrode — otherwise
// the model sees a number it never asked for and retries the same oversized call.
func TestShellForegroundTimeoutIsCappedAndSaysSo(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.Config.Limits.ToolTimeout = 150 * time.Millisecond
	_, err := call(t, Shell{}, env, map[string]any{
		"command": "sleep 2", "timeout": 5000,
	})
	if err == nil {
		t.Fatal("sleep 2 under a 150ms cap should time out")
	}
	msg := err.Error()
	if !strings.Contains(msg, "150ms") {
		t.Fatalf("error must name the cap that fired: %v", err)
	}
	if !strings.Contains(msg, "requested 5s was capped by limits.toolTimeout=150ms") {
		t.Fatalf("error must explain the clamp: %v", err)
	}
	if !strings.Contains(msg, "background=true") {
		t.Fatalf("error must point at the uncapped alternative: %v", err)
	}
}
