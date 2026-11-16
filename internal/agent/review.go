package agent

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/policy"
	"copher/internal/tool"
)

// The reviewer gate hands the turn's work to a second model that did not write it.
// Verification can only ask whether something that could fail was run; whether the
// change is right is a judgement, and a judgement made by the author is not one.

var verdictLine = regexp.MustCompile(`(?im)^\s*VERDICT:\s*(pass|fail)\s*$`)

// parseVerdict reads the reviewer's answer. The last verdict line wins: a review that
// discusses both possibilities before concluding has to be read from where it landed,
// not from the first option it mentions.
//
// stated is false when no verdict line came back at all. That is the reviewer failing,
// not the change failing, and the caller has to be able to tell those apart — treating
// a malformed review as a rejected change would let a reviewer that never answers stop
// every turn forever.
func parseVerdict(text string) (pass bool, findings string, stated bool) {
	locs := verdictLine.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return false, strings.TrimSpace(text), false
	}
	last := locs[len(locs)-1]
	verdict := strings.ToLower(strings.TrimSpace(text[last[2]:last[3]]))
	findings = strings.TrimSpace(text[:last[0]])
	// Anything the reviewer wrote after its own verdict line is not part of the
	// findings; a note appended below the fold is the model talking to itself.
	if after := strings.TrimSpace(text[last[1]:]); after != "" {
		findings = strings.TrimSpace(findings + "\n" + after)
	}
	return verdict == "pass", findings, true
}

// touchedPaths names what this turn put its hands on, in the order it did so. The
// list is the source of truth for what the turn wrote; reviewChanges pre-fetches a
// bounded diff of those files so the reviewer's first answer can judge instead of
// spending a model round-trip fetching one. The diff is a head start, not the whole
// story — on a dirty tree it can carry changes older than the turn — so the reviewer
// keeps git and read to produce the diff it actually needs and see code it does not show.
//
// It reads the dispatched calls, so a change the gate refused is not on the list: the
// reviewer would go and read files for a change that does not exist.
//
// A tool that admits writes is not enough: shell answers `ls` and `df` through the
// same door as `rm`, and naming no file for a read-only turn is what keeps a pure
// inspection out of the review gate — the reviewer with an empty list and no diff
// can only invent findings. Where a command line writes without a write tool, the
// target is pulled out of the line: the file a redirect lands in, the names rm, mv,
// cp and touch act on. A command too unreadable to classify writes nothing here;
// its effect, if any, is the working tree's own story to tell.
func touchedPaths(calls []*core.Part, tools map[string]tool.Tool) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, p := range calls {
		if p == nil || p.Tool == nil {
			continue
		}
		t, ok := tools[p.Tool.Name]
		if !ok || !t.Mutating() {
			continue
		}
		switch p.Tool.Name {
		case "patch":
			// A patch carries no path list of its own; the hunks are inside the text.
			add("<a patch across files — read the diff>")
			continue
		case "git":
			// git writes history and refs, not workspace files this list can name.
			// The reviewer asks the repository itself.
			continue
		case "shell", "shell_session", "terminal":
			args := callArgs(p)
			if !callMutated(p.Tool.Name, args) {
				continue
			}
			cmd, _ := args["command"].(string)
			for _, target := range writeTargets(cmd) {
				add(target)
			}
			continue
		}
		for _, key := range []string{"path", "to"} {
			if s, _ := p.Tool.Input[key].(string); s != "" {
				add(s)
			}
		}
	}
	return out
}

// fileOperationHeads are the commands whose arguments are the files they act on.
// The reviewer's list gains both ends of a copy or a move: which name disappeared
// and which appeared is a question a person reading the diff can answer, and
// guessing wrong here names a file nobody wrote, which costs a read and nothing
// more.
var fileOperationHeads = map[string]bool{
	"rm": true, "mv": true, "cp": true, "touch": true,
	"tee": true, "mkdir": true, "truncate": true, "ln": true,
}

