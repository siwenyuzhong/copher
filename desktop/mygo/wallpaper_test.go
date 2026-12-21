package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWallpaperDataURL(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]string{
		"a.png":  "data:image/png;base64,",
		"b.JPG":  "data:image/jpeg;base64,",
		"c.jpeg": "data:image/jpeg;base64,",
		"d.webp": "data:image/webp;base64,",
		"e.gif":  "data:image/gif;base64,",
		"f.bmp":  "data:image/bmp;base64,",
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := wallpaperDataURL(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.HasPrefix(got, want) {
			t.Fatalf("%s -> %q, want prefix %q", name, got, want)
		}
	}
}
