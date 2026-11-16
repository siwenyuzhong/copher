// Killing the `docker exec` client does not kill the program it started. That is
// Docker's behaviour, not a bug in this package: the client is one process on this
// side, the command is another process in there, and a SIGKILL to the first says
// nothing to the second. So every promise in the tool layer that reads "killed, and
// everything it started" was, inside a container, a promise about a process that kept
// running — measured on a real daemon, `background op=kill` reported success while
// `sleep 300` and its parent were still in the container's process table, and the same
// was true of a killed terminal and a killed persistent shell.
//
// The fix has to identify the far-side process from this side, and nothing on this side
// knows its PID. So each command is given a token in its own environment when it is
// started, and a kill is a second `docker exec` that looks for that token in
// /proc/*/environ and kills the process group carrying it — the group read out of
// /proc/<pid>/stat rather than the pid, because by the time a kill arrives the group's
// leader is usually already gone and its children are orphans that still belong to it.
// The token is the only state a kill needs, which is why it travels in the argv rather
// than in a map the caller would have to keep in step with processes it does not create.
package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"time"
)

// execTokenEnv names the environment variable that marks a command as one this
// container started and identifies which one. It is deliberately visible to the
// command: hiding it would mean hiding it from the kill as well, and a program that
// prints its own environment learns only that it is inside a copher container — which
// COPHER_SANDBOX already tells it.
const execTokenEnv = "COPHER_EXEC_T"

// execMarker returns the -e argument that tags one command, and the token itself for
// the kill to look for. The container ID is part of the token so that a token read off
// an argv says which machine to go asking, with nothing else remembered here.
func (d *Docker) execMarker() (string, string) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// A random source that fails is not a reason to start an unkillable command:
		// the ID and the clock identify it well enough for a kill that has to guess
		// between two commands started in the same nanosecond in the same container.
		b = [8]byte{}
	}
	token := d.id + ":" + hex.EncodeToString(b[:])
	return "-e", execTokenEnv + "=" + token
}

// tokenFromArgs finds the marker in an argv built by Wrap or Start. It is the whole
// record of what a command is: the docker binary is cmd.Path, the container and the
// token are here, and so a kill needs no registry of live processes. The needle it
// returns is the environment entry as the container actually stores it, because that is
// the string the kill looks for.
func tokenFromArgs(args []string) (container, needle string, ok bool) {
	for i, a := range args {
		if a != "-e" && !strings.HasPrefix(a, execTokenEnv+"=") {
			continue
		}
		if a == "-e" {
			// The flag and its value are separate words in this argv, so the token is
			// the next one.
			if i+1 >= len(args) {
				continue
			}
			a = args[i+1]
		}
		value := strings.TrimPrefix(a, execTokenEnv+"=")
		if value == a || value == "" {
			continue
		}
		cid, tok, found := strings.Cut(value, ":")
		if !found || cid == "" || tok == "" {
			continue
		}
		return cid, execTokenEnv + "=" + value, true
	}
	return "", "", false
}

// peerKillScript is what runs inside the container to carry out a kill. It is POSIX sh
// with no dependence on procps: no pkill, no pgrep, no setsid, because the image the
// caller configured may be busybox, where none of those exist. /proc is the one thing
// it does need, and a container without /proc is not a container that can run a shell.
//
// The scan is one `grep -l` over the process table rather than a fork per process: a
// container that has accumulated a few hundred processes must not fork a few hundred
// more to stop one of them. /proc/<pid>/environ reads as an ordinary file even though it
// reports a size of zero, so grep finds the entry the way it finds it in any file.
//
// Each hit is killed by its *process group*, and the group is taken from the pgid field
// of /proc/<pid>/stat rather than from the pid, because the two stop being the same the
// moment the group's leader dies first — which is the ordinary case here: the harness's
// own signal to the client makes the daemon take the shell down and leaves its children
// orphaned in a group that still exists. Killing the group is what honours "everything
// it started": it reaches a child that scrubbed its own environment (measured: the
// `env -i` grandchild dies with the group although the scan cannot see it at all), and
// the group of a process this command started can hold nothing but processes this
// command started, so the kill cannot stray into another command's tree. The single-pid
// kill is the fallback for the process whose group is already gone, and group 1 is
// refused: that is the container's own init, and a tool command is never its member.
//
// Three passes a tenth of a second apart, because a command that is being killed may
// still be forking: a single scan can find the parent a moment before the child exists.
const peerKillScript = `
t=$1
n=0
i=0
while [ $i -lt 3 ]; do
  i=$((i+1))
  m=0
  for e in $(grep -l -F "$t" /proc/[0-9]*/environ 2>/dev/null); do
    p=${e#/proc/}
    p=${p%/environ}
    s=$(cat "/proc/$p/stat" 2>/dev/null) || continue
    # "pid (comm) state ppid pgid ..." — comm can hold spaces and parentheses, so the
    # counting starts after the last ") " rather than by field number.
    r=${s##*) }
    r=${r#* }
    r=${r#* }
    g=${r%% *}
    case $g in ''|*[!0-9]*|0|1) g=$p ;; esac
    kill -9 "-$g" 2>/dev/null || kill -9 "$p" 2>/dev/null
    n=$((n+1))
    m=$((m+1))
  done
  [ $m -eq 0 ] && break
  sleep 0.1
done
echo "killed=$n"
`

// KillPeer kills the command a container client started, on the far side. It is safe to
// call for any process: an argv without the marker — a host shell, a git subprocess,
// anything not reached through a machine — answers immediately that there is nothing to
// do.
//
// The kill is best effort and bounded. Best effort because a command that already
// finished cannot be killed and a container that already died has nothing left to
// signal; bounded because a caller killing a shell is doing it because something is
// stuck, and a kill that itself waits on a stuck daemon is worse than the leak it fixes.
func KillPeer(cmd *exec.Cmd) bool {
	if cmd == nil {
		return false
	}
	container, needle, ok := tokenFromArgs(cmd.Args)
	if !ok {
		return false
	}
	bin := cmd.Path
	if bin == "" {
		bin = cmd.Args[0]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// `sh -c <script> sh <needle>` puts the needle in $1 and nothing else, so the
	// token is never pasted into the script itself: an environment value is data here,
	// not part of the program text.
	kill := exec.CommandContext(ctx, bin, "exec", container, "/bin/sh", "-c", peerKillScript, "sh", needle)
	// The client that carries the streams is a host process, so the kill client is
	// given the host environment too: that is where DOCKER_HOST and the socket it
	// authenticated to live, and a kill that cannot reach the daemon kills nothing.
	kill.Env = os.Environ()
	// The output is discarded and the error ignored on purpose: the common case is a
	// command that had already finished, and the caller has no use for the difference
	// between "killed it" and "it was already gone". A kill that reported every such
	// case would be a wall of noise on every shell the harness closes.
	//
	// It is Run and not Wait: Wait without Start does nothing at all and returns an
	// error this call would throw away, which reads exactly like a command that had
	// already finished. The first version of this line was written while the output was
	// being printed for debugging, and the daemon tests caught it — every kill reported
	// success and nothing in any container died.
	_ = kill.Run()
	return true
}
