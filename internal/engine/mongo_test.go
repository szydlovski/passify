package engine

import (
	"bytes"
	"compress/gzip"
	"testing"
)

func TestVerifyMongoDump(t *testing.T) {
	gz := func(b []byte) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		w.Write(b)
		w.Close()
		return buf.Bytes()
	}
	good := gz(append(append([]byte{}, mongoArchiveMagic...), "rest of the archive"...))
	if err := verifyMongoDump(bytes.NewReader(good)); err != nil {
		t.Fatalf("good archive: %v", err)
	}
	if err := verifyMongoDump(bytes.NewReader(good[:len(good)-6])); err == nil {
		t.Error("a cut archive passed")
	}
	if err := verifyMongoDump(bytes.NewReader(gz([]byte("-- MySQL dump")))); err == nil {
		t.Error("a non-archive passed")
	}
}
