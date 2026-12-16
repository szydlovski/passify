package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageNames(t *testing.T) {
	for ref, want := range map[string]string{
		"nginx":                            "docker.io/library/nginx",
		"nginx:1.27":                       "docker.io/library/nginx",
		"acme/api@sha256:abc":              "docker.io/acme/api",
		"docker.io/library/nginx:1":        "docker.io/library/nginx",
		"ghcr.io/acme/api:sha-1":           "ghcr.io/acme/api",
		"registry.local:5000/api":          "registry.local:5000/api",
		"localhost/api:2":                  "localhost/api",
		"ghcr.io/acme/api:1@sha256:abcdef": "ghcr.io/acme/api",
	} {
		if got := ImageRepository(ref); got != want {
			t.Errorf("ImageRepository(%q) = %q, want %q", ref, got, want)
		}
	}
	for in, want := range map[string]string{"https://GHCR.io/": "ghcr.io", "index.docker.io": "docker.io", "r.example.com:5000": "r.example.com:5000", "a b": "", "": ""} {
		if got := RegistryHost(in); got != want {
			t.Errorf("RegistryHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRegistryLogins(t *testing.T) {
	e, st := testEngine(t, Config{})
	ctx := t.Context()
	denied := errors.New("pull access denied for ghcr.io/acme/api")
	if !e.keepLocal(ctx, "ghcr.io/acme/api:1", denied) {
		t.Error("without a login the local copy stays usable")
	}
	b, _ := json.Marshal([]Registry{{Host: "docker.io", Username: "me", Password: "hubpass"}, {Host: "ghcr.io", Username: "me", Password: "ghpass"}})
	if err := st.SetSetting(ctx, keyRegistries, b); err != nil {
		t.Fatal(err)
	}
	if u, p, ok := e.registryAuth(ctx, "ghcr.io/acme/api:1"); !ok || u != "me" || p != "ghpass" {
		t.Errorf("ghcr.io login: %s %v", u, ok)
	}
	if _, p, ok := e.registryAuth(ctx, "acme/api"); !ok || p != "hubpass" {
		t.Error("docker.io login not used for a short name")
	}
	if _, _, ok := e.registryAuth(ctx, "quay.io/acme/api"); ok {
		t.Error("a login for a registry nobody signed in to")
	}
	if e.keepLocal(ctx, "ghcr.io/acme/api:1", denied) || !e.keepLocal(ctx, "ghcr.io/acme/api:1", errors.New("dial tcp: i/o timeout")) {
		t.Error("a refused login must fail the deploy, an unreachable registry must not")
	}
	if e.keepLocal(WithMustPull(ctx), "nginx:1", errors.New("dial tcp: i/o timeout")) {
		t.Error("a CI deploy must fail when its image can't be pulled")
	}
	if rs, _ := e.Registries(ctx); len(rs) != 2 || rs[0].Password != "" {
		t.Errorf("Registries shows a password or misses a login: %d", len(rs))
	}

	// The docker command line gets them next to what it already had.
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "config.json"), []byte(`{"HttpHeaders":{"Authorization":"Bearer agent"},"credsStore":"desktop","auths":{"quay.io":{"auth":"eDp5"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env, done, err := e.withRegistries(ctx, []string{"DOCKER_HOST=tcp://x", "DOCKER_CONFIG=" + base})
	if err != nil {
		t.Fatal(err)
	}
	dir := dockerConfigDir(env)
	raw, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	var conf struct {
		HttpHeaders map[string]string
		Auths       map[string]struct{ Auth string }
		CredHelpers map[string]string
	}
	if json.Unmarshal(raw, &conf) != nil || conf.HttpHeaders["Authorization"] != "Bearer agent" || len(conf.Auths) != 3 ||
		conf.Auths["ghcr.io"].Auth == "" || conf.Auths["https://index.docker.io/v1/"].Auth == "" {
		t.Errorf("docker config keeps %d headers and %d logins", len(conf.HttpHeaders), len(conf.Auths))
	}
	if v, ok := conf.CredHelpers["ghcr.io"]; !ok || v != "" {
		t.Error("the credential store would hide the login")
	}
	done()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Error("the logins stay on disk after the command")
	}
	if had, err := e.RemoveRegistry(ctx, "ghcr.io"); !had || err != nil {
		t.Errorf("remove: %v %v", had, err)
	}
	if b, _ := st.Setting(ctx, keyRegistries); strings.Contains(string(b), "ghpass") {
		t.Error("the removed login is still stored")
	}
}
