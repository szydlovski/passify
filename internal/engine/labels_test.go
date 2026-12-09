package engine

import (
	"testing"

	"passify/internal/store"
)

// Log shippers group an app's lines by this label; it must not change
// between deploys the way the container name does.
func TestContainerLabelsStableName(t *testing.T) {
	s := store.Service{ID: "svc_1", Project: "pipeville", Environment: "dev", Name: "crm-api"}
	a, b := containerLabels(s, 1), containerLabels(s, 2)
	if a[LabelSwarmService] != "pipeville-dev-crm-api" || a[LabelSwarmService] != b[LabelSwarmService] || a[LabelName] != "crm-api" {
		t.Fatalf("labels %v / %v", a, b)
	}
}
