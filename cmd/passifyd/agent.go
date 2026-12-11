package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"passify/internal/agent"
	"passify/internal/alert"
)

const agentUsage = `passifyd agent: report this server's metrics to a main Passify.

  passifyd agent -server https://passify.example.com -token pfs_…

The token comes from Server → Add server in the main Passify's panel; it can
also be given as PASSIFY_AGENT_TOKEN, and the server as PASSIFY_SERVER.`

func agentCLI(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	server := fs.String("server", os.Getenv("PASSIFY_SERVER"), "URL of the main Passify")
	token := fs.String("token", os.Getenv("PASSIFY_AGENT_TOKEN"), "agent token (pfs_…)")
	fs.Usage = func() { os.Stderr.WriteString(agentUsage + "\n") }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" || *token == "" {
		fs.Usage()
		return errors.New("-server and -token are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	disks := []string{"/"}
	if _, err := os.Stat("/var/lib/docker"); err == nil {
		disks = append(disks, "/var/lib/docker")
	}
	a := &agent.Agent{Server: *server, Token: *token, Version: version, Disks: disks, Usage: alert.StatFS,
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))}
	return a.Run(ctx)
}
