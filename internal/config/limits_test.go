package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A per-call ceiling and a retention window are both numbers somebody configures
// once and never looks at again, so the defaults have to be the ones that are right
// on the first run rather than the ones that happen to be easy to type.
func TestToolTimeoutAndRetentionDefaults(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if got := cfg.Limits.ToolTimeout; got != 5*time.Minute {
		t.Fatalf("limits.toolTimeout default = %v, want 5m", got)
	}
	r := cfg.Retention
	if !r.Enabled {
		t.Fatal("retention must be on: an unbounded event log is a leak, not a policy")
	}
	if r.Events != 5000 {
		t.Fatalf("retention.events = %d, want 5000", r.Events)
	}
	if r.Blobs != 720*time.Hour {
		t.Fatalf("retention.blobs = %v, want 720h", r.Blobs)
	}
	// Deleting conversations is the one part that destroys something a user might
	// still want, so it stays off until it is asked for.
	if r.Sessions != 0 {
		t.Fatalf("retention.sessions = %v, want off", r.Sessions)
	}
	// The same reasoning covers the snapshot refs: deleting a year of snapshots is not
	// something a number that arrived by default should do.
	if r.RefsAge != 0 {
		t.Fatalf("retention.refsAge = %v, want off", r.RefsAge)
	}
	if r.RefsKeep != 20 {
		t.Fatalf("retention.refsKeep = %d, want the newest 20 kept whenever the gate is on", r.RefsKeep)
	}
	if r.Tick != 6*time.Hour {
		t.Fatalf("retention.tick = %v, want 6h", r.Tick)
	}
}

func TestRetentionSectionsAreLayered(t *testing.T) {
	cfg := writeAndLoad(t, `{
	  "limits": {"toolTimeout": "90s"},
	  "retention": {"enabled": true, "events": 100, "blobs": "10m", "sessions": "1h", "tick": "30m",
	                "refsAge": "2160h", "refsKeep": 5}
	}`)
	if got := cfg.Limits.ToolTimeout; got != 90*time.Second {
		t.Fatalf("limits.toolTimeout = %v, want 90s", got)
	}
	r := cfg.Retention
	if r.Events != 100 || r.Blobs != 10*time.Minute || r.Sessions != time.Hour || r.Tick != 30*time.Minute {
		t.Fatalf("retention = %+v", r)
	}
	if r.RefsAge != 2160*time.Hour || r.RefsKeep != 5 {
		t.Fatalf("retention refs = %v / %d, want 2160h kept above 5 refs", r.RefsAge, r.RefsKeep)
	}
}

// A keep of zero reads like "keep none" and means, in the only implementation that has
// a floor at all, "as few as the policy allows" — one ref, so a pass can never be the
// thing that leaves a workspace with nothing to go back to.
func TestRefsKeepOfZeroMeansTheFloorNotNothing(t *testing.T) {
	cfg := writeAndLoad(t, `{"retention":{"refsKeep":0,"refsAge":"1h"}}`)
	if cfg.Retention.RefsKeep != 1 {
		t.Fatalf("refsKeep = %d, want the one-ref floor", cfg.Retention.RefsKeep)
	}
	writeAndExpect(t, `{"retention":{"refsKeep":-1}}`, "retention.refsKeep")
	// The age is a duration like the other two windows, so a mistyped one is named
	// rather than quietly leaving every snapshot ref in place forever.
	writeAndExpect(t, `{"retention":{"refsAge":"a few months"}}`, "retention.refsAge")
}

// A turn that is allowed to run for thirty minutes cannot be interrupted by a tool
// deadline of an hour: the turn boundary is the real one, and honouring the larger
// number would mean a tool that outlives the work it belongs to.
func TestToolTimeoutCannotOutliveTheTurn(t *testing.T) {
	cfg := writeAndLoad(t, `{"limits": {"turnTimeout": "4m", "toolTimeout": "1h"}}`)
	if got := cfg.Limits.ToolTimeout; got != 4*time.Minute {
		t.Fatalf("limits.toolTimeout = %v, want it clamped to the 4m turn", got)
	}
	cfg = writeAndLoad(t, `{"limits": {"turnTimeout": "30m", "toolTimeout": "1h"}}`)
	if got := cfg.Limits.ToolTimeout; got != 30*time.Minute {
		t.Fatalf("limits.toolTimeout = %v, want 30m", got)
	}
}

