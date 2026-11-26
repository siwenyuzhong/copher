package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chzyer/readline"

	"copher/internal/app"
	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/version"
)

func tui(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	agent := fs.String("agent", "", "agent name")
	model := fs.String("model", "", "model reference (e.g. openai/gpt-4o, anthropic/claude-sonnet-4-5-20250929)")
	sessionID := fs.String("session", "", "continue an existing session")
	db := fs.String("db", "", "SQLite database path")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	if *agent != "" {
		cfg.DefaultAgent = *agent
	}
	if *model != "" {
		cfg.Model = *model
	}
	if cfg.Model == "" {
		if os.Getenv("OPENAI_API_KEY") != "" {
			cfg.Model = "openai/gpt-4o-mini"
		} else if os.Getenv("ANTHROPIC_API_KEY") != "" {
			cfg.Model = "anthropic/claude-sonnet-4-5-20250929"
		} else {
			cfg.Model = "fake/echo"
		}
	}
	if _, ok := cfg.Agents[cfg.DefaultAgent]; !ok {
		cfg.DefaultAgent = "build"
	}

	log := logger(*logLevel)
	a, err := app.New(cfg, log)
	if err != nil {
		return err
	}
	defer a.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a.StartJobs(ctx)
	// An interactive session is the longest-lived process most users ever run, so it
	// is also the one that gets to tidy the store it is writing to.
	a.StartRetention(ctx)
	// Including the private working trees a delegated session was holding when the
	// last process for this workspace ended.
	a.SweepWorktrees()

	sid := strings.TrimSpace(*sessionID)
	if sid == "" {
		in := session.CreateInput{Agent: cfg.DefaultAgent, Model: cfg.Model}
		meta, err := a.Sessions.Create(ctx, in)
		if err != nil {
			return err
		}
		sid = meta.ID
		fmt.Printf("copher %s | session %s | %s | %s\n", version.Version, meta.ID, meta.Agent, meta.Model)
	} else {
		m, err := a.Sessions.Get(ctx, sid)
		if err != nil {
			return err
		}
		meta := m.Meta()
		fmt.Printf("copher %s | session %s | %s | %s\n", version.Version, meta.ID, meta.Agent, meta.Model)
	}

	rl, err := readline.NewEx(&readline.Config{
		Prompt:            "[build@fake/echo] > ",
		InterruptPrompt:   "^C",
		EOFPrompt:         "exit",
		HistorySearchFold: true,
	})
	if err != nil {
		reader := bufio.NewReader(os.Stdin)
		fmt.Println("Commands: /help, /models, /model, /connect, /agents, /agent, /session, /new, /exit")
		for {
			select {
			case <-ctx.Done():
				return nil
			default:
			}
			act, _ := a.Sessions.Get(ctx, sid)
			if act != nil {
				meta := act.Meta()
				fmt.Printf("[%s@%s] > ", meta.Agent, meta.Model)
			} else {
				fmt.Print("> ")
			}
			line, err := reader.ReadString('\n')
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
			line = strings.TrimRight(line, "\r\n")
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if strings.HasPrefix(trimmed, "/") && !strings.Contains(trimmed, " ") {
				sug := ""
				for _, c := range []string{"/help", "/models", "/model", "/connect", "/reload", "/config", "/agents", "/agent", "/session", "/new", "/clear", "/exit", "/quit"} {
					if strings.HasPrefix(c, trimmed) && c != trimmed {
						sug = c
						break
					}
				}
				if sug != "" {
					fmt.Printf("  \033[90m→ %s（按 Tab 补全）\033[0m\n", sug)
				}
			}
		}
	}
	defer rl.Close()
	fmt.Println("Commands: /help, /models, /model <ref>, /connect, /reload, /agents, /agent <name>, /session, /new, /exit (Tab for completion)")
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		act, _ := a.Sessions.Get(ctx, sid)
		if act != nil {
			meta := act.Meta()
			rl.SetPrompt(fmt.Sprintf("[%s@%s] > ", meta.Agent, meta.Model))
		}
		line, err := rl.Readline()
		if err != nil {
			if errors.Is(err, readline.ErrInterrupt) {
				continue
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "/") && !strings.Contains(trimmed, " ") {
			sug := ""
			for _, c := range []string{"/help", "/models", "/model", "/connect", "/reload", "/config", "/agents", "/agent", "/session", "/new", "/clear", "/exit", "/quit"} {
				if strings.HasPrefix(c, trimmed) && c != trimmed {
					sug = c
					break
				}
			}
			if sug != "" {
				fmt.Printf("  \033[90m→ %s (Tab 自动补全)\033[0m\n", sug)
			}
		}
		if trimmed == "/exit" || trimmed == "/quit" {
			return nil
		}
		if trimmed == "/help" || trimmed == "?" {
			fmt.Println("Commands:")
			fmt.Println("  /models              List available models")
			fmt.Println("  /model <ref>         Switch model (e.g. openai/gpt-4o, custom/my-model)")
			fmt.Println("  /connect             Add a custom provider (OpenAI-compatible) and reload")
			fmt.Println("  /reload              Reload config from files and env")
			fmt.Println("  /config              Show config file locations")
			fmt.Println("  /agents              List agents")
			fmt.Println("  /agent <name>        Switch agent")
			fmt.Println("  /session             Show current session info")
			fmt.Println("  /new                 Create a new session")
			fmt.Println("  /clear               Clear screen")
			fmt.Println("  /exit                Exit")
			continue
		}
		if trimmed == "/clear" {
			fmt.Print("\033[H\033[2J")
			continue
		}
		if trimmed == "/session" {
			if act, err := a.Sessions.Get(ctx, sid); err == nil {
				meta := act.Meta()
				fmt.Printf("session: %s\nagent: %s\nmodel: %s\nstatus: %s\nproject: %s\n", meta.ID, meta.Agent, meta.Model, meta.Status, meta.ProjectID)
			}
			continue
		}
		if trimmed == "/new" {
			in := session.CreateInput{Agent: cfg.DefaultAgent, Model: cfg.Model}
			meta, err := a.Sessions.Create(ctx, in)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %s\n", err)
				continue
			}
			sid = meta.ID
			fmt.Printf("Created session %s | %s | %s\n", meta.ID, meta.Agent, meta.Model)
			continue
		}
		if trimmed == "/models" {
			models := a.Providers.Models()
			if len(models) == 0 {
				fmt.Println("No models configured.")
				fmt.Println("Set OPENAI_API_KEY/ANTHROPIC_API_KEY or run /connect to add an OpenAI-compatible provider.")
				continue
			}
			for i, m := range models {
				line := fmt.Sprintf("%d. %s (%s) ctx:%d out:%d", i+1, m.Ref, m.Name, m.Context, m.Output)
				if m.ReasoningEffort != "" {
					line += " thinking:" + m.ReasoningEffort
				} else if m.Reasoning {
					line += " thinking"
				}
				fmt.Println(line)
			}
			fmt.Println("\nTip: use /model <ref> to switch. Add providers with /connect")
			continue
		}
		if trimmed == "/model" {
			fmt.Println("Usage: /model <provider/model> (e.g. openai/gpt-4o)")
			models := a.Providers.Models()
			if len(models) > 0 {
				fmt.Println("Available:")
				for i, m := range models {
					if i >= 8 {
						fmt.Printf("... and %d more, see /models\n", len(models)-8)
						break
					}
					fmt.Printf("  %s\n", m.Ref)
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "/model ") {
			ref := strings.TrimSpace(strings.TrimPrefix(trimmed, "/model "))
			if ref == "" {
				fmt.Println("Usage: /model <provider/model> or /model <model-id>")
				continue
			}
			if _, ok := a.Providers.Model(ref); !ok {
				pid, mid := cfg.ModelRef(ref)
				if _, ok2 := a.Providers.Model(pid + "/" + mid); !ok2 {
					fmt.Printf("Unknown model: %s\nUse /models to list available models. Add with /connect.\n", ref)
					continue
				}
				ref = pid + "/" + mid
			}
			act, err := a.Sessions.Get(ctx, sid)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %s\n", err)
				continue
			}
			act.SetModel(ref)
			fmt.Printf("Model set to %s\n", ref)
			continue
		}
		if trimmed == "/agent" {
			fmt.Println("Usage: /agent <name>")
			fmt.Println("Available agents:")
			for name, ag := range cfg.Agents {
				if ag.Mode == "internal" {
					continue
				}
				fmt.Printf("  %s - %s\n", name, ag.Description)
			}
			continue
		}
		if trimmed == "/agents" {
			for name, ag := range cfg.Agents {
				if ag.Mode == "internal" {
					continue
				}
				fmt.Printf("- %s: %s (model: %s)\n", name, ag.Description, cfg.ModelFor(name))
			}
			continue
		}
		if strings.HasPrefix(trimmed, "/agent ") {
			name := strings.TrimSpace(strings.TrimPrefix(trimmed, "/agent "))
			if name == "" {
				fmt.Println("Usage: /agent <name>")
				continue
			}
			act, err := a.Sessions.Get(ctx, sid)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %s\n", err)
				continue
			}
			if err := act.SetAgent(ctx, name); err != nil {
				fmt.Fprintf(os.Stderr, "error: %s\n", err)
				continue
			}
			fmt.Printf("Agent set to %s\n", name)
			continue
		}

		if trimmed == "/config" {
			fmt.Println("Config search paths:")
			fmt.Println("  Global: $XDG_CONFIG_HOME/copher/ or ~/.config/copher/")
			fmt.Println("  Project: copher.jsonc, copher.json, .copher/config.jsonc, .copher/config.json (from repo root to cwd)")
			fmt.Println("  Env: COPHER_MODEL, COPHER_ADDR, COPHER_TOKEN, COPHER_DB")
			fmt.Println("\nTo add a custom provider, use /connect")
			continue
		}

		if trimmed == "/connect" {
			fmt.Println("Use the full-screen TUI or edit ~/.config/copher/copher.json to add providers.")
			continue
		}
		if trimmed == "/reload" {
			fmt.Println("Reloading configuration...")
			if cfg2, err := loadConfig(*dir, "", "", *db, *logLevel); err == nil {
				cfg = cfg2
				if a.Providers != nil {
					if err := a.Providers.Reload(cfg); err != nil {
						fmt.Fprintf(os.Stderr, "reload providers error: %s\n", err)
						if a2, err := app.New(cfg, logger(*logLevel)); err == nil {
							a.Close()
							a = a2
						}
					}
				} else if a2, err := app.New(cfg, logger(*logLevel)); err == nil {
					a.Close()
					a = a2
				}
				fmt.Println("Config reloaded. Use /models to see changes.")
			} else {
				fmt.Fprintf(os.Stderr, "reload error: %s\n", err)
			}
			continue
		}

		p := core.Prompt{ID: fmt.Sprintf("prm_%d", time.Now().UnixNano()), Text: line}
		if err := a.Sessions.Prompt(ctx, sid, p); err != nil {
			fmt.Fprintf(os.Stderr, "error: %s\n", err)
			continue
		}
		if err := waitTUI(ctx, a, sid, 30*time.Minute); err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			fmt.Fprintf(os.Stderr, "warn: %s\n", err)
		}
		printMessages(a, sid)
		fmt.Println()
	}
}

