package spec

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Change is one line of a plan: "env.DB_POOL: 10 → 20".
type Change struct {
	Path string `json:"path"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	Op   string `json:"op"` // add, remove, change
}

// Plan says what applying a new spec will do, before anything happens.
type Plan struct {
	Changes []Change `json:"changes"`
	// Effect is the least disruptive action that converges: none, routes
	// (proxy only, no container restart), redeploy, or rebuild.
	Effect  string `json:"effect"`
	Summary string `json:"summary"`
	// Warnings are consequences to read before applying, e.g. data that
	// stays behind when a service moves to another server.
	Warnings []string `json:"warnings,omitempty"`
}

// Diff compares two specs. Secret values are never shown.
func Diff(old, new *Service) Plan {
	a, b := flatten(old), flatten(new)
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var changes []Change
	for k := range keys {
		av, aok := a[k]
		bv, bok := b[k]
		switch {
		case !secretPath(k) && (multiline(av) || multiline(bv)) && av != bv:
			// Files (compose YAML): report changed lines, not the whole text.
			changes = append(changes, lineChanges(k, av, bv)...)
		case aok && !bok:
			changes = append(changes, Change{Path: k, From: mask(k, av), Op: "remove"})
		case !aok && bok:
			changes = append(changes, Change{Path: k, To: mask(k, bv), Op: "add"})
		case av != bv:
			changes = append(changes, Change{Path: k, From: mask(k, av), To: mask(k, bv), Op: "change"})
		}
	}
	// Sort by field; line changes of one file keep their diff order.
	field := func(p string) string { f, _, _ := strings.Cut(p, ":"); return f }
	sort.SliceStable(changes, func(i, j int) bool { return field(changes[i].Path) < field(changes[j].Path) })
	p := Plan{Changes: changes, Effect: effect(changes, new != nil && new.Kind == KindStatic, new != nil && new.Server != "")}
	p.Summary = summary(p)
	return p
}

// effect: for a static site, the proxy serves the files, so serving
// settings only touch routes and everything else means a new build. On
// another server the site's own file server applies the serving settings,
// so they need a deploy there.
func effect(cs []Change, static, remote bool) string {
	if len(cs) == 0 {
		return "none"
	}
	e := "routes"
	for _, c := range cs {
		switch {
		case strings.HasPrefix(c.Path, "domains"), strings.HasPrefix(c.Path, "cron"), strings.HasPrefix(c.Path, "ports"):
			// the proxy, the port forwarder and the scheduler pick these up
		case static && (strings.HasPrefix(c.Path, "static.spa") || strings.HasPrefix(c.Path, "static.headers")):
			if remote {
				e = "redeploy"
			}
		case static && !strings.HasPrefix(c.Path, "autoDeploy") && !strings.HasPrefix(c.Path, "git.watchPaths"):
			return "rebuild"
		case strings.HasPrefix(c.Path, "autoDeploy"), strings.HasPrefix(c.Path, "git.watchPaths"):
			// trigger settings only
		case strings.HasPrefix(c.Path, "git"), strings.HasPrefix(c.Path, "build"):
			return "rebuild"
		default:
			e = "redeploy"
		}
	}
	return e
}

func summary(p Plan) string {
	switch p.Effect {
	case "none":
		return "No changes."
	case "routes":
		return fmt.Sprintf("%d change(s). Routes, ports or cron jobs change; nothing restarts.", len(p.Changes))
	case "redeploy":
		return fmt.Sprintf("%d change(s). The service will be redeployed.", len(p.Changes))
	default:
		return fmt.Sprintf("%d change(s). The image will be rebuilt and redeployed.", len(p.Changes))
	}
}

func secretPath(k string) bool {
	return strings.HasPrefix(k, "env.") || strings.HasPrefix(k, "build.secrets.") ||
		strings.HasPrefix(k, "build.args.") || k == "postgres.password" || k == "database.password" || k == "bucket.secretKey" ||
		((strings.HasPrefix(k, "postgres.databases[") || strings.HasPrefix(k, "database.databases[")) && strings.HasSuffix(k, ".password")) ||
		(strings.HasPrefix(k, "files[") && strings.HasSuffix(k, ".content"))
}

func mask(k, v string) string {
	if secretPath(k) {
		return "••••••"
	}
	return v
}

func flatten(s *Service) map[string]string {
	out := map[string]string{}
	if s == nil {
		return out
	}
	raw, _ := json.Marshal(s)
	var v any
	_ = json.Unmarshal(raw, &v)
	walk("", v, out)
	return out
}

func walk(prefix string, v any, out map[string]string) {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			walk(p, c, out)
		}
	case []any:
		for i, c := range t {
			walk(fmt.Sprintf("%s[%d]", prefix, i), c, out)
		}
	case string:
		if multiline(t) {
			out[prefix] = t
			return
		}
		b, _ := json.Marshal(t)
		out[prefix] = strings.Trim(string(b), `"`)
	default:
		b, _ := json.Marshal(t)
		out[prefix] = strings.Trim(string(b), `"`)
	}
}

func multiline(s string) bool { return strings.Contains(s, "\n") }

// lineChanges diffs two texts line by line (LCS) and returns one change per
// added or removed line, at most 40, as "path:line".
func lineChanges(path, a, b string) []Change {
	x, y := splitLines(a), splitLines(b)
	n, m := len(x), len(y)
	if n*m > 4_000_000 {
		return []Change{{Path: path, Op: "change", From: fmt.Sprintf("%d lines", n), To: fmt.Sprintf("%d lines", m)}}
	}
	l := make([][]int, n+1)
	for i := range l {
		l[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				l[i][j] = l[i+1][j+1] + 1
			} else {
				l[i][j] = max(l[i+1][j], l[i][j+1])
			}
		}
	}
	var out []Change
	add := func(c Change) {
		if len(out) < 40 {
			out = append(out, c)
		}
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && x[i] == y[j]:
			i, j = i+1, j+1
		case j < m && (i == n || l[i][j+1] >= l[i+1][j]):
			add(Change{Path: fmt.Sprintf("%s:%d", path, j+1), To: y[j], Op: "add"})
			j++
		default:
			add(Change{Path: fmt.Sprintf("%s:%d", path, i+1), From: x[i], Op: "remove"})
			i++
		}
	}
	return out
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
