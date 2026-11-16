// Package quest drives a project to a spec from outside the turn loop: it runs the
// acceptance commands a person approved, reads the task ledger, and only then decides
// whether another turn is owed. The model never grades its own work here.
package quest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"copher/internal/config"
)

// maxSpecBytes is the same ceiling the instruction files get: a spec that will not fit
// is a spec that should be split, and reading all of it into every prompt is how a
// document quietly becomes the context.
const maxSpecBytes = 64 << 10

// specFileNames are tried in order when no path was given. The file lives under
// .copher/ because that directory is already where a project keeps its own copher
// configuration.
var specFileNames = []string{"spec.jsonc", "spec.json"}

// Spec is one project's promise, written down.
type Spec struct {
	// Path is where it was read from, resolved.
	Path string `json:"-"`
	// Hash pins the bytes the acceptance commands were approved against. A spec that
	// changed is a different promise, and the judge says so instead of running the
	// new commands under the old approval.
	Hash string `json:"-"`

	Goal         string   `json:"goal"`
	Requirements string   `json:"requirements,omitempty"`
	Design       string   `json:"design,omitempty"`
	Files        []string `json:"files,omitempty"`

	Acceptance Acceptance `json:"acceptance"`
	Tasks      []SeedTask `json:"tasks,omitempty"`
	Limits     Limits     `json:"limits,omitempty"`
	Agent      string     `json:"agent,omitempty"`
	Mode       string     `json:"mode,omitempty"`
}

// Acceptance is what the judge actually runs. Nothing else in this file is evidence.
type Acceptance struct {
	Commands    []string      `json:"commands"`
	TimeoutText string        `json:"timeout,omitempty"`
	Timeout     time.Duration `json:"-"`
}

// SeedTask is one line of the plan the spec starts the ledger with. BlockedBy names
// subjects rather than ids because a person writing a spec does not know the ids yet;
// the quest resolves them when it writes the first round.
type SeedTask struct {
	Subject     string   `json:"subject"`
	Description string   `json:"description,omitempty"`
	BlockedBy   []string `json:"blockedBy,omitempty"`
}

// Limits override the configured ones for this project. A spec that needs a longer
// leash asks for it in the open, where the person approving it can see the ask.
type Limits struct {
	MaxRounds    int     `json:"maxRounds,omitempty"`
	StallLimit   int     `json:"stallLimit,omitempty"`
	WallClock    string  `json:"wallClock,omitempty"`
	TurnTimeout  string  `json:"turnTimeout,omitempty"`
	UsageCeiling float64 `json:"usageCeiling,omitempty"`

	WallClockDur   time.Duration `json:"-"`
	TurnTimeoutDur time.Duration `json:"-"`
}

// Load reads a spec. An empty path discovers it under the project root.
func Load(path, root string) (*Spec, error) {
	if path == "" {
		found, err := discover(root)
		if err != nil {
			return nil, err
		}
		path = found
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("spec: %w", err)
	}
	spec, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("spec %s: %w", abs, err)
	}
	spec.Path = abs
	spec.Hash = hash(raw)
	return spec, nil
}

// discover looks for the project's spec the way the config is looked for: a known name
// in a known place, not a search of the tree.
func discover(root string) (string, error) {
	var tried []string
	for _, name := range specFileNames {
		p := filepath.Join(root, ".copher", name)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		tried = append(tried, p)
	}
	return "", fmt.Errorf("no spec found: %s (write one, or pass -spec)", strings.Join(tried, ", "))
}

