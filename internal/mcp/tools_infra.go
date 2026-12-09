package mcp

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sort"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tools for what sits around services: projects and environments, shared
// variables, the Cloudflare Tunnel, zone records and Passify itself.

type createProjectIn struct {
	Name         string   `json:"name" jsonschema:"project name: lowercase letters, digits and dashes"`
	Environments []string `json:"environments,omitempty" jsonschema:"environments to make sure exist, e.g. [dev]; a new project always gets production"`
}

type envVarsIn struct {
	Project     string            `json:"project" jsonschema:"project name or id"`
	Environment string            `json:"environment" jsonschema:"environment name, e.g. dev"`
	Set         map[string]string `json:"set,omitempty" jsonschema:"variables to add or change"`
	Unset       []string          `json:"unset,omitempty" jsonschema:"variables to remove"`
}

type tunnelIn struct {
	Action       string `json:"action,omitempty" jsonschema:"status (default), enable, restart_agent or disable"`
	ConnectionID string `json:"connectionId,omitempty" jsonschema:"for enable: the Cloudflare DNS connection id from the domains tool"`
	Name         string `json:"name,omitempty" jsonschema:"for enable: tunnel name, default passify-<hostname>"`
	Confirm      bool   `json:"confirm,omitempty" jsonschema:"for disable: true once the user agreed"`
}

type dnsRecordsIn struct {
	Zone     string `json:"zone" jsonschema:"a connected zone, e.g. example.com"`
	DeleteID string `json:"deleteId,omitempty" jsonschema:"DESTRUCTIVE: id of a record to delete"`
	Confirm  string `json:"confirm,omitempty" jsonschema:"for delete: repeat the record's name, e.g. app.example.com"`
}

type systemIn struct {
	CheckRelease   bool    `json:"checkRelease,omitempty" jsonschema:"ask GitHub whether a newer Passify release exists (the answer's available field)"`
	InstallRelease string  `json:"installRelease,omitempty" jsonschema:"install a release: latest or a version like 0.2.0 (checksum verified); Passify restarts"`
	ReleaseRepo    *string `json:"releaseRepo,omitempty" jsonschema:"the GitHub repository (owner/name) releases come from; empty string: the default"`
	UpdateFile     string  `json:"updateFile,omitempty" jsonschema:"path of a new linux passifyd binary on this machine to install"`
	UpdateURL      string  `json:"updateUrl,omitempty" jsonschema:"or: URL Passify downloads the new binary from"`
	SHA256         string  `json:"sha256,omitempty" jsonschema:"expected checksum of the binary at updateUrl"`
	// Pointer: absent means "leave it", "" means "remove it".
	PanelDomain *string `json:"panelDomain,omitempty" jsonschema:"give the panel its own domain (e.g. passify.example.com), routed by the proxy and the tunnel; empty string removes it"`
}

func (t *tools) registerInfra(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{Name: "create_project", Title: "Create project or environment",
		Description: "Create a project (it gets a production environment) and/or make sure the listed environments exist. Safe to repeat.",
		Annotations: safeWrite}, t.createProject)
	sdk.AddTool(s, &sdk.Tool{Name: "env_variables", Title: "Shared variables",
		Description: "Read or change an environment's shared variables. Services use them in env, build args and secrets as ${{env.NAME}}; ${{db.url}} / ${{db.<database>.url}} / ${{svc.host}} point at other services. Values are hidden in answers. A change reaches services on their next deploy: the answer lists which to redeploy.",
		Annotations: safeWrite}, t.envVars)
	sdk.AddTool(s, &sdk.Tool{Name: "tunnel", Title: "Cloudflare Tunnel",
		Description: "Status of the Cloudflare Tunnel, or enable it for a Cloudflare DNS connection (creates the tunnel, runs cloudflared, moves that account's domains to proxied CNAMEs), restart its agent, or disable it (domains need the public IP again; ask the user first).",
		Annotations: disruptive}, t.tunnel)
	sdk.AddTool(s, &sdk.Tool{Name: "dns_records", Title: "DNS records of a zone",
		Description: "List every record in a connected DNS zone, marking which ones Passify made and for which service. With deleteId and confirm, DELETES that record (even one Passify didn't make). Ask the user before deleting.",
		Annotations: destructive}, t.dnsRecords)
	sdk.AddTool(s, &sdk.Tool{Name: "passify_system", Title: "Passify version, updates and panel domain",
		Description: "Passify's version, platform, last update and panel domain. checkRelease asks GitHub for a newer release; installRelease (latest or x.y.z) installs one, checksum verified, and restarts Passify. With panelDomain it gives the panel its own domain (routed like a service's, so DNS and the tunnel follow). With updateFile (a linux passifyd built on this machine) or updateUrl it installs that version and restarts Passify; services keep running. It refuses while operations run.",
		Annotations: disruptive}, t.system)
}

func (t *tools) createProject(ctx context.Context, _ *sdk.CallToolRequest, in createProjectIn) (*sdk.CallToolResult, any, error) {
	if err := need("name", in.Name); err != nil {
		return nil, nil, err
	}
	var p struct {
		Environments []struct{ Name string } `json:"environments"`
	}
	created := false
	if err := t.c.JSON(ctx, "GET", "/projects/"+esc(in.Name), nil, nil, &p); err != nil {
		if ae, ok := err.(*APIError); !ok || ae.Status != 404 {
			return nil, nil, err
		}
		if err := t.c.JSON(ctx, "POST", "/projects", nil, map[string]string{"name": in.Name}, nil); err != nil {
			return nil, nil, err
		}
		created = true
		if err := t.c.JSON(ctx, "GET", "/projects/"+esc(in.Name), nil, nil, &p); err != nil {
			return nil, nil, err
		}
	}
	have := map[string]bool{}
	for _, e := range p.Environments {
		have[e.Name] = true
	}
	var added []string
	for _, e := range in.Environments {
		if have[e] {
			continue
		}
		if err := t.c.JSON(ctx, "POST", "/projects/"+esc(in.Name)+"/environments", nil, map[string]string{"name": e}, nil); err != nil {
			return nil, nil, err
		}
		added = append(added, e)
		have[e] = true
	}
	envs := make([]string, 0, len(have))
	for e := range have {
		envs = append(envs, e)
	}
	sort.Strings(envs)
	return jsonResult(map[string]any{"project": in.Name, "created": created, "environmentsAdded": added, "environments": envs})
}

