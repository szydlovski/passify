package spec

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func redirect(host, to string) Domain {
	return Domain{Host: host, DomainOptions: DomainOptions{Redirect: &Redirect{To: to}}}
}

func guarded(host, access string, allow ...string) Domain {
	return Domain{Host: host, Port: 80, DomainOptions: DomainOptions{Access: access, Allow: allow}}
}

func TestDomainOptionsValidate(t *testing.T) {
	open := func(host string) Domain { return Domain{Host: host, Port: 80} }
	with := func(o DomainOptions) Domain { return Domain{Host: "a.dev", Port: 80, DomainOptions: o} }
	for _, c := range []struct {
		name string
		ds   []Domain
		err  string
	}{
		{"redirect needs no port", []Domain{open("a.dev"), redirect("www.a.dev", "a.dev")}, ""},
		{"redirect with a scheme", []Domain{redirect("www.a.dev", "https://A.dev/")}, ""},
		{"redirect to plain http and a port", []Domain{redirect("www.a.dev", "http://a.dev:8080")}, ""},
		{"redirect nowhere", []Domain{redirect("a.dev", "")}, "redirect.to is required"},
		{"redirect to itself", []Domain{redirect("a.dev", "A.dev")}, "can't redirect to itself"},
		{"redirect to itself over http", []Domain{redirect("a.dev", "http://a.dev")}, "can't redirect to itself"},
		{"wildcard onto a host it covers", []Domain{redirect("*.a.dev", "www.a.dev")}, "can't redirect to itself"},
		{"wildcard to its parent", []Domain{redirect("*.a.dev", "a.dev")}, ""},
		{"redirect with a path", []Domain{redirect("a.dev", "b.dev/x")}, "must be a host name"},
		{"redirect with a placeholder", []Domain{redirect("a.dev", "{env.X}")}, "must be a host name"},
		{"redirect from the platform address", []Domain{redirect("", "b.dev")}, "needs a host"},
		{"circle of two", []Domain{redirect("a.dev", "b.dev"), redirect("b.dev", "a.dev")}, "in a circle"},
		{"circle of three", []Domain{redirect("a.dev", "b.dev"), redirect("b.dev", "c.dev"), redirect("c.dev", "a.dev")}, "in a circle"},
		{"circle through a wildcard", []Domain{redirect("a.dev", "x.b.dev"), redirect("*.b.dev", "a.dev")}, "in a circle"},
		{"into a circle", []Domain{redirect("a.dev", "b.dev"), redirect("b.dev", "c.dev"), redirect("c.dev", "b.dev")}, "in a circle"},
		{"chain that ends", []Domain{redirect("a.dev", "b.dev"), redirect("b.dev", "c.dev"), open("c.dev")}, ""},
		{"protected redirect", []Domain{{Host: "a.dev", DomainOptions: DomainOptions{Redirect: &Redirect{To: "b.dev"}, Access: "password"}}}, "takes no access"},

		{"password", []Domain{guarded("a.dev", "password")}, ""},
		{"addresses", []Domain{guarded("a.dev", "", "203.0.113.7", "10.0.0.0/8", "2001:db8::/32")}, ""},
		{"unknown access", []Domain{guarded("a.dev", "secret")}, "access must be"},
		{"bad address", []Domain{guarded("a.dev", "", "office")}, "not an address"},
		{"open on a public domain", []Domain{with(DomainOptions{Open: []string{"/x"}})}, "protected domain"},
		{"open everything", []Domain{with(DomainOptions{Access: "password", Open: []string{"/"}})}, "must be a path"},
		{"open with dots", []Domain{with(DomainOptions{Access: "password", Open: []string{"/a/../b"}})}, "must be a path"},
		{"one host, two protections", []Domain{guarded("a.dev", "password"), {Host: "a.dev", Paths: []string{"/api"}, Port: 80}}, "same access"},
		{"two hosts, two protections", []Domain{guarded("a.dev", "password"), open("b.dev")}, ""},

		{"headers", []Domain{with(DomainOptions{Headers: map[string]string{"X-Robots-Tag": "noindex"}, StrictHTTPS: true})}, ""},
		{"header with a line break", []Domain{with(DomainOptions{Headers: map[string]string{"X-A": "a\r\nSet-Cookie: b"}})}, "one line"},
		{"header Passify needs", []Domain{with(DomainOptions{Headers: map[string]string{"Set-Cookie": "a=b"}})}, "can't be set"},
		{"strict https over http", []Domain{{Host: "a.dev", Port: 80, HTTPS: new(bool), DomainOptions: DomainOptions{StrictHTTPS: true}}}, "needs https"},

		{"uptime", []Domain{with(DomainOptions{Uptime: &Uptime{Path: "/health", Status: 204}})}, ""},
		{"uptime status", []Domain{with(DomainOptions{Uptime: &Uptime{Status: 9}})}, "status must be"},
		{"uptime path", []Domain{with(DomainOptions{Uptime: &Uptime{Path: "health"}})}, "must start with /"},
	} {
		s := &Service{Kind: KindApp, Image: "x", Domains: c.ds}
		s.Normalize("web")
		err := s.Validate()
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: %v, want %q", c.name, err, c.err)
		}
	}
}

