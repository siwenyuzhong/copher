package version

import (
	"regexp"
	"strings"
	"testing"
)

// The version string is what a provider log and an MCP handshake see, and the user
// agent is built out of it: a half-edited Version would show up as a client that
// identifies itself inconsistently.
func TestVersionIsASemverAndTheUserAgentFollowsIt(t *testing.T) {
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(Version) {
		t.Fatalf("Version = %q, want major.minor.patch", Version)
	}
	if UserAgent != "copher/"+Version {
		t.Fatalf("UserAgent = %q", UserAgent)
	}
	if strings.ContainsAny(UserAgent, " \n") {
		t.Fatalf("UserAgent %q cannot go in an HTTP header", UserAgent)
	}
}
