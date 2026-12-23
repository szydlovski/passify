package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Hidden replaces every secret value this server shows. Sending it back in
// a spec keeps the stored value, so an agent can edit a spec it only ever
// saw redacted.
const Hidden = "<hidden>"

// secretMaps are maps whose values are all secret: env vars, build secrets
// and build args (the same set spec.Diff masks).
func secretMap(parent, key string) bool {
	switch key {
	case "env", "secrets":
		return true
	case "args":
		return parent == "build"
	}
	return false
}

func secretKey(key string) bool {
	k := strings.ToLower(key)
	return strings.Contains(k, "password") || strings.Contains(k, "secret") ||
		strings.Contains(k, "token") || k == "apikey" || k == "webhookurl" || k == "discordurl" || k == "privatekey" || k == "backupkey"
}

var urlPassword = regexp.MustCompile(`(://[^:/@\s]+:)[^@\s]+@`)

// Redact returns a copy of decoded JSON with secret values replaced by
// Hidden. Keys stay visible: an agent may know DATABASE_URL is set, never
// what it is.
func Redact(v any) any { return redact("", v) }

func redact(parent string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		secretFile := t["secret"] == true && t["target"] != nil
		for k, val := range t {
			switch {
			case secretFile && k == "content":
				out[k] = hideScalar(val)
			case k == "vars" && t["environmentId"] != nil:
				out[k] = hideAll(val)
			case secretMap(parent, k):
				out[k] = hideAll(val)
			case parent != "headers" && secretKey(k): // every visitor gets the headers
				out[k] = hideScalar(val)
			case k == "connection":
				if s, ok := val.(string); ok {
					out[k] = urlPassword.ReplaceAllString(s, "${1}"+Hidden+"@")
					continue
				}
				out[k] = redact(k, val)
			default:
				out[k] = redact(k, val)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = redact(parent, val)
		}
		return out
	}
	return v
}

func hideAll(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return hideScalar(v)
	}
	out := make(map[string]any, len(m))
	for k, val := range m {
		out[k] = hideScalar(val)
	}
	return out
}

func hideScalar(v any) any {
	if s, ok := v.(string); ok && s == "" {
		return s
	}
	if v == nil {
		return nil
	}
	if _, ok := v.(bool); ok {
		return v
	}
	return Hidden
}

// RedactJSON redacts a raw JSON document; anything that is not JSON comes
// back unchanged.
func RedactJSON(b []byte) []byte {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return b
	}
	out, err := marshal(Redact(v))
	if err != nil {
		return b
	}
	return out
}

// marshal is indented JSON that keeps "<hidden>" readable.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// RestoreHidden puts the stored value back wherever a new spec still says
// Hidden, so redacted values survive a read-modify-write. It fails when a
// Hidden value has nothing to restore from.
func RestoreHidden(next, current map[string]any) error {
	var missing []string
	restoreMap := func(path string, nm, cm map[string]any) {
		for k, v := range nm {
			if v != Hidden {
				continue
			}
			if cv, ok := cm[k]; ok {
				nm[k] = cv
			} else {
				missing = append(missing, path+"."+k)
			}
		}
	}
	sub := func(m map[string]any, k string) map[string]any {
		if m == nil {
			return nil
		}
		s, _ := m[k].(map[string]any)
		return s
	}
	restoreMap("env", sub(next, "env"), sub(current, "env"))
	nb, cb := sub(next, "build"), sub(current, "build")
	restoreMap("build.secrets", sub(nb, "secrets"), sub(cb, "secrets"))
	restoreMap("build.args", sub(nb, "args"), sub(cb, "args"))
	for _, key := range []string{"database", "postgres"} {
		np := sub(next, key)
		if np == nil {
			continue
		}
		if np["password"] == Hidden {
			// The API keeps the stored password when none is sent.
			delete(np, "password")
		}
		if dbs, ok := np["databases"].([]any); ok {
			for _, d := range dbs {
				if dm, ok := d.(map[string]any); ok && dm["password"] == Hidden {
					delete(dm, "password") // kept by database name
				}
			}
		}
	}
	if nb := sub(next, "bucket"); nb != nil && nb["secretKey"] == Hidden {
		delete(nb, "secretKey") // the API keeps the stored key
	}
	if nf, ok := next["files"].([]any); ok {
		cur, _ := current["files"].([]any)
		key := func(m map[string]any) string { return fmt.Sprint(m["service"], "|", m["target"]) }
		old := map[string]any{}
		for _, f := range cur {
			if fm, ok := f.(map[string]any); ok {
				old[key(fm)] = fm["content"]
			}
		}
		for i, f := range nf {
			fm, ok := f.(map[string]any)
			if !ok || fm["content"] != Hidden {
				continue
			}
			if c, ok := old[key(fm)]; ok {
				fm["content"] = c
			} else {
				missing = append(missing, fmt.Sprintf("files[%d].content", i))
			}
		}
	}
	// A read-only sign-in gets the current spec hidden too; the API refuses it.
	missing = append(missing, leftHidden("", next, append(leftHidden("", current, nil), missing...))...)
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("%s: value is %q but the current spec has no such key; send the real value", strings.Join(missing, ", "), Hidden)
	}
	return nil
}

// leftHidden lists the places in v that still say Hidden, but for those in
// known: saving them would replace the value by the placeholder.
func leftHidden(path string, v any, known []string) (out []string) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			out = append(out, leftHidden(strings.TrimPrefix(path+"."+k, "."), val, known)...)
		}
	case []any:
		for i, val := range t {
			out = append(out, leftHidden(fmt.Sprintf("%s[%d]", path, i), val, known)...)
		}
	case string:
		if t == Hidden && !slices.Contains(known, path) {
			out = append(out, path)
		}
	}
	return out
}