// An unparseable window is reported by its own field name, or the reader has to
// guess which of the durations in the file is the one they mistyped.
func TestRetentionAndToolTimeoutRejectBadDurations(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"retention": {"blobs": "seven days"}}`, "retention.blobs"},
		{`{"retention": {"sessions": "5"}}`, "retention.sessions"},
		{`{"retention": {"tick": "six"}}`, "retention.tick"},
		{`{"limits": {"toolTimeout": "5 minutes"}}`, "limits.toolTimeout"},
		{`{"limits": {"turnAskAfter": "half an hour"}}`, "limits.turnAskAfter"},
		{`{"limits": {"steerForceAfter": "in a jiffy"}}`, "limits.steerForceAfter"},
		{`{"limits": {"streamIdleTimeout": "forever"}}`, "limits.streamIdleTimeout"},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, ".copher", "config.json")
		if err := os.WriteFile(p, []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(dir)
		if err == nil {
			t.Fatalf("%s loaded a duration that is not one: %s", tc.want, tc.body)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error says %q", tc.want, err)
		}
	}
}

// A negative window is not a request to delete everything older than the future; it
// is a mis-typed sign, and the safe reading is the one that keeps data.
func TestRetentionClampsNonsenseToNoOp(t *testing.T) {
	cfg := writeAndLoad(t, `{"retention": {"events": -5, "blobs": "-1h", "tick": "0s"}}`)
	if cfg.Retention.Events != 0 {
		t.Fatalf("retention.events = %d, want 0 so nothing is pruned", cfg.Retention.Events)
	}
	if cfg.Retention.Blobs > 0 {
		t.Fatalf("retention.blobs = %v, want a window that frees nothing", cfg.Retention.Blobs)
	}
}

// Zero on either ceiling is not a blank to be filled in: it is the request to stop
// counting, and the shipped default is that request. A turn that is merely long is
// not a turn that is wrong, so the boundary moved from a number nobody chose to a
// question a person answers. These pin the arithmetic down, because the old code
// turned 0 back into 50 and 30 and there was no way to say "unlimited" at all.
func TestZeroCeilingsMeanUnlimitedNotDefault(t *testing.T) {
	d := Default()
	if d.Limits.MaxSteps != 0 || d.Limits.MaxToolCalls != 0 {
		t.Fatalf("Default() ceilings = %d/%d, want 0/0 so a turn ends when the model stops",
			d.Limits.MaxSteps, d.Limits.MaxToolCalls)
	}
	cfg := writeAndLoad(t, `{"limits": {"maxSteps": 0, "maxToolCalls": 0}}`)
	if cfg.Limits.MaxSteps != 0 || cfg.Limits.MaxToolCalls != 0 {
		t.Fatalf("finalize() rewrote the ceilings to %d/%d", cfg.Limits.MaxSteps, cfg.Limits.MaxToolCalls)
	}
	// A mis-typed sign is the same request, read the safe way: counted nowhere.
	neg := writeAndLoad(t, `{"limits": {"maxSteps": -1, "maxToolCalls": -1}}`)
	if neg.Limits.MaxSteps != 0 || neg.Limits.MaxToolCalls != 0 {
		t.Fatalf("negative ceilings = %d/%d, want 0/0", neg.Limits.MaxSteps, neg.Limits.MaxToolCalls)
	}
	// An explicit number still means exactly that number.
	set := writeAndLoad(t, `{"limits": {"maxSteps": 8, "maxToolCalls": 3}}`)
	if set.Limits.MaxSteps != 8 || set.Limits.MaxToolCalls != 3 {
		t.Fatalf("ceilings = %d/%d, want 8/3", set.Limits.MaxSteps, set.Limits.MaxToolCalls)
	}
}

// The check-in is on unless somebody says otherwise, and it fires on whichever of
// the two thresholds arrives first. Turning it off entirely is the one way to get a
// long turn that asks nothing and stops nowhere, so `turnAsk: false` has to work.
func TestLongTurnCheckInDefaults(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if !cfg.Limits.TurnAskWanted() {
		t.Fatal("the long-turn question must be asked by default")
	}
	if cfg.Limits.TurnAskCalls != 80 {
		t.Fatalf("turnAskCalls = %d, want 80", cfg.Limits.TurnAskCalls)
	}
	if cfg.Limits.TurnAskAfter != 8*time.Minute {
		t.Fatalf("turnAskAfter = %v, want 8m", cfg.Limits.TurnAskAfter)
	}
	off := writeAndLoad(t, `{"limits": {"turnAsk": false, "turnAskCalls": 20, "turnAskAfter": "1m"}}`)
	if off.Limits.TurnAskWanted() {
		t.Fatal("turnAsk: false must be honoured")
	}
	if off.Limits.TurnAskCalls != 20 || off.Limits.TurnAskAfter != time.Minute {
		t.Fatalf("thresholds = %d/%v, want 20/1m", off.Limits.TurnAskCalls, off.Limits.TurnAskAfter)
	}
	// A zero on one axis silences that axis; the engine only asks when at least one
	// threshold survives, so 0/0 is a turn that is never interrupted.
	quiet := writeAndLoad(t, `{"limits": {"turnAskCalls": 0, "turnAskAfter": "0s"}}`)
	if quiet.Limits.TurnAskCalls != 0 || quiet.Limits.TurnAskAfter != 0 {
		t.Fatalf("quiet thresholds = %d/%v, want 0/0s", quiet.Limits.TurnAskCalls, quiet.Limits.TurnAskAfter)
	}
}

// How long an interjection is allowed to go unread before the turn is made to read
// it. The shipped window is the compromise: long enough that a step which was about
// to finish anyway finishes, short enough that a person is not ignored for the length
// of a delegated task. Zero is not a blank, it is the old behaviour — a steer waits
// for whatever boundary the model feels like.
func TestSteerForceWindow(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if cfg.Limits.SteerForce != 30*time.Second {
		t.Fatalf("steerForceAfter default = %v, want 30s", cfg.Limits.SteerForce)
	}
	set := writeAndLoad(t, `{"limits": {"steerForceAfter": "5s"}}`)
	if set.Limits.SteerForce != 5*time.Second {
		t.Fatalf("steerForceAfter = %v, want 5s", set.Limits.SteerForce)
	}
	off := writeAndLoad(t, `{"limits": {"steerForceAfter": "0s"}}`)
	if off.Limits.SteerForce != 0 {
		t.Fatalf("steerForceAfter 0s = %v, want forcing off", off.Limits.SteerForce)
	}
	// A mis-typed sign is read the safe way: nothing gets interrupted.
	neg := writeAndLoad(t, `{"limits": {"steerForceAfter": "-1m"}}`)
	if neg.Limits.SteerForce != 0 {
		t.Fatalf("steerForceAfter -1m = %v, want forcing off", neg.Limits.SteerForce)
	}
}

// How long a turn waits on a model stream that has gone silent. A weak or
// overloaded model can accept the request and then send nothing, and without
// this the turn sits on the whole turnTimeout (an hour by default). The shipped
// window is 90s; "0s" is the explicit request to wait it out, like the old
// behaviour; a negative value reads the same safe way (off).
func TestStreamIdleWindow(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if cfg.Limits.StreamIdleTimeout != 90*time.Second {
		t.Fatalf("streamIdleTimeout default = %v, want 90s", cfg.Limits.StreamIdleTimeout)
	}
	set := writeAndLoad(t, `{"limits": {"streamIdleTimeout": "2m"}}`)
	if set.Limits.StreamIdleTimeout != 2*time.Minute {
		t.Fatalf("streamIdleTimeout = %v, want 2m", set.Limits.StreamIdleTimeout)
	}
	off := writeAndLoad(t, `{"limits": {"streamIdleTimeout": "0s"}}`)
	if off.Limits.StreamIdleTimeout != 0 {
		t.Fatalf("streamIdleTimeout 0s = %v, want the guard off", off.Limits.StreamIdleTimeout)
	}
	neg := writeAndLoad(t, `{"limits": {"streamIdleTimeout": "-1m"}}`)
	if neg.Limits.StreamIdleTimeout != 0 {
		t.Fatalf("streamIdleTimeout -1m = %v, want the guard off", neg.Limits.StreamIdleTimeout)
	}
}

// The repetition-loop correction budget: how many times one turn re-asks after the
// stream degenerates into the same sentence. Shipped as two; a number is honoured;
// zero and a mis-typed sign fall back to the shipped two.
func TestLoopBreaksDefaultAndOverride(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if cfg.Limits.LoopBreaks != 2 {
		t.Fatalf("limits.loopBreaks default = %d, want 2", cfg.Limits.LoopBreaks)
	}
	set := writeAndLoad(t, `{"limits": {"loopBreaks": 5}}`)
	if set.Limits.LoopBreaks != 5 {
		t.Fatalf("limits.loopBreaks = %d, want 5", set.Limits.LoopBreaks)
	}
	zero := writeAndLoad(t, `{"limits": {"loopBreaks": 0}}`)
	if zero.Limits.LoopBreaks != 2 {
		t.Fatalf("limits.loopBreaks 0 = %d, want the shipped 2", zero.Limits.LoopBreaks)
	}
	neg := writeAndLoad(t, `{"limits": {"loopBreaks": -1}}`)
	if neg.Limits.LoopBreaks != 2 {
		t.Fatalf("limits.loopBreaks -1 = %d, want the shipped 2", neg.Limits.LoopBreaks)
	}
}

// The progress guard is on unless the profile explicitly turns it off: a model
// that only thinks out loud or acts without a plan is the problem it exists
// for, and a config built in code (no pointer) must behave like the shipped
// default rather than silently disabling it.
func TestProgressGuardSwitch(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if !cfg.Limits.ProgressGuardWanted() {
		t.Fatal("progressGuard default = off, want on")
	}
	off := writeAndLoad(t, `{"limits": {"progressGuard": false}}`)
	if off.Limits.ProgressGuardWanted() {
		t.Fatal("progressGuard false = on, want off")
	}
	on := writeAndLoad(t, `{"limits": {"progressGuard": true}}`)
	if !on.Limits.ProgressGuardWanted() {
		t.Fatal("progressGuard true = off, want on")
	}
}
