package stack

import (
	"encoding/json"
	"reflect"
	"testing"

	"passify/internal/spec"
)

const optioned = `{"image":"nginx","domains":[
 {"host":"acme.dev","port":80,"access":"password","allow":["203.0.113.0/24"],"open":["/api/webhooks"],"headers":{"X-Robots-Tag":"noindex"},"strictHttps":true,"uptime":{"path":"/health"}},
 {"host":"www.acme.dev","redirect":{"to":"acme.dev","permanent":true}}]}`

// Domain options come from the file, survive an export, and a preview
// keeps the protection but neither the redirects nor the uptime checks.
func TestDomainOptionsInTheFile(t *testing.T) {
	sp, _, err := Overlay(nil, json.RawMessage(optioned), Source{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sp.Normalize("web")
	if err := sp.Validate(); err != nil {
		t.Fatal(err)
	}
	d := sp.Domains[0]
	if d.Access != spec.AccessPassword || !d.StrictHTTPS || d.Uptime.Path != "/health" || d.Headers["X-Robots-Tag"] != "noindex" ||
		d.Open[0] != "/api/webhooks" || d.Allow[0] != "203.0.113.0/24" || !sp.Domains[1].Redirect.Permanent || sp.Domains[1].Port != 0 {
		t.Fatalf("%+v", sp.Domains)
	}
	b, err := json.Marshal(sp)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := Overlay(sp, json.RawMessage(optioned), Source{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Normalize("web"); !reflect.DeepEqual(again.Domains, sp.Domains) {
		t.Errorf("a second push changes %s", b)
	}

	pv, _, err := Overlay(nil, json.RawMessage(optioned), Source{}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.Domains) != 1 || pv.Domains[0].Access != spec.AccessPassword || pv.Domains[0].Uptime != nil {
		t.Errorf("preview %+v", pv.Domains)
	}
}

// A password has no place in the file, and a misspelled option would leave
// the domain open: both are refused, not ignored.
func TestNoPasswordInTheFile(t *testing.T) {
	for _, bad := range []string{`"access":"password","password":"sesame"`, `"acces":"password"`} {
		if _, err := Parse([]byte(`{"services":{"web":{"image":"nginx","domains":[{"host":"acme.dev","port":80,` + bad + `}]}}}`)); err == nil {
			t.Errorf("%s in the file went through", bad)
		}
	}
}
