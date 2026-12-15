// Package docsmetrics computes a handful of code-derived numbers and verifies
// that the `<!-- metrics:key=value -->` markers in docs agree with them. It is the
// guard against the slow drift where a doc says "4 hooks" long after the code
// grew fifteen. No external dependencies: CI runs it with plain `go run`.
package docsmetrics

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var markerRE = regexp.MustCompile(`<!--\s*metrics:([a-zA-Z0-9_]+)=([0-9]+)\s*-->`)

// Compute derives all known metrics from the repository rooted at root.
func Compute(root string) (map[string]int, error) {
	out := map[string]int{}
	n, err := countHookEvents(filepath.Join(root, "internal", "hooks", "hooks.go"))
	if err != nil {
		return nil, err
	}
	out["hook_events"] = n
	n, err = countHookBuckets(filepath.Join(root, "internal", "config", "config.go"))
	if err != nil {
		return nil, err
	}
	out["hook_config_buckets"] = n
	n, err = countGoLines(root)
	if err != nil {
		return nil, err
	}
	out["go_lines"] = n
	return out, nil
}

// countHookEvents counts the entries in the Events slice by reading hooks.go and
// summing the identifiers listed between `var Events = []string{` and its `}`.
func countHookEvents(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	s := string(b)
	start := strings.Index(s, "var Events = []string{")
	if start < 0 {
		return 0, fmt.Errorf("%s: Events slice not found", path)
	}
	rest := s[start+len("var Events = []string{"):]
	end := strings.Index(rest, "}")
	if end < 0 {
		return 0, fmt.Errorf("%s: Events slice not closed", path)
	}
	body := rest[:end]
	n := 0
	for _, part := range strings.Split(body, ",") {
		if strings.TrimSpace(part) != "" {
			n++
		}
	}
	return n, nil
}

// countHookBuckets counts the []Hook fields in the config.Hooks struct block.
func countHookBuckets(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	s := string(b)
	start := strings.Index(s, "type Hooks struct {")
	if start < 0 {
		return 0, fmt.Errorf("%s: Hooks struct not found", path)
	}
	rest := s[start:]
	end := strings.Index(rest, "\n}")
	if end < 0 {
		return 0, fmt.Errorf("%s: Hooks struct not closed", path)
	}
	return strings.Count(rest[:end], "[]Hook"), nil
}

func countGoLines(root string) (int, error) {
	total := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := d.Name()
		if d.IsDir() {
			if base == ".git" || base == "node_modules" || base == "dist" || base == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(base, ".go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		total += strings.Count(string(b), "\n")
		return nil
	})
	return total, err
}

// Docs returns the doc files that actually exist and are checked for metrics
// markers. Keeping this list code-derived avoids claiming "N docs verified"
// when one of the paths is absent from the tree.
func Docs(root string) []string {
	candidates := []string{"README.md", "docs/manual.md", "docs/architecture.md", "docs/agent-architecture.md"}
	docs := make([]string, 0, len(candidates))
	for _, rel := range candidates {
		if _, err := os.Stat(filepath.Join(root, rel)); err == nil {
			docs = append(docs, rel)
		}
	}
	return docs
}

// Verify scans the named doc files for metrics markers and reports any whose
// value differs from computed. It returns one error line per mismatch.
func Verify(root string, computed map[string]int, docs []string) []string {
	var problems []string
	for _, rel := range docs {
		path := filepath.Join(root, rel)
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		for _, m := range markerRE.FindAllStringSubmatch(string(b), -1) {
			key, raw := m[1], m[2]
			want, ok := computed[key]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: unknown metric %q", rel, key))
				continue
			}
			got, err := strconv.Atoi(raw)
			if err != nil || got != want {
				problems = append(problems, fmt.Sprintf("%s: %s=%d, code says %d", rel, key, got, want))
			}
		}
	}
	return problems
}
