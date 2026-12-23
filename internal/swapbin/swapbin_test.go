package swapbin

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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

// A version that takes a while to fail, each time, makes room for the one
// before it. The rollback unit only sees versions that fail within seconds.
func TestGiveUp(t *testing.T) {
	setUp := func(pending string) string {
		exe := filepath.Join(t.TempDir(), "passifyd")
		write(t, exe, "new")
		write(t, exe+".prev", "old")
		if pending != "" {
			write(t, exe+".pending", pending)
		}
		return exe
	}
	start := time.Unix(1_800_000_000, 0)
	starts := func(exe string, after ...int) (backAt int) {
		for i, s := range after {
			back, err := GiveUp(exe, "2.0.0", start.Add(time.Duration(s)*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if back {
				return i + 1
			}
		}
		return 0
	}

	exe := setUp("2.0.0\n")
	if n := starts(exe, 0, 25, 50, 75, 100); n != 4 {
		t.Errorf("back at start %d, want 4", n)
	}
	holds(t, exe, "old")
	holds(t, exe+".failed", "new")
	if _, err := os.Stat(exe + ".pending"); err == nil {
		t.Error("the mark is still there: the old version could be taken away too")
	}

	exe = setUp("2.0.0\n")
	if n := starts(exe, 0, 2, 4, 6, 8, 10); n != 0 {
		t.Errorf("gave up at start %d, within seconds: Docker may only be starting", n)
	}
	for name, pending := range map[string]string{"proven": "", "about another version": "1.9.0\n", "empty": "\n"} {
		exe := setUp(pending)
		if n := starts(exe, 0, 60, 120, 180, 240); n != 0 {
			t.Errorf("%s: gave up at start %d", name, n)
		}
		holds(t, exe, "new")
	}
	exe = setUp("2.0.0\n")
	if err := os.Remove(exe + ".prev"); err != nil {
		t.Fatal(err)
	}
	if n := starts(exe, 0, 60, 120, 180, 240); n != 0 {
		t.Error("gave up with nothing to go back to")
	}
}
