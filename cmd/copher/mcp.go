package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"copher/internal/app"
	"copher/internal/mcp"
	"copher/internal/mcpsrv"
	"copher/internal/version"
)

// mcpCmd runs Copher itself as a Model Context Protocol server, so another agent
// can call its tools, read its workspace and use its custom commands.
//
// Logs go to stderr: on stdio the only thing allowed on stdout is protocol.
func mcpCmd(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "auth":
			return mcpAuth(args[1:])
		case "list", "resources", "prompts", "read", "prompt":
			return mcpInspect(args[0], args[1:])
		}
	}
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	allow := fs.String("allow", "", "comma separated tool names a client may call, or '*' for every tool")
	mode := fs.String("mode", "", "permission mode: default|acceptEdits|bypassPermissions|fullAccess|plan")
	httpAddr := fs.String("http", "", "serve over streamable HTTP on this address instead of stdio")
	urlPath := fs.String("path", "/mcp", "HTTP path the server answers on")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	wantMode, err := modeFlag(*mode, false, false)
	if err != nil {
		return err
	}
	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	log := logger(*logLevel)
	a, err := app.New(cfg, log)
	if err != nil {
		return err
	}
	defer a.Close()

	srv, err := mcpsrv.New(mcpsrv.Deps{
		Cfg:      cfg,
		Engine:   a.Engine,
		Tools:    a.Tools,
		Sessions: a.Sessions,
		Commands: a.Commands,
		Log:      log,
		Allow:    csvList(*allow),
		Mode:     modeOr(wantMode),
		Name:     "copher",
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *httpAddr == "" {
		log.Info("mcp server ready on stdio", "version", version.Version, "allow", *allow)
		return srv.ServeStdio(ctx)
	}
	mux := http.NewServeMux()
	mux.Handle(*urlPath, srv.HTTPHandler())
	ln, err := net.Listen("tcp", *httpAddr)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		err := httpSrv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()
	fmt.Fprintf(os.Stderr, "copher mcp listening on http://%s%s\n", ln.Addr(), *urlPath)
	select {
	case <-ctx.Done():
	case err := <-errCh:
		return err
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	return nil
}

// mcpAuth finishes the OAuth dance for one configured remote server and stores the
// token, so the application itself never has to open a browser.
func mcpAuth(args []string) error {
	fs := flag.NewFlagSet("mcp auth", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	name := strings.TrimSpace(fs.Arg(0))
	if name == "" {
		return errors.New("usage: copher mcp auth <server name>")
	}
	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcp.Authorize(ctx, cfg, name, app.StateDir(), logger(*logLevel))
}

func csvList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// mcpInspect asks the configured servers what they offer. Resources and prompts are
// part of the protocol, and a list only a model can read is not something a human
// can debug, so the same discovery is available from a terminal.
func mcpInspect(what string, args []string) error {
	fs := flag.NewFlagSet("mcp "+what, flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	jsonOut := fs.Bool("json", false, "print JSON")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	if len(cfg.MCP.Servers) == 0 {
		return errors.New("no mcp servers are configured; add mcp.servers to .copher/config.json")
	}
	// One deadline for the whole command: a server that is down would otherwise
	// hold the listing for its own timeout on every call it is asked about.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	m := mcp.Start(ctx, cfg, logger(*logLevel), app.StateDir())
	defer m.Close()

	rest := fs.Args()
	only := ""
	if len(rest) > 0 {
		only = strings.TrimSpace(rest[0])
	}
	if what == "read" || what == "prompt" {
		if len(rest) < 2 {
			if what == "read" {
				return errors.New("usage: copher mcp read <server> <uri>")
			}
			return errors.New("usage: copher mcp prompt <server> <name> [name=value ...]")
		}
		only = rest[0]
	}
	if only != "" {
		var found bool
		for _, srv := range m.Servers() {
			if name, _ := srv["name"].(string); name == only {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("no connected mcp server named %q (a server that is down is not listed)", only)
		}
	}

	switch what {
	case "list":
		type row struct {
			Name      string   `json:"name"`
			Type      string   `json:"type"`
			Tools     []string `json:"tools"`
			Prompts   []string `json:"prompts"`
			Resources []string `json:"resources"`
		}
		byServer := map[string]*row{}
		order := make([]string, 0, len(m.Servers()))
		for _, srv := range m.Servers() {
			name, _ := srv["name"].(string)
			typ, _ := srv["type"].(string)
			byServer[name] = &row{Name: name, Type: typ}
			order = append(order, name)
		}
		for _, t := range m.Tools() {
			if r := byServer[t.ServerName()]; r != nil {
				r.Tools = append(r.Tools, t.Name())
			}
		}
		for name, list := range m.AllPrompts(ctx) {
			if r := byServer[name]; r != nil {
				for _, p := range list {
					r.Prompts = append(r.Prompts, p.Name)
				}
			}
		}
		for name, list := range m.AllResources(ctx) {
			if r := byServer[name]; r != nil {
				for _, res := range list {
					r.Resources = append(r.Resources, res.URI)
				}
			}
		}
		if *jsonOut {
			rows := make([]*row, 0, len(order))
			for _, n := range order {
				rows = append(rows, byServer[n])
			}
			return printJSON(map[string]any{"servers": rows})
		}
		if len(order) == 0 {
			return errors.New("no configured mcp server could be reached")
		}
		for _, n := range order {
			r := byServer[n]
			fmt.Printf("%s (%s)\n", r.Name, r.Type)
			fmt.Printf("  tools:     %s\n", strings.Join(r.Tools, ", "))
			fmt.Printf("  prompts:   %s\n", strings.Join(r.Prompts, ", "))
			fmt.Printf("  resources: %s\n", strings.Join(r.Resources, ", "))
		}
		return nil
	case "resources":
		var list []mcp.ResourceInfo
		for name, rl := range m.AllResources(ctx) {
			if only != "" && name != only {
				continue
			}
			for _, res := range rl {
				res.Name = name + "/" + res.Name
				list = append(list, res)
			}
		}
		if *jsonOut {
			return printJSON(map[string]any{"resources": list})
		}
		if len(list) == 0 {
			fmt.Println("no server exposed resources")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVER/NAME\tMIME\tURI")
		for _, res := range list {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", res.Name, res.MIMEType, res.URI)
		}
		return tw.Flush()
	case "prompts":
		type prompt struct {
			Server string `json:"server"`
			Name   string `json:"name"`
			Args   string `json:"args"`
		}
		var list []prompt
		for name, pl := range m.AllPrompts(ctx) {
			if only != "" && name != only {
				continue
			}
			for _, p := range pl {
				var args []struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(p.Arguments, &args)
				var names []string
				for _, a := range args {
					names = append(names, a.Name)
				}
				list = append(list, prompt{
					Server: name, Name: p.Name, Args: strings.Join(names, " "),
				})
			}
		}
		if *jsonOut {
			return printJSON(map[string]any{"prompts": list})
		}
		if len(list) == 0 {
			fmt.Println("no server exposed prompts")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVER\tPROMPT\tARGUMENTS")
		for _, p := range list {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Server, p.Name, p.Args)
		}
		return tw.Flush()
	case "read":
		uri := rest[1]
		text, data, mime, err := m.ReadResource(ctx, only, uri)
		if err != nil {
			return err
		}
		if text == "" && data != nil {
			fmt.Fprintf(os.Stderr, "%s is %s (%d bytes); only text resources print here\n", uri, mime, len(data))
			_, err = os.Stdout.Write(data)
			return err
		}
		fmt.Print(text)
		if !strings.HasSuffix(text, "\n") {
			fmt.Println()
		}
		return nil
	case "prompt":
		values := map[string]string{}
		for _, kv := range rest[2:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return fmt.Errorf("argument %q is not name=value", kv)
			}
			values[k] = v
		}
		out, err := m.GetPrompt(ctx, only, rest[1], values)
		if err != nil {
			return err
		}
		fmt.Println(out)
		return nil
	}
	return errors.New("unreachable mcp subcommand " + what)
}
