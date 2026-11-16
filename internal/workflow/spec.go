// Package workflow runs a named sequence of agent, shell and verification steps
// without a person driving each one.
//
// A quest is one promise driven to acceptance by a judge; a workflow is a recipe
// somebody already worked out. The difference matters: a workflow does not decide
// whether the work is good, it does what it was told in the order it was told, and
// records where that stopped. The shell and verify steps are run as the local user,
// so a workflow is a trusted file in the same sense a Makefile is.
package workflow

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

const maxSpecBytes = 64 << 10

// Step types. "verify" is a shell step whose failure is always fatal and whose
// output is read as evidence; "shell" may continue when the spec says so.
const (
	StepAgent  = "agent"
	StepShell  = "shell"
	StepVerify = "verify"
)

var stepTypes = []string{StepAgent, StepShell, StepVerify}

// Spec is one workflow, as written.
type Spec struct {
	// Path and Hash describe the file this was read from. A spec stored in the
	// database has neither: it is the spec, not a pointer to one.
	Path string `json:"-"`
	Hash string `json:"-"`

	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Agent and Mode are the defaults for agent steps that do not name their own.
	Agent string `json:"agent,omitempty"`
	Mode  string `json:"mode,omitempty"`
	Steps []Step `json:"steps"`
}

// Step is one move in the recipe.
type Step struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Type string `json:"type"`

	// Prompt is what an agent step runs. Command is what a shell or verify step
	// runs through `sh -c`.
	Prompt  string `json:"prompt,omitempty"`
	Command string `json:"command,omitempty"`

	// Agent overrides the spec's default for this step.
	Agent string `json:"agent,omitempty"`
	// Mode overrides the spec's permission mode for this step's agent run.
	Mode string `json:"mode,omitempty"`

	TimeoutText string        `json:"timeout,omitempty"`
	Timeout     time.Duration `json:"-"`
	// Retries is how many extra attempts a failed step gets. Zero means one try.
	Retries int `json:"retries,omitempty"`
	// ContinueOnError lets the recipe move on after this step fails. A verify step
	// ignores it: the point of a verification is that the run stops when it is red.
	ContinueOnError bool              `json:"continueOnError,omitempty"`
	Workdir         string            `json:"workdir,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
}

// Definition is a workflow with the identity and provenance the database keeps.
type Definition struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectID"`
	Spec      Spec      `json:"spec"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Parse decodes and checks a workflow's bytes.
func Parse(raw []byte) (*Spec, error) {
	var s Spec
	if err := jsonUnmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("not valid JSONC: %w", err)
	}
	return check(&s)
}

// Load reads a workflow file. An empty path discovers `.copher/workflows/*.jsonc`
// and `.copher/workflows/*.json` under root, or the single file the caller named.
func Load(path, root string) (*Spec, error) {
	if path == "" {
		return nil, fmt.Errorf("workflow: a path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("workflow: %w", err)
	}
	if len(raw) > maxSpecBytes {
		return nil, fmt.Errorf("workflow %s: %d bytes; keep one recipe under %d KiB", abs, len(raw), maxSpecBytes>>10)
	}
	s, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("workflow %s: %w", abs, err)
	}
	s.Path = abs
	s.Hash = hash(raw)
	return s, nil
}

// Discover lists the workflow files a project keeps, sorted by name. It is how the
// CLI answers `workflow list` before anyone has imported anything.
func Discover(root string) ([]string, error) {
	dir := filepath.Join(root, ".copher", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".jsonc", ".json":
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// check validates and fills the defaults that can be inferred.
func check(s *Spec) (*Spec, error) {
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if len(s.Steps) == 0 {
		return nil, fmt.Errorf("steps is required: a workflow with no steps does nothing")
	}
	seen := map[string]bool{}
	for i := range s.Steps {
		st := &s.Steps[i]
		st.Type = strings.ToLower(strings.TrimSpace(st.Type))
		if !validType(st.Type) {
			return nil, fmt.Errorf("steps[%d]: unknown type %q (want %s)", i, st.Type, strings.Join(stepTypes, ", "))
		}
		if st.ID == "" {
			st.ID = fmt.Sprintf("step-%d", i+1)
		}
		if seen[st.ID] {
			return nil, fmt.Errorf("steps[%d]: duplicate id %q", i, st.ID)
		}
		seen[st.ID] = true
		if st.Name == "" {
			st.Name = st.ID
		}
		switch st.Type {
		case StepAgent:
			if strings.TrimSpace(st.Prompt) == "" {
				return nil, fmt.Errorf("steps[%d] (%s): an agent step needs a prompt", i, st.ID)
			}
		case StepShell, StepVerify:
			if strings.TrimSpace(st.Command) == "" {
				return nil, fmt.Errorf("steps[%d] (%s): a %s step needs a command", i, st.ID, st.Type)
			}
		}
		if st.Retries < 0 {
			return nil, fmt.Errorf("steps[%d] (%s): retries cannot be negative", i, st.ID)
		}
		if st.Type == StepVerify {
			// A verification that can be told to continue is not a verification.
			st.ContinueOnError = false
		}
		d, err := duration(st.TimeoutText, 0)
		if err != nil {
			return nil, fmt.Errorf("steps[%d] (%s): timeout: %w", i, st.ID, err)
		}
		st.Timeout = d
	}
	return s, nil
}

func validType(t string) bool {
	for _, v := range stepTypes {
		if v == t {
			return true
		}
	}
	return false
}

func duration(text string, def time.Duration) (time.Duration, error) {
	if strings.TrimSpace(text) == "" {
		return def, nil
	}
	return time.ParseDuration(text)
}

func hash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// jsonUnmarshal is json.Unmarshal with the comment stripper the rest of the
// configuration uses. It lives here rather than in every caller so a spec and a
// workflow file accept the same dialect.
func jsonUnmarshal(raw []byte, v any) error {
	return json.Unmarshal(config.StripJSONC(raw), v)
}

// Block is the recipe as it enters an agent step's prompt: the step's own prompt
// plus enough of the recipe for the model to know where it is.
func (s *Spec) StepPrompt(st Step) string {
	var b strings.Builder
	b.WriteString(st.Prompt)
	if s.Description != "" {
		b.WriteString("\n\nWorkflow: ")
		b.WriteString(s.Name)
		b.WriteString(" — ")
		b.WriteString(s.Description)
	}
	return b.String()
}
