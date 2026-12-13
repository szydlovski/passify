package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strconv"

	"passify/internal/mcp"
)

// machine is one server of the Passify you're signed in to (not to be
// confused with "servers", the Passify instances you signed in to).
type machine struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Remote   bool   `json:"remote"`
	Hostname string `json:"hostname"`
	Services int    `json:"services"`
	Mesh     *struct {
		Address   string `json:"address"`
		Endpoint4 string `json:"endpoint4"`
		Endpoint6 string `json:"endpoint6"`
		Mode      string `json:"mode,omitempty"` // kernel or userspace WireGuard
		Handshake *int64 `json:"handshake"`
		Joined    bool   `json:"joined"`
		Error     string `json:"error"`
	} `json:"mesh"`
}

func (m machine) meshState() string {
	switch {
	case m.Mesh == nil:
		return "-"
	case m.Mesh.Error != "":
		return "error: " + m.Mesh.Error
	case !m.Remote:
		return "up"
	case !m.Mesh.Joined:
		return "not joined"
	case m.Mesh.Handshake == nil || *m.Mesh.Handshake < 0:
		return "no handshake"
	case *m.Mesh.Handshake < 180:
		return "connected"
	}
	return "last handshake " + strconv.FormatInt(*m.Mesh.Handshake/60, 10) + " min ago"
}

// cmdMachines lists the Passify's servers and their place in the mesh.
func (a *app) cmdMachines(ctx context.Context, c *mcp.Client, args []string) error {
	var list []machine
	if err := c.JSON(ctx, "GET", "/servers", nil, nil, &list); err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "rename" {
		return a.renameMachine(ctx, c, list, args[1:])
	}
	if a.json {
		return a.printJSON(list)
	}
	w := a.table()
	fmt.Fprintln(w, "SERVER\tSTATUS\tSERVICES\tMESH\tADDRESS\tREACHED AT")
	for i, m := range list {
		name, addr, ep := m.Name, "-", ""
		if i == 0 {
			name += " (main)"
		}
		if m.Mesh != nil {
			addr = m.Mesh.Address
			ep = m.Mesh.Endpoint6
			if ep == "" || m.Mesh.Endpoint4 != "" {
				ep = firstOf(m.Mesh.Endpoint4, ep)
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\t%s\n", name, m.Status, m.Services, m.meshState(), addr, firstOf(ep, "-"))
	}
	return w.Flush()
}

// cmdMove runs a service on another server: it changes spec.server and
// deploys. "main" is the main server.
func (a *app) cmdMove(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("move", flag.ContinueOnError)
	noWait := fs.Bool("no-wait", false, "")
	yes := fs.Bool("yes", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("usage: passify move <project.environment.name> <server|main> [--yes]")
	}
	svc := url.PathEscape(pos[0])
	var cur struct {
		Revision int            `json:"revision"`
		Spec     map[string]any `json:"spec"`
	}
	if err := c.JSON(ctx, "GET", "/services/"+svc, nil, nil, &cur); err != nil {
		return err
	}
	to := pos[1]
	if to == "main" {
		to = ""
	}
	if from, _ := cur.Spec["server"].(string); from == to {
		fmt.Fprintf(a.out, "%s already runs on %s\n", pos[0], firstOf(to, "the main server"))
		return nil
	}
	if to == "" {
		delete(cur.Spec, "server")
	} else {
		cur.Spec["server"] = to
	}
	// Nothing moves with the service: say what stays behind first.
	var plan struct {
		Warnings []string `json:"warnings"`
	}
	if err := c.JSON(ctx, "POST", "/services/"+svc+"/plan", nil, map[string]any{"spec": cur.Spec}, &plan); err != nil {
		return err
	}
	if len(plan.Warnings) > 0 && !*yes {
		for _, w := range plan.Warnings {
			fmt.Fprintln(a.out, "warning: "+w)
		}
		return errors.New("nothing was changed; run it again with --yes to move it anyway")
	}
	var res struct {
		Operation *operation `json:"operation"`
	}
	q := url.Values{"deploy": {"1"}}
	if err := c.JSON(ctx, "PUT", "/services/"+svc+"/spec", q, map[string]any{"spec": cur.Spec, "revision": cur.Revision}, &res); err != nil {
		return err
	}
	if res.Operation == nil {
		fmt.Fprintln(a.out, "Saved; nothing to deploy.")
		return nil
	}
	if *noWait {
		fmt.Fprintf(a.out, "%s %s started: %s\n", res.Operation.Kind, res.Operation.Target, res.Operation.ID)
		return nil
	}
	return a.follow(ctx, c, *res.Operation)
}

// renameMachine: machines rename <old> <new>. "main" (or the main
// server's name) renames how the main server is shown.
func (a *app) renameMachine(ctx context.Context, c *mcp.Client, list []machine, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: passify machines rename <old> <new>")
	}
	id := ""
	for i, m := range list {
		if m.Name == args[0] || (i == 0 && args[0] == "main") {
			id = m.ID
			break
		}
	}
	if id == "" {
		return fmt.Errorf("no server called %s (see passify machines)", args[0])
	}
	var res struct {
		Name     string `json:"name"`
		Services int    `json:"services"`
		Warning  string `json:"warning"`
	}
	if err := c.JSON(ctx, "PATCH", "/servers/"+url.PathEscape(id), nil, map[string]any{"name": args[1]}, &res); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(res)
	}
	fmt.Fprintf(a.out, "%s is now %s", args[0], firstOf(res.Name, "shown by its host name"))
	if res.Services > 0 {
		fmt.Fprintf(a.out, "; %d service(s) there follow the new name", res.Services)
	}
	fmt.Fprintln(a.out)
	if res.Warning != "" {
		fmt.Fprintln(a.out, "warning: "+res.Warning)
	}
	return nil
}
