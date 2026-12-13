package mcp

import "syscall"

// limitData caps this process's data segment and private memory: past it,
// allocations fail and the Go runtime stops the process.
func limitData(n uint64) {
	_ = syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Cur: n, Max: n})
}
