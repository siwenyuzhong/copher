// Package skills discovers and loads SKILL.md instruction bundles.
package skills

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/frontmatter"
)

// Skill is one discoverable instruction bundle.
type Skill struct {
	// ID is the path-derived name a person can type as @id in the composer. It
	// stays stable when the frontmatter renames the display name, and it is what
	// makes a skill reachable without asking the model to choose it.
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Path        string            `json:"path"`
	Dir         string            `json:"dir"`
	Builtin     bool              `json:"builtin"`
	Content     string            `json:"-"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// source is one place skills are read from: a directory on disk, or the layer
// compiled into the binary. Its file system is always read from ".", so display is
// what a path inside it gets reported as.
type source struct {
	fsys    fs.FS
	display string
	builtin bool
}

// show turns a path inside the source into something a person can act on.
func (s source) show(p string) string {
	if p == "" || p == "." {
		return s.display
	}
	return filepath.Join(s.display, filepath.FromSlash(p))
}

// Catalog is a snapshot of available skills.
type Catalog struct {
	mu     sync.RWMutex
	cfg    *config.Config
	skills map[string]*Skill
	// alias maps a path-derived ID to the display name it belongs to. A skill
	// whose frontmatter name differs from its folder is reachable by either, so
	// @folder and the skill tool's display name point at one procedure.
	alias map[string]string
	order []string

	// scanMu guards lastScan and serialises rescans. It is taken before the snapshot
	// lock and never after, so a reader holding RLock cannot block a rescan.
	scanMu     sync.Mutex
	lastScan   time.Time
	autoRescan time.Duration
}

// autoRescanInterval is how long a snapshot may be trusted before a miss is worth
// another look at disk. Skills are installed by writing a file and asking for it in
// the same turn, so waiting for the next process start would be a dead end.
const autoRescanInterval = 2 * time.Second

// Load scans all skill sources for the effective config.
func Load(cfg *config.Config) (*Catalog, error) {
	c := &Catalog{cfg: cfg, skills: map[string]*Skill{}, alias: map[string]string{}, autoRescan: autoRescanInterval}
	if err := c.Rescan(); err != nil {
		return c, err
	}
	return c, nil
}

// Rescan rebuilds the catalog from its sources, whether or not anything changed.
func (c *Catalog) Rescan() error {
	c.scanMu.Lock()
	defer c.scanMu.Unlock()
	return c.rescan()
}

// rescanned rebuilds the snapshot once it has aged past the window, and reports
// whether it was worth looking again.
func (c *Catalog) rescanned() bool {
	c.scanMu.Lock()
	defer c.scanMu.Unlock()
	if time.Since(c.lastScan) < c.autoRescan {
		return false
	}
	c.rescan()
	return true
}

func (c *Catalog) rescan() error {
	skills := map[string]*Skill{}
	alias := map[string]string{}
	for _, src := range c.sources() {
		entries, err := fs.ReadDir(src.fsys, ".")
		if err != nil {
			continue
		}
		for _, e := range entries {
			var p, dirPath, id string
			if e.IsDir() {
				p = path.Join(e.Name(), "SKILL.md")
				dirPath = e.Name()
				id = e.Name()
				if _, err := fs.Stat(src.fsys, p); err != nil {
					// Also accept <name>/skill.md.
					alt := path.Join(e.Name(), "skill.md")
					if _, err := fs.Stat(src.fsys, alt); err != nil {
						continue
					}
					p = alt
				}
			} else if strings.EqualFold(path.Ext(e.Name()), ".md") {
				p = e.Name()
				dirPath = "."
				id = strings.TrimSuffix(e.Name(), path.Ext(e.Name()))
			} else {
				continue
			}
			s, err := loadSkill(src, p)
			if err != nil {
				continue
			}
			if s.Name == "" {
				s.Name = id
			}
			s.ID = id
			s.Dir = src.show(dirPath)
			s.Builtin = src.builtin
			skills[s.Name] = s
			if id != s.Name {
				alias[id] = s.Name
			}
		}
	}
	// An exact display name always wins over somebody else's path ID, so a skill
	// cannot become unreachable because a neighbour happens to share its folder
	// name.
	for name := range skills {
		delete(alias, name)
	}
	c.mu.Lock()
	c.skills = skills
	c.alias = alias
	c.order = c.order[:0]
	for name := range skills {
		c.order = append(c.order, name)
	}
	sort.Strings(c.order)
	c.mu.Unlock()
	c.lastScan = time.Now()
	return nil
}

// sources lists the layers the catalog is read from, lowest precedence first: the
// skills compiled into the binary, then the operator's and the project's own
// directories. A directory somebody can write always wins over what shipped.
func (c *Catalog) sources() []source {
	var out []source
	if src, err := builtinSource(); err == nil {
		out = append(out, src)
	}
	for _, dir := range c.dirs() {
		out = append(out, source{fsys: os.DirFS(dir), display: dir})
	}
	return out
}

func (c *Catalog) dirs() []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" {
			return
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(c.cfg.Workdir, p)
		}
		p = filepath.Clean(p)
		if seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if root, ok := core.UserConfigRoot(); ok {
		add(filepath.Join(root, "skills"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, ".copher", "skills"))
	}
	add(filepath.Join(c.cfg.Root, ".copher", "skills"))
	add(filepath.Join(c.cfg.Workdir, ".copher", "skills"))
	for _, p := range c.cfg.Skills {
		add(p)
	}
	return out
}

// List returns skills sorted by name.
func (c *Catalog) List() []Skill {
	c.rescanned()
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Skill, 0, len(c.order))
	for _, name := range c.order {
		out = append(out, *c.skills[name])
	}
	return out
}

// Get returns one skill by display name or path-derived ID. A name that is not
// in the snapshot sends one look back to the sources, because installing a skill
// and using it is one breath, not a restart.
func (c *Catalog) Get(name string) (Skill, bool) {
	s, ok := c.lookup(name)
	if ok {
		return s, true
	}
	if !c.rescanned() {
		return Skill{}, false
	}
	return c.lookup(name)
}

func (c *Catalog) lookup(name string) (Skill, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.skills[name]
	if !ok {
		if canonical, aliased := c.alias[name]; aliased {
			s, ok = c.skills[canonical]
		}
	}
	if !ok {
		return Skill{}, false
	}
	return *s, true
}

// Load returns the body of a skill.
func (c *Catalog) Load(name string) (string, bool) {
	s, ok := c.Get(name)
	if !ok {
		return "", false
	}
	return s.Content, true
}

// LoadBody returns the instructions of a skill plus, for a skill read off disk, the
// directory it came from: the way to improve a skill is to edit that file. A builtin
// has no such path, so it says nothing rather than pointing at the binary.
func (c *Catalog) LoadBody(name string) (string, bool) {
	s, ok := c.Get(name)
	if !ok {
		return "", false
	}
	// Every body load — the skill tool, an @id mention — funnels through here, so
	// this is where usage is counted. Best-effort: telemetry never blocks a load.
	c.RecordUsage(s.Name)
	body := s.Content
	if !s.Builtin && s.Dir != "" {
		body += "\nSkill files: " + s.Dir + "\n"
	}
	return body, true
}

// Index renders the short prompt index of available skills. The rendering is
// subject to the workdir's manifest.jsonc — the evolvable policy layer: sort by
// usage and keep the top N instead of listing everything in name order. With no
// manifest the output is exactly what it has always been.
func (c *Catalog) Index() string {
	c.rescanned()
	p := c.policy()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.order) == 0 {
		return ""
	}
	names := make([]string, len(c.order))
	copy(names, c.order)
	ordered := make([]Skill, 0, len(names))
	for _, name := range names {
		ordered = append(ordered, *c.skills[name])
	}
	ordered = c.applyPolicy(p, ordered)
	var b strings.Builder
	for _, s := range ordered {
		if s.ID != "" && s.ID != s.Name {
			fmt.Fprintf(&b, "- %s (@%s): %s\n", s.Name, s.ID, s.Description)
			continue
		}
		fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Description)
	}
	return b.String()
}

func loadSkill(src source, p string) (*Skill, error) {
	st, err := fs.Stat(src.fsys, p)
	if err != nil {
		return nil, err
	}
	if st.Size() > 1<<20 {
		return nil, fmt.Errorf("skill too large")
	}
	raw, err := fs.ReadFile(src.fsys, p)
	if err != nil {
		return nil, err
	}
	s := &Skill{Path: src.show(p), Content: string(raw), Metadata: map[string]string{}}
	text := string(raw)
	if front, body, ok := frontmatter.Parse(text); ok {
		var meta struct {
			Name        string            `yaml:"name"`
			Description string            `yaml:"description"`
			Metadata    map[string]string `yaml:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(front), &meta); err == nil {
			s.Name = strings.TrimSpace(meta.Name)
			s.Description = strings.TrimSpace(meta.Description)
			if meta.Metadata != nil {
				s.Metadata = meta.Metadata
			}
		}
		s.Content = body
	}
	if s.Description == "" {
		s.Description = firstParagraph(s.Content)
	}
	return s, nil
}

func firstParagraph(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "\n\n"); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimPrefix(s, "# ")
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		s = core.ClipBytes(s, 300) + "…"
	}
	return s
}
