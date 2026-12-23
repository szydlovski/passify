package engine

import (
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"passify/internal/spec"
	"passify/internal/store"
)

func summary(id string, onEdge bool, labels map[string]string) container.Summary {
	nets := map[string]*network.EndpointSettings{"pfy-env": {}}
	if onEdge {
		nets[EdgeNetwork] = &network.EndpointSettings{}
	}
	return container.Summary{ID: id, State: container.StateRunning, Labels: labels,
		NetworkSettings: &container.NetworkSettingsSummary{Networks: nets}}
}

func TestEdgeLeftToTheProxy(t *testing.T) {
	db := store.Service{ID: "db", EnvID: "env", Kind: spec.KindDatabase, Spec: &spec.Service{Kind: spec.KindDatabase}}
	web := store.Service{ID: "web", EnvID: "env", Kind: spec.KindApp, Spec: &spec.Service{Kind: spec.KindApp, Domains: []spec.Domain{{Host: "a.test", Port: 80}}}}
	stack := store.Service{ID: "st", EnvID: "env", Kind: spec.KindCompose, Spec: &spec.Service{Kind: spec.KindCompose, Domains: []spec.Domain{{Host: "s.test", Port: 80, Target: "front"}}}}
	front := map[string]string{composeServiceLabel: "front"}
	withAlias := summary("c1", false, front)
	withAlias.NetworkSettings.Networks["pfy-env"].Aliases = []string{"st", composeAlias("st", "front")}

	lost := summary("c1", false, front)
	delete(lost.NetworkSettings.Networks, "pfy-env")
	shares := lost
	shares.HostConfig.NetworkMode = "container:abc"

	cases := []struct {
		name string
		s    store.Service
		c    container.Summary
		want []edgeChange
	}{
		{"database deployed by an older Passify leaves", db, summary("d1", true, nil), []edgeChange{{ID: "d1", LeaveEdge: true}}},
		{"database stays off", db, summary("d1", false, nil), nil},
		{"routed app leaves the shared network too", web, summary("a1", true, nil), []edgeChange{{ID: "a1", LeaveEdge: true}}},
		{"routed app off it stays off", web, summary("a1", false, nil), nil},
		{"older compose target leaves and gets its alias", stack, summary("c1", true, front),
			[]edgeChange{{ID: "c1", LeaveEdge: true, Alias: composeAlias("st", "front")}}},
		{"compose target with its alias is left alone", stack, withAlias, nil},
		{"compose target that lost its network gets it back", stack, lost, []edgeChange{{ID: "c1", Alias: composeAlias("st", "front"), Off: true, Of: 1}}},
		{"one that shares another container's network has none", stack, shares, nil},
		{"compose database leaves", stack, summary("c2", true, map[string]string{composeServiceLabel: "db"}), []edgeChange{{ID: "c2", LeaveEdge: true}}},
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
	if !routed(web) || !routed(stack) || routed(db) {
		t.Error("routed: apps and stacks with domains only")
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
