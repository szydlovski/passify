//go:build !(linux || darwin || freebsd)

package backup

func sameDisk(string, string) bool { return false }

func freeSpace(string) (uint64, bool) { return 0, false }