// writeTargets names the files a command line sends bytes to. Three shapes
// survive without a write tool: `> f` and `>> f`, glued or spaced, the arguments
// of rm, mv, cp and friends, and the local end of a pulled copy — `scp host:/x
// ./y` writes ./y here as surely as cp does. What cannot be named is not guessed
// at — a target carrying a substitution, an fd duplicate (`2>&1`), or /dev/null
// is skipped, because a list the reviewer is pointed at has to point somewhere
// real. And a redirect written inside quotes belongs to whatever shell finally
// parses it — `ssh prod 'df > /tmp/x'` fills a file on the server, not here —
// which is why the line is read as words the shell would read, not as blanks
// between characters.
func writeTargets(cmd string) []string {
	var out []string
	cmd = unmarkSecrets(cmd)
	add := func(t string) {
		t = strings.TrimSpace(t)
		if t == "" || strings.ContainsAny(t, "&$`()|") || strings.HasPrefix(t, "/dev/") {
			return
		}
		out = append(out, t)
	}
	for _, seg := range policy.ShellSegments(cmd) {
		words := shellWords(seg)
		if len(words) == 0 {
			continue
		}
		if fileOperationHeads[baseCommand(words[0])] {
			for _, f := range words[1:] {
				// A flag names no file, and a word opening on a redirect operator
				// is the next loop's business, not this one's.
				if strings.HasPrefix(f, "-") || strings.HasPrefix(f, ">") {
					continue
				}
				add(f)
			}
		}
		for i, f := range words {
			if !strings.HasPrefix(f, ">") {
				continue
			}
			t := strings.TrimLeft(f, ">")
			if t == "" {
				if i+1 >= len(words) {
					continue
				}
				t = words[i+1]
			}
			// A leading digit is a file descriptor being moved, not a file:
			// `2>err.log` does write err.log, and `2>&1` does not write anything.
			if t != "" && t[0] >= '0' && t[0] <= '9' {
				continue
			}
			add(t)
		}
		// The file movers answer for their effect only when the line settles
		// which side they write: ssh and sftp with a payload run that payload
		// over there, and `scp ./y host:/x` pushes bytes away from this disk.
		// What is left — an interactive ssh, or a mover whose last operand is a
		// local name — pulls bytes down into it.
		if _, remote, _, _, isTransport := policy.RemoteTransport(seg); isTransport && remote == "" {
			add(pulledDestination(words))
		}
	}
	return out
}

// pulledDestination names the local end of a mover line, when it has one. The
// direction is written in the order of the operands: the colon lives on the
// machine the bytes belong to, so `scp host:/x ./y` ends on this disk while
// `scp ./y host:/x` ends over there. A last operand carrying the colon is the
// far side and nothing is written here; a last operand without one, when an
// operand before it holds the colon, is this side's destination. No colon
// anywhere is not a mover's line this parser can trust, and neither is one with
// nothing left but the machine — an interactive `ssh prod` moves no bytes to
// any path. A word carrying a redirect is the redirect loop's target, not an
// operand: `scp host:/x ./y 2>/dev/null` still names ./y.
func pulledDestination(words []string) string {
	var operands []string
	for i, w := range words {
		if i == 0 || strings.HasPrefix(w, "-") || strings.Contains(w, ">") {
			continue
		}
		operands = append(operands, w)
	}
	if len(operands) == 0 {
		return ""
	}
	last := operands[len(operands)-1]
	if strings.Contains(last, ":") {
		return "" // a push: the far end is the machine being written to
	}
	for _, op := range operands[:len(operands)-1] {
		if strings.Contains(op, ":") {
			return last
		}
	}
	return "" // a local copy, or a line whose mover side the words do not name
}

