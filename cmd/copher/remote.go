package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"copher/internal/config"
	"copher/pkg/client"
)

func remoteClient(dir, addr, token string) (*client.Client, *config.Config, error) {
	cfg, err := config.Load(dir)
	if err != nil {
		return nil, nil, err
	}
	// A command that only talks to a server never builds an App, so nothing else here
	// holds a logger to say this with. Stderr keeps it off the table a person pipes.
	for _, warning := range cfg.Warnings {
		fmt.Fprintln(os.Stderr, "copher:", warning)
	}
	if addr == "" {
		addr = cfg.Server.Addr
	}
	if addr == "" {
		addr = os.Getenv("COPHER_ADDR")
	}
	if addr == "" {
		addr = "127.0.0.1:4096"
	}
	if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
		addr = "http://" + addr
	}
	if token == "" {
		token = cfg.Server.Token
	}
	if token == "" {
		token = os.Getenv("COPHER_TOKEN")
	}
	return client.New(addr, token), cfg, nil
}

func listSessions(args []string) error {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	addr := fs.String("addr", "", "server URL")
	token := fs.String("token", "", "API token")
	dir := fs.String("dir", ".", "working directory")
	limit := fs.Int("limit", 50, "maximum sessions")
	project := fs.String("project", "", "project id")
	all := fs.Bool("all", false, "list sessions from every project")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, cfg, err := remoteClient(*dir, *addr, *token)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pid := *project
	if *all {
		pid = "*"
	} else if pid == "" {
		pid = cfg.Project
	}
	list, err := c.ListSessions(ctx, pid, *limit)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(list)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tUPDATED\tMODEL\tTITLE")
	for _, s := range list.Sessions {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			s.ID, s.Status, s.UpdatedAt.Local().Format("2006-01-02 15:04"), s.Model, display(s.Title))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if list.Next != "" {
		fmt.Fprintf(os.Stderr, "next cursor: %s\n", list.Next)
	}
	return nil
}

func listModels(args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	addr := fs.String("addr", "", "server URL")
	token := fs.String("token", "", "API token")
	dir := fs.String("dir", ".", "working directory")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, _, err := remoteClient(*dir, *addr, *token)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	models, err := c.Models(ctx)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(map[string]any{"models": models})
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REF\tNAME\tCONTEXT\tOUTPUT\tREASONING")
	for _, m := range models {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%v\n", m.Ref, m.Name, m.Context, m.Output, m.Reasoning)
	}
	return tw.Flush()
}

func listTools(args []string) error {
	fs := flag.NewFlagSet("tools", flag.ContinueOnError)
	addr := fs.String("addr", "", "server URL")
	token := fs.String("token", "", "API token")
	dir := fs.String("dir", ".", "working directory")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, _, err := remoteClient(*dir, *addr, *token)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tools, err := c.Tools(ctx)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(map[string]any{"tools": tools})
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tMUTATING\tDESCRIPTION")
	for _, t := range tools {
		fmt.Fprintf(tw, "%s\t%v\t%s\n", t.Name, t.Mutating, firstLine(t.Description))
	}
	return tw.Flush()
}

func listSkills(args []string) error {
	fs := flag.NewFlagSet("skills", flag.ContinueOnError)
	addr := fs.String("addr", "", "server URL")
	token := fs.String("token", "", "API token")
	dir := fs.String("dir", ".", "working directory")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, _, err := remoteClient(*dir, *addr, *token)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	skills, err := c.Skills(ctx)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(map[string]any{"skills": skills})
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tDESCRIPTION\tSOURCE")
	for _, s := range skills {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Name, firstLine(s.Description), s.Path)
	}
	return tw.Flush()
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func display(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(untitled)"
	}
	return s
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > 100 {
		return string(r[:100]) + "…"
	}
	return s
}
