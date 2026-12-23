package api

import (
	"os"
	"testing"
)

// The tests never talk to this machine's Docker: an engine that syncs its
// routes takes a real Passify's proxy off its networks. Tests that need a
// Docker set DOCKER_HOST to a fake one.
func TestMain(m *testing.M) {
	os.Setenv("DOCKER_HOST", "unix:///nonexistent/passify-test.sock")
	os.Exit(m.Run())
}
