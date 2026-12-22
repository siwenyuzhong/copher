package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// The usage side of the catalog is the RSI measurement layer: which skills the
// model actually opens, and whether the tasks that opened them ended well. It is
// deliberately telemetry, not control — nothing here changes which skills exist,
// and a broken or missing usage.json degrades to today's behaviour (name order,
// no truncation) rather than an error.
//
// The file is a single read-modify-write per load with no lock. Two sessions in
// one workdir can lose a bump to a last-write-wins race; a counter that is
// occasionally one low is acceptable telemetry, and a lock file per load is not.

// usageEntry is one skill's recorded history.
type usageEntry struct {
	Count   int    `json:"count"`   // times the body was loaded
	Last    string `json:"last"`    // RFC3339 of the last load
	Harmful int    `json:"harmful"` // outcome attribution: tasks that went badly
}

// usageFile is the on-disk shape of .copher/skills/usage.json, keyed by skill name.
type usageFile map[string]usageEntry

// usagePath is where a project's skill telemetry lives, beside the skills it
// describes: <workdir>/.copher/skills/usage.json.
func usagePath(workdir string) string {
	return filepath.Join(workdir, ".copher", "skills", "usage.json")
}

// manifestPath is the evolvable index policy: <sort> and <keep> decide the shape
// of <available_skills> on the next turn. Editing it is prompt-layer
// self-modification, so it belongs behind the RSI guardrails, not in a hot path.
func manifestPath(workdir string) string {
	return filepath.Join(workdir, ".copher", "skills", "manifest.jsonc")
}

// manifest is the policy <available_skills> is rendered by. Empty strings and
// zero values mean "the default": name order, every skill listed.
type manifest struct {
	Sort string `json:"sort"` // "name" (default) or "usage"
	Keep int    `json:"keep"` // list at most this many; <=0 keeps all
}

// loadManifest reads the workdir's manifest.jsonc, tolerating absence, garbage
// and comments (the .jsonc convention the workflow specs already use). Anything
// unreadable falls back to the default policy.
func loadManifest(workdir string) manifest {
	data, err := os.ReadFile(manifestPath(workdir))
	if err != nil {
		return manifest{}
	}
	var m manifest
	if err := json.Unmarshal(stripJSONC(data), &m); err != nil {
		return manifest{}
	}
	if m.Sort != "usage" {
		m.Sort = "name"
	}
	return m
}

// stripJSONC drops //-comments outside string literals, the same tolerance the
// workflow specs get. Good enough for files this repo writes itself.
func stripJSONC(data []byte) []byte {
	var out []byte
	inStr := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inStr {
			out = append(out, c)
			if c == '\\' && i+1 < len(data) {
				out = append(out, data[i+1])
				i++
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out = append(out, c)
			continue
		}
		if c == '/' && i+1 < len(data) && data[i+1] == '/' {
			for i < len(data) && data[i] != '\n' {
				i++
			}
			if i < len(data) {
				out = append(out, '\n')
			}
			continue
		}
		out = append(out, c)
	}
	return out
}

// parseUsage decodes the telemetry file shape; a test helper and a future
// reader (retro, dashboards) share one decoder.
func parseUsage(data []byte) (usageFile, error) {
	u := usageFile{}
	if err := json.Unmarshal(data, &u); err != nil {
		return usageFile{}, err
	}
	return u, nil
}

// loadUsage reads the telemetry file; absence is the zero map, corruption the
// same — telemetry must never turn into an error the turn has to answer.
func loadUsage(workdir string) usageFile {
	data, err := os.ReadFile(usagePath(workdir))
	if err != nil {
		return usageFile{}
	}
	u, err := parseUsage(data)
	if err != nil {
		return usageFile{}
	}
	return u
}

// RecordUsage counts one body load of the named skill. Best-effort: a failure
// to record costs nothing but a missing data point.
func (c *Catalog) RecordUsage(name string) {
	u := loadUsage(c.cfg.Workdir)
	e := u[name]
	e.Count++
	e.Last = nowRFC3339()
	u[name] = e
	data, err := json.MarshalIndent(u, "", "  ")
	if err != nil {
		return
	}
	path := usagePath(c.cfg.Workdir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0o644)
}

// RecordOutcome attributes a task's ending to the skills it loaded: the +
// reinforces a description that pulled its weight, the − marks one that led the
// turn astray. This is the ACE-style signal a retro (Reflector) reads before it
// rewrites anything.
func (c *Catalog) RecordOutcome(name string, success bool) {
	u := loadUsage(c.cfg.Workdir)
	e := u[name]
	if success {
		if e.Harmful > 0 {
			e.Harmful--
		}
	} else {
		e.Harmful++
	}
	u[name] = e
	data, err := json.MarshalIndent(u, "", "  ")
	if err != nil {
		return
	}
	path := usagePath(c.cfg.Workdir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0o644)
}

// indexPolicy is what a manifest does to one rendering of the index.
type indexPolicy struct {
	sort string
	keep int
}

// policy resolves the manifest for this rendering. A workdir of "" (config not
// tied to a project yet) keeps the default.
func (c *Catalog) policy() indexPolicy {
	if c.cfg == nil || c.cfg.Workdir == "" {
		return indexPolicy{sort: "name"}
	}
	m := loadManifest(c.cfg.Workdir)
	return indexPolicy{sort: m.Sort, keep: m.Keep}
}

// applyPolicy orders and truncates a snapshot of the catalog. The default policy
// returns the input untouched: no manifest, no behaviour change.
func (c *Catalog) applyPolicy(p indexPolicy, in []Skill) []Skill {
	if p.sort != "usage" {
		return in
	}
	u := loadUsage(c.cfg.Workdir)
	// Usage count descending; ties and never-loaded skills fall back to the
	// name order the input already carries, so the list stays stable.
	sort.SliceStable(in, func(i, j int) bool {
		return u[in[i].Name].Count > u[in[j].Name].Count
	})
	if p.keep > 0 && p.keep < len(in) {
		in = in[:p.keep]
	}
	return in
}

// nowRFC3339 is a var so tests can pin the clock.
var nowRFC3339 = func() string { return time.Now().Format(time.RFC3339) }
