package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"passify/internal/cli"
	"passify/internal/store"
)

// TestE2EPrivateRegistry deploys from a registry that wants a login: an
// image service, a stack that builds on a private base image, and the
// deploy of a new tag with a deploy token, as CI does it.
func TestE2EPrivateRegistry(t *testing.T) {
	d := start(t)
	const reg, name = "127.0.0.1:5055", "e2e-registry"
	_ = exec.Command("docker", "rm", "-f", name).Run()
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	hash, err := bcrypt.GenerateFromPassword([]byte("regpass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	pull(t, "registry:2")
	docker(t, "create", "--name", name, "-p", reg+":5000", "-e", "REGISTRY_AUTH=htpasswd", "-e", "REGISTRY_AUTH_HTPASSWD_REALM=e2e",
		"-e", "REGISTRY_AUTH_HTPASSWD_PATH=/htpasswd", "registry:2")
	pw := filepath.Join(t.TempDir(), "htpasswd")
	if err := os.WriteFile(pw, []byte("ci:"+string(hash)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	docker(t, "cp", pw, name+":/htpasswd")
	docker(t, "start", name)

	// Push as CI would, with a docker configuration of its own.
	conf := t.TempDir()
	push := func(tag, body string) {
		t.Helper()
		build := exec.Command("docker", "build", "-q", "-t", reg+"/app:"+tag, "-")
		build.Stdin = strings.NewReader("FROM nginx:alpine\nRUN echo " + body + " > /usr/share/nginx/html/index.html\n")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		docker(t, "--config", conf, "push", "-q", reg+"/app:"+tag)
		docker(t, "rmi", "-f", reg+"/app:"+tag)
	}
	ready := false
	for range 40 {
		login := exec.Command("docker", "--config", conf, "login", "-u", "ci", "--password-stdin", reg)
		login.Stdin = strings.NewReader("regpass")
		if ready = login.Run() == nil; ready {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !ready {
		t.Fatal("the registry never took the login")
	}
	push("1", "version-one")
	push("2", "version-two")

	d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil)
	var app created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "app", "deploy": true,
		"spec": map[string]any{"kind": "app", "image": reg + "/app:1", "domains": []map[string]any{{"host": "app.e2e.localhost", "port": 80, "https": false}}}}, &app)
	d.wait(app.Operation, "failed") // no login yet
	if code := d.call("PUT", "/api/v1/registries/"+reg, map[string]any{"username": "ci", "password": "wrong"}, nil); code != 422 {
		t.Fatalf("a wrong password was saved: %d", code)
	}
	if code := d.call("PUT", "/api/v1/registries/"+reg, map[string]any{"username": "ci", "password": "regpass"}, nil); code != 200 {
		t.Fatalf("save the login: %d", code)
	}
	var op store.Operation
	d.call("POST", "/api/v1/services/"+app.Service.ID+"/deploy", nil, &op)
	d.wait(op, "succeeded")
	eventually(t, "app.e2e.localhost", 200, "version-one")

	// CI: a token for this service, and passify deploy --image.
	var tok struct {
		Token string `json:"token"`
	}
	d.call("POST", "/api/v1/deploy-tokens", map[string]any{"name": "CI", "services": []string{"e2e.production.app"}}, &tok)
	t.Setenv("PASSIFY_SERVER", d.url)
	t.Setenv("PASSIFY_TOKEN", tok.Token)
	passify := func(args ...string) (int, string) {
		var out bytes.Buffer
		code := cli.Main(args, strings.NewReader(""), &out, &out)
		return code, out.String()
	}
	if code, out := passify("deploy", "e2e.production.app", "--image", reg+"/app:2"); code != 0 {
		t.Fatalf("deploy with the token: %d %s", code, out)
	}
	eventually(t, "app.e2e.localhost", 200, "version-two")
	if code, _ := passify("deploy", "e2e.production.app", "--image", reg+"/app:3"); code == 0 {
		t.Error("deploying a tag that doesn't exist succeeded")
	}
	eventually(t, "app.e2e.localhost", 200, "version-two") // still serving
	// The server has tag 1, but the registry can't vouch for it any more.
	docker(t, "stop", name)
	if code, _ := passify("deploy", "e2e.production.app", "--image", reg+"/app:1"); code == 0 {
		t.Error("a CI deploy ran the server's old copy of the image")
	}
	docker(t, "start", name)
	if code, _ := passify("logs", "e2e.production.app"); code == 0 {
		t.Error("the deploy token reads logs")
	}

	// A stack that builds on a private base image and runs another.
	docker(t, "rmi", "-f", reg+"/app:1")
	var st created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "stack", "deploy": true,
		"spec": map[string]any{"kind": "compose", "compose": map[string]any{"inline": "services:\n  built:\n    build:\n      context: .\n      dockerfile_inline: |\n        FROM " + reg + "/app:1\n        LABEL x=y\n  plain:\n    image: " + reg + "/app:1\n"}}}, &st)
	d.wait(st.Operation, "succeeded")
	for _, id := range []string{st.Service.ID, app.Service.ID} {
		d.call("DELETE", "/api/v1/services/"+id+"?purge=1", nil, &op)
		d.wait(op, "succeeded")
	}
}
