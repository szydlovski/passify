package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Detection is what Passify can tell about a repository before deploying
// it: how it builds, what it is, and which port it probably listens on.
type Detection struct {
	Repo          string   `json:"repo"`
	Branch        string   `json:"branch"`
	DefaultBranch string   `json:"defaultBranch,omitempty"`
	Private       bool     `json:"private"`
	Dockerfiles   []string `json:"dockerfiles"`
	ComposeFiles  []string `json:"composeFiles"`
	Framework     string   `json:"framework,omitempty"` // nextjs, vite, nuxt, astro, sveltekit, remix, node, go, python, static
	Port          int      `json:"port,omitempty"`
	Stages        []string `json:"stages,omitempty"`
	Standalone    bool     `json:"standalone,omitempty"` // Next.js output: "standalone"
	Notes         []string `json:"notes,omitempty"`
}

type entry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"`
}

// Detect looks at a repository's top level (and a Dockerfile, package.json
// or next.config if present). It uses the App's token when it has one for
// the owner, so private repositories work too.
func (c *Client) Detect(ctx context.Context, repo, branch string) (Detection, error) {
	owner, name, _ := strings.Cut(repo, "/")
	d := Detection{Repo: repo, Branch: branch, Dockerfiles: []string{}, ComposeFiles: []string{}}
	auth := ""
	if tok := c.TokenFor(ctx, owner); tok != "" {
		auth = "token " + tok
	}
	var meta struct {
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
	}
	if err := c.do(ctx, "GET", "/repos/"+owner+"/"+name, auth, nil, &meta); err != nil {
		return d, err
	}
	d.DefaultBranch, d.Private = meta.DefaultBranch, meta.Private
	if d.Branch == "" {
		d.Branch = meta.DefaultBranch
	}
	ref := "?ref=" + url.QueryEscape(d.Branch)

	var root []entry
	if err := c.do(ctx, "GET", "/repos/"+owner+"/"+name+"/contents/"+ref, auth, nil, &root); err != nil {
		return d, err
	}
	has := map[string]bool{}
	for _, e := range root {
		has[e.Name] = true
		low := strings.ToLower(e.Name)
		switch {
		case e.Type == "file" && (low == "dockerfile" || strings.HasPrefix(low, "dockerfile.") || strings.HasSuffix(low, ".dockerfile")):
			d.Dockerfiles = append(d.Dockerfiles, e.Name)
		case e.Type == "file" && regexp.MustCompile(`^(docker-)?compose(\.[\w-]+)?\.ya?ml$`).MatchString(low):
			d.ComposeFiles = append(d.ComposeFiles, e.Name)
		}
	}
	file := func(path string) string {
		var f struct {
			Content  string `json:"content"`
			Encoding string `json:"encoding"`
		}
		if c.do(ctx, "GET", "/repos/"+owner+"/"+name+"/contents/"+path+ref, auth, nil, &f) != nil || f.Encoding != "base64" {
			return ""
		}
		b, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
		return string(b)
	}

	if has["package.json"] {
		var pkg struct {
			Dependencies    map[string]string `json:"dependencies"`
			DevDependencies map[string]string `json:"devDependencies"`
		}
		_ = json.Unmarshal([]byte(file("package.json")), &pkg)
		dep := func(n string) bool { _, a := pkg.Dependencies[n]; _, b := pkg.DevDependencies[n]; return a || b }
		switch {
		case dep("next"):
			d.Framework, d.Port = "nextjs", 3000
			for _, f := range []string{"next.config.ts", "next.config.mjs", "next.config.js"} {
				if has[f] {
					d.Standalone = regexp.MustCompile(`output\s*:\s*['"]standalone['"]`).MatchString(file(f))
					break
				}
			}
		case dep("nuxt"):
			d.Framework, d.Port = "nuxt", 3000
		case dep("@sveltejs/kit"):
			d.Framework, d.Port = "sveltekit", 3000
		case dep("astro"):
			d.Framework, d.Port = "astro", 4321
		case dep("@remix-run/node") || dep("react-router") && dep("@react-router/node"):
			d.Framework, d.Port = "remix", 3000
		case dep("vite"):
			d.Framework, d.Port = "vite", 80
		default:
			d.Framework, d.Port = "node", 3000
		}
	} else if has["go.mod"] {
		d.Framework, d.Port = "go", 8080
	} else if has["requirements.txt"] || has["pyproject.toml"] {
		d.Framework, d.Port = "python", 8000
	} else if has["index.html"] {
		d.Framework, d.Port = "static", 80
	}

	// The Dockerfile knows best: EXPOSE and named stages.
	if len(d.Dockerfiles) > 0 {
		df := file(d.Dockerfiles[0])
		if m := regexp.MustCompile(`(?mi)^\s*EXPOSE\s+(\d+)`).FindStringSubmatch(df); m != nil {
			var p int
			for _, ch := range m[1] {
				p = p*10 + int(ch-'0')
			}
			d.Port = p
		}
		for _, m := range regexp.MustCompile(`(?mi)^\s*FROM\s+\S+\s+AS\s+([\w.-]+)`).FindAllStringSubmatch(df, -1) {
			d.Stages = append(d.Stages, m[1])
		}
	}
	return d, nil
}
