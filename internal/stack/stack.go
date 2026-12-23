// Package stack reads and writes passify.json, the stack file: a project's
// services described in its repository. The file sets the fields it names
// and nothing else, so what the panel adds (a custom domain, a variable
// with a secret value) survives the next sync. Values of secrets never go
// in the file: it names them as inputs, and services reference them as
// ${{env.NAME}}.
package stack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"passify/internal/secret"
	"passify/internal/spec"
)

// FileName is where Passify looks for the stack file in a repository.
const FileName = "passify.json"

// SchemaURL is written into exported files so editors can complete them.
const SchemaURL = "https://raw.githubusercontent.com/szydlovski/passify/main/docs/passify.schema.json"

// File is a parsed stack file.
type File struct {
	Schema string `json:"$schema,omitempty"`
	// Name is the project a folder deploys to with passify up, and a
	// template's title.
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// Inputs are shared variables a person (or Passify) fills in: never in
	// the file, referenced by services as ${{env.NAME}}.
	Inputs map[string]Input `json:"inputs,omitempty"`
	// Services by name. Each is a service spec in the API's shape; only
	// the fields it names are taken from the file.
	Services map[string]json.RawMessage `json:"services"`
}

// Input is a required shared variable. In the file it is either a string
// (where the value comes from) or {"description","generate"}.
type Input struct {
	Description string `json:"description,omitempty"`
	// Generate fills a random secret when no value is given.
	Generate bool `json:"generate,omitempty"`
	// Format of the generated value: token (default, URL-safe letters),
	// hex, base64 or alphanumeric. Length in characters (bytes for
	// base64), default 32.
	Format string `json:"format,omitempty"`
	Length int    `json:"length,omitempty"`
}

// Value generates the input's value.
func (in Input) Value() (string, error) { return secret.Generate(in.Format, in.Length) }

func (in *Input) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*in = Input{Description: s}
		return nil
	}
	type plain Input
	var p plain
	if err := strictUnmarshal(b, &p); err != nil {
		return err
	}
	*in = Input(p)
	return nil
}

func (in Input) MarshalJSON() ([]byte, error) {
	if !in.Generate {
		return json.Marshal(in.Description)
	}
	type plain Input
	return json.Marshal(plain(in))
}

var varName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// specKeys are the JSON keys of spec.Service, the only ones a service in
// the file may use.
var specKeys = func() map[string]bool {
	out := map[string]bool{}
	t := reflect.TypeOf(spec.Service{})
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" && name != "postgres" {
			out[name] = true
		}
	}
	return out
}()

