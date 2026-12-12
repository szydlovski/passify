// Package brand is how one Passify instance looks: its name, its icon,
// the panel theme and a few adjustments. Someone running several
// instances for different purposes tells them apart by these.
package brand

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"passify/internal/store"
)

const (
	keyAppearance = "panel.appearance"
	keyIcon       = "panel.icon"

	// DefaultName is what an instance is called until someone names it.
	DefaultName = "Passify"
	// MaxIconBytes caps an uploaded icon.
	MaxIconBytes = 1 << 20
)

// Themes are the built-in panel themes. Each is a set of CSS variables in
// the panel's stylesheet.
var Themes = []string{"graphite", "paper", "neon", "ivory", "lagoon"}

// Light are the themes with a light background, for the browser chrome.
var Light = map[string]bool{"paper": true, "ivory": true}

// Background is each theme's page background, for browser chrome and the
// installed app's splash screen.
var Background = map[string]string{"graphite": "#0e0e0e", "paper": "#f6f6f3", "neon": "#07060c", "ivory": "#f3efe4", "lagoon": "#0b1b20"}

// Appearance is stored as one setting. Density and Radius are percentages
// of the theme's own spacing and corner rounding.
type Appearance struct {
	Name    string `json:"name"`
	Theme   string `json:"theme"`
	Accent  string `json:"accent,omitempty"` // #rrggbb; empty = the theme's
	Density int    `json:"density"`          // 80–125
	Radius  int    `json:"radius"`           // 0–150
	Icon    *Icon  `json:"icon,omitempty"`   // nil = the Passify icon
}

// Icon says how the custom icon was made, so the panel can edit it again.
// The PNG itself is stored apart.
type Icon struct {
	Kind    string    `json:"kind"`             // letter or image
	Letter  string    `json:"letter,omitempty"` // for kind letter
	Color   string    `json:"color,omitempty"`  // letter background
	Updated time.Time `json:"updated"`
}

// Default is a fresh instance.
func Default() Appearance {
	return Appearance{Name: DefaultName, Theme: "graphite", Density: 100, Radius: 100}
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Normalize trims a and checks it, filling in defaults.
func (a Appearance) Normalize() (Appearance, error) {
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		a.Name = DefaultName
	}
	if utf8.RuneCountInString(a.Name) > 40 {
		return a, errors.New("name: at most 40 characters")
	}
	for _, r := range a.Name {
		if unicode.IsControl(r) {
			return a, errors.New("name: no control characters")
		}
	}
	if a.Theme == "" {
		a.Theme = "graphite"
	}
	ok := false
	for _, t := range Themes {
		ok = ok || t == a.Theme
	}
	if !ok {
		return a, fmt.Errorf("theme: one of %s", strings.Join(Themes, ", "))
	}
	a.Accent = strings.ToLower(strings.TrimSpace(a.Accent))
	if a.Accent != "" && !hexColor.MatchString(a.Accent) {
		return a, errors.New("accent: a color like #7c9cff")
	}
	if a.Density == 0 {
		a.Density = 100
	}
	if a.Density < 80 || a.Density > 125 {
		return a, errors.New("density: 80 to 125 (percent)")
	}
	if a.Radius < 0 || a.Radius > 150 {
		return a, errors.New("radius: 0 to 150 (percent)")
	}
	return a, nil
}

// Load reads the instance's appearance; never fails on a missing setting.
func Load(ctx context.Context, st *store.Store) (Appearance, error) {
	a := Default()
	b, err := st.Setting(ctx, keyAppearance)
	if errors.Is(err, store.ErrNotFound) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return Default(), err
	}
	if n, err := a.Normalize(); err == nil {
		a = n
	}
	return a, nil
}

// Save stores a (except the icon, which SetIcon and ClearIcon own) and
// returns what was stored.
func Save(ctx context.Context, st *store.Store, a Appearance) (Appearance, error) {
	a, err := a.Normalize()
	if err != nil {
		return a, err
	}
	cur, err := Load(ctx, st)
	if err != nil {
		return a, err
	}
	a.Icon = cur.Icon
	return a, put(ctx, st, a)
}

func put(ctx context.Context, st *store.Store, a Appearance) error {
	b, _ := json.Marshal(a)
	return st.SetSetting(ctx, keyAppearance, b)
}

// SetIcon stores a square PNG (at least 192 px) as the instance icon.
func SetIcon(ctx context.Context, st *store.Store, pngBytes []byte, meta Icon) (Appearance, error) {
	if len(pngBytes) > MaxIconBytes {
		return Appearance{}, errors.New("icon: at most 1 MB")
	}
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return Appearance{}, errors.New("icon: not a PNG image")
	}
	b := img.Bounds()
	if b.Dx() != b.Dy() || b.Dx() < 192 {
		return Appearance{}, errors.New("icon: a square image of at least 192×192")
	}
	switch meta.Kind {
	case "image":
		meta.Letter, meta.Color = "", ""
	case "letter":
		if utf8.RuneCountInString(meta.Letter) > 2 || meta.Letter == "" {
			return Appearance{}, errors.New("icon: one or two letters")
		}
		if !hexColor.MatchString(meta.Color) {
			return Appearance{}, errors.New("icon: a color like #7c9cff")
		}
	default:
		return Appearance{}, errors.New("icon: kind is letter or image")
	}
	a, err := Load(ctx, st)
	if err != nil {
		return a, err
	}
	if err := st.SetSetting(ctx, keyIcon, pngBytes); err != nil {
		return a, err
	}
	meta.Updated = time.Now().UTC().Truncate(time.Second)
	a.Icon = &meta
	return a, put(ctx, st, a)
}

// ClearIcon goes back to the Passify icon.
func ClearIcon(ctx context.Context, st *store.Store) (Appearance, error) {
	a, err := Load(ctx, st)
	if err != nil {
		return a, err
	}
	if err := st.SetSetting(ctx, keyIcon, nil); err != nil {
		return a, err
	}
	a.Icon = nil
	return a, put(ctx, st, a)
}

// IconPNG returns the custom icon scaled to size×size, or ErrNotFound.
func IconPNG(ctx context.Context, st *store.Store, size int) ([]byte, error) {
	b, err := st.Setting(ctx, keyIcon)
	if err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if img.Bounds().Dx() == size {
		return b, nil
	}
	var out bytes.Buffer
	if err := png.Encode(&out, Scale(img, size)); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Scale shrinks (or grows) a square image to size×size by averaging the
// source pixels each target pixel covers.
func Scale(src image.Image, size int) *image.NRGBA {
	sb := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	sw, sh := sb.Dx(), sb.Dy()
	for y := 0; y < size; y++ {
		y0, y1 := y*sh/size, max((y+1)*sh/size, y*sh/size+1)
		for x := 0; x < size; x++ {
			x0, x1 := x*sw/size, max((x+1)*sw/size, x*sw/size+1)
			var r, g, b, al, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					c := color.NRGBA64Model.Convert(src.At(sb.Min.X+sx, sb.Min.Y+sy)).(color.NRGBA64)
					// Weight by alpha so transparent edges don't darken.
					r += uint64(c.R) * uint64(c.A)
					g += uint64(c.G) * uint64(c.A)
					b += uint64(c.B) * uint64(c.A)
					al += uint64(c.A)
					n++
				}
			}
			px := color.NRGBA{A: uint8(al / n >> 8)}
			if al > 0 {
				px.R, px.G, px.B = uint8(r/al>>8), uint8(g/al>>8), uint8(b/al>>8)
			}
			dst.SetNRGBA(x, y, px)
		}
	}
	return dst
}
