package engine

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"passify/internal/spec"
	"passify/internal/store"
)

// References let a service's variables point at shared values instead of
// copying them:
//
//	${{env.NAME}}                 a shared variable of the environment
//	${{db.host}}                  another service's name on the network
//	${{db.url}}                   a database's admin connection URL
//	                              (postgres://, mysql:// or redis://;
//	                              also as .DATABASE_URL / .REDIS_URL)
//	${{db.crm.url}}               ...or one of its extra databases
//	                              (also .user .password .name .host .port)
//	${{web.url}}                  a web service's public address: its
//	                              first domain, or its platform address
//	${{files.endpoint}}           a bucket's S3 endpoint in the network
//	                              (also .bucket .accessKeyId
//	                              .secretAccessKey .region .publicEndpoint
//	                              .publicUrl, and the AWS_* / S3_* names)
//
// They are resolved when a deploy starts, so the panel and the spec keep
// the reference and every service picks up a change on its next deploy.
var refRe = regexp.MustCompile(`\$\{\{\s*([a-zA-Z0-9_.-]+)\s*\}\}`)

// Ref is one reference found in a service's variables.
type Ref struct {
	Var string `json:"var"`           // the variable that uses it
	Ref string `json:"ref"`           // e.g. env.OIDC_ISSUER
	OK  bool   `json:"ok"`            // resolves right now
	Err string `json:"err,omitempty"` // why not
}

type resolver struct {
	vars     map[string]string
	services map[string]store.Service // by name, same environment, with specs
}

func (e *Engine) newResolver(ctx context.Context, envID string) (*resolver, error) {
	ev, err := e.st.EnvVars(ctx, envID)
	if err != nil {
		return nil, err
	}
	list, err := e.st.Services(ctx, store.ServiceFilter{EnvID: envID})
	if err != nil {
		return nil, err
	}
	r := &resolver{vars: ev.Vars, services: map[string]store.Service{}}
	for _, s := range list {
		r.services[s.Name] = s
	}
	return r, nil
}

func (r *resolver) spec(ctx context.Context, e *Engine, name string) (*spec.Service, error) {
	s, ok := r.services[name]
	if !ok {
		return nil, fmt.Errorf("no service %q in this environment", name)
	}
	if s.Spec == nil {
		full, err := e.st.Service(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		r.services[name] = full
		s = full
	}
	return s.Spec, nil
}

func (r *resolver) lookup(ctx context.Context, e *Engine, ref string, depth int) (string, error) {
	parts := strings.Split(ref, ".")
	if parts[0] == "env" {
		if len(parts) != 2 {
			return "", fmt.Errorf("write it as env.NAME")
		}
		v, ok := r.vars[parts[1]]
		if !ok {
			return "", fmt.Errorf("the environment has no shared variable %s", parts[1])
		}
		if depth > 0 {
			return "", fmt.Errorf("shared variables can point at services, not at other shared variables")
		}
		return r.expand(ctx, e, v, depth+1)
	}
	sp, err := r.spec(ctx, e, parts[0])
	if err != nil {
		return "", err
	}
	host := parts[0]
	if sp.IsShared() {
		host = spec.SharedPostgresHost // the shared server, joined to the environment
	} else if sp.IsSharedBucket() {
		host = spec.SharedBucketHost
	}
	if len(parts) == 2 && parts[1] == "host" {
		return host, nil
	}
	if sp.Kind == spec.KindBucket && sp.Bucket != nil && len(parts) == 2 {
		return e.bucketRef(ctx, r.services[parts[0]], sp, parts[1])
	}
	if sp.Kind != spec.KindDatabase || sp.Database == nil {
		if len(parts) == 2 && parts[1] == "url" {
			return e.publicURL(ctx, r.services[parts[0]], sp)
		}
		return "", fmt.Errorf("%s is not a database; only .host and .url are available", parts[0])
	}
	p := sp.Database
	db, user, pass := p.Database, p.User, p.Password
	field := ""
	switch len(parts) {
	case 2:
		field = parts[1]
	case 3:
		field = parts[2]
		found := false
		for _, d := range p.Databases {
			if d.Name == parts[1] {
				db, user, pass, found = d.Name, d.User, d.Password, true
			}
		}
		if !found {
			return "", fmt.Errorf("%s has no database %s", parts[0], parts[1])
		}
	default:
		return "", fmt.Errorf("unknown reference")
	}
	if !p.HasDatabases() && (field == "user" || field == "name" || field == "database" || len(parts) == 3) {
		return "", fmt.Errorf("%s runs Redis: use url, password, host or port", parts[0])
	}
	switch field {
	// The upper-case names are what Railway and similar platforms call them.
	case "url", "DATABASE_URL", "REDIS_URL", "MYSQL_URL", "MONGO_URL":
		return p.URL(host, db, user, pass), nil
	case "user":
		return user, nil
	case "password":
		return pass, nil
	case "name", "database":
		return db, nil
	case "port":
		return strconv.Itoa(p.Port()), nil
	}
	return "", fmt.Errorf("unknown field %q (use url, user, password, name, host or port)", field)
}

// publicURL is where a service answers from outside: its first domain
// with its first path, https unless the domain turns it off.
func (e *Engine) publicURL(ctx context.Context, s store.Service, sp *spec.Service) (string, error) {
	ds := sp.Served()
	if len(ds) == 0 && sp.Kind == spec.KindStatic {
		ds = []spec.Domain{{Port: 80}} // a site with no domain answers at its platform address
	}
	if len(ds) == 0 {
		return "", fmt.Errorf("%s has no domain", s.Name)
	}
	d := ds[0]
	host := domainHost(d, s, e.PlatformDomain(ctx))
	if host == "" {
		return "", fmt.Errorf("%s answers only at its platform address, and no platform domain is set", s.Name)
	}
	scheme := "https://"
	if !d.TLS() {
		scheme = "http://"
	}
	p := ""
	if len(d.Paths) > 0 && d.Paths[0] != "/" {
		p = strings.TrimSuffix(d.Paths[0], "/")
	}
	return scheme + host + p, nil
}

func (r *resolver) expand(ctx context.Context, e *Engine, v string, depth int) (string, error) {
	var firstErr error
	out := refRe.ReplaceAllStringFunc(v, func(m string) string {
		ref := refRe.FindStringSubmatch(m)[1]
		s, err := r.lookup(ctx, e, ref, depth)
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("${{%s}}: %w", ref, err)
		}
		return s
	})
	return out, firstErr
}