func waitTUI(ctx context.Context, a *app.App, sid string, d time.Duration) error {
	wctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	act, err := a.Sessions.Get(wctx, sid)
	if err != nil {
		return err
	}
	return act.WaitIdle(wctx)
}

func printMessages(a *app.App, sid string) {
	act, err := a.Sessions.Get(context.Background(), sid)
	if err != nil {
		return
	}
	msgs := act.Messages()
	if len(msgs) == 0 {
		return
	}
	last := msgs[len(msgs)-1]
	if last.Role == core.RoleAssistant {
		for _, p := range last.Parts {
			if p == nil {
				continue
			}
			if p.Type == core.PartReasoning && p.Text != "" {
				fmt.Printf("▸ %s\n", strings.TrimSpace(p.Text))
			}
			if p.Type == core.PartText && p.Text != "" {
				fmt.Println(p.Text)
			}
			if p.Type == core.PartTool && p.Tool != nil {
				fmt.Printf("[tool:%s] %s\n", p.Tool.Name, p.Tool.State)
				if p.Tool.Error != "" {
					fmt.Printf("  error: %s\n", p.Tool.Error)
				} else if p.Tool.Output != "" {
					out := p.Tool.Output
					if len(out) > 800 {
						out = out[:800] + "..."
					}
					fmt.Printf("  %s\n", out)
				}
			}
		}
		if last.Error != "" {
			fmt.Fprintf(os.Stderr, "error: %s\n", last.Error)
		}
		return
	}
}

type sessionCreateInput = struct {
	Agent    string `json:"agent"`
	Model    string `json:"model"`
	Title    string `json:"title"`
	ParentID string `json:"parentID"`
	Location string `json:"location"`
}

var _ = strconv.Itoa
