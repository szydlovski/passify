package engine

import (
	"testing"

	"passify/internal/store"
)

// An undo marks a newer revision as deployed before the old container runs.
// Cut off there, it must not pass for a move that got through: the live data
// would become an old copy with a date to be deleted on.
func TestUndoneMoveHasNotArrived(t *testing.T) {
	m := dataMove{Revision: 5, NewRevision: 6}
	if !m.arrived(store.Service{DeployedRevision: 6}) || m.arrived(store.Service{DeployedRevision: 5}) {
		t.Error("a move has arrived once its revision is deployed")
	}
	m.Back = true
	if m.arrived(store.Service{DeployedRevision: 7}) || m.copied() {
		t.Error("an undo passes for a finished move")
	}
}
