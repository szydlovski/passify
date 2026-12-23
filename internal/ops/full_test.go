package ops

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/store"
)

// An operation that ends while the disk is full has ended: for whoever asks,
// for the next one on the service, and for a shutdown.
func TestEndOnFullDisk(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := NewRunner(st, NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.Explain(func(why string) string { return why + " (disk full)" })
	op, err := r.Start(ctx, Request{ServiceID: "svc_a", Kind: "deploy", Steps: []string{"unpack"}}, func(_ context.Context, rep *Reporter) error {
		rep.Step("unpack")
		if _, err := db.Exec(`CREATE TRIGGER full BEFORE UPDATE ON operations BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
			t.Error(err)
		}
		return errors.New("no space left on device")
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()
	got, err := st.Op(ctx, op.ID)
	if err != nil || got.State != "failed" || got.Error != "no space left on device (disk full)" || got.Steps[0].State != "failed" {
		t.Fatalf("while the disk is full: %+v, %v", got, err)
	}
	if _, err := db.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	var state string
	for end := time.Now().Add(15 * time.Second); state != "failed" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if err := db.QueryRow(`SELECT state FROM operations WHERE id=?`, op.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
	}
	if state != "failed" {
		t.Errorf("with room again the database still says %q", state)
	}
}
