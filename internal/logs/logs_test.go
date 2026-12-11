package logs

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	c := Config{}
	if err := c.Normalize(); err != nil || c.Store != VictoriaLogs || c.Retention != "30d" || !c.Managed() {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []Config{{Store: "elastic"}, {Store: Loki}, {Retention: "forever"}, {URL: "ftp://x"}} {
		if err := bad.Normalize(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	ext := Config{Store: Loki, URL: "https://logs.example.com/", Retention: "7d", User: "u", Password: "p"}
	if err := ext.Normalize(); err != nil || ext.URL != "https://logs.example.com" || ext.Retention != "" || ext.Managed() {
		t.Fatalf("%+v %v", ext, err)
	}
}

func TestVectorConfig(t *testing.T) {
	vl := VectorConfig(Config{Store: VictoriaLogs}, "http://victorialogs:9428")
	for _, want := range []string{`"http://victorialogs:9428/insert/elasticsearch/"`, "VL-Stream-Fields: service,container_name", `dev.passify.managed=true`} {
		if !strings.Contains(vl, want) {
			t.Errorf("victorialogs config lacks %q:\n%s", want, vl)
		}
	}
	loki := VectorConfig(Config{Store: Loki, User: "u", Password: `p"w`}, "https://loki.example.com")
	for _, want := range []string{"type: loki", `endpoint: "https://loki.example.com"`, `password: "p\"w"`, `service: "{{ service }}"`} {
		if !strings.Contains(loki, want) {
			t.Errorf("loki config lacks %q:\n%s", want, loki)
		}
	}
}
