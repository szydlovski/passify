package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strings"

	"passify/internal/mcp"
)

// cmdDokploy takes over what Dokploy runs on Passify's server.
func (a *app) cmdDokploy(ctx context.Context, c *mcp.Client, args []string) error {
	type item struct {
		Name      string   `json:"name"`
		Kind      string   `json:"kind"`
		Suggested string   `json:"suggested"`
		Running   bool     `json:"running"`
		Domains   []string `json:"domains"`
		Databases []string `json:"databases"`
		State     string   `json:"state"`
		Service   string   `json:"service"`
		Warnings  []string `json:"warnings"`
		Blocked   string   `json:"blocked"`
	}
	const use = "usage: passify dokploy | dokploy show <name> | dokploy import <name> <project.environment.service> | dokploy takeover <name> | dokploy giveback <name>"
	fs := flag.NewFlagSet("dokploy", flag.ContinueOnError)
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 || len(pos) == 2 && pos[0] == "show" {
		var out struct {
			Items []item `json:"items"`
		}
		if err := c.JSON(ctx, "GET", "/dokploy", nil, nil, &out); err != nil {
			return err
		}
		if len(pos) == 0 {
			if a.json {
				return a.printJSON(out.Items)
			}
			w := a.table()
			fmt.Fprintln(w, "NAME\tKIND\tRUNS IN\tSERVICE\tDOMAINS\tNOTES")
			for _, it := range out.Items {
				where := "nothing"
				switch {
				case it.State == "passify":
					where = "Passify"
				case it.Running:
					where = "Dokploy"
				}
				note := fmt.Sprintf("%d", len(it.Warnings))
				if it.Blocked != "" {
					note = "can't be imported"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", it.Name, it.Kind, where, dash(it.Service), dash(strings.Join(it.Domains, ", ")), note)
			}
			return w.Flush()
		}
		for _, it := range out.Items {
			if it.Name != pos[1] {
				continue
			}
			if a.json {
				return a.printJSON(it)
			}
			fmt.Fprintf(a.out, "%s (%s), %s\n", it.Name, it.Kind, it.State)
			for _, l := range [][2]string{{"service", it.Service}, {"suggested name", it.Suggested},
				{"domains", strings.Join(it.Domains, ", ")}, {"databases", strings.Join(it.Databases, ", ")}, {"can't be imported", it.Blocked}} {
				if l[1] != "" {
					fmt.Fprintf(a.out, "  %s: %s\n", l[0], l[1])
				}
			}
			for _, w := range it.Warnings {
				fmt.Fprintf(a.out, "  - %s\n", w)
			}
			return nil
		}
		return fmt.Errorf("Dokploy runs nothing called %s here", pos[1])
	}
	if len(pos) < 2 {
		return errors.New(use)
	}
	path := "/dokploy/" + url.PathEscape(pos[1]) + "/"
	switch {
	case pos[0] == "import" && len(pos) == 3:
		to := strings.Split(pos[2], ".")
		if len(to) != 3 {
			return errors.New(use)
		}
		var out struct {
			Warnings []string `json:"warnings"`
		}
		if err := c.JSON(ctx, "POST", path+"import", nil, map[string]any{"project": to[0], "environment": to[1], "name": to[2]}, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		fmt.Fprintf(a.out, "Imported %s as %s. Dokploy still runs it; move it with: passify dokploy takeover %s\n", pos[1], pos[2], pos[1])
		for _, w := range out.Warnings {
			fmt.Fprintf(a.out, "  - %s\n", w)
		}
		return nil
	case (pos[0] == "takeover" || pos[0] == "giveback") && len(pos) == 2:
		return a.startOp(ctx, c, path+pos[0], nil, nil, !*noWait)
	}
	return errors.New(use)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
