package engine

import (
	"strings"
	"testing"
	"time"

	"passify/internal/traffic"
)

func TestReadAccess(t *testing.T) {
	in := `{"level":"info","ts":1765530000.25,"logger":"http.log.access.passify_access","msg":"handled request","request":{"remote_ip":"172.18.0.1","remote_port":"51000","client_ip":"203.0.113.9","proto":"HTTP/2.0","method":"GET","host":"Web-pr-1-x.apps.dev:443","uri":"/users/7?tab=1","headers":{"User-Agent":["Mozilla/5.0 Firefox/140.0"],"Referer":["https://example.org/"]}},"bytes_read":0,"duration":0.0125,"size":5120,"status":404}
{"level":"info","ts":1797052644.6,"logger":"http.log.access.passify_access","msg":"handled request","request":{"client_ip":"172.18.0.1","method":"GET","host":"web.localhost","uri":"/"},"duration":0.00002,"size":0,"status":308,"resp_headers":{"Server":["Caddy"],"Location":["https://web.localhost/"]}}
not json
{"level":"info","logger":"tls","msg":"x"}
`
	var got []traffic.Event
	readAccess(strings.NewReader(in), func(ev traffic.Event) { got = append(got, ev) })
	if len(got) != 1 {
		t.Fatal(got)
	}
	ev := got[0]
	if ev.Host != "web-pr-1-x.apps.dev" || ev.Path != "/users/7" || ev.Status != 404 || ev.Bytes != 5120 || ev.ClientIP != "203.0.113.9" ||
		ev.Duration != 12500*time.Microsecond || ev.Agent != "Mozilla/5.0 Firefox/140.0" || ev.Referer != "https://example.org/" ||
		ev.Method != "GET" || ev.Time.Unix() != 1765530000 {
		t.Fatalf("%+v", ev)
	}
}
