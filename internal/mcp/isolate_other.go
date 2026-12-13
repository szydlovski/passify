//go:build !linux

package mcp

// limitData has no portable equivalent; the heap watch still applies.
func limitData(uint64) {}
