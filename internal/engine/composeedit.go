package engine

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Taking a service out of a compose file and pointing the others at a host
// outside the stack. The file is edited line by line, so comments and the
// owner's layout stay; whatever can't be done that way is said instead.

// ComposeEdit is what a compose file needs once one of its services moved
// out of the stack.
type ComposeEdit struct {
	// File is the whole file after the change.
	File string `json:"file"`
	// Changes says what is different, a line each, without any values.
	Changes []string `json:"changes"`
	// Check are places that still mention the service and may need a look.
	Check []string `json:"check,omitempty"`
}

type lineEdit struct {
	drop map[int]bool
	text map[int]string
}

// composeWithout takes service out of a compose file; host is where the
// others reach it from now on.
func composeWithout(file, service, host string) (ComposeEdit, error) {
	out := ComposeEdit{Changes: []string{}}
	root, err := composeRootNode(file)
	if err != nil {
		return out, err
	}
	services := mapValue(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return out, errors.New("the compose file has no services")
	}
	gone := mapValue(services, service)
	if gone == nil {
		return out, fmt.Errorf("the compose file has no service %s (it may come from an included file)", service)
	}
	if len(services.Content) <= 2 {
		return out, fmt.Errorf("%s is the stack's only service: create a database and restore a backup into it instead", service)
	}
	if services.Style&yaml.FlowStyle != 0 || gone.Style&yaml.FlowStyle != 0 {
		return out, errors.New("the services are written on one line: give each its own block first")
	}
	lines := strings.Split(file, "\n")
	ed := lineEdit{drop: map[int]bool{}, text: map[int]string{}}
	names := hostNames(service, gone)

	ed.dropKey(root, services, service, lines)
	out.Changes = append(out.Changes, "service "+service+" is taken out")
	for i := 0; i+1 < len(services.Content); i += 2 {
		name, svc := services.Content[i].Value, services.Content[i+1]
		if name == service || svc.Kind != yaml.MappingNode {
			continue
		}
		where := "service " + name
		for _, k := range []string{"network_mode", "pid", "ipc"} {
			if v := mapValue(svc, k); v != nil && v.Value == "service:"+service {
				return out, fmt.Errorf("%s uses %s: %s, so it can't run without it", name, k, v.Value)
			}
		}
		if v := mapValue(svc, "volumes_from"); v != nil && slices.ContainsFunc(v.Content, func(n *yaml.Node) bool { a, _, _ := strings.Cut(n.Value, ":"); return a == service }) {
			return out, fmt.Errorf("%s uses the volumes of %s, so it can't run without it", name, service)
		}
		if v := mapValue(svc, "extends"); v != nil {
			if from := mapValue(v, "service"); v.Value == service || (from != nil && from.Value == service && mapValue(v, "file") == nil) {
				return out, fmt.Errorf("%s extends %s, so it can't do without it", name, service)
			}
		}
		if v := mapValue(svc, "links"); v != nil {
			for _, l := range v.Content {
				if a, alias, ok := strings.Cut(l.Value, ":"); ok && a == service {
					names = append(names, alias)
				}
			}
		}
		for _, k := range []string{"depends_on", "links"} {
			if ed.dropItem(svc, k, service, lines) {
				out.Changes = append(out.Changes, where+": "+k+" no longer names "+service)
			}
		}
	}
	for i := 0; i+1 < len(services.Content); i += 2 {
		name, svc := services.Content[i].Value, services.Content[i+1]
		if name == service || svc.Kind != yaml.MappingNode {
			continue
		}
		for _, k := range []string{"environment", "command", "entrypoint", "healthcheck", "labels"} {
			ed.hosts(mapValue(svc, k), "service "+name+": "+k, "", names, host, lines, &out)
		}
	}
	// Shared blocks (x-…) that services pull in with an anchor.
	for i := 0; i+1 < len(root.Content); i += 2 {
		if k := root.Content[i].Value; strings.HasPrefix(k, "x-") {
			ed.hosts(root.Content[i+1], k, "", names, host, lines, &out)
		}
	}
	var kept []string
	for i, l := range lines {
		if ed.drop[i+1] {
			continue
		}
		if t, ok := ed.text[i+1]; ok {
			l = t
		}
		kept = append(kept, l)
	}
	out.File = strings.Join(kept, "\n")
	after, err := composeRootNode(out.File)
	if err != nil {
		return out, fmt.Errorf("the file can't be changed automatically (%v)", err)
	}
	if left := mapValue(after, "services"); left == nil || mapValue(left, service) != nil || len(left.Content) != len(services.Content)-2 {
		return out, errors.New("the file can't be changed automatically: take the service out by hand")
	}
	return out, nil
}

