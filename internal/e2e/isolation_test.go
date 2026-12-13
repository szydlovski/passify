package e2e

import (
	"os/exec"
	"strings"
	"testing"

	"passify/internal/engine"
)

// reaches runs wget from inside one service's container to a host and
// reports whether it got an answer.
func reaches(t *testing.T, fromService, host string) bool {
	t.Helper()
	id := strings.Fields(docker(t, "ps", "-q", "--filter", "label="+engine.LabelService+"="+fromService))
	if len(id) == 0 {
		t.Fatalf("no running container for %s", fromService)
	}
	out, err := dockerTry("exec", id[0], "wget", "-q", "-T", "3", "-O", "-", "http://"+host+"/")
	return err == nil && out != ""
}

// containerIPs lists every address a service's container has.
func containerIPs(t *testing.T, service string) []string {
	t.Helper()
	id := strings.Fields(docker(t, "ps", "-q", "--filter", "label="+engine.LabelService+"="+service))
	if len(id) == 0 {
		t.Fatalf("no running container for %s", service)
	}
	return strings.Fields(docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", id[0]))
}

// TestE2ERoutedAppsAreIsolated: apps that domains route to, in different
// environments, can't reach each other directly; the proxy still reaches
// both (and a compose stack's routed service).
func TestE2ERoutedAppsAreIsolated(t *testing.T) {
	d := start(t)
	if code := d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil); code != 201 {
		t.Fatalf("create project: %d", code)
	}
	if code := d.call("POST", "/api/v1/projects/e2e/environments", map[string]any{"name": "other"}, nil); code/100 != 2 {
		t.Fatalf("create environment: %d", code)
	}
	app := func(env, name, host string) created {
		var c created
		d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "environment": env, "name": name, "deploy": true,
			"spec": map[string]any{"kind": "app", "image": "nginx:alpine",
				"domains": []map[string]any{{"host": host, "port": 80, "https": false}}}}, &c)
		d.wait(c.Operation, "succeeded")
		return c
	}
	a := app("production", "web", "a.e2e.localhost")
	b := app("other", "web", "b.e2e.localhost")
	var stack created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "environment": "other", "name": "stack", "deploy": true,
		"spec": map[string]any{"kind": "compose",
			"compose": map[string]any{"inline": "services:\n  front:\n    image: nginx:alpine\n"},
			"domains": []map[string]any{{"host": "c.e2e.localhost", "port": 80, "target": "front", "https": false}}}}, &stack)
	d.wait(stack.Operation, "succeeded")
	for _, h := range []string{"a.e2e.localhost", "b.e2e.localhost", "c.e2e.localhost"} {
		eventually(t, h, 200, "nginx")
	}

	// Production's app can't reach the other environment's app at any of
	// its addresses, and the other way round.
	for _, ip := range containerIPs(t, b.Service.ID) {
		if reaches(t, a.Service.ID, ip) {
			t.Errorf("an app in production reached an app in another environment at %s", ip)
		}
	}
	for _, ip := range containerIPs(t, a.Service.ID) {
		if reaches(t, b.Service.ID, ip) {
			t.Errorf("an app in another environment reached production's app at %s", ip)
		}
	}
	// Nor the compose stack's routed service, by the name the proxy uses.
	alias := strings.ReplaceAll(stack.Service.ID, "_", "-") + "-front"
	if reaches(t, a.Service.ID, alias) {
		t.Errorf("an app in production reached another environment's compose service as %s", alias)
	}
	// Inside one environment, services still reach each other by name.
	if !reaches(t, b.Service.ID, "stack") && !reaches(t, b.Service.ID, "stack-front") {
		t.Error("an app no longer reaches the compose stack of its own environment")
	}
}

func dockerTry(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
