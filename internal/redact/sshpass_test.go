package redact

import (
	"strings"
	"testing"
)

// sshpass hands ssh a password on the command line, and the command line is what
// a session keeps. No credential-shaped pattern sees a bare `-p 5Ms2...`: the
// secret has no label word around it, only a flag — which is exactly why the
// flag itself has to be the pattern.
func TestMaskerHidesSSHPassPasswords(t *testing.T) {
	m, invalid := New(Config{Enabled: true})
	if len(invalid) > 0 || m == nil {
		t.Fatal("default masker must build")
	}
	for _, line := range []string{
		"sshpass -p 5Ms2Ztg4j4PD ssh root@45.197.145.109 df -h",
		"sshpass -p '5Ms2Ztg4j4PD' ssh root@45.197.145.109 df -h",
		`sshpass -p"5Ms2Ztg4j4PD" ssh host uptime`,
		"sshpass -p5Ms2Ztg4j4PD ssh host uptime",
	} {
		out, n := m.Text(line)
		if strings.Contains(out, "5Ms2Ztg4j4PD") {
			t.Errorf("%q still carries the password: %q", line, out)
		}
		if n == 0 || !strings.Contains(out, "[redacted ssh password]") {
			t.Errorf("%q did not record its masking: %q", line, out)
		}
		// The prefix stays, so the transcript still shows which program was
		// handed a secret rather than pretending nothing was there.
		if !strings.HasPrefix(out, "sshpass -p") {
			t.Errorf("%q lost the command it was masking inside: %q", line, out)
		}
	}

	// The env-var spelling keeps the secret off the line entirely: there is
	// nothing to hide and nothing to mark.
	line := "sshpass -e ssh host uptime"
	if out, n := m.Text(line); n != 0 || out != line {
		t.Errorf("a flag was masked as a secret: %q", out)
	}
	// The prompt-regex spelling is not a password either.
	line = "sshpass -P 'Password:' ssh host uptime"
	if out, _ := m.Text(line); strings.Contains(out, "[redacted ssh password]") {
		t.Errorf("the prompt regex was called a password: %q", out)
	}
}
