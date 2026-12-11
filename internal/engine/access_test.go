package engine

import (
	"strings"
	"testing"
)

func TestReadAccess(t *testing.T) {
	in := `{"level":"info","logger":"http.log.access.passify_access","msg":"handled request","request":{"host":"web-pr-1-x.apps.dev:443","uri":"/"}}
not json
{"level":"info","logger":"tls","msg":"x"}
`
	var got []string
	readAccess(strings.NewReader(in), func(h string) { got = append(got, h) })
	if len(got) != 1 || got[0] != "web-pr-1-x.apps.dev" {
		t.Fatal(got)
	}
}