// A redirect needs no port, whatever the kind of service, and never counts
// as an address of the service.
func TestRedirectsAreNotServed(t *testing.T) {
	for _, s := range []*Service{
		{Kind: KindStatic, Git: &Git{Repo: "o/site"}, Static: &Static{}},
		{Kind: KindBucket},
		{Kind: KindCompose, Git: &Git{Repo: "o/x"}, Compose: &Compose{Path: "compose.yml"}},
	} {
		s.Domains = []Domain{redirect("www.a.dev", "a.dev")}
		s.Normalize("files")
		if err := s.Validate(); err != nil {
			t.Errorf("%s: %v", s.Kind, err)
		}
		if s.Domains[0].Port != 0 || len(s.Served()) != 0 {
			t.Errorf("%s: %+v", s.Kind, s.Domains)
		}
	}
}

// A spec from before these options reads and writes the same.
func TestOldDomainsUnchanged(t *testing.T) {
	const old = `{"host":"a.dev","paths":["/api"],"port":80,"https":false,"proxied":true}`
	var d Domain
	if err := json.Unmarshal([]byte(old), &d); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(d); string(b) != old {
		t.Fatalf("%s", b)
	}
	if d.Guard() != nil || !d.Serves() {
		t.Fatal("an old domain is open and serves")
	}
}

func TestStrictestGuard(t *testing.T) {
	pw := &Guard{Mode: "password", Allow: []string{"10.0.0.0/8", "1.1.1.1"}, Open: []string{"/hook", "/x"}}
	in := &Guard{Mode: "signin", Open: []string{"/hook"}}
	want := &Guard{Mode: "signin", Allow: pw.Allow, Open: []string{"/hook"}}
	if g := pw.Stricter(in); !reflect.DeepEqual(g, want) {
		t.Errorf("%+v", g)
	}
	if g := in.Stricter(pw); !reflect.DeepEqual(g, want) {
		t.Errorf("the other way round: %+v", g)
	}
	var none *Guard
	if none.Stricter(pw) != pw || pw.Stricter(none) != pw {
		t.Error("no guard")
	}
	if g := pw.Stricter(&Guard{Allow: []string{"2.2.2.2"}}); g.Mode != "password" || len(g.Allow) != 1 || g.Allow[0] != nobody {
		t.Errorf("lists with nothing in common let nobody in: %+v", g)
	}
	ds := MergeDomains([]Domain{{Host: "x", Port: 80}, guarded("x", "password")})
	if len(ds) != 1 || ds[0].Access != "password" {
		t.Errorf("merged hosts keep the protection: %+v", ds)
	}
	s := &Service{Domains: []Domain{{Port: 80}, {Host: "a.dev", Port: 80}, guarded("b.dev", "password")}}
	if g := s.StrictestGuard(); g == nil || g.Mode != "password" {
		t.Errorf("%+v", g)
	}
}

// Turning on a check with nothing else set is a change, not an empty one.
func TestUptimeAloneIsAChange(t *testing.T) {
	mk := func(u *Uptime) *Service {
		s := &Service{Kind: KindApp, Image: "nginx", Domains: []Domain{{Host: "acme.dev", Paths: []string{"/api"}, Port: 80, DomainOptions: DomainOptions{Uptime: u}}}}
		s.Normalize("web")
		return s
	}
	p := Diff(mk(nil), mk(&Uptime{}))
	if len(p.Changes) != 1 || p.Changes[0].Path != "domains[0].uptime.path" || p.Changes[0].To != "/api" || p.Effect != "routes" {
		t.Errorf("%+v", p)
	}
}

// A protected host is HTTPS as a whole or not at all: its password must not
// travel in the clear.
func TestProtectedHostsShareHTTPS(t *testing.T) {
	no := false
	s := func(access string) *Service {
		return &Service{Kind: KindApp, Image: "x", Domains: []Domain{
			{Host: "a.example.com", Port: 80, DomainOptions: DomainOptions{Access: access}},
			{Host: "a.example.com", Port: 80, Paths: []string{"/hook"}, HTTPS: &no, DomainOptions: DomainOptions{Access: access}}}}
	}
	if err := s("").Validate(); err != nil {
		t.Errorf("open: %v", err)
	}
	if err := s(AccessPassword).Validate(); err == nil {
		t.Error("accepted")
	}
}