// Parse decodes and checks a spec's bytes.
func Parse(raw []byte) (*Spec, error) {
	var s Spec
	var err error
	if err := json.Unmarshal(config.StripJSONC(raw), &s); err != nil {
		return nil, fmt.Errorf("not valid JSONC: %w", err)
	}
	if strings.TrimSpace(s.Goal) == "" {
		return nil, fmt.Errorf("goal is required: a quest with no stated goal has nothing to judge against")
	}
	// A spec with no acceptance commands would let the judge answer "done" the moment
	// the task list emptied, which is the model grading the model by another route.
	// Requiring at least one command is what keeps the judge a judge.
	var cmds []string
	for _, c := range s.Acceptance.Commands {
		if c = strings.TrimSpace(c); c != "" {
			cmds = append(cmds, c)
		}
	}
	if len(cmds) == 0 {
		return nil, fmt.Errorf("acceptance.commands is required: at least one command that can fail")
	}
	s.Acceptance.Commands = cmds
	if s.Acceptance.Timeout, err = duration(s.Acceptance.TimeoutText, 10*time.Minute); err != nil {
		return nil, fmt.Errorf("acceptance.timeout: %w", err)
	}
	if s.Limits.WallClockDur, err = duration(s.Limits.WallClock, 0); err != nil {
		return nil, fmt.Errorf("limits.wallClock: %w", err)
	}
	if s.Limits.TurnTimeoutDur, err = duration(s.Limits.TurnTimeout, 0); err != nil {
		return nil, fmt.Errorf("limits.turnTimeout: %w", err)
	}
	for i, t := range s.Tasks {
		if strings.TrimSpace(t.Subject) == "" {
			return nil, fmt.Errorf("tasks[%d]: subject is required", i)
		}
	}
	return &s, nil
}

func duration(text string, def time.Duration) (time.Duration, error) {
	if strings.TrimSpace(text) == "" {
		return def, nil
	}
	d, err := time.ParseDuration(text)
	if err != nil {
		return 0, err
	}
	return d, nil
}

func hash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Block is the spec as it enters the model's context: the goal, the prose, the files it
// pointed at, and the commands it will be judged on. It is asked for once per prompt
// build rather than cached, for the same reason the instruction files are: a spec that
// was just edited should be the one being read.
//
// drift is a sentence about the file having changed since the session pinned it. It goes
// inside the block because a model that silently works toward a different spec than the
// one it was approved on is worse off than one told the ground moved.
func (s *Spec) Block(root, drift string) string {
	var b strings.Builder
	b.WriteString("<quest_spec path=\"")
	b.WriteString(s.Path)
	b.WriteString("\">\n")
	if drift != "" {
		b.WriteString("[注意] " + drift + "\n")
	}
	b.WriteString("Goal: " + clip(s.Goal, maxSpecBytes) + "\n")
	if r := strings.TrimSpace(s.Requirements); r != "" {
		b.WriteString("\nRequirements:\n" + clip(r, maxSpecBytes) + "\n")
	}
	if d := strings.TrimSpace(s.Design); d != "" {
		b.WriteString("\nDesign:\n" + clip(d, maxSpecBytes) + "\n")
	}
	for _, rel := range s.Files {
		b.WriteString("\n")
		b.WriteString(readRef(s, root, rel))
	}
	b.WriteString("\nWhat will be run to judge this quest — every one must exit 0:\n")
	for _, c := range s.Acceptance.Commands {
		b.WriteString("  " + c + "\n")
	}
	b.WriteString("\nYou do not decide when this is finished. The commands above do. Report what you " +
		"changed and why; a claim that the work is done is not what ends the loop.\n")
	b.WriteString("</quest_spec>")
	return b.String()
}

// readRef pulls one referenced file in, or says why it did not. A missing reference is
// reported inside the prompt rather than failed: a spec that names a document that is
// not there yet is a normal mid-project state, and the model can say so.
func readRef(s *Spec, root, rel string) string {
	if filepath.IsAbs(rel) {
		return fmt.Sprintf("<file path=%q>refused: a spec references files inside the project only</file>\n", rel)
	}
	abs := filepath.Join(root, filepath.Clean("/"+rel))
	raw, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Sprintf("<file path=%q>not readable: %v</file>\n", rel, err)
	}
	body, note := clipNote(string(raw), maxSpecBytes)
	return fmt.Sprintf("<file path=%q%s>%s</file>\n", rel, note, body)
}

// clip keeps text inside a byte ceiling at a line boundary, because a prompt that cuts
// mid-sentence reads as evidence and is not.
func clip(s string, max int) string {
	body, _ := clipNote(s, max)
	return body
}

// clipNote truncates and returns the reason alongside, so the reader knows the document
// continued somewhere rather than assuming this was all of it.
func clipNote(s string, max int) (string, string) {
	if max <= 0 || len(s) <= max {
		return s, ""
	}
	cut := s[:max]
	if i := strings.LastIndex(cut, "\n"); i > 0 {
		cut = cut[:i]
	}
	note := fmt.Sprintf(" truncated=\"true\" droppedBytes=\"%d\"", len(s)-len(cut))
	return cut, note
}
