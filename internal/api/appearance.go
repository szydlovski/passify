package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"strconv"
	"strings"

	"passify/internal/brand"
	"passify/internal/store"
)

// The instance's look: name, icon, theme. Reading it needs no sign-in,
// because the sign-in page and the installed app's manifest use it too.

type appearanceView struct {
	brand.Appearance
	Themes []string `json:"themes"`
	// IconURL is where the icon is served, with a version so browsers
	// pick up a new one; "" while the instance uses the Passify icon.
	IconURL string `json:"iconUrl,omitempty"`
}

func viewOf(a brand.Appearance) appearanceView {
	v := appearanceView{Appearance: a, Themes: brand.Themes}
	if a.Icon != nil {
		v.IconURL = "/brand/icon-512.png?v=" + strconv.FormatInt(a.Icon.Updated.Unix(), 10)
	}
	return v
}

func (s *Server) getAppearance(w http.ResponseWriter, r *http.Request) error {
	a, err := brand.Load(r.Context(), s.st)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, 200, viewOf(a))
	return nil
}

func (s *Server) putAppearance(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name    string `json:"name"`
		Theme   string `json:"theme"`
		Accent  string `json:"accent"`
		Density int    `json:"density"`
		Radius  int    `json:"radius"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	a, err := brand.Save(r.Context(), s.st, brand.Appearance{Name: req.Name, Theme: req.Theme, Accent: req.Accent, Density: req.Density, Radius: req.Radius})
	if err != nil {
		return errf(400, "invalid_appearance", "", "%v", err)
	}
	s.log.Info("panel appearance changed", "name", a.Name, "theme", a.Theme, "by", actor(r))
	writeJSON(w, 200, viewOf(a))
	return nil
}

func (s *Server) putIcon(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		PNG    []byte `json:"png"` // base64
		Kind   string `json:"kind"`
		Letter string `json:"letter"`
		Color  string `json:"color"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	a, err := brand.SetIcon(r.Context(), s.st, req.PNG, brand.Icon{Kind: req.Kind, Letter: req.Letter, Color: strings.ToLower(req.Color)})
	if err != nil {
		return errf(400, "invalid_icon", "send a square PNG, 512×512 works best", "%v", err)
	}
	s.log.Info("panel icon changed", "kind", req.Kind, "by", actor(r))
	writeJSON(w, 200, viewOf(a))
	return nil
}

func (s *Server) deleteIcon(w http.ResponseWriter, r *http.Request) error {
	a, err := brand.ClearIcon(r.Context(), s.st)
	if err != nil {
		return err
	}
	writeJSON(w, 200, viewOf(a))
	return nil
}

// iconSizes are the sizes /brand/icon-<n>.png serves, and the stock file
// each falls back to.
var iconSizes = map[int]string{512: "icon-512.png", 192: "icon-192.png", 180: "apple-touch-icon.png", 96: "badge-96.png", 32: "icon-192.png"}

func (s *Server) brandIcon(w http.ResponseWriter, r *http.Request) error {
	f := r.PathValue("file")
	n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(f, "icon-"), ".png"))
	stock, ok := iconSizes[n]
	if !ok || f != "icon-"+strconv.Itoa(n)+".png" {
		return errf(404, "not_found", "", "no such icon size")
	}
	b, err := brand.IconPNG(r.Context(), s.st, n)
	if errors.Is(err, store.ErrNotFound) {
		if s.panel == nil {
			return errf(404, "not_found", "", "no icon")
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, s.panel, stock)
		return nil
	}
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/png")
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, err = w.Write(b)
	return err
}

// themeColor is each theme's page background, for browser chrome.
var themeColor = map[string]string{"graphite": "#0e0e0e", "paper": "#f6f6f3"}

