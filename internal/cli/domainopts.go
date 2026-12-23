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

// optionFlags change what a domain does besides routing: who gets in,
// where it redirects, its headers and its uptime check. An empty value
// (--allow "") or a --no-… flag takes an option off again.
var optionFlags = map[string]func(d map[string]any, v string) error{
	"redirect": func(d map[string]any, v string) error {
		if v == "" {
			delete(d, "redirect")
			return nil
		}
		r, _ := d["redirect"].(map[string]any)
		if r == nil {
			r = map[string]any{}
		}
		r["to"] = strings.TrimSuffix(strings.TrimPrefix(v, "https://"), "/")
		d["redirect"] = r
		return nil
	},
	"access": func(d map[string]any, v string) error {
		switch v {
		case "":
			delete(d, "access")
		case "public", "password", "signin":
			d["access"] = v
		default:
			return errors.New("--access is public, password or signin")
		}
		return nil
	},
	"allow": listFlag("allow"),
	"open":  listFlag("open"),
	"check": func(d map[string]any, v string) error {
		u, _ := d["uptime"].(map[string]any)
		if u == nil {
			u = map[string]any{}
		}
		if delete(u, "path"); v != "" {
			u["path"] = v
		}
		d["uptime"] = u
		return nil
	},
}

func listFlag(key string) func(map[string]any, string) error {
	return func(d map[string]any, v string) error {
		var out []string
		for _, x := range strings.Split(v, ",") {
			if x = strings.TrimSpace(x); x != "" {
				out = append(out, x)
			}
		}
		if delete(d, key); len(out) > 0 {
			d[key] = out
		}
		return nil
	}
}

// addOptionFlags registers the flags; the function it returns puts those
// that were given on a domain, and says whether there were any.
func addOptionFlags(fs *flag.FlagSet) func(d map[string]any) (bool, error) {
	for name := range optionFlags {
		fs.String(name, "", "")
	}
	var headers []string
	fs.Func("header", "", func(v string) error {
		if name, _, ok := strings.Cut(v, ":"); !ok || strings.TrimSpace(name) == "" {
			return errors.New(`write it as "Name: value"`)
		}
		headers = append(headers, v)
		return nil
	})
	permanent := fs.Bool("permanent", false, "")
	strict := fs.Bool("strict-https", false, "")
	status := fs.Int("check-status", 0, "")
	noCheck := fs.Bool("no-check", false, "")
	return func(d map[string]any) (given bool, err error) {
		set := map[string]string{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = f.Value.String() })
		for name, apply := range optionFlags {
			if v, ok := set[name]; ok {
				given = true
				if err := apply(d, v); err != nil {
					return given, err
				}
			}
		}
		if _, ok := set["permanent"]; ok {
			r, _ := d["redirect"].(map[string]any)
			if r == nil {
				return given, errors.New("--permanent goes with --redirect <host>")
			}
			given = true
			if delete(r, "permanent"); *permanent {
				r["permanent"] = true
			}
		}
		if _, ok := set["strict-https"]; ok {
			given = true
			if delete(d, "strictHttps"); *strict {
				d["strictHttps"] = true
			}
		}
		if _, ok := set["check-status"]; ok {
			given = true
			u, _ := d["uptime"].(map[string]any)
			if u == nil {
				u = map[string]any{}
			}
			if delete(u, "status"); *status != 0 {
				u["status"] = *status
			}
			d["uptime"] = u
		}
		if *noCheck {
			given = true
			delete(d, "uptime")
		}
		for _, h := range headers {
			given = true
			name, value, _ := strings.Cut(h, ":")
			name, value = strings.TrimSpace(name), strings.TrimSpace(value)
			hs, _ := d["headers"].(map[string]any)
			if hs == nil {
				hs = map[string]any{}
			}
			for k := range hs {
				if strings.EqualFold(k, name) {
					delete(hs, k)
				}
			}
			if value != "" {
				hs[name] = value
			}
			if delete(d, "headers"); len(hs) > 0 {
				d["headers"] = hs
			}
		}
		if d["redirect"] != nil { // nothing is served there
			delete(d, "port")
			delete(d, "target")
		}
		return given, nil
	}
}

func sameServed(a, b map[string]any) bool {
	return a["host"] == b["host"] && a["host"] != "" && a["redirect"] == nil && b["redirect"] == nil
}

func copyGuard(to, from map[string]any) {
	for _, k := range []string{"access", "allow", "open"} {
		v := from[k]
		if delete(to, k); v != nil {
			to[k] = v
		}
	}
}

