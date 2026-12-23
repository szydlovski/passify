package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func squarePNG(t *testing.T, n int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 200, G: 40, B: 90, A: 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAppearance(t *testing.T) {
	index, err := os.ReadFile("../../web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := os.ReadFile("../../web/public/manifest.json")
	s := testServer(t)
	s.panel = fstest.MapFS{
		"index.html":    {Data: index},
		"manifest.json": {Data: manifest},
		"icon-192.png":  {Data: []byte("stock")},
	}
	h := s.Handler()
	do := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth {
			req.Header.Set("Authorization", "Bearer tok_123")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Anyone can read it (the sign-in page needs it); defaults first.
	rec := do("GET", "/api/v1/appearance", "", false)
	var v map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != 200 || v["name"] != "Passify" || v["theme"] != "graphite" || v["density"] != 100.0 {
		t.Fatalf("default: %d %v", rec.Code, v)
	}
	// Changing it needs sign-in.
	if rec := do("PUT", "/api/v1/appearance", `{"name":"Ops"}`, false); rec.Code != 401 {
		t.Fatalf("unauthenticated put: %d", rec.Code)
	}
	for _, bad := range []string{`{"theme":"sepia"}`, `{"accent":"blue"}`, `{"density":200}`, `{"radius":-1}`, `{"name":"` + strings.Repeat("x", 41) + `"}`} {
		if rec := do("PUT", "/api/v1/appearance", bad, true); rec.Code != 400 {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
	rec = do("PUT", "/api/v1/appearance", `{"name":"  Client <Ops>  ","theme":"paper","accent":"#E0663C","density":90,"radius":0}`, true)
	if rec.Code != 200 {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}

	// The page comes with the look in it.
	rec = do("GET", "/projects", "", false)
	page := rec.Body.String()
	for _, want := range []string{`data-theme="paper"`, `--accent:#e0663c;--boot-bg:#f6f6f3;--d:0.9;--r:0`, `<title>Client &lt;Ops&gt;</title>`,
		`content="light"`, `id="passify-appearance"`, `\u003cOps\u003e`} {
		if !strings.Contains(page, want) {
			t.Errorf("index lacks %q", want)
		}
	}

	// Without a custom icon, icons fall back to the stock files.
	if rec := do("GET", "/brand/icon-192.png", "", false); rec.Body.String() != "stock" {
		t.Errorf("stock icon: %d %q", rec.Code, rec.Body)
	}
	if rec := do("GET", "/brand/icon-7.png", "", false); rec.Code != 404 {
		t.Errorf("odd size: %d", rec.Code)
	}

	// A letter icon.
	if rec := do("PUT", "/api/v1/appearance/icon", `{"png":"`+base64.StdEncoding.EncodeToString(squarePNG(t, 100))+`","kind":"image"}`, true); rec.Code != 400 {
		t.Errorf("small icon: %d", rec.Code)
	}
	rec = do("PUT", "/api/v1/appearance/icon", `{"png":"`+base64.StdEncoding.EncodeToString(squarePNG(t, 512))+`","kind":"letter","letter":"O","color":"#E0663C"}`, true)
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != 200 || !strings.HasPrefix(v["iconUrl"].(string), "/brand/icon-512.png?v=") {
		t.Fatalf("icon: %d %s", rec.Code, rec.Body)
	}
	rec = do("GET", "/brand/icon-180.png", "", false)
	img, err := png.Decode(rec.Body)
	if err != nil || img.Bounds().Dx() != 180 {
		t.Fatalf("scaled icon: %v", err)
	}
	if r, g, _, _ := img.At(90, 90).RGBA(); r>>8 != 200 || g>>8 != 40 {
		t.Errorf("scaled color: %d %d", r>>8, g>>8)
	}
	page = do("GET", "/", "", false).Body.String()
	if strings.Contains(page, `font-size='17'`) || strings.Count(page, `rel="icon"`) != 1 {
		t.Errorf("stock favicon left behind: %s", page)
	}
	if !strings.Contains(page, `href="/brand/icon-180.png?v=`) || !strings.Contains(page, `<link rel="icon" type="image/png" href="/brand/icon-192.png?v=`) {
		t.Errorf("index icons: %s", page)
	}
	rec = do("GET", "/manifest.json", "", false)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	if m["name"] != "Client <Ops>" || m["theme_color"] != "#f6f6f3" || !strings.Contains(rec.Body.String(), "/brand/icon-512.png?v=") {
		t.Errorf("manifest: %s", rec.Body)
	}
	// Saving the rest keeps the icon; clearing it goes back to stock.
	rec = do("PUT", "/api/v1/appearance", `{"name":"Ops","theme":"graphite"}`, true)
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v["iconUrl"] == nil || v["radius"] != 0.0 && v["radius"] != nil {
		t.Errorf("after save: %v", v)
	}
	do("DELETE", "/api/v1/appearance/icon", "", true)
	rec = do("GET", "/brand/icon-192.png", "", false)
	b, _ := io.ReadAll(rec.Body)
	if string(b) != "stock" {
		t.Errorf("cleared icon: %q", b)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" || rec.Code != http.StatusOK {
		t.Errorf("cleared icon headers: %d %v", rec.Code, rec.Header())
	}
}
