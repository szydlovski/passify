package api

import (
	"context"
	"testing"

	"passify/internal/store"
)

func TestFileManagedEnvironmentIsLocked(t *testing.T) {
	s, _ := varsServer(t)
	ctx := context.Background()
	_, env, _ := s.environment(ctx, "shop", "production")
	put := func(id, body string) (int, map[string]any) {
		return call(t, s, func(s *Server) handler { return s.putSpec }, "PUT", "/", body, map[string]string{"id": id})
	}
	web, _ := s.loadService(ctx, "shop.production.web")
	spec := `{"revision":0,"spec":{"kind":"app","image":"nginx:2","env":{"STRIPE_KEY":"${{env.STRIPE_KEY}}","LOCAL":"<hidden>"}}}`

	// Not following a file: edits go through.
	if err := s.checkServiceLock(ctx, web, "change its settings", false); err != nil {
		t.Fatalf("unlinked edit: %v", err)
	}

	// Linked, never applied: everything in the environment is locked.
	if err := s.st.SetStack(ctx, env.ID, &store.Stack{Repo: "acme/shop", Branch: "main", Auto: true}); err != nil {
		t.Fatal(err)
	}
	code, out := put("shop.production.web", spec)
	if code != 409 || out["error"].(map[string]any)["code"] != fileLockCode {
		t.Fatalf("linked edit: %d %v", code, out)
	}
	if code, out := call(t, s, func(s *Server) handler { return s.createService }, "POST", "/",
		`{"project":"shop","environment":"production","name":"worker","spec":{"kind":"app","image":"busybox"}}`, nil); code != 409 || out["error"].(map[string]any)["code"] != fileLockCode {
		t.Fatalf("create in a managed environment: %d %v", code, out)
	}
	if code, out := call(t, s, func(s *Server) handler { return s.renameService }, "POST", "/", `{"name":"site"}`,
		map[string]string{"id": "shop.production.web"}); code != 409 || out["error"].(map[string]any)["code"] != fileLockCode {
		t.Fatalf("rename: %d %v", code, out)
	}
	if err := s.checkServiceLock(ctx, web, "delete it", true); err == nil {
		t.Fatal("delete before the first apply should be refused")
	}

	// Applied: web isn't in the file, so it may only be deleted.
	if err := s.st.SetStack(ctx, env.ID, &store.Stack{Repo: "acme/shop", Branch: "main", Auto: true,
		SyncedAt: "2026-12-13T08:00:00Z", Managed: map[string][]string{"api": {"image"}}}); err != nil {
		t.Fatal(err)
	}
	if code, out := put("shop.production.web", spec); code != 409 {
		t.Fatalf("leftover edit: %d %v", code, out)
	}
	if err := s.checkServiceLock(ctx, web, "delete it", true); err != nil {
		t.Fatalf("deleting a leftover: %v", err)
	}
	web.Name = "api" // as if the file named it
	if err := s.checkServiceLock(ctx, web, "delete it", true); err == nil {
		t.Fatal("deleting a service the file names should be refused")
	}

	// Project variables still change.
	if code, out := call(t, s, func(s *Server) handler { return s.putEnvVars }, "PUT", "/", `{"vars":{"STRIPE_KEY":"sk_test_1"}}`,
		map[string]string{"ref": "shop", "env": "production"}); code != 200 {
		t.Fatalf("project variables: %d %v", code, out)
	}

	// Other environments aren't affected.
	_, dev, _ := s.environment(ctx, "shop", "development")
	if err := s.checkEnvLock(ctx, dev.ID, "shop.development"); err != nil {
		t.Fatalf("development: %v", err)
	}

	// A file applied inline (no repository) doesn't lock.
	if err := s.st.SetStack(ctx, env.ID, &store.Stack{SyncedAt: "2026-12-13T08:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := s.checkServiceLock(ctx, web, "change its settings", false); err != nil {
		t.Fatalf("inline stack edit: %v", err)
	}

	// Unlinked: edits go through again.
	if code, out := call(t, s, func(s *Server) handler { return s.putStack }, "PUT", "/", `{"repo":""}`,
		map[string]string{"ref": "shop", "env": "production"}); code != 200 {
		t.Fatalf("unlink: %d %v", code, out)
	}
	if err := s.checkServiceLock(ctx, web, "change its settings", false); err != nil {
		t.Fatalf("after unlink: %v", err)
	}
}
