// Package commands discovers slash commands written as markdown files.
package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/frontmatter"
)

// Command is one custom slash command.
type Command struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Argument    string `json:"argumentHint,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Model       string `json:"model,omitempty"`
	Body        string `json:"body"`
	Path        string `json:"path"`
	// Plugin names the helper process that serves this command, when it is not a
	// markdown file. Its text comes from the plugin instead of a template.
	Plugin string `json:"plugin,omitempty"`
}

// Catalog is a snapshot of the available commands.
type Catalog struct {
	mu    sync.RWMutex
	cfg   *config.Config
	cmds  map[string]*Command
	order []string
	// dynamic holds what plugins contributed, kept apart from the disk scan so a
	// Rescan cannot delete a running plugin's commands.
	dynamic map[string]*Command
	runs    map[string]Runner
}

// Runner renders one of a plugin's commands into the text the model should see.
type Runner func(ctx context.Context, name, args string) (string, bool, error)

// Load scans the command directories for the effective config.
func Load(cfg *config.Config) (*Catalog, error) {
	c := &Catalog{
		cfg:     cfg,
		cmds:    map[string]*Command{},
		dynamic: map[string]*Command{},
		runs:    map[string]Runner{},
	}
	return c, c.Rescan()
}

// AddPluginCommands publishes a plugin's commands, replacing that plugin's
// previous set. A plugin command with the same name as a file command loses: the
// file is what the user wrote and can edit.
func (c *Catalog) AddPluginCommands(plugin string, list []Command) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dynamic == nil {
		c.dynamic = map[string]*Command{}
	}
	for name, cmd := range c.dynamic {
		if cmd.Plugin == plugin {
			delete(c.dynamic, name)
		}
	}
	for _, cmd := range list {
		if _, taken := c.cmds[cmd.Name]; taken {
			continue
		}
		clone := cmd
		clone.Plugin = plugin
		c.dynamic[cmd.Name] = &clone
	}
}

// RemovePluginCommands takes one plugin's commands out of the catalog.
func (c *Catalog) RemovePluginCommands(plugin string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, cmd := range c.dynamic {
		if cmd.Plugin == plugin {
			delete(c.dynamic, name)
		}
	}
	delete(c.runs, plugin)
}

// SetPluginRunner installs the callback that renders one plugin's commands.
func (c *Catalog) SetPluginRunner(plugin string, fn Runner) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runs == nil {
		c.runs = map[string]Runner{}
	}
	c.runs[plugin] = fn
}

// Rescan rebuilds the catalog from disk.
func (c *Catalog) Rescan() error {
	cmds := map[string]*Command{}
	for _, dir := range c.dirs() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".md") {
				continue
			}
			cmd, ok := load(filepath.Join(dir, e.Name()))
			if !ok {
				continue
			}
			if cmd.Name == "" {
				cmd.Name = strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			}
			cmds[cmd.Name] = cmd
		}
	}
	order := make([]string, 0, len(cmds))
	for name := range cmds {
		order = append(order, name)
	}
	sort.Strings(order)
	c.mu.Lock()
	c.cmds = cmds
	c.order = order
	c.mu.Unlock()
	return nil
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
		add(filepath.Join(root, "commands"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, ".copher", "commands"))
	}
	add(filepath.Join(c.cfg.Root, ".copher", "commands"))
	add(filepath.Join(c.cfg.Workdir, ".copher", "commands"))
	for _, p := range c.cfg.Commands {
		add(p)
	}
	return out
}

// List returns commands sorted by name.
func (c *Catalog) List() []Command {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Command, 0, len(c.order)+len(c.dynamic))
	for _, name := range c.order {
		out = append(out, *c.cmds[name])
	}
	extra := make([]string, 0, len(c.dynamic))
	for name := range c.dynamic {
		extra = append(extra, name)
	}
	sort.Strings(extra)
	for _, name := range extra {
		out = append(out, *c.dynamic[name])
	}
	return out
}

// Get returns one command.
func (c *Catalog) Get(name string) (Command, bool) {
	if c == nil {
		return Command{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	// A file command wins over a plugin's, so a project can always override a
	// helper it does not like.
	if cmd, ok := c.cmds[name]; ok {
		return *cmd, true
	}
	if cmd, ok := c.dynamic[name]; ok {
		return *cmd, true
	}
	return Command{}, false
}

// Expand fills the template with the arguments the user typed.
//
// $ARGUMENTS holds the whole string and $1 … $9 hold single whitespace-separated
// tokens. A body without any placeholder still gets the arguments appended, so
// typing extra words never silently disappears.
func (c *Catalog) Expand(name, args string) (string, Command, bool) {
	cmd, ok := c.Get(name)
	if !ok {
		return "", Command{}, false
	}
	return expand(cmd.Body, args), cmd, true
}

// Text renders a command into the prompt to submit. A file command is expanded
// from its template; a plugin command is asked for, because its text depends on
// whatever the helper does at that moment.
func (c *Catalog) Text(ctx context.Context, name, args string) (string, Command, bool, error) {
	cmd, ok := c.Get(name)
	if !ok {
		return "", Command{}, false, nil
	}
	if cmd.Plugin == "" {
		return expand(cmd.Body, args), cmd, true, nil
	}
	c.mu.RLock()
	run := c.runs[cmd.Plugin]
	c.mu.RUnlock()
	if run == nil {
		return "", cmd, false, fmt.Errorf("command /%s belongs to plugin %q, which is not running", name, cmd.Plugin)
	}
	text, handled, err := run(ctx, cmd.Name, args)
	if err != nil {
		return "", cmd, false, err
	}
	if !handled {
		return "", cmd, false, fmt.Errorf("plugin %q did not answer command /%s", cmd.Plugin, name)
	}
	return text, cmd, true, nil
}

func expand(body, args string) string {
	tokens := strings.Fields(args)
	out := body
	has := strings.Contains(out, "$ARGUMENTS")
	// The positional slots go first so text arriving from $ARGUMENTS is never
	// rescanned for placeholders.
	for i := 1; i <= 9; i++ {
		ph := "$" + strconv.Itoa(i)
		if !strings.Contains(out, ph) {
			continue
		}
		has = true
		val := ""
		if i-1 < len(tokens) {
			val = tokens[i-1]
		}
		out = strings.ReplaceAll(out, ph, val)
	}
	out = strings.ReplaceAll(out, "$ARGUMENTS", args)
	if !has && strings.TrimSpace(args) != "" {
		out = strings.TrimRight(out, "\n") + "\n\n" + args
	}
	return out
}

func load(path string) (*Command, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	if len(raw) > 1<<20 {
		return nil, false
	}
	cmd := &Command{Path: path}
	text := string(raw)
	if front, body, ok := frontmatter.Parse(text); ok {
		var meta struct {
			Name         string `yaml:"name"`
			Description  string `yaml:"description"`
			Argument     string `yaml:"argument"`
			ArgumentHint string `yaml:"argument-hint"`
			Agent        string `yaml:"agent"`
			Model        string `yaml:"model"`
		}
		if err := yaml.Unmarshal([]byte(front), &meta); err == nil {
			cmd.Name = strings.TrimSpace(meta.Name)
			cmd.Description = strings.TrimSpace(meta.Description)
			cmd.Agent = strings.TrimSpace(meta.Agent)
			cmd.Model = strings.TrimSpace(meta.Model)
			cmd.Argument = strings.TrimSpace(meta.ArgumentHint)
			if cmd.Argument == "" {
				cmd.Argument = strings.TrimSpace(meta.Argument)
			}
		}
		cmd.Body = body
	} else {
		cmd.Body = text
	}
	if cmd.Description == "" {
		cmd.Description = firstLine(cmd.Body)
	}
	return cmd, cmd.Body != "" || cmd.Description != ""
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimPrefix(s, "# ")
	if len(s) > 200 {
		s = core.ClipBytes(s, 200) + "…"
	}
	return s
}
