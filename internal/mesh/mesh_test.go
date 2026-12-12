package mesh

import (
	"net/http"
	"testing"
)

func TestAddresses(t *testing.T) {
	if got := NodeAddr(0).String(); got != "10.209.0.1" {
		t.Errorf("main = %s", got)
	}
	if got := NodePrefix(3).String(); got != "10.209.3.0/24" {
		t.Errorf("prefix = %s", got)
	}
	if got := ServiceAddr(2, 17).String(); got != "10.209.2.17" {
		t.Errorf("service = %s", got)
	}
	if !Prefix.Contains(ServiceAddr(249, 254)) {
		t.Error("last address outside the mesh")
	}
}

func TestCheckEndpoint(t *testing.T) {
	for _, ok := range []string{"", "203.0.113.7:51820", "[2001:db8::1]:40000", "vps.example.com:443"} {
		if err := CheckEndpoint(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"203.0.113.7", "2001:db8::1:51820", ":51820", "host:0", "host:70000", "host:x"} {
		if CheckEndpoint(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAuthorized(t *testing.T) {
	r, _ := http.NewRequest("GET", "/", nil)
	if Authorized(r, "") {
		t.Error("empty key must never authorize")
	}
	r.Header.Set("Authorization", "Bearer pfc_x")
	if !Authorized(r, "pfc_x") || Authorized(r, "pfc_y") {
		t.Error("key check")
	}
}
