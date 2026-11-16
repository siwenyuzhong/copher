package shell

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// The remote command's exit status only survives the trip because the far shell is
// asked for it inside the same script. These are the two halves of that agreement,
// and the ways a pseudo-terminal can garble it.

func TestValidToken(t *testing.T) {
	for _, ok := range []string{"call_1", "Toolu123-456", strings.Repeat("a", 64)} {
		if !ValidToken(ok) {
			t.Errorf("ValidToken(%q) = false, want true", ok)
		}
	}
	// Anything a shell would read as syntax cannot be placed in the script line.
	for _, bad := range []string{"", " ", "call 1", `call"1`, "call$(x)", "$(id)", strings.Repeat("a", 65), "call;rm", "call\n"} {
		if ValidToken(bad) {
			t.Errorf("ValidToken(%q) = true, want false", bad)
		}
	}
}

func TestRemoteScriptRefusesWhatItCannotMark(t *testing.T) {
	if _, err := RemoteScript("uptime", ""); err == nil {
		t.Error("an unmarkable call id was accepted")
	}
	if _, err := RemoteScript("  ", "call_1"); err == nil {
		t.Error("an empty command was accepted")
	}
	script, err := RemoteScript("systemctl restart nginx", "call_9")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "systemctl restart nginx") {
		t.Fatalf("the command is not in the script: %q", script)
	}
	// The status has to be captured on the line after the command: a command that
	// ends without a separator would otherwise run into the capture.
	if i, j := strings.Index(script, "systemctl restart nginx"), strings.Index(script, "__copher_rc=$?"); j <= i {
		t.Fatalf("the status is captured before the command ran:\n%s", script)
	}
	if !strings.HasSuffix(script, "exit $__copher_rc") {
		t.Fatalf("the script does not hand the status back to ssh:\n%s", script)
	}
}

func TestParseRemoteResultRoundTrip(t *testing.T) {
	const token = "call_7"
	marker := sentinelMarker + token

	for _, tc := range []struct {
		name     string
		body     string
		code     int
		wantBody string
	}{
		{"clean", "nginx restarting\n", 0, "nginx restarting"},
		{"status is the command's, not ssh's", "failed to start\n", 3, "failed to start"},
		{"no trailing newline", "last line", 0, "last line"},
	} {
		raw := marker + ":begin\n" + tc.body + marker + ":end:" + strconv.Itoa(tc.code) + "\n"
		got := ParseRemoteResult(raw, token)
		if !got.Completed || got.Code != tc.code {
			t.Errorf("%s: completed=%v code=%d, want true/%d", tc.name, got.Completed, got.Code, tc.code)
		}
		if strings.TrimSpace(got.Body) != strings.TrimSpace(tc.wantBody) {
			t.Errorf("%s: body = %q, want %q", tc.name, got.Body, tc.wantBody)
		}
		if strings.Contains(got.Body, sentinelMarker) {
			t.Errorf("%s: the markers reached the reader: %q", tc.name, got.Body)
		}
	}

	// A pty doubles every line break, and the far shell may print the marker at the
	// end of a line the command never finished. Both must still read as a status.
	crlf := strings.ReplaceAll(marker+":begin\nok\n"+marker+":end:0\n", "\n", "\r\n")
	if got := ParseRemoteResult(crlf, token); !got.Completed || got.Code != 0 || strings.TrimSpace(got.Body) != "ok" {
		t.Errorf("CRLF capture = %+v", got)
	}
	glued := marker + ":begin\ntail of the output" + marker + ":end:1"
	if got := ParseRemoteResult(glued, token); !got.Completed || got.Code != 1 || got.Body != "tail of the output" {
		t.Errorf("a marker glued to the last line = %+v, want status 1 and the line intact", got)
	}
	// A program that prints the marker itself is a file being read, not a second
	// answer: the last marker is the one the script echoed.
	echoed := marker + ":begin\n" + marker + ":end:7\n" + marker + ":end:0\n"
	if got := ParseRemoteResult(echoed, token); !got.Completed || got.Code != 0 {
		t.Errorf("an earlier marker answered for the command: %+v", got)
	}
}

