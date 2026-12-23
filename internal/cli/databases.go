package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"time"

	"passify/internal/mcp"
)

type keptCopy struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Label    string    `json:"label"`
	External bool      `json:"external"`
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
}

// cmdDB upgrades a database to a new major version and looks after the old
// copies of its data that upgrades leave.
func (a *app) cmdDB(ctx context.Context, c *mcp.Client, args []string) error {
	const use = "usage: passify db upgrade <database> <version> [--image <ref>] [--yes] | db old <service> | db back <database> [--copy <id>] [--yes] | db forget <service> <id> [--yes] | db move <stack> <service> [name] [--file <path>] [--yes] | db move <stack> <service> --cancel"
	fs := flag.NewFlagSet("db", flag.ContinueOnError)
	image := fs.String("image", "", "")
	which := fs.String("copy", "", "")
	yes := fs.Bool("yes", false, "")
	noWait := fs.Bool("no-wait", false, "")
	cancel := fs.Bool("cancel", false, "")
	file := fs.String("file", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return errors.New(use)
	}
	svc := "/services/" + url.PathEscape(pos[1])
	switch {
	case pos[0] == "move" && (len(pos) == 3 || len(pos) == 4):
		path := svc + "/databases/" + url.PathEscape(pos[2]) + "/move"
		if *cancel {
			var op operation
			if err := c.JSON(ctx, "DELETE", path, nil, nil, &op); err != nil {
				return err
			}
			return a.follow(ctx, c, op)
		}
		body := map[string]any{}
		if len(pos) == 4 {
			body["name"] = pos[3]
		}
		return a.moveDatabase(ctx, c, path, body, *file, *yes, !*noWait)
	case pos[0] == "upgrade" && len(pos) == 3:
		if !*yes {
			return fmt.Errorf("%s can't be used while its data is copied to version %s, and what uses it fails meanwhile; the old data stays for 7 days. Run it again with --yes", pos[1], pos[2])
		}
		return a.startOp(ctx, c, svc+"/database/upgrade", nil, map[string]any{"version": pos[2], "image": *image}, !*noWait)
	case pos[0] == "forget" && len(pos) == 3:
		if !*yes {
			return fmt.Errorf("this deletes the old copy %s for good: %s can't go back to it afterwards. Run it again with --yes", pos[2], pos[1])
		}
		if err := c.JSON(ctx, "DELETE", svc+"/kept/"+url.PathEscape(pos[2]), nil, nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Deleted", pos[2])
		return nil
	case (pos[0] == "old" || pos[0] == "back") && len(pos) == 2:
	default:
		return errors.New(use)
	}
	var list []keptCopy
	if err := c.JSON(ctx, "GET", svc+"/kept", nil, nil, &list); err != nil {
		return err
	}
	if pos[0] == "old" {
		if a.json {
			return a.printJSON(list)
		}
		if len(list) == 0 {
			fmt.Fprintln(a.out, "No old copies.")
			return nil
		}
		w := a.table()
		fmt.Fprintln(w, "ID\tCOPY\tFROM\tSTAYS UNTIL")
		for _, k := range list {
			until := k.Until.Local().Format("2006-01-02 15:04")
			if k.External {
				until = "not deleted by Passify"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", k.ID, k.Label, k.Since.Local().Format("2006-01-02 15:04"), until)
		}
		return w.Flush()
	}
	var to *keptCopy
	for i, k := range list {
		if k.Kind == "move" { // on another server: nothing to run it on here
			continue
		}
		if (*which == "" && (to == nil || k.Since.After(to.Since))) || k.ID == *which {
			to = &list[i]
		}
	}
	if to == nil {
		return errors.New("there is no such old copy of an upgrade: see passify db old")
	}
	if !*yes {
		return fmt.Errorf("this goes back to %s from %s; everything written since is missing from it (that newer data is kept for 7 days). Run it again with --yes", to.Label, to.Since.Local().Format("2006-01-02 15:04"))
	}
	return a.startOp(ctx, c, svc+"/kept/"+url.PathEscape(to.ID)+"/restore", nil, nil, !*noWait)
}

// moveDatabase shows what moving a compose database out of its stack does,
// and does it with yes.
func (a *app) moveDatabase(ctx context.Context, c *mcp.Client, path string, body map[string]any, file string, yes, wait bool) error {
	var p struct {
		Service     string   `json:"service"`
		Name        string   `json:"name"`
		Engine      string   `json:"engine"`
		Version     string   `json:"version"`
		Host        string   `json:"host"`
		Inline      bool     `json:"inline"`
		EditProblem string   `json:"editProblem"`
		Variables   []string `json:"variables"`
		Lost        []string `json:"lost"`
		Edit        struct {
			File    string   `json:"file"`
			Changes []string `json:"changes"`
			Check   []string `json:"check"`
		} `json:"edit"`
	}
	body["plan"] = true
	if err := c.JSON(ctx, "POST", path, nil, body, &p); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "%s (%s %s) becomes the database service %s\n", p.Service, p.Engine, p.Version, p.Name)
	for _, l := range p.Edit.Changes {
		fmt.Fprintln(a.out, "  "+l)
	}
	for _, v := range p.Variables {
		fmt.Fprintf(a.out, "  variable %s points to %s\n", v, p.Host)
	}
	for _, l := range p.Edit.Check {
		fmt.Fprintf(a.out, "  check by hand: %s mentions %s\n", l, p.Service)
	}
	for _, l := range p.Lost {
		fmt.Fprintf(a.out, "  %s doesn't get %s\n", p.Name, l)
	}
	if p.EditProblem != "" {
		fmt.Fprintf(a.out, "  change the compose file yourself (%s); the new host is %s\n", p.EditProblem, p.Host)
	}
	if file != "" && p.EditProblem == "" {
		if err := os.WriteFile(file, []byte(p.Edit.File), 0o600); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "The changed compose file is in", file)
	}
	if !yes {
		if !p.Inline || p.EditProblem != "" {
			return fmt.Errorf("nothing was changed. The stack stays stopped from the copy until a compose file without %s is deployed; run it again with --yes when the change is ready", p.Service)
		}
		return errors.New("nothing was changed. The stack is stopped while the data is copied; run it again with --yes")
	}
	delete(body, "plan")
	body["name"] = p.Name
	return a.startOp(ctx, c, path, nil, body, wait)
}
