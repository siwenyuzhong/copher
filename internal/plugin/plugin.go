package plugin

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"copher/internal/config"
)

// Manager owns every running plugin for one application.
type Manager struct {
	peers []*Peer
	log   *slog.Logger
}

// StartAll launches each configured plugin. A plugin that fails to start is
// logged and left out: a broken helper should cost a capability, not the
// application. The returned error is only for a configuration that cannot be
// read at all.
func StartAll(ctx context.Context, cfg *config.Config, log *slog.Logger, target Target) *Manager {
	m := &Manager{log: log}
	if log == nil {
		m.log = slog.Default()
	}
	if len(cfg.Plugins) == 0 {
		return m
	}
	for _, p := range cfg.Plugins {
		peer, err := Start(ctx, cfg, p, m.log, target)
		if err != nil {
			m.log.Warn("plugin failed to start", "plugin", p.Name, "command", p.Command, "err", err)
			continue
		}
		m.peers = append(m.peers, peer)
	}
	return m
}

// Peers lists the running plugins, by name.
func (m *Manager) Peers() []*Peer {
	out := make([]*Peer, len(m.peers))
	copy(out, m.peers)
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Status is what a client shows for one plugin: what it is running, what it gave
// us, and what it said when it failed.
type Status struct {
	Name     string   `json:"name"`
	Command  string   `json:"command"`
	Running  bool     `json:"running"`
	Provides []string `json:"provides"`
	Hooks    []string `json:"hooks,omitempty"`
	Tools    []string `json:"tools,omitempty"`
	Commands []string `json:"commands,omitempty"`
}

func (m *Manager) Status(ctx context.Context) []Status {
	var out []Status
	for _, p := range m.Peers() {
		st := Status{Name: p.Name(), Command: p.cfg.Command, Running: true, Provides: p.provides}
		for _, spec := range p.hookSpecs() {
			st.Hooks = append(st.Hooks, strings.TrimSpace(spec.Event))
		}
		for _, t := range p.availableTools(ctx) {
			st.Tools = append(st.Tools, t.Name())
		}
		for _, c := range p.availableCommands(ctx) {
			st.Commands = append(st.Commands, "/"+c.Name)
		}
		out = append(out, st)
	}
	return out
}

// Refresh re-reads what every plugin contributes.
func (m *Manager) Refresh(ctx context.Context) {
	for _, p := range m.peers {
		p.Refresh(ctx)
	}
}

// Close stops every plugin. The first failure is returned after all of them have
// been reaped, because a plugin that had to be killed still has to be killed
// even when the one before it also misbehaved.
func (m *Manager) Close() error {
	var problems []string
	for _, p := range m.peers {
		if err := p.Close(); err != nil {
			problems = append(problems, err.Error())
		}
	}
	m.peers = nil
	if len(problems) > 0 {
		return fmt.Errorf("plugins: %s", strings.Join(problems, "; "))
	}
	return nil
}
