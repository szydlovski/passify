package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"passify/internal/catalog"
)

// Operations: every API route by name, for find_operations, call_operation
// and the api object of run_script.

type opView struct {
	Name        string   `json:"name"`
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	Params      []string `json:"params,omitempty"`
	Description string   `json:"description"`
	Destructive bool     `json:"destructive,omitempty"`
}

func viewOf(r catalog.Route) opView {
	return opView{r.Name, r.Method, r.Path, r.Params(), r.Description, r.Destructive}
}

// callResult is a decoded answer: JSON (redacted) or text.
type callResult struct {
	Status int
	JSON   any
	Text   string
}

func (c callResult) value() any {
	if c.JSON != nil {
		return c.JSON
	}
	return c.Text
}

var specPath = regexp.MustCompile(`^/services/([^/]+)/(spec|plan)$`)

// invoke runs one catalog operation. args fill the path parameters; the
// rest become query parameters. Destructive operations need confirm.
func (t *tools) invoke(ctx context.Context, name string, args map[string]any, body any, confirm bool) (callResult, error) {
	r, ok := catalog.ByName(name)
	if !ok {
		return callResult{}, fmt.Errorf("no operation %q; find one with find_operations", name)
	}
	if r.Stream() {
		return callResult{}, fmt.Errorf("%s is a stream or a download; use service_logs or get_operation instead", name)
	}
	if r.Destructive && !confirm {
		return callResult{}, fmt.Errorf("%s is destructive: ask the user first, then call again with confirm=true", name)
	}
	sargs := map[string]string{}
	for k, v := range args {
		if v != nil {
			sargs[k] = fmt.Sprint(v)
		}
	}
	path, rest, missing := r.Fill(sargs)
	if len(missing) > 0 {
		return callResult{}, fmt.Errorf("%s needs %s in args", name, strings.Join(missing, ", "))
	}
	q := url.Values{}
	for k, v := range rest {
		q.Set(k, v)
	}
	if q.Get("follow") == "1" {
		q.Del("follow") // a followed log never ends
	}
	// Keep <hidden> secrets when a spec read through this server is sent back.
	if m := specPath.FindStringSubmatch(path); m != nil {
		if b, ok := body.(map[string]any); ok {
			if sp, ok := b["spec"].(map[string]any); ok {
				var cur struct {
					Spec map[string]any `json:"spec"`
				}
				if err := t.c.JSON(ctx, "GET", "/services/"+m[1], nil, nil, &cur); err != nil {
					return callResult{}, err
				}
				if err := RestoreHidden(sp, cur.Spec); err != nil {
					return callResult{}, err
				}
			}
		}
	}
	resp, err := t.c.Do(ctx, r.Method, path, q, body)
	if err != nil {
		return callResult{}, err
	}
	if err := resp.Err(); err != nil {
		return callResult{}, err
	}
	out := callResult{Status: resp.Status}
	if strings.Contains(resp.ContentType, "json") && len(resp.Body) > 0 {
		if err := json.Unmarshal(resp.Body, &out.JSON); err != nil {
			return callResult{}, err
		}
		out.JSON = Redact(out.JSON)
		return out, nil
	}
	out.Text = string(resp.Body)
	if out.Text == "" {
		out.Text = fmt.Sprintf("%d %s", resp.Status, http.StatusText(resp.Status))
	}
	return out, nil
}

type findIn struct {
	Query string `json:"query,omitempty" jsonschema:"words to look for in names, paths and descriptions, e.g. 'volumes' or 'dns address'; empty lists every operation"`
	Topic string `json:"topic,omitempty" jsonschema:"instead of query, read the guide on a topic: specs, addresses, databases, buckets, variables, uploads, changes, servers or operations"`
}

type callOpIn struct {
	Operation string         `json:"operation" jsonschema:"operation name from find_operations, e.g. services.volumes"`
	Args      map[string]any `json:"args,omitempty" jsonschema:"path parameters (id, ref, env, name, …) and query parameters, e.g. {id: 'acme.production.api', tail: 50}"`
	Body      any            `json:"body,omitempty" jsonschema:"JSON request body"`
	Confirm   bool           `json:"confirm,omitempty" jsonschema:"required for destructive operations, once the user agreed"`
}

func (t *tools) findOperations(ctx context.Context, req *sdk.CallToolRequest, in findIn) (*sdk.CallToolResult, any, error) {
	if in.Topic != "" {
		return t.guide(ctx, req, guideIn{Topic: in.Topic})
	}
	rs := catalog.Search(in.Query)
	if len(rs) == 0 {
		return text("no operation matches; search with fewer words, or an empty query to list all"), nil, nil
	}
	if in.Query != "" && len(rs) > 25 {
		rs = rs[:25]
	}
	out := make([]opView, 0, len(rs))
	for _, r := range rs {
		out = append(out, viewOf(r))
	}
	return jsonResult(map[string]any{
		"operations": out,
		"notes": "Call one with call_operation {operation, args, body}. {id} is a service id or project.environment.name; {ref} a project name or id. " +
			"Mutations return an operation; follow it with get_operation. In run_script: api.call(name, args, body).",
	})
}

func (t *tools) callOperation(ctx context.Context, _ *sdk.CallToolRequest, in callOpIn) (*sdk.CallToolResult, any, error) {
	if err := need("operation", in.Operation); err != nil {
		return nil, nil, err
	}
	res, err := t.invoke(ctx, in.Operation, in.Args, in.Body, in.Confirm)
	if err != nil {
		return nil, nil, err
	}
	if res.JSON == nil {
		return text(res.Text), nil, nil
	}
	return jsonResult(res.JSON)
}