func composeRootNode(file string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(file), &doc); err != nil {
		return nil, fmt.Errorf("the compose file can't be read: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the compose file is empty")
	}
	return doc.Content[0], nil
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// hostNames are the names the other services may know a service by.
func hostNames(service string, svc *yaml.Node) []string {
	out := []string{service}
	for _, k := range []string{"container_name", "hostname"} {
		if v := mapValue(svc, k); v != nil && v.Value != "" {
			out = append(out, v.Value)
		}
	}
	if nets := mapValue(svc, "networks"); nets != nil && nets.Kind == yaml.MappingNode {
		for i := 1; i < len(nets.Content); i += 2 {
			if as := mapValue(nets.Content[i], "aliases"); as != nil {
				for _, a := range as.Content {
					out = append(out, a.Value)
				}
			}
		}
	}
	return out
}

// lastLineOf is the last line a node takes up.
func lastLineOf(n *yaml.Node) int {
	last := n.Line
	if n.Kind == yaml.ScalarNode && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		last += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
	}
	for _, c := range n.Content {
		last = max(last, lastLineOf(c))
	}
	return last
}

// dropKey drops a key of a mapping with everything under it. parent is the
// mapping that holds m, to see where m ends.
func (ed lineEdit) dropKey(parent, m *yaml.Node, key string, lines []string) {
	from, to := 0, len(lines)+1
	for i := 0; i+1 < len(m.Content); i += 2 {
		switch {
		case from > 0:
			to = min(to, m.Content[i].Line)
		case m.Content[i].Value == key:
			from = m.Content[i].Line
		}
	}
	if parent != nil {
		for i := 0; i+1 < len(parent.Content); i += 2 {
			if l := parent.Content[i].Line; l > from {
				to = min(to, l)
			}
		}
	}
	// Comments and blank lines right above the next key belong to it.
	for to-1 > from && blankOrComment(lines[to-2]) {
		to--
	}
	for l := from; l < to; l++ {
		ed.drop[l] = true
	}
}

func blankOrComment(l string) bool {
	l = strings.TrimSpace(l)
	return l == "" || strings.HasPrefix(l, "#")
}

// dropItem takes service out of a list or map under key, and the key with
// it when nothing is left.
func (ed lineEdit) dropItem(svc *yaml.Node, key, service string, lines []string) bool {
	v := mapValue(svc, key)
	if v == nil {
		return false
	}
	var keyLine int
	for i := 0; i+1 < len(svc.Content); i += 2 {
		if svc.Content[i].Value == key {
			keyLine = svc.Content[i].Line
		}
	}
	names := func(s string) bool { a, _, _ := strings.Cut(s, ":"); return a == service }
	step := 1
	if v.Kind == yaml.MappingNode {
		step = 2
	}
	at, left := -1, 0
	var rest []string
	for i := 0; i < len(v.Content); i += step {
		if names(v.Content[i].Value) {
			at = i
		} else {
			left++
			rest = append(rest, v.Content[i].Value)
		}
	}
	if at < 0 {
		return false
	}
	if left == 0 {
		for l := keyLine; l <= lastLineOf(v); l++ {
			ed.drop[l] = true
		}
		// A flow list may close on a line of its own.
		if v.Style&yaml.FlowStyle != 0 {
			for l := lastLineOf(v); l < len(lines) && !strings.ContainsAny(lines[l-1], "]}"); l++ {
				ed.drop[l+1] = true
			}
		}
		return true
	}
	if v.Style&yaml.FlowStyle != 0 {
		if v.Kind == yaml.SequenceNode && v.Line == keyLine && lastLineOf(v) == keyLine {
			l := lines[keyLine-1]
			if i := strings.Index(l, "["); i >= 0 {
				ed.text[keyLine] = l[:i] + "[" + strings.Join(rest, ", ") + "]"
				return true
			}
		}
		return false
	}
	end := lastLineOf(v.Content[at+step-1])
	for l := v.Content[at].Line; l <= end; l++ {
		ed.drop[l] = true
	}
	return true
}

