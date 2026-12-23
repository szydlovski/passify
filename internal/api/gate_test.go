package api

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"testing"
)

// Going back to a revision from before the domain was protected keeps the
// protection.
func TestRollbackKeepsProtection(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, nil)
	var sv struct{ Spec map[string]any }
	f.want(200, "GET", "/api/v1/services/"+id, nil, &sv)
	sv.Spec["image"] = "nginx:broken"
	sv.Spec["domains"].([]any)[0].(map[string]any)["access"] = "password"
	var put struct{ Operation struct{ ID string } }
	f.want(200, "PUT", "/api/v1/services/"+id+"/spec?deploy=1", map[string]any{"spec": sv.Spec, "revision": 1}, &put)
	if op := f.waitOp(put.Operation.ID); op.State != "succeeded" {
		t.Fatal(op.Error)
	}
	var op struct{ ID string }
	f.want(202, "POST", "/api/v1/services/"+id+"/rollback", map[string]any{"revision": 1}, &op)
	if op := f.waitOp(op.ID); op.State != "succeeded" {
		t.Fatal(op.Error)
	}
	f.want(200, "GET", "/api/v1/services/"+id, nil, &sv)
	if sv.Spec["image"] != "nginx:alpine" {
		t.Errorf("not rolled back: %v", sv.Spec["image"])
	}
	for h, r := range routesOf(t, f) {
		if r.Guard == nil || r.Guard.Mode != "password" {
			t.Errorf("%s is open after the rollback", h)
		}
	}
}

// The generated address gets one check for all its routes: the strictest.
func TestOneCheckPerHost(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"access": "password"},
		map[string]any{"port": 9000, "paths": []string{"/admin"}, "access": "signin", "allow": []string{"10.0.0.0/8"}})
	rs, err := f.eng.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Host == generatedHost && r.ServiceID == id && (r.Guard.Mode != "signin" || len(r.Guard.Allow) != 1) {
			t.Errorf("%v: %+v", r.Paths, r.Guard)
		}
	}
	g, ok := f.s.accessGate(generatedHost, id)
	if !ok || g.mode != "signin" || !g.limited {
		t.Errorf("%+v", g)
	}
}

// Addresses set for the generated host come on top of the password it
// inherits.
func TestAllowOnTheGeneratedAddressKeepsThePassword(t *testing.T) {
	f := fullServer(t)
	protectedApp(t, f, map[string]any{"access": "password"}, map[string]any{"port": 80, "allow": []string{"10.0.0.0/8"}})
	if g := routesOf(t, f)[generatedHost].Guard; g == nil || g.Mode != "password" || len(g.Allow) != 1 {
		t.Errorf("%+v", g)
	}
}

func TestLocalPathTricks(t *testing.T) {
	for p, want := range map[string]bool{"/": true, "/a?b=c#d": true, "//evil.example": false, "/\\evil.example": false,
		"/\t/evil.example": false, "/\n/evil.example": false, "/\x7f": false, "https://evil.example": false, "": false} {
		if localPath(p) != want {
			t.Errorf("%q: %v", p, !want)
		}
	}
}

// Many guesses at once are slowed down like the same guesses in a row, and
// the right password for one service doesn't clear them for another.
func TestParallelGuesses(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"access": "password"})
	f.want(200, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": "letmein123"}, nil)
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := map[int]int{}
	for i := range 40 {
		wg.Go(func() {
			res := f.visit(visit{host: "web.acme.dev", path: accessPath + "/" + id + "/auth", ip: "203.0.113.9", form: url.Values{"password": {fmt.Sprint("guess", i)}}})
			mu.Lock()
			got[res.StatusCode]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if got[401] > 6 || got[429] < 34 {
		t.Errorf("%v", got)
	}
}

// Only real names are under a wildcard: the sign-in page redirects there.
func TestWildcardGateWantsAName(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"host": "*.acme.dev", "access": "signin"})
	routesOf(t, f)
	for h, want := range map[string]bool{"shop.acme.dev": true, "16909060/.acme.dev": false, "evil。com/.acme.dev": false, "a@b.acme.dev": false, ".acme.dev": false} {
		if _, ok := f.s.accessGate(h, id); ok != want {
			t.Errorf("%q: %v", h, ok)
		}
	}
}

// An agent that saw the alert settings redacted can send them back.
func TestHiddenAlertAddressesAreKept(t *testing.T) {
	f := fullServer(t)
	f.want(200, "PUT", "/api/v1/system/alerts", map[string]any{"webhookUrl": "https://hooks.example.com/a", "discordUrl": "https://discord.com/api/webhooks/1/b"}, nil)
	f.want(200, "PUT", "/api/v1/system/alerts", map[string]any{"webhookUrl": "<hidden>", "discordUrl": "<hidden>", "serverOffline": true}, nil)
	c, err := f.s.alerts.Config(context.Background())
	if err != nil || c.WebhookURL != "https://hooks.example.com/a" || c.DiscordURL != "https://discord.com/api/webhooks/1/b" || !c.ServerOffline {
		t.Errorf("%v %+v", err, c)
	}
}
