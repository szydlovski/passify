package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// A service whose deploy was cut off waits for its clean up until one
// succeeds, whatever else was tried meanwhile.
func TestCutOffOutlivesNewerOperations(t *testing.T) {
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	open := func() *Engine {
		st, err := store.Open(filepath.Join(dir, "passify.db"), box)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		e, err := New(Config{DataDir: dir}, st, nil, log)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	ctx := t.Context()
	e := open()
	p, err := e.st.CreateProject(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := e.st.Environments(ctx, p.ID)
	add := func(name, kind string) string {
		s, err := e.st.CreateService(ctx, envs[0].ID, name, "test", &spec.Service{Kind: spec.KindApp, Image: "nginx"})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := e.st.InsertOp(ctx, store.Operation{ID: store.NewID("op"), ServiceID: s.ID, Kind: kind, State: "running",
			CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}, ""); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	web := add("web", "deploy")
	add("old", "delete") // its owner tries again

	e = open() // Passify starts again
	e.noteCutOff(ctx)
	r := ops.NewRunner(e.st, ops.NewHub(), log)
	for _, kind := range []string{"restart", CleanUpKind, "deploy"} {
		if _, err := r.Start(ctx, ops.Request{ServiceID: web, Kind: kind}, func(context.Context, *ops.Reporter) error {
			return errors.New("its server is away")
		}); err != nil {
			t.Fatal(err)
		}
		r.Wait()
		if got := e.CutOff(ctx); !slices.Equal(got, []string{web}) {
			t.Errorf("after a failed %s: %v wait for a clean up", kind, got)
		}
	}
	if got := open().CutOff(ctx); !slices.Equal(got, []string{web}) {
		t.Errorf("after another start: %v", got)
	}
}
