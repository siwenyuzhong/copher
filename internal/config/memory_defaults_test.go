package config

import "testing"

// Memory is durable context that makes later sessions cheaper, so both the store
// and the capture side are on out of the box. A user who does not want the extra
// small-model call per turn can still turn capture off explicitly.
func TestMemoryDefaultsOnIncludingCapture(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if !cfg.Memory.Enabled {
		t.Fatal("memory.enabled should default on")
	}
	if !cfg.Memory.AutoCapture {
		t.Fatal("memory.autoCapture should default on")
	}

	off := writeAndLoad(t, `{"memory":{"autoCapture":false}}`)
	if off.Memory.AutoCapture {
		t.Fatal("explicit autoCapture:false should be respected")
	}
}
