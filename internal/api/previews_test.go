package api

import (
	"testing"

	"golang.org/x/crypto/bcrypt"

	"passify/internal/spec"
	"passify/internal/store"
)

func TestLooksSecret(t *testing.T) {
	secret := map[string]string{
		"STRIPE_SECRET_KEY": "sk_live_x", "GITHUB_TOKEN": "ghp_x", "SMTP_PASSWORD": "x", "API_KEY": "x",
		"AWS_ACCESS_KEY_ID": "AKIA", "SENTRY_DSN": "https://k@o1.ingest.sentry.io/1", "JWT_SIGNING": "x",
		"DATABASE_URL": "postgres://app:hunter2@db:5432/app", "SESSION_COOKIE_SALT": "x", "KEY": "x",
	}
	for k, v := range secret {
		if !looksSecret(k, v) {
			t.Errorf("%s should look secret", k)
		}
	}
	plain := map[string]string{
		"NODE_ENV": "production", "PORT": "3000", "PUBLIC_URL": "https://example.com", "LOG_LEVEL": "info",
		"DATABASE_URL": "${{db.url}}", "API_TOKEN": "${{env.API_TOKEN}}", "REDIS_HOST": "redis://cache:6379", "EMPTY_SECRET": "",
	}
	for k, v := range plain {
		if looksSecret(k, v) {
			t.Errorf("%s=%s should not look secret", k, v)
		}
	}
}

func TestPreviewSpecKeepsCodeAwayFromHostAndSecrets(t *testing.T) {
	base := store.Service{Name: "web", Spec: &spec.Service{
		Kind: spec.KindApp, Image: "x",
		Env:     map[string]string{"STRIPE_SECRET_KEY": "sk_live_1", "NODE_ENV": "production", "DATABASE_URL": "${{db.url}}", "SMTP_PASSWORD": "p"},
		Build:   &spec.Build{Args: map[string]string{"NPM_TOKEN": "npm_x", "MODE": "prod"}, Secrets: map[string]string{"GH": "x"}},
		Volumes: []spec.Volume{{Source: "/var/run/docker.sock", Target: "/var/run/docker.sock"}, {Name: "data", Target: "/data"}},
	}}
	pv := &store.Preview{Number: 7, Branch: "feat"}
	sp := previewSpec(base, nil, pv, nil, true, map[string]string{"SMTP_PASSWORD": "preview-pw"})
	if len(sp.Volumes) != 1 || sp.Volumes[0].Name != "data" {
		t.Errorf("a preview must not get host mounts: %+v", sp.Volumes)
	}
	if _, ok := sp.Env["STRIPE_SECRET_KEY"]; ok {
		t.Error("a production secret reached the preview")
	}
	if sp.Env["SMTP_PASSWORD"] != "preview-pw" {
		t.Errorf("an override should fill a secret left out, got %q", sp.Env["SMTP_PASSWORD"])
	}
	if sp.Env["NODE_ENV"] != "production" || sp.Env["DATABASE_URL"] != "${{db.url}}" {
		t.Errorf("plain values and references are copied: %+v", sp.Env)
	}
	if _, ok := sp.Build.Args["NPM_TOKEN"]; ok || sp.Build.Secrets != nil || sp.Build.Args["MODE"] != "prod" {
		t.Errorf("build: %+v", sp.Build)
	}
	if base.Spec.Env["STRIPE_SECRET_KEY"] != "sk_live_1" || len(base.Spec.Volumes) != 2 {
		t.Error("the base spec was changed")
	}
	// "copy" keeps everything but still never the host mounts.
	sp = previewSpec(base, nil, pv, nil, false, nil)
	if sp.Env["STRIPE_SECRET_KEY"] != "sk_live_1" || len(sp.Volumes) != 1 {
		t.Errorf("copy: env %+v volumes %+v", sp.Env, sp.Volumes)
	}
	stack := store.Service{Name: "st", Spec: &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Path: "c.yml", Host: true}}}
	if sp := previewSpec(stack, nil, pv, nil, true, nil); sp.Compose.Host {
		t.Error("a preview kept compose host access")
	}
	// A plain clone of an environment (no preview) is the operator's own copy.
	sp = previewSpec(base, nil, nil, nil, false, nil)
	if len(sp.Volumes) != 2 {
		t.Error("an environment clone keeps host mounts")
	}
}

func TestPreviewPassword(t *testing.T) {
	h, _ := bcrypt.GenerateFromPassword([]byte("correct horse"), bcrypt.MinCost)
	c := PreviewSettings{PasswordHash: string(h)}
	if !c.passwordOK("correct horse") || c.passwordOK("wrong") || c.passwordOK("") {
		t.Fatal("hashed password check")
	}
	legacy := PreviewSettings{Password: "plain-old-pw"}
	if !legacy.passwordOK("plain-old-pw") || legacy.passwordOK("x") {
		t.Fatal("legacy plain password check")
	}
	if (PreviewSettings{}).passwordOK("") {
		t.Fatal("no password set must refuse")
	}
}

// A copy of an environment never shares what its base took over: two
// databases on one volume would destroy it.
func TestCopiesGetTheirOwnVolumes(t *testing.T) {
	db := store.Service{Name: "db", Spec: &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: "postgres", Version: "17"},
		Networks: []string{"old-net"}, Volumes: []spec.Volume{{External: "Old_PG", Target: "/var/lib/postgresql/data"}}}}
	for _, pv := range []*store.Preview{nil, {Number: 7}} {
		sp := previewSpec(db, nil, pv, nil, false, nil)
		if len(sp.Volumes) != 1 || sp.Volumes[0].External != "" || sp.Volumes[0].Name != "data" || sp.Networks != nil {
			t.Errorf("preview %v: volumes %+v networks %v", pv != nil, sp.Volumes, sp.Networks)
		}
	}
	stack := store.Service{Name: "st", Spec: &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Path: "c.yml", Project: "old-ab12"}}}
	if sp := previewSpec(stack, nil, nil, nil, false, nil); sp.Compose.Project != "" {
		t.Error("a copy kept the base's compose project: it would replace its containers")
	}
	if db.Spec.Volumes[0].External != "Old_PG" || stack.Spec.Compose.Project != "old-ab12" {
		t.Error("the base spec was changed")
	}
}
