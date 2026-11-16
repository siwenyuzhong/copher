// Code Mode inside a container is the one path where the harness holds all three
// streams of a process that lives on the far side: the script's files are written
// there, the interpreter is the image's, and the JSON-RPC the shim speaks goes over
// a pipe into `docker exec`. The fake box in container_test.go proves every call was
// asked of the box; only a daemon proves the run still works end to end once the box
// is real. It is off unless asked for:
//
//	COPHER_TEST_DOCKER=1 go test -run TestDaemon ./internal/codemode
//
// The image comes from COPHER_TEST_IMAGE and defaults to copher-sandbox:latest from
// deploy/container, because this one needs node in there — alpine does not have it.
package codemode

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"copher/internal/sandbox"
)

func daemonBox(t *testing.T) sandbox.Box {
	t.Helper()
	if os.Getenv("COPHER_TEST_DOCKER") == "" {
		t.Skip("set COPHER_TEST_DOCKER=1 to test against a live Docker daemon")
	}
	image := os.Getenv("COPHER_TEST_IMAGE")
	if image == "" {
		image = "copher-sandbox:latest"
	}
	m, err := sandbox.New(sandbox.Options{Enabled: true, Image: image}, nil)
	if err != nil {
		t.Skipf("no container manager: %v", err)
	}
	t.Cleanup(m.Close)
	machine, err := m.Machine(context.Background(), "s1", t.TempDir())
	if err != nil {
		// The image is the thing a developer has to build once, and a test that
		// cannot run because it is missing is not a failure of the code under test.
		t.Skipf("no container from %s (build it with deploy/container/Dockerfile, or point COPHER_TEST_IMAGE at an image that has node): %v", image, err)
	}
	box, ok := machine.(sandbox.Box)
	if !ok {
		t.Fatalf("%T is not a Box", machine)
	}
	if _, ok := box.LookPath(context.Background(), "node"); !ok {
		t.Skipf("the image %s has no node, so there is no interpreter in there to run a script", image)
	}
	return box
}

func TestDaemonRunInAContainerCallsToolsThroughTheHost(t *testing.T) {
	box := daemonBox(t)
	host := &fakeHost{}
	cfg := testConfig()
	cfg.Box = box
	cfg.Timeout = time.Minute
	res, err := Run(context.Background(), cfg, host, `
const twice = await tools.add({ a: 2, b: 3 });
console.log("printed in the container");
export default { twice };
`)
	if err != nil {
		t.Fatalf("run: %v (console %q)", err, res.Console)
	}
	if !strings.Contains(res.Console, "printed in the container") {
		t.Fatalf("console = %q, want what the script printed in there", res.Console)
	}
	if got := host.called(); len(got) != 1 || got[0] != "add" {
		t.Fatalf("the host was called with %v, want the tool the script called", got)
	}
	// The value comes back across the boundary as JSON, which is the whole point of
	// the shim: a run that printed the right words and returned nothing would still
	// look alive in a log.
	var got struct {
		Twice struct {
			Sum float64 `json:"sum"`
		} `json:"twice"`
	}
	if err := json.Unmarshal(res.Value, &got); err != nil {
		t.Fatalf("value %s: %v", res.Value, err)
	}
	if got.Twice.Sum != 5 {
		t.Fatalf("a tool call did not come back through the host: %s", res.Value)
	}
}

func TestDaemonRunInAContainerSeesTheWorkspaceAndItsOwnScratch(t *testing.T) {
	box := daemonBox(t)
	cfg := testConfig()
	cfg.Box = box
	cfg.Timeout = time.Minute
	// The script writes a file next to itself, in the scratch directory the container
	// handed back, and reads it from the workspace too: the two places a run touches,
	// both on the far side.
	res, err := Run(context.Background(), cfg, &fakeHost{}, `
const fs = await import("node:fs");
fs.writeFileSync("written-by-the-script.txt", "in there");
const back = fs.readFileSync("written-by-the-script.txt", "utf8");
export default { back, cwd: process.cwd(), files: fs.readdirSync(".") };
`)
	if err != nil {
		t.Fatalf("run: %v (console %q)", err, res.Console)
	}
	if !strings.Contains(string(res.Value), "in there") {
		t.Fatalf("a file the script wrote in the container did not read back: %s", res.Value)
	}
	if !strings.Contains(string(res.Value), "shim.mjs") {
		t.Fatalf("the generated files are not the script's own directory: %s", res.Value)
	}
	// HOME and TMPDIR in there are the container's, not this machine's, or a script
	// that writes to $HOME would be writing to the host's home directory.
	if strings.Contains(res.Console, os.TempDir()) {
		t.Fatalf("the run named the host's temporary directory: %s", res.Console)
	}
}