func (t *tools) envVars(ctx context.Context, _ *sdk.CallToolRequest, in envVarsIn) (*sdk.CallToolResult, any, error) {
	if err := need("project", in.Project); err != nil {
		return nil, nil, err
	}
	if err := need("environment", in.Environment); err != nil {
		return nil, nil, err
	}
	path := "/projects/" + esc(in.Project) + "/environments/" + esc(in.Environment) + "/variables"
	var cur struct {
		Revision int               `json:"revision"`
		Vars     map[string]string `json:"vars"`
	}
	if err := t.c.JSON(ctx, "GET", path, nil, nil, &cur); err != nil {
		return nil, nil, err
	}
	if len(in.Set) == 0 && len(in.Unset) == 0 {
		v, err := t.get(ctx, "GET", path, nil, nil)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(Redact(v))
	}
	vars := map[string]string{}
	for k, v := range cur.Vars {
		vars[k] = v
	}
	for k, v := range in.Set {
		if v == Hidden {
			continue // keep the stored value
		}
		vars[k] = v
	}
	for _, k := range in.Unset {
		delete(vars, k)
	}
	v, err := t.get(ctx, "PUT", path, nil, map[string]any{"vars": vars, "revision": cur.Revision})
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(Redact(v))
}

func (t *tools) tunnel(ctx context.Context, _ *sdk.CallToolRequest, in tunnelIn) (*sdk.CallToolResult, any, error) {
	var v any
	var err error
	switch in.Action {
	case "", "status":
		v, err = t.get(ctx, "GET", "/dns/tunnel", nil, nil)
	case "enable":
		if err := need("connectionId", in.ConnectionID); err != nil {
			return nil, nil, err
		}
		v, err = t.get(ctx, "POST", "/dns/tunnel", nil, map[string]string{"connectionId": in.ConnectionID, "name": in.Name})
	case "restart_agent":
		v, err = t.get(ctx, "POST", "/dns/tunnel/agent", nil, nil)
	case "disable":
		if !in.Confirm {
			return nil, nil, fmt.Errorf("not disabled: domains would stop resolving here until A records with a public IP replace the tunnel. Ask the user, then pass confirm=true")
		}
		v, err = t.get(ctx, "DELETE", "/dns/tunnel", nil, nil)
	default:
		return nil, nil, fmt.Errorf("action must be status, enable, restart_agent or disable")
	}
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(Redact(v))
}

func (t *tools) dnsRecords(ctx context.Context, _ *sdk.CallToolRequest, in dnsRecordsIn) (*sdk.CallToolResult, any, error) {
	if err := need("zone", in.Zone); err != nil {
		return nil, nil, err
	}
	path := "/dns/zones/" + esc(in.Zone) + "/records"
	var recs []map[string]any
	if err := t.c.JSON(ctx, "GET", path, nil, nil, &recs); err != nil {
		return nil, nil, err
	}
	if in.DeleteID == "" {
		return jsonResult(recs)
	}
	for _, r := range recs {
		if str(r, "id") != in.DeleteID {
			continue
		}
		if in.Confirm != str(r, "name") {
			return nil, nil, fmt.Errorf("not deleted: confirm must be %q (the record's name)", str(r, "name"))
		}
		v, err := t.get(ctx, "DELETE", path+"/"+url.PathEscape(in.DeleteID), nil, nil)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]any{"deleted": v})
	}
	return nil, nil, fmt.Errorf("no record %s in %s", in.DeleteID, in.Zone)
}

func (t *tools) system(ctx context.Context, _ *sdk.CallToolRequest, in systemIn) (*sdk.CallToolResult, any, error) {
	switch {
	case in.ReleaseRepo != nil:
		v, err := t.get(ctx, "PUT", "/system/release-repo", nil, map[string]string{"repo": *in.ReleaseRepo})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(v)
	case in.CheckRelease:
		v, err := t.get(ctx, "GET", "/system/release", url.Values{"fresh": {"1"}}, nil)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(v)
	case in.InstallRelease != "":
		v, err := t.get(ctx, "POST", "/system/update", nil, map[string]string{"release": in.InstallRelease})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]any{"update": v, "note": "Passify is restarting; call passify_system again in a few seconds to see the new version"})
	case in.PanelDomain != nil:
		v, err := t.get(ctx, "PUT", "/system/panel-domain", nil, map[string]string{"host": *in.PanelDomain})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(v)
	case in.UpdateFile != "":
		b, err := os.ReadFile(in.UpdateFile)
		if err != nil {
			return nil, nil, err
		}
		v, err := t.get(ctx, "POST", "/system/update", nil, RawBody{ContentType: "application/octet-stream", Data: b})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]any{"update": v, "note": "Passify is restarting; call passify_system again in a few seconds to see the new version"})
	case in.UpdateURL != "":
		v, err := t.get(ctx, "POST", "/system/update", nil, map[string]string{"url": in.UpdateURL, "sha256": in.SHA256})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(v)
	}
	v, err := t.get(ctx, "GET", "/system", nil, nil)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(v)
}