var hostKey = regexp.MustCompile(`(?i)(host|hostname|server|addr|address|endpoint|_url)$`)

// newHosts replaces a host name where it stands for a host: before a port,
// in a URL, as host=…, or as the whole value of a variable named like one.
func newHosts(value, key string, names []string, host string) string {
	for _, n := range names {
		if value == n && hostKey.MatchString(key) {
			return host
		}
		q := regexp.QuoteMeta(n)
		for _, re := range []string{
			`(^|[\s"'=@/(,;])(` + q + `)(:\d{2,5})($|[^\w.])`,
			`(//|@)(` + q + `)()($|[/?,;"'\s#)])`,
			`(?i)(\b(?:host|hostname|server|addr|address|data source)\s*=\s*)(` + q + `)()($|[;,&"'\s])`,
			`(?i)(\$\{\w*(?:host|server|addr)\w*:?-)(` + q + `)()(\})`,
		} {
			value = regexp.MustCompile(re).ReplaceAllString(value, "${1}"+strings.ReplaceAll(host, "$", "$$")+"${3}${4}")
		}
	}
	return value
}

func mentions(value string, names []string) bool {
	for _, n := range names {
		if regexp.MustCompile(`(^|[^\w.-])` + regexp.QuoteMeta(n) + `($|[^\w.-])`).MatchString(value) {
			return true
		}
	}
	return false
}

// hosts goes through the values under a node.
func (ed lineEdit) hosts(n *yaml.Node, where, key string, names []string, host string, lines []string, out *ComposeEdit) {
	if n == nil {
		return
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			ed.hosts(n.Content[i+1], where+" "+n.Content[i].Value, n.Content[i].Value, names, host, lines, out)
		}
		return
	case yaml.SequenceNode:
		for _, c := range n.Content {
			ed.hosts(c, where, "", names, host, lines, out)
		}
		return
	case yaml.ScalarNode:
	default:
		return // an alias: changed where its anchor is
	}
	value := n.Value
	if k, v, ok := strings.Cut(value, "="); ok && key == "" && regexp.MustCompile(`^\w+$`).MatchString(k) {
		key, value, where = k, v, where+" "+k // the list form of environment
	}
	want := newHosts(value, key, names, host)
	if want == value {
		if mentions(value, names) {
			out.Check = append(out.Check, where)
		}
		return
	}
	cur, ok := ed.text[n.Line]
	if !ok {
		cur = lines[n.Line-1]
	}
	// The value as it is written, quotes and escapes included.
	i := -1
	if n.Column-1 <= len(cur) {
		i = strings.Index(cur[n.Column-1:], value)
	}
	if i < 0 || ed.drop[n.Line] {
		out.Check = append(out.Check, where)
		return
	}
	i += n.Column - 1
	ed.text[n.Line] = cur[:i] + want + cur[i+len(value):]
	out.Changes = append(out.Changes, where+" points to "+host)
	if mentions(want, names) {
		out.Check = append(out.Check, where)
	}
}
