package engine

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/store"
)

// The next Passify knows which containers were being stopped, on which
// server, and waits for no other.
func TestStopsAreRemembered(t *testing.T) {
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	open := func() *Engine {
		e, err := New(Config{DataDir: dir}, st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	ctx := t.Context()
	waits := func(e *Engine, name string, grace int) time.Duration {
		until := e.stopUntil(ctx, name, grace)
		if until.IsZero() {
			return 0
		}
		return time.Until(until).Round(time.Second)
	}

	// The version before this one wrote nothing down: wait to be sure.
	if got := waits(open(), "db", 10); got != 15*time.Second {
		t.Errorf("after an older version: %s", got)
	}
	e := open()
	if got := waits(e, "db", 10); got != 0 {
		t.Errorf("nothing is being stopped, yet it waits %s", got)
	}
	e.stopAsks(ctx, "db", 120)
	e.stopAsks(ctx, "app", 30)
	e.stopEnds(ctx, "/app")

	e = open()
	if got := waits(e, "/db", 10); got != 125*time.Second {
		t.Errorf("db: %s", got)
	}
	if got := waits(e, "app", 10); got != 0 {
		t.Errorf("app is down already, yet it waits %s", got)
	}
	other := *e
	other.server = "srv_2"
	if got := waits(&other, "db", 10); got != 0 {
		t.Errorf("the other server's db: %s", got)
	}
	e.stopEnds(ctx, "db")
	if got := waits(open(), "db", 10); got != 0 {
		t.Errorf("db after it went: %s", got)
	}
}
