package engine

import (
	"testing"

	"passify/internal/spec"
)

// TestSharedLoginCannotTakeTheServer: the shared server has
// sharedPGMaxConnections slots (3 kept for the superuser). One login's cap
// must leave most of them to the others, or one busy app shuts every other
// shared database out ("too many clients").
func TestSharedLoginCannotTakeTheServer(t *testing.T) {
	sp := &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: spec.EnginePostgres, Shared: true, Password: "x"}}
	sp.Normalize("db")
	largest := 0
	for n := 1; n <= 1000; n++ {
		sp.Database.Connections = n
		if sp.Validate() == nil {
			largest = n
		}
	}
	if largest == 0 {
		t.Fatal("no connection cap validates")
	}
	if largest > sharedPGMaxConnections/4 {
		t.Fatalf("one login may hold %d of the server's %d connections; keep it to a quarter", largest, sharedPGMaxConnections)
	}
	if spec.SharedConnections > largest {
		t.Fatalf("the default cap %d is above the largest allowed %d", spec.SharedConnections, largest)
	}
}
