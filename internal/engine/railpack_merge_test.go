package engine

import (
	"encoding/json"
	"testing"
)

func TestMergesLayers(t *testing.T) {
	if !mergesLayers([][2]string{{"driver-type", "io.containerd.snapshotter.v1"}}) {
		t.Error("the containerd image store merges layers")
	}
	if mergesLayers([][2]string{{"Backing Filesystem", "extfs"}, {"Supports d_type", "true"}}) {
		t.Error("the older image store can't merge layers")
	}
}

// Railpack merges a list of inputs unless two of them overlap.
func TestUnmergedPlan(t *testing.T) {
	raw := `{"steps":[
		{"name":"packages","inputs":[{"image":"base"}]},
		{"name":"build","inputs":[{"step":"packages"},{"step":"install","include":["/app"]}]},
		{"name":"files","inputs":[{"image":"base"},{"local":true,"include":["."]}]}],
		"deploy":{"base":{"image":"run"},"inputs":[{"step":"build","include":["."]}],"startCommand":"x"}}`
	plan, ok := unmergedPlan([]byte(raw))
	if !ok {
		t.Fatal("not rewritten")
	}
	type inputs struct {
		Inputs []struct {
			Step, Image string
			Include     []string
		}
	}
	var p struct {
		Steps  []inputs
		Deploy inputs
	}
	if err := json.Unmarshal(plan, &p); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		in   inputs
		n    int
		from string
	}{
		"one input": {p.Steps[0], 1, ""}, "two inputs": {p.Steps[1], 4, "install"},
		"the app's files": {p.Steps[2], 2, ""}, "deploy": {p.Deploy, 3, "build"},
	} {
		if len(c.in.Inputs) != c.n {
			t.Errorf("%s: %d inputs, want %d: %+v", name, len(c.in.Inputs), c.n, c.in.Inputs)
			continue
		}
		if c.from == "" {
			continue
		}
		for _, i := range c.in.Inputs[c.n-2:] {
			if i.Step != c.from || len(i.Include) != 1 || i.Include[0] != noFiles {
				t.Errorf("%s: %+v", name, i)
			}
		}
	}
	if _, ok := unmergedPlan([]byte("no plan")); ok {
		t.Error("rewrote something that is no plan")
	}
}
