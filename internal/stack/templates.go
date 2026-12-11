package stack

import (
	"embed"
	"encoding/json"
	"path"
	"sort"
	"strings"
)

//go:embed templates/*.json
var builtin embed.FS

// Template is a stack file someone starts a project from.
type Template struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	BuiltIn     bool   `json:"builtIn"`
	// Inputs are what "New from template" asks for (or generates).
	Inputs   map[string]Input  `json:"inputs"`
	Services []TemplateService `json:"services"`
	File     json.RawMessage   `json:"file"`
}

// TemplateService summarizes one service of a template.
type TemplateService struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Source string `json:"source"` // image, or engine and version
}

// Describe turns a parsed file into a template entry.
func Describe(id string, f *File, builtIn bool) Template {
	t := Template{ID: id, Name: f.Name, Description: f.Description, BuiltIn: builtIn, Inputs: f.Inputs, File: f.Marshal()}
	if t.Inputs == nil {
		t.Inputs = map[string]Input{}
	}
	if t.Name == "" {
		t.Name = id
	}
	for _, n := range f.Names() {
		sp, _, err := Overlay(nil, f.Services[n], Source{Repo: "your/repo", Branch: "main"}, nil)
		if err != nil {
			continue
		}
		ts := TemplateService{Name: n, Kind: string(sp.Kind), Source: sp.Image}
		switch {
		case sp.Database != nil:
			e := sp.Database.Engine
			if e == "" {
				e = "postgres"
			}
			ts.Source = e + " " + sp.Database.Version
		case sp.Image == "" && sp.Git != nil:
			ts.Source = "built from your repository"
		}
		t.Services = append(t.Services, ts)
	}
	return t
}

// BuiltIn lists the templates that ship with Passify.
func BuiltIn() []Template {
	entries, _ := builtin.ReadDir("templates")
	var out []Template
	for _, e := range entries {
		b, err := builtin.ReadFile(path.Join("templates", e.Name()))
		if err != nil {
			continue
		}
		f, err := Parse(b)
		if err != nil {
			panic("built-in template " + e.Name() + ": " + err.Error())
		}
		out = append(out, Describe(strings.TrimSuffix(e.Name(), ".json"), f, true))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
