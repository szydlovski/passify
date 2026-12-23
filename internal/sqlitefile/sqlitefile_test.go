package sqlitefile

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// A database the app has open, with rows that are still only in the
// write-ahead log: the copy holds them, and not an unfinished transaction.
func TestDumpWhileOpen(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "my songs#%.db")
	w, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Dir(p))+"/my%20songs%23%25.db?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for _, q := range []string{`CREATE TABLE tracks (id INTEGER PRIMARY KEY, name TEXT)`, `CREATE TABLE "odd ""name" (x)`,
		`INSERT INTO tracks (name) VALUES ('a'), ('b'), ('c')`} {
		if _, err := w.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := os.Stat(p + "-wal"); err != nil || st.Size() == 0 {
		t.Fatalf("the rows should be in the log: %v", err)
	}
	tx, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO tracks (name) VALUES ('unfinished')`); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Dump(ctx, p, &buf); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	c, err := Check(ctx, bytes.NewReader(buf.Bytes()), t.TempDir())
	if err != nil || c.Tables != 2 || c.Rows != 3 {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := Check(ctx, bytes.NewReader(buf.Bytes()[:buf.Len()/2]), t.TempDir()); err == nil {
		t.Fatal("a truncated dump passed")
	}
}

func TestDumpRefusesOtherFiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.db")
	if err := Dump(context.Background(), p, &bytes.Buffer{}); err == nil {
		t.Fatal("missing file")
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("created the file")
	}
	os.WriteFile(p, bytes.Repeat([]byte("not a database "), 100), 0o600)
	if err := Dump(context.Background(), p, &bytes.Buffer{}); err == nil {
		t.Fatal("not a database")
	}
}
