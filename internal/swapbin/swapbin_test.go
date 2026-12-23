package swapbin

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

func holds(t *testing.T, path, want string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Errorf("%s: %q, %v; want %q", filepath.Base(path), b, err, want)
	}
}

func TestSwap(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "passifyd")
	write(t, exe, "one")
	write(t, exe+".new", "two")
	write(t, exe+".prev", "zero")
	if err := Swap(exe, "2.0.0\n"); err != nil {
		t.Fatal(err)
	}
	holds(t, exe, "two")
	holds(t, exe+".prev", "one")
	holds(t, exe+".pending", "2.0.0\n")
	if _, err := os.Stat(exe + ".new"); err == nil {
		t.Error("the new file is still there")
	}
}

// Whatever step fails, the program is in its place.
func TestSwapFails(t *testing.T) {
	for _, block := range []string{".new", ".prev", ".pending"} {
		exe := filepath.Join(t.TempDir(), "passifyd")
		write(t, exe, "one")
		if block != ".new" {
			write(t, exe+".new", "two")
			// A folder that isn't empty can't be replaced by a file.
			if err := os.MkdirAll(filepath.Join(exe+block, "x"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := Swap(exe, "2.0.0\n"); err == nil {
			t.Errorf("%s in the way: no error", block)
		}
		holds(t, exe, "one")
	}
}
