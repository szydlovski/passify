package api

import (
	"os"
	"testing"

	"passify/internal/backup"
)

// The tests never talk to this machine's Docker: an engine that syncs its
// routes takes a real Passify's proxy off its networks. Tests that need a
// Docker set DOCKER_HOST to a fake one.
func TestMain(m *testing.M) {
	// Folder locations run this program again as their helper.
	if len(os.Args) > 1 && os.Args[1] == backup.HelperCommand {
		os.Exit(backup.RunHelper(os.Args[2:]))
	}
	os.Setenv("DOCKER_HOST", "unix:///nonexistent/passify-test.sock")
	os.Exit(m.Run())
}
