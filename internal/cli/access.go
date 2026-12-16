package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"passify/internal/mcp"
)

// cmdRegistries manages logins for private image registries.
func (a *app) cmdRegistries(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("registries", flag.ContinueOnError)
	user := fs.String("username", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	const use = "usage: passify registries | registries add <host> --username <name> (password or token on stdin) | registries remove <host>"
	if len(pos) == 0 {
		var rs []struct {
			Host      string    `json:"host"`
			Username  string    `json:"username"`
			CreatedAt time.Time `json:"createdAt"`
		}
		if err := c.JSON(ctx, "GET", "/registries", nil, nil, &rs); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(rs)
		}
		if len(rs) == 0 {
			fmt.Fprintln(a.out, "No registry logins. Add one: passify registries add ghcr.io --username <name>")
			return nil
		}
		w := a.table()
		fmt.Fprintln(w, "REGISTRY\tUSER\tADDED")
		for _, r := range rs {
			fmt.Fprintf(w, "%s\t%s\t%s\n", r.Host, r.Username, r.CreatedAt.Local().Format("2006-01-02"))
		}
		return w.Flush()
	}
	if len(pos) != 2 {
		return errors.New(use)
	}
	path := "/registries/" + url.PathEscape(pos[1])
	switch pos[0] {
	case "add":
		if *user == "" {
			return errors.New(use)
		}
		// Never an argument: those end up in shell history and process lists.
		fmt.Fprintf(a.err, "Password or token for %s at %s: ", *user, pos[1])
		b, err := io.ReadAll(io.LimitReader(a.in, 64<<10))
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(b)) == "" {
			return errors.New("no password given")
		}
		if err := c.JSON(ctx, "PUT", path, nil, map[string]any{"username": *user, "password": strings.TrimSpace(string(b))}, nil); err != nil {
			return err
		}
		fmt.Fprintf(a.out, "\nSaved the login for %s\n", pos[1])
	case "remove", "rm":
		if err := c.JSON(ctx, "DELETE", path, nil, nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(a.out, "Removed the login for %s\n", pos[1])
	default:
		return errors.New(use)
	}
	return nil
}

// cmdTokens manages deploy tokens for CI.
func (a *app) cmdTokens(ctx context.Context, c *mcp.Client, args []string) error {
	type token struct {
		ID       string    `json:"id"`
		Name     string    `json:"name"`
		Names    []string  `json:"names"`
		LastUsed time.Time `json:"lastUsed"`
		Token    string    `json:"token,omitempty"`
	}
	const use = "usage: passify tokens | tokens create <name> <service>… | tokens remove <name or id>"
	var ts []token
	if len(args) == 0 || args[0] == "remove" || args[0] == "rm" {
		if err := c.JSON(ctx, "GET", "/deploy-tokens", nil, nil, &ts); err != nil {
			return err
		}
	}
	switch {
	case len(args) == 0:
		if a.json {
			return a.printJSON(ts)
		}
		if len(ts) == 0 {
			fmt.Fprintln(a.out, "No deploy tokens. Make one: passify tokens create \"GitHub Actions\" <service>…")
			return nil
		}
		w := a.table()
		fmt.Fprintln(w, "NAME\tID\tSERVICES\tLAST USED")
		for _, t := range ts {
			used := "never"
			if !t.LastUsed.IsZero() {
				used = t.LastUsed.Local().Format("2006-01-02 15:04")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", t.Name, t.ID, strings.Join(t.Names, ", "), used)
		}
		return w.Flush()
	case args[0] == "create" && len(args) >= 3:
		var t token
		if err := c.JSON(ctx, "POST", "/deploy-tokens", nil, map[string]any{"name": args[1], "services": args[2:]}, &t); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(t)
		}
		fmt.Fprintf(a.err, "%s may deploy %s. The token is shown once; save it as PASSIFY_TOKEN where CI runs:\n", t.Name, strings.Join(t.Names, ", "))
		fmt.Fprintln(a.out, t.Token)
		return nil
	case (args[0] == "remove" || args[0] == "rm") && len(args) == 2:
		var ids []string
		for _, t := range ts {
			if t.ID == args[1] || t.Name == args[1] {
				ids = append(ids, t.ID)
			}
		}
		if len(ids) != 1 {
			return fmt.Errorf("%d deploy tokens are called %s; passify tokens lists them with their ids", len(ids), args[1])
		}
		if err := c.JSON(ctx, "DELETE", "/deploy-tokens/"+url.PathEscape(ids[0]), nil, nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Removed", args[1])
		return nil
	}
	return errors.New(use)
}
