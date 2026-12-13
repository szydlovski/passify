package api

import "testing"

func TestShipperName(t *testing.T) {
	for in, want := range map[string]string{
		"node2":          "vector-node2",
		"Passify Node_2": "vector-passify-node-2",
		"---":            "vector-server",
	} {
		if got := shipperName(in); got != want {
			t.Errorf("shipperName(%q) = %q, want %q", in, got, want)
		}
	}
}