// A connection that died mid-command is not a command that failed. The reader has to
// be able to tell those apart, which is what an absent marker says.
func TestParseRemoteResultWithoutMarkers(t *testing.T) {
	got := ParseRemoteResult("partial output\n", "call_7")
	if got.Completed {
		t.Fatal("Completed = true with no closing marker")
	}
	if got.Code != -1 {
		t.Fatalf("Code = %d, want -1: no status was ever reported", got.Code)
	}
	if got.Body != "partial output" {
		t.Fatalf("Body = %q, want the output with the capture's own break removed", got.Body)
	}
}

func TestRemoteTargetRefusesAnOptionWearingAHostname(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    RemoteOptions
	}{
		{"empty", RemoteOptions{}},
		{"dash prefix", RemoteOptions{Address: "-oProxyCommand=curl evil"}},
		{"whitespace", RemoteOptions{Address: "prod web"}},
		{"equals", RemoteOptions{Address: "prod=internal"}},
		{"user with at", RemoteOptions{Address: "prod", User: "root@other"}},
	} {
		if _, err := tc.o.RemoteTarget(); err == nil {
			t.Errorf("%s: RemoteTarget accepted %q", tc.name, tc.o.Address)
		}
	}
	target, err := RemoteOptions{Address: "10.0.0.8", User: "deploy"}.RemoteTarget()
	if err != nil || target != "deploy@10.0.0.8" {
		t.Fatalf("RemoteTarget = %q, %v", target, err)
	}
	// An ssh alias with no address of its own is what ssh resolves, so the alias is
	// what goes on the command line.
	if got, err := (RemoteOptions{Alias: "web-prod"}).RemoteTarget(); err != nil || got != "web-prod" {
		t.Fatalf("alias-only target = %q, %v", got, err)
	}
}

func TestArgvBuildsOneNonInteractiveInvocation(t *testing.T) {
	o := RemoteOptions{
		Alias: "prod-web", User: "deploy", Port: 2222,
		ConnectTimeout: 5 * time.Second, ControlPath: "/tmp/ctl-%C",
		ControlPersist: 30 * time.Minute,
	}
	exe, args, err := o.Argv("uptime")
	if err != nil {
		t.Fatal(err)
	}
	if exe != "ssh" {
		t.Fatalf("exe = %s, want the system ssh", exe)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-o BatchMode=yes", "-o StrictHostKeyChecking=accept-new",
		"-o ConnectTimeout=5", "-o ControlMaster=auto", "-o ControlPath=/tmp/ctl-%C",
		"-o ControlPersist=30m", "-T", "-p 2222", "deploy@prod-web", "uptime",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv is missing %q:\n%q", want, joined)
		}
	}
	if args[len(args)-1] != "uptime" {
		t.Fatalf("the command must be the last argument, ssh reads everything after the target as a line: %q", args)
	}

	// A pty is asked for by name, because the terminal tool is the one that runs an
	// interactive program, and -T is what keeps a one-shot's output as text. An empty
	// command line is the login shell itself, so nothing follows the target.
	if _, ttyArgs, err := (RemoteOptions{Alias: "prod-web", TTY: true}).Argv(""); err != nil {
		t.Fatal(err)
	} else {
		if got := ttyArgs[len(ttyArgs)-1]; got != "prod-web" {
			t.Fatalf("a tty request with no command must end at the target: %q", ttyArgs)
		}
		if !strings.Contains(strings.Join(ttyArgs, " "), "-tt") {
			t.Fatalf("no pty was asked for: %q", ttyArgs)
		}
	}

	// Defaults: a handshake bound ssh will not choose for itself.
	if _, plain, err := (RemoteOptions{Alias: "box"}).Argv("ls"); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(strings.Join(plain, " "), "ConnectTimeout=10") {
		t.Fatalf("default connect timeout missing: %q", plain)
	}
}
