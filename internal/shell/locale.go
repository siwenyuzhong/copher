package shell

import (
	"runtime"
	"strings"
)

// localeVars are what a C program consults, in that order, to pick its character
// set. None of them is consulted for the terminal's own decoding — only for what the
// programs running inside it believe the bytes mean.
var localeVars = []string{"LC_ALL", "LC_CTYPE", "LANG"}

// WithUTF8Locale gives a spawned shell a UTF-8 locale when its environment promises
// none. A server started from the desktop app inherits no LANG at all (launchd hands
// GUI processes a thin environment), and under the C locale coreutils replaces every
// non-ASCII byte with "?" — so a Chinese filename comes back as ????????, in the
// browser terminal and in the shell tool's output alike.
//
// Anything the person already set wins, including a deliberately non-UTF-8 LC_ALL:
// overruling a stated choice to fix the encoding would be the app deciding the
// script should break somewhere else instead.
func WithUTF8Locale(env []string) []string {
	slots := make(map[string]int, len(localeVars))
	for i, kv := range env {
		name, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		for _, want := range localeVars {
			if name != want {
				continue
			}
			slots[name] = i
			if val != "" {
				return env
			}
		}
	}

	locale := utf8Locale()
	for _, name := range localeVars {
		if name == "LC_ALL" {
			continue
		}
		entry := name + "=" + locale
		if i, ok := slots[name]; ok {
			env[i] = entry
			continue
		}
		env = append(env, entry)
	}
	return env
}

// utf8Locale picks a name every install of the OS actually has: darwin ships
// en_US.UTF-8 and has no C.UTF-8, on linux en_US.UTF-8 exists only if someone
// generated it while C.UTF-8 ships with the libc.
func utf8Locale() string {
	if runtime.GOOS == "darwin" {
		return "en_US.UTF-8"
	}
	return "C.UTF-8"
}