func TestDaemonRunInAContainerWithoutNodeSaysSo(t *testing.T) {
	// The image the rest of this file wants is the one with node. The one that proves
	// the negative is alpine, and the answer must be a message about the image rather
	// than a script that ran on the host.
	if os.Getenv("COPHER_TEST_DOCKER") == "" {
		t.Skip("set COPHER_TEST_DOCKER=1 to test against a live Docker daemon")
	}
	m, err := sandbox.New(sandbox.Options{Enabled: true, Image: "alpine:3.20"}, nil)
	if err != nil {
		t.Skipf("no container manager: %v", err)
	}
	t.Cleanup(m.Close)
	machine, err := m.Machine(context.Background(), "s1", t.TempDir())
	if err != nil {
		t.Skipf("no container from alpine:3.20: %v", err)
	}
	cfg := testConfig()
	cfg.Box = machine.(sandbox.Box)
	cfg.Timeout = time.Minute
	_, err = Run(context.Background(), cfg, &fakeHost{}, `export default 1;`)
	if err == nil {
		t.Fatal("a container with no node reported success")
	}
	if !strings.Contains(err.Error(), "container image") {
		t.Fatalf("err = %v, want it to name the image as the side that is missing node", err)
	}
	// And no tool call happened: the failure is before the script runs, not after.
	host := &fakeHost{}
	if _, err := Run(context.Background(), cfg, host, `export default 1;`); err == nil {
		t.Fatal("a container with no node reported success")
	}
	if len(host.called()) != 0 {
		t.Fatalf("the host was called by a run that could not start: %v", host.called())
	}
}

func TestDaemonRunInAContainerIsNotGivenTheHostEnvironment(t *testing.T) {
	box := daemonBox(t)
	cfg := testConfig()
	cfg.Box = box
	// The same session the container was made for: what the script is told about who
	// asked is the label on the machine, not a string invented here.
	cfg.Scope = "s1"
	cfg.Log = slog.New(slog.NewTextHandler(&syncBuffer{}, nil))
	cfg.Timeout = time.Minute
	// The provider keys are in this process's environment. A script that prints what
	// it was given must not be able to name them, which is the claim the allowlist
	// exists to keep.
	t.Setenv("COPHER_DAEMON_TEST_SECRET", "do-not-leak")
	res, err := Run(context.Background(), cfg, &fakeHost{}, `
export default {
  env: Object.keys(process.env).sort().join(","),
  home: process.env.HOME,
  nodeOptions: process.env.NODE_OPTIONS || "",
};
`)
	if err != nil {
		t.Fatalf("run: %v (console %q)", err, res.Console)
	}
	if strings.Contains(string(res.Value), "do-not-leak") ||
		strings.Contains(string(res.Value), "COPHER_DAEMON_TEST_SECRET") {
		t.Fatalf("the host's environment reached a script in the container: %s", res.Value)
	}
	// A script is a command, and every other command in there is told where it is and
	// which conversation it belongs to. Code Mode is the path that writes its own
	// argv, so it is the one that could quietly forget to say anything.
	for _, want := range []string{"CODEMODE", "COPHER_SANDBOX", "COPHER_SESSION"} {
		if !strings.Contains(string(res.Value), want) {
			t.Errorf("the script was not told %s: %s", want, res.Value)
		}
	}
	// The image's own HOME, not this machine's: a script that wrote to $HOME would
	// otherwise be writing into the container.
	if !strings.Contains(string(res.Value), `"home":"/tmp"`) {
		t.Fatalf("HOME in there = %s, want the container's own", res.Value)
	}
	// An inherited NODE_OPTIONS with a --require in it would be loaded by the shim
	// before any of the model's code ran, so it is cleared on both sides.
	if strings.Contains(string(res.Value), `"nodeOptions":"--`) {
		t.Fatalf("NODE_OPTIONS reached the script: %s", res.Value)
	}
}
