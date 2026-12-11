//go:build !(linux || darwin || freebsd)

package alert

import "errors"

// StatFS is not available here; disk alerts run on the Linux server.
func StatFS(string) (uint64, uint64, error) { return 0, 0, errors.New("not supported") }