// ResolveEnv returns env with every reference replaced. All broken
// references are reported together.
func (e *Engine) ResolveEnv(ctx context.Context, envID string, env map[string]string) (map[string]string, error) {
	if !hasRefs(env) {
		return env, nil
	}
	r, err := e.newResolver(ctx, envID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(env))
	var problems []string
	for _, k := range sortedKeys(env) {
		v, err := r.expand(ctx, e, env[k], 0)
		if err != nil {
			problems = append(problems, k+": "+err.Error())
		}
		out[k] = v
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("variables with broken references:\n  %s", strings.Join(problems, "\n  "))
	}
	return out, nil
}

// Refs lists the references in env and whether each resolves, without
// revealing any value.
func (e *Engine) Refs(ctx context.Context, envID string, env map[string]string) ([]Ref, error) {
	r, err := e.newResolver(ctx, envID)
	if err != nil {
		return nil, err
	}
	out := []Ref{}
	for _, k := range sortedKeys(env) {
		for _, m := range refRe.FindAllStringSubmatch(env[k], -1) {
			_, err := r.lookup(ctx, e, m[1], 0)
			ref := Ref{Var: k, Ref: m[1], OK: err == nil}
			if err != nil {
				ref.Err = err.Error()
			}
			out = append(out, ref)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Var < out[j].Var })
	return out, nil
}

func hasRefs(env map[string]string) bool {
	for _, v := range env {
		if strings.Contains(v, "${{") {
			return true
		}
	}
	return false
}

// resolved returns a copy of sp with references in variables, build
// arguments and build secrets replaced.
func (e *Engine) resolved(ctx context.Context, envID string, sp *spec.Service) (*spec.Service, error) {
	out := *sp
	var err error
	if out.Env, err = e.ResolveEnv(ctx, envID, sp.Env); err != nil {
		return nil, err
	}
	if sp.Build != nil {
		b := *sp.Build
		if b.Args, err = e.ResolveEnv(ctx, envID, b.Args); err != nil {
			return nil, fmt.Errorf("build arguments: %w", err)
		}
		if b.Secrets, err = e.ResolveEnv(ctx, envID, b.Secrets); err != nil {
			return nil, fmt.Errorf("build secrets: %w", err)
		}
		out.Build = &b
	}
	return &out, nil
}
