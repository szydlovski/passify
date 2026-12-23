package backup

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestLazyFileOpensOnFirstRead(t *testing.T) {
	opened := 0
	l := &lazyFile{open: func() (io.ReadCloser, Source, error) {
		opened++
		return io.NopCloser(strings.NewReader("PGDMP")), Source{Kind: "s3"}, nil
	}}
	if opened != 0 {
		t.Fatal("opened before the first read")
	}
	b, err := io.ReadAll(l)
	if err != nil || string(b) != "PGDMP" || opened != 1 || l.src.Kind != "s3" {
		t.Fatalf("read %q, %v; opened %d times from %v", b, err, opened, l.src)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	failing := &lazyFile{open: func() (io.ReadCloser, Source, error) { return nil, Source{}, errors.New("gone") }}
	if _, err := failing.Read(make([]byte, 5)); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("got %v, want the open error", err)
	}
	if err := (&lazyFile{}).Close(); err != nil {
		t.Fatal("closing an unopened file failed")
	}
}
