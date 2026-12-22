package main

import (
	"strings"
	"testing"
)

func TestMygoAcceleratorTranslatesTauriSpelling(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"CommandOrControl+Shift+W", "CmdOrCtrl+Shift+W"},
		{"commandorcontrol+alt+j", "CmdOrCtrl+alt+j"},
		{"CmdOrCtrl+K", "CmdOrCtrl+K"},
	} {
		if got := mygoAccelerator(tc.in); got != tc.want {
			t.Errorf("mygoAccelerator(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSettingsRoundTripCarriesWakeFields(t *testing.T) {
	store := NewSettingsStore(t.TempDir())
	in := Settings{Workspace: "/tmp/w", Port: 42110, Token: "tok", Wake: true, WakeHotkey: "CommandOrControl+Shift+W"}
	if err := store.Save(in); err != nil {
		t.Fatal(err)
	}
	got := store.Load()
	if got.Wake != in.Wake || got.WakeHotkey != in.WakeHotkey {
		t.Fatalf("wake settings did not survive: %+v", got)
	}
}

func TestAmbientURLKeepsTokenInFragment(t *testing.T) {
	c := &wakeController{sidecar: &startedSidecar{Port: 42110, Token: "secret", Version: "1.9.1"}}
	u := c.ambientURL("wake")
	if !strings.Contains(u, "ambient=wake") {
		t.Fatalf("ambient marker missing: %s", u)
	}
	if strings.Index(u, "#token=secret") < 0 || strings.Index(u, "ambient=wake") > strings.Index(u, "#") {
		t.Fatalf("ambient marker or fragment is in the wrong place: %s", u)
	}
}
