package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenCreatesKeyOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "master.key")
	b1, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil || st.Size() != 32 || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file %v %v", st, err)
	}
	sealed := b1.Seal([]byte("db password"))
	// Reopening uses the same key, so old values still open.
	b2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := b2.Unseal(sealed); err != nil || string(got) != "db password" {
		t.Fatalf("unseal after reopen: %q %v", got, err)
	}
}

func TestSealIsRandomizedAndOpaque(t *testing.T) {
	b, _ := Open(filepath.Join(t.TempDir(), "k"))
	a, c := b.Seal([]byte("same")), b.Seal([]byte("same"))
	if a == c {
		t.Fatal("same plaintext sealed identically")
	}
	if !strings.HasPrefix(a, "pfy1:") || strings.Contains(a, "same") {
		t.Fatalf("sealed %q", a)
	}
	if got, err := b.Unseal(b.Seal(nil)); err != nil || len(got) != 0 {
		t.Fatalf("empty value: %q %v", got, err)
	}
}

func TestUnsealRefusesTamperingAndOtherKeys(t *testing.T) {
	dir := t.TempDir()
	b, _ := Open(filepath.Join(dir, "a"))
	other, _ := Open(filepath.Join(dir, "b"))
	s := b.Seal([]byte("secret"))
	tampered := []byte(s)
	tampered[len(tampered)-3] ^= 1
	for name, v := range map[string]string{
		"other key": s, "tampered": string(tampered), "no prefix": strings.TrimPrefix(s, "pfy1:"),
		"bad base64": "pfy1:!!!", "too short": "pfy1:AAAA",
	} {
		box := b
		if name == "other key" {
			box = other
		}
		if _, err := box.Unseal(v); err == nil {
			t.Errorf("%s: unsealed", name)
		}
	}
}

func TestOpenRefusesBadKeyFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "k")
	os.WriteFile(p, []byte("short"), 0o600)
	if _, err := Open(p); err == nil {
		t.Fatal("accepted a 5-byte key")
	}
	if _, err := Open(filepath.Join(t.TempDir(), "missing-dir", "k")); err == nil {
		t.Fatal("created a key where it can't be written")
	}
}

func TestToken(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 2000; i++ {
		tok := Token(24)
		if len(tok) != 24 || strings.HasPrefix(tok, "-") || strings.ContainsAny(tok, "+/=") || seen[tok] {
			t.Fatalf("token %q", tok)
		}
		seen[tok] = true
	}
}