// manifest is the installed app's manifest with this instance's name and
// icon, so two instances on one phone look like two apps.
func (s *Server) manifest(w http.ResponseWriter, r *http.Request) error {
	raw, err := fs.ReadFile(s.panel, "manifest.json")
	if err != nil {
		return errf(404, "not_found", "", "no manifest")
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	a, err := brand.Load(r.Context(), s.st)
	if err != nil {
		return err
	}
	m["name"], m["short_name"] = a.Name, a.Name
	if a.Name != brand.DefaultName {
		m["description"] = a.Name + ", a Passify server: deploys, services, backups and alerts."
	}
	m["theme_color"], m["background_color"] = themeColor[a.Theme], themeColor[a.Theme]
	if a.Icon != nil {
		v := "?v=" + strconv.FormatInt(a.Icon.Updated.Unix(), 10)
		m["icons"] = []map[string]string{
			{"src": "/brand/icon-192.png" + v, "sizes": "192x192", "type": "image/png"},
			{"src": "/brand/icon-512.png" + v, "sizes": "512x512", "type": "image/png"},
		}
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	return json.NewEncoder(w).Encode(m)
}

// index serves the panel's index.html with the instance's look already in
// it, so the first paint, the tab title and an "add to home screen" are
// right before any script runs.
func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	raw, err := fs.ReadFile(s.panel, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := brand.Load(r.Context(), s.st)
	if err != nil {
		s.log.Warn("load appearance", "err", err)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(brandIndex(raw, viewOf(a)))
}

func brandIndex(raw []byte, v appearanceView) []byte {
	a := v.Appearance
	name := html.EscapeString(a.Name)
	attrs := fmt.Sprintf(` data-theme="%s" style="%s"`, a.Theme, html.EscapeString(cssVars(a)))
	out := bytes.Replace(raw, []byte(`<html lang="en"`), []byte(`<html lang="en"`+attrs), 1)
	out = bytes.Replace(out, []byte(`<title>Passify</title>`), []byte(`<title>`+name+`</title>`), 1)
	out = bytes.Replace(out, []byte(`content="Passify"`), []byte(`content="`+name+`"`), 1)
	out = bytes.Replace(out, []byte(`name="theme-color" content="#0D0E10"`), []byte(`name="theme-color" content="`+themeColor[a.Theme]+`"`), 1)
	if a.Theme == "paper" {
		out = bytes.Replace(out, []byte(`name="color-scheme" content="dark"`), []byte(`name="color-scheme" content="light"`), 1)
		out = bytes.Replace(out, []byte(`name="apple-mobile-web-app-status-bar-style" content="black"`), []byte(`name="apple-mobile-web-app-status-bar-style" content="default"`), 1)
	}
	if v.IconURL != "" {
		ver := strings.TrimPrefix(v.IconURL, "/brand/icon-512.png")
		out = bytes.Replace(out, []byte(`href="/apple-touch-icon.png"`), []byte(`href="/brand/icon-180.png`+ver+`"`), 1)
		// The inline SVG favicon is the one link rel="icon"; its href is a
		// data URL full of '>', so skip past the closing quote first.
		if i := bytes.Index(out, []byte(`<link rel="icon" href="`)); i >= 0 {
			start := i + len(`<link rel="icon" href="`)
			if q := bytes.IndexByte(out[start:], '"'); q >= 0 {
				if j := bytes.IndexByte(out[start+q:], '>'); j >= 0 {
					end := start + q + j + 1
					out = append(out[:i:i], append([]byte(`<link rel="icon" type="image/png" href="/brand/icon-192.png`+ver+`" />`), out[end:]...)...)
				}
			}
		}
	}
	js, _ := json.Marshal(v)
	tag := []byte(`<script type="application/json" id="passify-appearance">` + strings.ReplaceAll(string(js), "<", `<`) + `</script>`)
	return bytes.Replace(out, []byte(`</head>`), append(tag, []byte("\n  </head>")...), 1)
}

// cssVars are the adjustments as CSS custom properties on <html>.
func cssVars(a brand.Appearance) string {
	var b strings.Builder
	if a.Accent != "" {
		b.WriteString("--accent:" + a.Accent + ";")
	}
	fmt.Fprintf(&b, "--d:%s;--r:%s", strconv.FormatFloat(float64(a.Density)/100, 'f', -1, 64), strconv.FormatFloat(float64(a.Radius)/100, 'f', -1, 64))
	return b.String()
}
