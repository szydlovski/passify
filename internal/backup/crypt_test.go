package backup

import (
	"bytes"
	"crypto/rand"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func encrypt(t *testing.T, k Key, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := Encrypt(&buf, k)
	if err != nil {
		t.Fatal(err)
	}
	// Odd write sizes cross chunk boundaries.
	for p := plain; len(p) > 0; {
		n := min(len(p), 77777)
		if _, err := w.Write(p[:n]); err != nil {
			t.Fatal(err)
		}
		p = p[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decrypt(k Key, ct []byte) ([]byte, error) {
	r, err := Decrypt(bytes.NewReader(ct), k)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func TestEncryptRoundTrip(t *testing.T) {
	k, _ := NewKey()
	for _, size := range []int{0, 1, chunkSize - 1, chunkSize, chunkSize + 1, 3*chunkSize + 12345} {
		plain := make([]byte, size)
		rand.Read(plain)
		ct := encrypt(t, k, plain)
		got, err := decrypt(k, ct)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("size %d: %v", size, err)
		}
		// (A short plaintext turns up in random ciphertext by chance.)
		if size >= 16 && bytes.Contains(ct, plain[:min(size, 64)]) {
			t.Fatalf("size %d: plaintext visible", size)
		}
	}
}

func TestDecryptRefusesDamage(t *testing.T) {
	k, _ := NewKey()
	plain := make([]byte, 2*chunkSize+100)
	rand.Read(plain)
	ct := encrypt(t, k, plain)
	other, _ := NewKey()

	flip := append([]byte(nil), ct...)
	flip[len(flip)/2] ^= 1
	// Cut at a chunk boundary: everything left authenticates, but the last
	// chunk is missing.
	firstChunkEnd := len(magic) + prefixLen + 4 + chunkSize + 16
	cases := map[string]struct {
		key Key
		ct  []byte
	}{
		"wrong key":         {other, ct},
		"flipped bit":       {k, flip},
		"cut mid-chunk":     {k, ct[:len(ct)-10]},
		"cut at boundary":   {k, ct[:firstChunkEnd]},
		"trailing garbage":  {k, append(append([]byte(nil), ct...), 'x')},
		"not a backup":      {k, []byte("hello world, not a backup at all")},
		"header only":       {k, ct[:len(magic)+prefixLen]},
		"header from other": {k, append(encrypt(t, k, nil)[:len(magic)+prefixLen], ct[len(magic)+prefixLen:]...)},
	}
	for name, c := range cases {
		if got, err := decrypt(c.key, c.ct); err == nil {
			t.Errorf("%s: accepted (%d bytes)", name, len(got))
		}
	}
}

func TestKeyFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "backup.key")
	k1, err := LoadOrCreateKey(p)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := LoadOrCreateKey(p)
	if err != nil || k1 != k2 {
		t.Fatal("key changed on reload")
	}
	if !strings.HasPrefix(k1.String(), "pfybk1:") {
		t.Fatal(k1.String())
	}
	if k3, err := ParseKey("  " + k1.String() + "\n"); err != nil || k3 != k1 {
		t.Fatal("parse failed")
	}
	for _, bad := range []string{"", "pfybk1:", "pfybk1:abc", "nope:" + k1.String()[7:]} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
