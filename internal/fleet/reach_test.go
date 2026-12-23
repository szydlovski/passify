package fleet

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"passify/internal/mesh"
	"passify/internal/store"
)

// A server whose reports arrive but which doesn't answer over the mesh is
// refused at once after two missed pings, and let back in by one answer.
func TestReach(t *testing.T) {
	f, st := newFleet(t)
	ctx := context.Background()
	s, _ := st.CreateServer(ctx, "edge-1", "hash")
	withInfo(t, st, s, &mesh.Info{PublicKey: "k"})
	_ = st.SetServerControlKey(ctx, s.ID, "ctl")
	reports, _ := st.CreateServer(ctx, "only-reports", "hash2")
	withInfo(t, st, reports, nil)

	var answer error
	asked := map[string]int{}
	f.ping = func(_ context.Context, r store.RemoteServer) error { asked[r.Name]++; return answer }
	back := make(chan string, 4)
	f.OnReachable(func(id string) { back <- id })

	if _, err := f.Docker(ctx, s.ID); err != nil {
		t.Fatalf("before the first ping: %v", err)
	}
	f.checkAll(ctx)
	if r := f.Reach(s.ID); !r.OK || r.LastOK.IsZero() {
		t.Fatalf("after an answer: %+v", r)
	}
	if id := <-back; id != s.ID {
		t.Fatalf("reachable: %s", id)
	}
	if asked["only-reports"] != 0 || f.Reach(reports.ID).Known {
		t.Error("a server outside the mesh was asked over it")
	}

	answer = errors.New("no answer over the mesh")
	f.mu.Lock()
	f.pushed[s.ID] = nodeState{Addrs: []string{"10.209.1.2"}}
	f.mu.Unlock()
	f.checkAll(ctx)
	if _, err := f.Docker(ctx, s.ID); err != nil {
		t.Fatalf("one miss is not enough: %v", err)
	}
	f.checkAll(ctx)
	var away *UnreachableError
	if _, err := f.Docker(ctx, s.ID); !errors.As(err, &away) || !strings.Contains(err.Error(), "can't be reached over the mesh") {
		t.Fatalf("after two misses: %v", err)
	}
	if _, err := f.DockerEnv(ctx, s.ID); !errors.As(err, &away) {
		t.Fatalf("docker command line: %v", err)
	}
	if f.Reach(s.ID).Since.IsZero() {
		t.Error("no time since when it is away")
	}
	f.mu.Lock()
	if _, ok := f.pushed[s.ID]; ok {
		t.Error("its last state counts as delivered: a restarted agent would not get it again")
	}
	f.mu.Unlock()

	answer = nil
	f.checkAll(ctx)
	if _, err := f.Docker(ctx, s.ID); err != nil {
		t.Fatalf("back again: %v", err)
	}
	<-back

	_ = st.DeleteServer(ctx, s.ID)
	f.checkAll(ctx)
	if f.Reach(s.ID).Known {
		t.Error("a removed server is still tracked")
	}
}

// Calls under way to a server that went silent end; one still moving data
// goes on.
func TestCloseIdle(t *testing.T) {
	t.Cleanup(SetDial(func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		t.Cleanup(func() { b.Close() })
		return a, nil
	}))
	set := &connSet{conns: map[*trackedConn]struct{}{}}
	idle, _ := set.dial(context.Background(), "tcp", "x")
	busy, _ := set.dial(context.Background(), "tcp", "x")
	idle.(*trackedConn).last.Store(time.Now().Add(-time.Minute).UnixNano())
	set.closeIdle(idleConn)
	if _, err := idle.Read(make([]byte, 1)); err == nil {
		t.Error("the idle connection is still open")
	}
	if len(set.conns) != 1 {
		t.Errorf("%d connections tracked, want the busy one", len(set.conns))
	}
	_ = busy.Close()
}
