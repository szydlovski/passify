package alert

import (
	"errors"
	"strings"
	"testing"
)

func TestNameFullDisk(t *testing.T) {
	free := map[string]uint64{"/data": 40 << 30, "/docker": 40 << 30}
	usage := func(p string) (uint64, uint64, error) {
		if f, ok := free[p]; ok {
			return f, 80 << 30, nil
		}
		return 0, 0, errors.New("not there")
	}
	paths := []string{"/gone", "/data", "/docker"}
	const why = "docker run: write /dev/stdout: broken pipe"
	if got := NameFullDisk(why, paths, usage); got != why {
		t.Errorf("with room: %q", got)
	}
	free["/docker"] = 12 << 20
	if got := NameFullDisk(why, paths, usage); !strings.HasPrefix(got, why) || !strings.Contains(got, "disk is full: 12.0 MiB left") {
		t.Errorf("without room: %q", got)
	}
	if got := NameFullDisk("not enough disk space: 12 MB are free", paths, usage); strings.Contains(got, "full") {
		t.Errorf("said twice: %q", got)
	}
	if got := NameFullDisk("write x: no space left on device", paths, usage); strings.Contains(got, "full") {
		t.Errorf("said twice: %q", got)
	}
}