// shellWords reads a segment the way a shell splits one: a quoted span survives
// as one word with the quotes gone, which is what tells `ssh prod 'df > f'` (a
// redirect on the far machine) from `ssh prod df > f` (a file written here).
// Text analysis that reads the two alike guesses the wrong side's filesystem,
// and an empty word quotes nothing: it is dropped, as the shell drops it too.
func shellWords(seg string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if s := cur.String(); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	quote := byte(0)
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ' ' || c == '\t' || c == '\n':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// baseCommand strips the directory from a command word, so /bin/rm is still rm.
func baseCommand(word string) string {
	if i := strings.LastIndexByte(word, '/'); i >= 0 {
		return word[i+1:]
	}
	return word
}

// reviewDiffMax bounds the pre-fetched diff. A reviewer handed half a diff without
// knowing it was cut would pass the half it was not shown, so clipText marks the cut.
const reviewDiffMax = 8000

// reviewChanges pre-fetches what the reviewer would otherwise spend its first model
// round-trips fetching: the working-tree diff of the files the turn wrote, and the
// names of new files git does not track yet. Both git calls are read-only — no index
// or tree is touched — and anything git cannot answer (no repo, no git, an unborn
// branch) leaves the brief with just the file list, exactly as before. Doing it here
// once, in milliseconds, is what lets the child's first answer judge the change
// instead of asking for it.
func reviewChanges(ctx context.Context, workdir string, paths []string) string {
	if strings.TrimSpace(workdir) == "" || len(paths) == 0 {
		return ""
	}
	var files []string
	for _, p := range paths {
		// The patch marker names no file; git would only error on it.
		if p == "" || strings.HasPrefix(p, "<") {
			continue
		}
		files = append(files, p)
	}
	if len(files) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	run := func(args ...string) string {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = workdir
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	diff := run(append([]string{"-c", "core.quotepath=false", "diff", "--no-renames", "--no-color", "-U3", "HEAD", "--"}, files...)...)
	fresh := run(append([]string{"-c", "core.quotepath=false", "ls-files", "--others", "--exclude-standard", "--"}, files...)...)
	if diff == "" && fresh == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("Head start — the current state of the touched files, fetched so you can judge without spending a round-trip asking for it. On a dirty tree the diff can include changes older than this turn; judge whether the task is done by the current state, and use git/read to see anything the diff does not show.\n")
	if diff != "" {
		b.WriteString("Working-tree diff (vs HEAD):\n")
		b.WriteString(clipText(diff, reviewDiffMax))
		b.WriteString("\n")
	}
	if fresh != "" {
		b.WriteString("New files the turn created (untracked, so absent from the diff — read them):\n")
		for _, line := range strings.Split(fresh, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				b.WriteString("- " + line + "\n")
			}
		}
	}
	b.WriteString("\n")
	return b.String()
}

// reviewBrief is the whole of what the reviewer knows about the turn. It has to fit
// in one message: the child session cannot ask what this was about.
func reviewBrief(task string, paths []string, ranCheck bool, answer, changes string) string {
	var b strings.Builder
	b.WriteString("A turn in this repository just declared itself finished. Review it.\n\n")
	b.WriteString("What was asked:\n")
	if t := strings.TrimSpace(task); t != "" {
		b.WriteString(clipText(t, 2000) + "\n\n")
	} else {
		b.WriteString("(not recoverable — judge the change on its own terms)\n\n")
	}
	b.WriteString("Files the turn wrote:\n")
	if len(paths) == 0 {
		b.WriteString("(none named — inspect the working tree with git)\n\n")
	} else {
		for _, p := range paths {
			b.WriteString("- " + p + "\n")
		}
		b.WriteString("\n")
	}
	if changes != "" {
		b.WriteString(changes)
	}
	if ranCheck {
		b.WriteString("The turn ran a test, build or lint command as part of the work. Look at whether that check could have caught what you are finding.\n\n")
	} else {
		b.WriteString("The turn ran no test, build or lint command at all.\n\n")
	}
	b.WriteString("What the turn said it did:\n")
	if a := strings.TrimSpace(answer); a != "" {
		b.WriteString(clipText(a, 4000) + "\n")
	} else {
		b.WriteString("(it said nothing)\n")
	}
	// The persona's prompt already says this, and a real model was observed
	// finishing a review without the line anyway. The brief is the last thing it
	// reads before answering, so the format is repeated where it can be missed least:
	// without the verdict line the gate cannot tell a passing review from a broken one.
	b.WriteString("\nEnd your answer with exactly one line, nothing after it: `VERDICT: pass` or `VERDICT: fail`.")
	return b.String()
}

// clipText bounds a block by lines, then by characters, and marks what it cut: a
// reviewer that silently reads half a diff will pass the half it was not shown.
func clipText(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	if i := strings.LastIndexByte(cut, '\n'); i > max/2 {
		cut = cut[:i]
	}
	return fmt.Sprintf("%s\n…(cut at %d of %d characters)", cut, len(cut), len(s))
}

// appendUnique keeps the turn's touched-path list in order without repeats: a file
// edited in step two and again in step seven is one file the reviewer has to read.
func appendUnique(dst, add []string) []string {
	have := map[string]bool{}
	for _, s := range dst {
		have[s] = true
	}
	for _, s := range add {
		if have[s] {
			continue
		}
		have[s] = true
		dst = append(dst, s)
	}
	return dst
}

// reviewTurn runs the reviewer persona over a turn that has just answered, and
// reports how it judged the work. `reviewed` says whether the reviewer actually
// handed down a verdict: the caller must not say "reviewed and clean" about a turn
// nobody reviewed, which is the difference between a gate that passed and a gate
// that was not consulted.
//
// A reviewer that fails to answer with a verdict is treated as passing. That is a
// deliberate fail-open: the gate exists to catch a model that declared victory too
// early, not to hold a turn hostage to a second model's formatting, and a runtime
// that stopped every turn whenever a child session misbehaved would be switched off
// within a week. The notice makes the miss visible either way.
func (e *Engine) reviewTurn(ctx context.Context, h core.Host, brief string) (pass bool, findings string, reviewed bool) {
	name := strings.TrimSpace(e.cfg.Review.Agent)
	if name == "" {
		name = "review"
	}
	// The RootCallID is how the parent's screen finds this child's progress: the
	// running strip matches a feed to the call that owns it, and a review is not
	// a tool call, so it carries a synthetic one under the "review:" prefix the
	// front end recognises. A fresh id per round keeps a finished round's trail
	// from posing as the next round's work.
	rid := "review:" + id.New("rev")
	// The child's session id is captured from its first delta: the closing
	// signal has to be keyed the same way the progress was, and a cancelled
	// spawn does not hand back the child it ran.
	var childID atomic.Pointer[string]
	opts := core.SpawnOptions{RootCallID: rid, OnDelta: func(d core.SubagentDelta) {
		if d.SessionID != "" {
			sid := d.SessionID
			childID.Store(&sid)
		}
		h.Emit(core.EvSubagentDelta, d)
	}}
	// Two things end the round before the reviewer does. A steer means the human
	// has begun redirecting this turn — spending the rest of the review on the
	// answer they just redirected is the gate judging a verdict nobody waits for.
	// And the clock: the change under review is already written; a reviewer that
	// needs minutes is either lost in the repository or waiting on a model that
	// will not answer, and neither earns the turn's remaining minutes.
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var steered atomic.Bool
	if sw, ok := h.(core.SteerWatch); ok {
		go func() {
			select {
			case <-sw.SteerWake():
				steered.Store(true)
				cancel()
			case <-rctx.Done():
			}
		}()
	}
	// The deadline hangs off the cancel we already own, in a variable of its
	// own: the wake watcher above reads rctx, and rebinding that same name here
	// would be the race the detector catches. The watcher does not need to see
	// the timeout — it exits when reviewTurn returns and cancel() closes the
	// base context, and cancelling the base is what unblocks a spawn waiting
	// on the timed one.
	runCtx := rctx
	if to := e.cfg.Review.Timeout; to > 0 {
		var cancelTo context.CancelFunc
		runCtx, cancelTo = context.WithTimeout(rctx, to)
		defer cancelTo()
	}
	// done is the strip's cue that the round is over: without it the synthetic
	// call would report "复核中" until the next turn starts, long after the
	// reviewer answered (or stopped). Keyed by the child's session when deltas
	// carried one, by the synthetic call otherwise.
	defer func() {
		sid := rid
		if p := childID.Load(); p != nil {
			sid = *p
		}
		h.Emit(core.EvSubagentDelta, core.SubagentDelta{
			RootCallID: rid, SessionID: sid, Agent: name,
			Kind: "state", Payload: map[string]any{"state": "done"},
		})
	}()
	res, err := e.spawn(runCtx, h.Meta(), name, brief, opts)
	if err != nil {
		msg := fmt.Sprintf("复核智能体 %s 没有跑起来（%v），本回合按未复核放行。", name, err)
		switch {
		case steered.Load():
			msg = "收到插话，本回合的复核已取消，按未复核放行。"
		case errors.Is(err, context.DeadlineExceeded):
			msg = fmt.Sprintf("复核智能体 %s 在 %v 内没有给出结论，本回合按未复核放行。", name, e.cfg.Review.Timeout)
		}
		h.Emit(core.EvNotice, map[string]any{"level": "warn", "message": msg})
		return true, "", false
	}
	pass, findings, stated := parseVerdict(res.Text)
	if !stated {
		h.Emit(core.EvNotice, map[string]any{
			"level":   "warn",
			"message": fmt.Sprintf("复核智能体 %s 没有给出 VERDICT 行，本回合按未复核放行。", name),
		})
		// An answer without a verdict still says something about the change, so it
		// goes back to the author as findings instead of being thrown away — the
		// caller simply does not treat it as a rejection.
		return true, findings, false
	}
	return pass, findings, true
}