func strictUnmarshal(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// Parse reads a stack file and checks its shape: names, known fields, and
// that each service is a valid spec on its own (with a placeholder
// repository where the file leaves it to the source).
func Parse(b []byte) (*File, error) {
	var f File
	if err := strictUnmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	var errs []error
	if len(f.Services) == 0 {
		errs = append(errs, errors.New("services: name at least one service"))
	}
	for k := range f.Inputs {
		if !varName.MatchString(k) {
			errs = append(errs, fmt.Errorf("inputs: %q is not a variable name", k))
		}
		if in := f.Inputs[k]; in.Format != "" || in.Length != 0 {
			if !in.Generate {
				errs = append(errs, fmt.Errorf("inputs.%s: format and length need generate: true", k))
			} else if _, err := in.Value(); err != nil {
				errs = append(errs, fmt.Errorf("inputs.%s: %w", k, err))
			}
		}
	}
	for _, name := range f.Names() {
		if !spec.ValidName(name) {
			errs = append(errs, fmt.Errorf("services: %q: use lowercase letters, digits and dashes", name))
			continue
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(f.Services[name], &m); err != nil {
			errs = append(errs, fmt.Errorf("services.%s: %w", name, err))
			continue
		}
		for k := range m {
			if !specKeys[k] {
				errs = append(errs, fmt.Errorf("services.%s: unknown field %q", name, k))
			}
		}
		// A misspelled setting must not be left out in silence: without its
		// "access", say, a domain is open to everyone.
		var wrong []error
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if !specKeys[k] {
				continue
			}
			one, _ := json.Marshal(map[string]json.RawMessage{k: m[k]})
			if err := strictUnmarshal(one, &spec.Service{}); err != nil {
				wrong = append(wrong, fmt.Errorf("services.%s: %s: %w", name, k, err))
			}
		}
		if len(wrong) > 0 {
			errs = append(errs, wrong...)
			continue
		}
		sp, _, err := Overlay(nil, f.Services[name], Source{Repo: "placeholder/repo", Branch: "main"}, nil)
		if err != nil {
			errs = append(errs, fmt.Errorf("services.%s: %w", name, err))
			continue
		}
		sp.Normalize(name)
		if err := sp.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("services.%s: %w", name, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &f, nil
}

// Names lists the services, databases first (others reference them), then
// by name.
func (f *File) Names() []string {
	names := slices.Collect(maps.Keys(f.Services))
	sort.Slice(names, func(i, j int) bool {
		data := func(k spec.Kind) bool { return k == spec.KindDatabase || k == spec.KindBucket }
		di, dj := data(f.kind(names[i])), data(f.kind(names[j]))
		if di != dj {
			return di
		}
		return names[i] < names[j]
	})
	return names
}

func (f *File) kind(name string) spec.Kind {
	var k struct {
		Kind     spec.Kind       `json:"kind"`
		Database json.RawMessage `json:"database"`
		Bucket   json.RawMessage `json:"bucket"`
	}
	_ = json.Unmarshal(f.Services[name], &k)
	if k.Kind == "" && k.Database != nil {
		return spec.KindDatabase
	}
	if k.Kind == "" && k.Bucket != nil {
		return spec.KindBucket
	}
	return k.Kind
}

// Source is where the file's services build from: the repository and
// branch the file was read at. Repo is "" for templates, whose services
// run images.
type Source struct {
	Repo   string
	Branch string
}

// Overlay applies one service of the file onto its current spec (nil for
// a new service) and returns the result and the fields the file set. The
// file's variables are merged by name; every other field it names
// replaces the current one. mapHost, if set, rewrites custom hosts (a
// preview gives them generated ones); a host it maps to "" becomes the
// service's platform address.
func Overlay(cur *spec.Service, raw json.RawMessage, src Source, mapHost func(string) string) (*spec.Service, []string, error) {
	var file map[string]json.RawMessage
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, nil, err
	}
	base := map[string]json.RawMessage{}
	if cur != nil {
		b, _ := json.Marshal(cur)
		if err := json.Unmarshal(b, &base); err != nil {
			return nil, nil, err
		}
	}
	fields := slices.Sorted(maps.Keys(file))
	if err := noHostMounts(file["volumes"]); err != nil {
		return nil, nil, err
	}
	if c, ok := file["compose"]; ok {
		var fc spec.Compose
		if json.Unmarshal(c, &fc) == nil && fc.Host {
			return nil, nil, errors.New("compose.host can't come from a stack file: allow host access on the service in the panel")
		}
		if fc.Project != "" {
			return nil, nil, errors.New("compose.project can't come from a stack file: it could name another project's stack; set it on the service with the API or CLI")
		}
	}
	if n, ok := file["networks"]; ok && string(n) != "null" && string(n) != "[]" {
		return nil, nil, errors.New("networks can't come from a stack file: set them on the service with the API or CLI")
	}
	// Image and Git exclude each other: whichever the file names wins.
	if _, ok := file["image"]; ok {
		delete(base, "git")
		delete(base, "build")
	}
	if _, ok := file["git"]; ok {
		delete(base, "image")
	}
	if _, ok := file["build"]; ok {
		delete(base, "image")
	}
	for k, v := range file {
		if k != "env" {
			base[k] = v
			continue
		}
		var env map[string]string
		if err := json.Unmarshal(v, &env); err != nil {
			return nil, nil, fmt.Errorf("env: %w", err)
		}
		merged := map[string]string{}
		if old, ok := base["env"]; ok {
			_ = json.Unmarshal(old, &merged)
		}
		maps.Copy(merged, env)
		base["env"], _ = json.Marshal(merged)
	}
	b, _ := json.Marshal(base)
	var sp spec.Service
	if err := json.Unmarshal(b, &sp); err != nil {
		return nil, nil, err
	}
	sp.Upgrade()
	if cur != nil {
		sp.Volumes = keepHostMounts(cur.Volumes, sp.Volumes)
		if cur.Compose != nil && cur.Compose.Host && sp.Compose != nil {
			sp.Compose.Host = true // set in the panel; the file can't change it
		}
		if cur.Compose != nil && sp.Compose != nil {
			sp.Compose.Project = cur.Compose.Project // likewise
		}
	}
	if sp.Kind == "" {
		sp.Kind = inferKind(&sp)
	}
	if cur != nil && cur.Kind != "" {
		var fk spec.Service
		_ = json.Unmarshal(raw, &fk)
		k := fk.Kind
		if k == "" && (fk.Database != nil || fk.Compose != nil || fk.Static != nil || fk.Bucket != nil) {
			k = inferKind(&fk)
		}
		if k == spec.KindPostgres {
			k = spec.KindDatabase
		}
		if k != "" && k != cur.Kind || sp.Kind != cur.Kind {
			return nil, nil, fmt.Errorf("kind cannot change from %s to %s: remove the service first", cur.Kind, firstKind(k, sp.Kind))
		}
		keepValues(cur, &sp)
	}
	// Code comes from where the file was read, unless it says otherwise.
	if needsSource(&sp) {
		if sp.Git == nil {
			sp.Git = &spec.Git{}
		}
		if _, set := gitRepoSet(file); !set {
			if src.Repo == "" {
				return nil, nil, errors.New("builds from source, but there is no repository: link one, or deploy the folder with passify up")
			}
			sp.Git.Repo, sp.Git.Branch = src.Repo, src.Branch
			if !slices.Contains(fields, "git") {
				fields = append(fields, "git")
				sort.Strings(fields)
			}
		}
	}
	if mapHost != nil {
		var ds []spec.Domain
		for _, d := range sp.Domains {
			if !d.Serves() {
				continue // a preview has no use for the real site's old addresses
			}
			d.Uptime = nil
			if !d.Platform() {
				d.Host = mapHost(d.Host)
				if d.Host == "" {
					d.HTTPS, d.Proxied = nil, false
				}
			}
			ds = append(ds, d)
		}
		sp.Domains = spec.MergeDomains(ds)
	}
	return &sp, fields, nil
}

// noHostMounts refuses host paths in a file's volumes. The file comes from
// a repository, and a push or a pull request's preview applies it: a host
// mount (the Docker socket, /) would give whoever can push a branch root
// on the server. Host mounts are added in the panel or the API instead.
func noHostMounts(raw json.RawMessage) error {
	if raw == nil {
		return nil
	}
	var vols []spec.Volume
	if err := json.Unmarshal(raw, &vols); err != nil {
		return fmt.Errorf("volumes: %w", err)
	}
	for i, v := range vols {
		if v.Source != "" {
			return fmt.Errorf("volumes[%d]: a stack file can't mount a host path (%s); add it to the service in the panel", i, v.Source)
		}
		if v.External != "" {
			return fmt.Errorf("volumes[%d]: a stack file can't use an existing volume (%s), which may be another service's; set it on the service with the API or CLI", i, v.External)
		}
	}
	return nil
}

// keepHostMounts keeps the host mounts set in the panel when a file names
// the service's volumes, which it can't do itself.
func keepHostMounts(cur, next []spec.Volume) []spec.Volume {
	taken := map[string]bool{}
	for _, v := range next {
		taken[v.Target] = true
	}
	for _, v := range cur {
		if v.Source == "" && v.External == "" || slices.Contains(next, v) {
			continue
		}
		if !taken[v.Target] {
			next = append(next, v)
		} else if v.External != "" {
			// The file names the volume at this path as its own: the data is
			// in the existing one.
			next = slices.DeleteFunc(next, func(n spec.Volume) bool { return n.Target == v.Target })
			next = append(next, v)
		}
	}
	return next
}

func firstKind(a, b spec.Kind) spec.Kind {
	if a != "" {
		return a
	}
	return b
}

// keepValues carries over what the file never holds: database passwords
// and build secrets.
func keepValues(cur, sp *spec.Service) {
	if cur.Build != nil && sp.Build != nil && sp.Build.Secrets == nil {
		sp.Build.Secrets = cur.Build.Secrets
	}
	if cur.Bucket != nil && sp.Bucket != nil {
		if cur.Bucket.Shared && sp.Bucket.Shared {
			sp.Bucket.Name, sp.Bucket.AccessKey, sp.Bucket.SecretKey = cur.Bucket.Name, cur.Bucket.AccessKey, cur.Bucket.SecretKey
		}
		if sp.Bucket.AccessKey == "" {
			sp.Bucket.AccessKey = cur.Bucket.AccessKey
		}
		if sp.Bucket.SecretKey == "" {
			sp.Bucket.SecretKey = cur.Bucket.SecretKey
		}
		if sp.Bucket.Region == "" {
			sp.Bucket.Region = cur.Bucket.Region
		}
	}
	// A port the file leaves to Passify keeps the number it was given.
	for i := range sp.Ports {
		p := &sp.Ports[i]
		for _, o := range cur.Ports {
			if p.Public == 0 && o.Port == p.Port && o.Target == p.Target {
				p.Public, p.Public6 = o.Public, o.Public6
			}
		}
	}
	if cur.Database == nil || sp.Database == nil {
		return
	}
	if sp.Database.Password == "" {
		sp.Database.Password = cur.Database.Password
	}
	if cur.Database.Shared && sp.Database.Shared {
		sp.Database.Database, sp.Database.User = cur.Database.Database, cur.Database.User
	}
	for i := range sp.Database.Databases {
		d := &sp.Database.Databases[i]
		for _, o := range cur.Database.Databases {
			if o.Name == d.Name && d.Password == "" {
				d.Password = o.Password
			}
		}
	}
}

func gitRepoSet(file map[string]json.RawMessage) (string, bool) {
	raw, ok := file["git"]
	if !ok {
		return "", false
	}
	var g struct {
		Repo string `json:"repo"`
	}
	_ = json.Unmarshal(raw, &g)
	return g.Repo, g.Repo != ""
}

func inferKind(sp *spec.Service) spec.Kind {
	switch {
	case sp.Bucket != nil:
		return spec.KindBucket
	case sp.Database != nil:
		return spec.KindDatabase
	case sp.Compose != nil:
		return spec.KindCompose
	case sp.Static != nil:
		return spec.KindStatic
	}
	return spec.KindApp
}

// needsSource reports whether the service builds or reads files from a
// repository.
func needsSource(sp *spec.Service) bool {
	switch sp.Kind {
	case spec.KindApp:
		return sp.Image == ""
	case spec.KindStatic:
		return true
	case spec.KindCompose:
		return sp.Compose != nil && sp.Compose.Path != ""
	}
	return false
}

// Named is one service of an environment, for Export.
type Named struct {
	Name string
	Spec *spec.Service
}

// Export writes a stack file from what an environment runs. The
// repository most services build from is left out (it is wherever the
// file lives). Values never go in: database passwords, build secrets,
// secret files and variables that hold a value rather than a reference
// stay in Passify, and notes says which.
func Export(name string, svcs []Named, inputs map[string]string) (*File, []string) {
	f := &File{Schema: SchemaURL, Name: name, Services: map[string]json.RawMessage{}}
	if len(inputs) > 0 {
		f.Inputs = map[string]Input{}
		for k, d := range inputs {
			f.Inputs[k] = Input{Description: d}
		}
	}
	primary := primaryRepo(svcs)
	var notes []string
	for _, n := range svcs {
		if n.Spec == nil {
			continue
		}
		b, _ := json.Marshal(n.Spec)
		var sp spec.Service
		_ = json.Unmarshal(b, &sp) // a deep copy
		var kept []string
		sp.Env, kept = refsOnly(sp.Env)
		if len(kept) > 0 {
			notes = append(notes, fmt.Sprintf("%s: %s hold values, not references; they stay in Passify", n.Name, strings.Join(kept, ", ")))
		}
		if sp.Git != nil {
			if sameRepo(sp.Git.Repo, primary) {
				if len(sp.Git.WatchPaths) > 0 {
					sp.Git = &spec.Git{WatchPaths: sp.Git.WatchPaths}
				} else {
					sp.Git = nil
				}
			}
		}
		if b := sp.Build; b != nil {
			if b.Dockerfile == "Dockerfile" {
				b.Dockerfile = ""
			}
			if b.Context == "." {
				b.Context = ""
			}
			var args []string
			b.Args, args = refsOnly(b.Args)
			if len(args) > 0 {
				notes = append(notes, fmt.Sprintf("%s: build arguments %s stay in Passify", n.Name, strings.Join(args, ", ")))
			}
			if len(b.Secrets) > 0 {
				notes = append(notes, fmt.Sprintf("%s: build secrets %s stay in Passify", n.Name, strings.Join(slices.Sorted(maps.Keys(b.Secrets)), ", ")))
				b.Secrets = nil
			}
			if reflect.ValueOf(*b).IsZero() {
				sp.Build = nil
			}
		}
		var vols []spec.Volume
		for _, v := range sp.Volumes {
			if v.External != "" {
				notes = append(notes, fmt.Sprintf("%s: the existing volume %s stays in Passify", n.Name, v.External))
				continue
			}
			if v.Source != "" {
				// A file can't carry host mounts (see noHostMounts).
				notes = append(notes, fmt.Sprintf("%s: the host mount %s stays in Passify", n.Name, v.Source))
				continue
			}
			vols = append(vols, v)
		}
		sp.Volumes = vols
		if len(sp.Networks) > 0 {
			notes = append(notes, fmt.Sprintf("%s: the networks %s stay in Passify", n.Name, strings.Join(sp.Networks, ", ")))
			sp.Networks = nil
		}
		if sp.Compose != nil {
			sp.Compose.Project = ""
			if sp.Compose.Host {
				notes = append(notes, n.Name+": host access stays in Passify; allow it on the service in the panel")
				sp.Compose.Host = false
			}
		}
		for i := range sp.Ports {
			// Server ports belong to this server; another picks its own.
			sp.Ports[i].Public, sp.Ports[i].Public6 = 0, 0
		}
		if b := sp.Bucket; b != nil {
			b.AccessKey, b.SecretKey = "", ""
			if b.Name == n.Name || b.Shared {
				b.Name = ""
			}
			if b.Version == spec.GarageVersion {
				b.Version = ""
			}
			if b.Region == spec.BucketRegion {
				b.Region = ""
			}
			if reflect.ValueOf(*b).IsZero() {
				sp.Bucket = nil
			}
			if len(sp.Volumes) == 1 && sp.Volumes[0].Name == "data" && sp.Volumes[0].Target == spec.BucketDataDir {
				sp.Volumes = nil
			}
		}
		if db := sp.Database; db != nil && db.Shared {
			// Passify names it.
			db.Password, db.Database, db.User = "", "", ""
			if db.Connections == spec.SharedConnections {
				db.Connections = 0
			}
		} else if db := sp.Database; db != nil {
			db.Password = ""
			for i := range db.Databases {
				db.Databases[i].Password = ""
				if db.Databases[i].User == db.Databases[i].Name {
					db.Databases[i].User = ""
				}
			}
			if db.Database == strings.ReplaceAll(n.Name, "-", "_") {
				db.Database = ""
			}
			if db.User == "postgres" && db.Engine == spec.EnginePostgres || db.User == "root" && db.Engine != spec.EnginePostgres {
				db.User = ""
			}
			if len(sp.Volumes) == 1 && sp.Volumes[0].Name == db.DataVolume() && sp.Volumes[0].Target == db.DataDir() {
				sp.Volumes = nil
			}
			db.Volume = "" // Passify keeps track of it
		}
		var files []spec.File
		for _, fl := range sp.Files {
			if fl.Secret {
				notes = append(notes, fmt.Sprintf("%s: secret file %s stays in Passify", n.Name, fl.Target))
				continue
			}
			files = append(files, fl)
		}
		sp.Files = files
		if sp.Kind == spec.KindStatic {
			for i := range sp.Domains {
				if sp.Domains[i].Port == 80 && sp.Domains[i].Serves() {
					sp.Domains[i].Port = 0
				}
			}
			if sp.Static != nil && reflect.ValueOf(*sp.Static).IsZero() {
				sp.Static = &spec.Static{}
			}
		}
		out, _ := json.Marshal(sp)
		f.Services[n.Name] = out
	}
	sort.Strings(notes)
	return f, notes
}

// Marshal writes the file as people read it: indented, keys in a stable
// order.
func (f *File) Marshal() []byte {
	svcs := map[string]any{}
	for k, v := range f.Services {
		var m map[string]any
		_ = json.Unmarshal(v, &m)
		svcs[k] = m
	}
	out := map[string]any{"services": svcs}
	if f.Schema != "" {
		out["$schema"] = f.Schema
	}
	if f.Name != "" {
		out["name"] = f.Name
	}
	if f.Description != "" {
		out["description"] = f.Description
	}
	if len(f.Inputs) > 0 {
		out["inputs"] = f.Inputs
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return buf.Bytes()
}

func refsOnly(env map[string]string) (map[string]string, []string) {
	var kept []string
	out := map[string]string{}
	for k, v := range env {
		if strings.Contains(v, "${{") {
			out[k] = v
		} else {
			kept = append(kept, k)
		}
	}
	sort.Strings(kept)
	if len(out) == 0 {
		out = nil
	}
	return out, kept
}

func primaryRepo(svcs []Named) string {
	count := map[string]int{}
	best := ""
	for _, n := range svcs {
		if n.Spec == nil || n.Spec.Git == nil {
			continue
		}
		r := NormRepo(n.Spec.Git.Repo)
		count[r]++
		if count[r] > count[best] || count[r] == count[best] && r < best {
			best = r
		}
	}
	return best
}

// NormRepo turns https://github.com/Owner/Name.git into owner/name.
func NormRepo(r string) string {
	r = strings.TrimSpace(r)
	for _, p := range []string{"https://", "http://", "github.com/"} {
		r = strings.TrimPrefix(r, p)
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(r, "/"), ".git"))
}

func sameRepo(a, b string) bool { return a != "" && NormRepo(a) == NormRepo(b) }
