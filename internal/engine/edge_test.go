package engine

import (
	"testing"

	"passify/internal/spec"
	"passify/internal/store"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

func summary(id string, onEdge bool, labels map[string]string) container.Summary {
	nets := map[string]*network.EndpointSettings{"pfy-env": {}}
	if onEdge {
		nets[EdgeNetwork] = &network.EndpointSettings{}
	}
	return container.Summary{ID: id, State: container.StateRunning, Labels: labels,
		NetworkSettings: &container.NetworkSettingsSummary{Networks: nets}}
}

func TestEdgeOnlyForRoutedContainers(t *testing.T) {
	db := store.Service{ID: "db", Kind: spec.KindDatabase, Spec: &spec.Service{Kind: spec.KindDatabase}}
	web := store.Service{ID: "web", Kind: spec.KindApp, Spec: &spec.Service{Kind: spec.KindApp, Domains: []spec.Domain{{Host: "a.test", Port: 80}}}}
	worker := store.Service{ID: "w", Kind: spec.KindApp, Spec: &spec.Service{Kind: spec.KindApp}}
	stack := store.Service{ID: "st", Kind: spec.KindCompose, Spec: &spec.Service{Kind: spec.KindCompose, Domains: []spec.Domain{{Host: "s.test", Port: 80, Target: "front"}}}}

	cases := []struct {
		name string
		s    store.Service
		c    container.Summary
		want []edgeChange
	}{
		{"database deployed by an older Passify leaves", db, summary("d1", true, nil), []edgeChange{{ID: "d1"}}},
		{"database stays off", db, summary("d1", false, nil), nil},
		{"worker leaves", worker, summary("w1", true, nil), []edgeChange{{ID: "w1"}}},
		{"routed app joins (domain added without a redeploy)", web, summary("a1", false, nil), []edgeChange{{ID: "a1", Connect: true}}},
		{"routed app stays", web, summary("a1", true, nil), nil},
		{"compose target joins with its alias", stack, summary("c1", false, map[string]string{composeServiceLabel: "front"}),
			[]edgeChange{{ID: "c1", Connect: true, Alias: composeAlias("st", "front")}}},
		{"compose database leaves", stack, summary("c2", true, map[string]string{composeServiceLabel: "db"}), []edgeChange{{ID: "c2"}}},
	}
	for _, c := range cases {
		got := edgeChanges(c.s, []container.Summary{c.c})
		if len(got) != len(c.want) || (len(got) == 1 && got[0] != c.want[0]) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	stopped := summary("x", true, nil)
	stopped.State = container.StateExited
	if got := edgeChanges(db, []container.Summary{stopped}); got != nil {
		t.Errorf("a stopped container is left alone, got %+v", got)
	}
}

func TestContainerIPPrefersEdge(t *testing.T) {
	nets := map[string]*network.EndpointSettings{
		"pfy-env":   {IPAddress: mustAddr("172.20.0.5")},
		EdgeNetwork: {IPAddress: mustAddr("172.18.0.9")},
	}
	if ip := containerIP(nets); ip != "172.18.0.9" {
		t.Fatalf("got %s", ip)
	}
	delete(nets, EdgeNetwork)
	if ip := containerIP(nets); ip != "172.20.0.5" {
		t.Fatalf("off the edge network the host still reaches it on its own network, got %q", ip)
	}
}
