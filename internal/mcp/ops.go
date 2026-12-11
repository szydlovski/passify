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
)

// Operations: every API route by name, for find_operations, call_operation
// and the api object of run_script.

var paramRe = regexp.MustCompile(`\{([a-z]+)\}`)

// Params lists a route's path parameters, e.g. [id] or [ref env].
func (r Route) Params() []string {
	var out []string
	for _, m := range paramRe.FindAllStringSubmatch(r.Path, -1) {
		out = append(out, m[1])
	}
	return out
}

// RouteByName finds an operation in the catalog.
func RouteByName(name string) (Route, bool) {
	name = strings.TrimSpace(name)
	for _, r := range Routes {
		if r.Name == name {
			return r, true
		}
	}
	return Route{}, false
}

// streams can't be answered as one value.
func stream(r Route) bool {
	return r.Name == "services.terminal" || r.Name == "events" || r.Name == "backups.download"
}

type opView struct {
	Name        string   `json:"name"`
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	Params      []string `json:"params,omitempty"`
	Description string   `json:"description"`
	Destructive bool     `json:"destructive,omitempty"`
}

func viewOf(r Route) opView {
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
	r, ok := RouteByName(name)
	if !ok {
		return callResult{}, fmt.Errorf("no operation %q; find one with find_operations", name)
	}
	if stream(r) {
		return callResult{}, fmt.Errorf("%s is a stream or a download; use service_logs or get_operation instead", name)
	}
	if r.Destructive && !confirm {
		return callResult{}, fmt.Errorf("%s is destructive: ask the user first, then call again with confirm=true", name)
	}
	q := url.Values{}
	used := map[string]bool{}
	path := strings.TrimPrefix(r.Path, "/api/v1")
	var missing []string
	path = paramRe.ReplaceAllStringFunc(path, func(m string) string {
		k := m[1 : len(m)-1]
		v := strings.TrimSpace(fmt.Sprint(args[k]))
		if args[k] == nil || v == "" {
			missing = append(missing, k)
			return m
		}
		used[k] = true
		return esc(v)
	})
	if len(missing) > 0 {
		return callResult{}, fmt.Errorf("%s needs %s in args", name, strings.Join(missing, ", "))
	}
	for k, v := range args {
		if !used[k] && v != nil {
			q.Set(k, fmt.Sprint(v))
		}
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
}

type callOpIn struct {
	Operation string         `json:"operation" jsonschema:"operation name from find_operations, e.g. services.volumes"`
	Args      map[string]any `json:"args,omitempty" jsonschema:"path parameters (id, ref, env, name, …) and query parameters, e.g. {id: 'acme.production.api', tail: 50}"`
	Body      any            `json:"body,omitempty" jsonschema:"JSON request body"`
	Confirm   bool           `json:"confirm,omitempty" jsonschema:"required for destructive operations, once the user agreed"`
}

func (t *tools) findOperations(_ context.Context, _ *sdk.CallToolRequest, in findIn) (*sdk.CallToolResult, any, error) {
	rs := SearchRoutes(in.Query)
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
