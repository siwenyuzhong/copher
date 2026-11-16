package shell

import (
	"strings"
	"testing"
)

func lookup(env []string, name string) []string {
	var hits []string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			hits = append(hits, v)
		}
	}
	return hits
}

func TestWithUTF8LocaleFillsAnEmptyEnvironment(t *testing.T) {
	got := WithUTF8Locale([]string{"PATH=/usr/bin", "TERM=xterm-256color"})
	want := utf8Locale()
	for _, name := range []string{"LANG", "LC_CTYPE"} {
		if v := lookup(got, name); len(v) != 1 || v[0] != want {
			t.Errorf("%s = %v, want exactly one %q", name, v, want)
		}
	}
	if v := lookup(got, "LC_ALL"); len(v) != 0 {
		t.Errorf("LC_ALL = %v, want it left alone", v)
	}
	if v := lookup(got, "PATH"); len(v) != 1 || v[0] != "/usr/bin" {
		t.Errorf("PATH = %v, want it carried through", v)
	}
}

// Anything the person already named wins, including a deliberate non-UTF-8 locale:
// the alternative is the app deciding their script should break somewhere else.
func TestWithUTF8LocaleKeepsAStatedLocale(t *testing.T) {
	for _, env := range [][]string{
		{"LANG=C"},
		{"LC_ALL=POSIX", "LANG=C"},
		{"LC_CTYPE=en_US.ISO8859-1"},
	} {
		got := WithUTF8Locale(append([]string{}, env...))
		if len(got) != len(env) {
			t.Errorf("WithUTF8Locale(%q) = %q, want it unchanged", env, got)
		}
	}
}

// An entry that exists but is empty has to be overwritten in place: appending a
// second LANG would leave the empty one first, and a C program reads that one.
func TestWithUTF8LocaleReplacesAnEmptyEntryInPlace(t *testing.T) {
	got := WithUTF8Locale([]string{"LANG=", "PATH=/usr/bin"})
	v := lookup(got, "LANG")
	if len(v) != 1 || v[0] != utf8Locale() {
		t.Errorf("LANG = %v, want exactly one %q", v, utf8Locale())
	}
	for i, kv := range got {
		if kv == "LANG=" {
			t.Errorf("empty LANG survived at %d: %q", i, got)
		}
	}
}