// shareGuard gives the other entries of d's host (its other paths) the same
// protection: Passify wants one per host.
func shareGuard(doms []any, d map[string]any) {
	for _, x := range doms {
		if m, _ := x.(map[string]any); m != nil && sameServed(m, d) {
			copyGuard(m, d)
		}
	}
}

// domainNotes are a domain's options in a few words, for the list.
func domainNotes(d map[string]any) string {
	var out []string
	if r, _ := d["redirect"].(map[string]any); r != nil {
		s := fmt.Sprintf("redirects to %v", r["to"])
		if r["permanent"] == true {
			s += " (permanent)"
		}
		out = append(out, s)
	}
	switch d["access"] {
	case "password":
		out = append(out, "password")
	case "signin":
		out = append(out, "Passify sign-in")
	}
	if l, _ := d["allow"].([]any); len(l) > 0 {
		out = append(out, fmt.Sprintf("%d allowed address%s", len(l), map[bool]string{true: "es"}[len(l) > 1]))
	}
	if l, _ := d["open"].([]any); len(l) > 0 {
		out = append(out, "open: "+strings.Trim(strings.ReplaceAll(fmt.Sprint(l), " ", ","), "[]"))
	}
	if hs, _ := d["headers"].(map[string]any); len(hs) > 0 {
		out = append(out, fmt.Sprintf("%d header%s", len(hs), map[bool]string{true: "s"}[len(hs) > 1]))
	}
	if d["strictHttps"] == true {
		out = append(out, "strict HTTPS")
	}
	if d["uptime"] != nil {
		out = append(out, "uptime check")
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, " · ")
}

// domainPassword sets or removes the password of a service's protected
// domains. It is read from stdin: arguments end up in shell history.
func (a *app) domainPassword(ctx context.Context, c *mcp.Client, service string, remove bool) error {
	pw := ""
	if !remove {
		fmt.Fprintf(a.err, "Password for visitors of %s: ", service)
		b, err := io.ReadAll(io.LimitReader(a.in, 4096))
		if err != nil {
			return err
		}
		if pw = strings.TrimRight(string(b), "\r\n"); pw == "" {
			return errors.New("no password given (--remove takes the current one away)")
		}
	}
	var out struct {
		Warnings []string `json:"warnings"`
	}
	if err := c.JSON(ctx, "PUT", "/services/"+url.PathEscape(service)+"/access", nil, map[string]any{"password": pw}, &out); err != nil {
		return err
	}
	if remove {
		fmt.Fprintf(a.out, "Removed the password of %s\n", service)
	} else {
		fmt.Fprintf(a.out, "\nSaved. Everyone who had signed in with an older password has to sign in again.\n")
	}
	for _, w := range out.Warnings {
		fmt.Fprintln(a.out, "Note:", w)
	}
	return nil
}

// cmdUptime shows how the checked domains of a service did.
func (a *app) cmdUptime(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("uptime", flag.ContinueOnError)
	rng := fs.String("range", "24h", "24h, 7d or 30d")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	svc, err := needService(pos, "uptime")
	if err != nil {
		return err
	}
	var out struct {
		Range   string `json:"range"`
		Targets []struct {
			Target    string   `json:"target"`
			State     string   `json:"state"`
			Checks    int      `json:"checks"`
			Percent   *float64 `json:"percent"`
			AverageMS int      `json:"averageMs"`
			LastError string   `json:"lastError,omitempty"`
			Incidents []struct {
				From  time.Time  `json:"from"`
				To    *time.Time `json:"to,omitempty"`
				Error string     `json:"error"`
			} `json:"incidents"`
		} `json:"targets"`
	}
	if err := c.JSON(ctx, "GET", "/services/"+svc+"/uptime", url.Values{"range": {*rng}}, nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if len(out.Targets) == 0 {
		fmt.Fprintf(a.out, "No deployed domain of %s is checked. Turn it on: passify domains set %s <host> --check /\n", pos[0], pos[0])
		return nil
	}
	w := a.table()
	fmt.Fprintf(w, "ADDRESS\tNOW\tUPTIME (%s)\tAVERAGE\tCHECKS\n", *rng)
	for _, t := range out.Targets {
		up := "-"
		if t.Percent != nil {
			up = fmt.Sprintf("%.2f%%", *t.Percent)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d ms\t%d\n", t.Target, t.State, up, t.AverageMS, t.Checks)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, t := range out.Targets {
		for _, i := range t.Incidents {
			end := "still down"
			if i.To != nil {
				end = "for " + i.To.Sub(i.From).Round(time.Minute).String()
			}
			fmt.Fprintf(a.out, "%s was down %s, %s: %s\n", t.Target, i.From.Local().Format("2006-01-02 15:04"), end, i.Error)
		}
	}
	return nil
}
