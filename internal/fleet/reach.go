package fleet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"passify/internal/store"
)

// A remote server reports to the main server over HTTPS, but services on
// it are driven over the mesh: a server whose reports arrive can still be
// out of reach. Watch asks every server for a sign of life over the mesh
// every few seconds, so a call to one that is gone fails at once instead
// of waiting for a timeout.

const (
	pingEvery   = 5 * time.Second
	pingTimeout = 4 * time.Second
	// pingFails misses in a row and a server counts as unreachable.
	pingFails = 2
	// idleConn: a connection to an unreachable server that moved no data
	// for this long is dead; one that did is left alone.
	idleConn = 15 * time.Second
)

// UnreachableError says a server can't take calls now.
type UnreachableError struct {
	ServerID, Name, Reason string
}

func (e *UnreachableError) Error() string { return "server " + e.Name + " " + e.Reason }

// Reach is whether a server answers over the mesh.
type Reach struct {
	// Known: it was asked at least once since the start.
	Known bool
	OK    bool
	// LastOK is when it last answered, Since when it stopped (zero: it answers).
	LastOK, Since time.Time
	Err           string
}

type reachState struct {
	Reach
	fails int
	key   string // the control key it was asked with: a new one starts over
}

// connSet holds the open connections to one server's Docker.
type connSet struct {
	mu    sync.Mutex
	conns map[*trackedConn]struct{}
}

type trackedConn struct {
	net.Conn
	set  *connSet
	last atomic.Int64
}

func (c *trackedConn) moved(n int) {
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
}

func (c *trackedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.moved(n)
	return n, err
}

func (c *trackedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.moved(n)
	return n, err
}

// CloseWrite half-closes the connection (exec and attach streams need it).
func (c *trackedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (c *trackedConn) Close() error {
	c.set.mu.Lock()
	delete(c.set.conns, c)
	c.set.mu.Unlock()
	return c.Conn.Close()
}

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

var meshDial atomic.Pointer[dialFunc]

// SetDial replaces how connections over the mesh are opened (tests of code
// that runs a fleet without a mesh) and returns what puts it back.
func SetDial(fn dialFunc) (restore func()) {
	old := meshDial.Swap(&fn)
	return func() { meshDial.Store(old) }
}

// dialMesh opens a connection over the mesh.
func dialMesh(ctx context.Context, network, addr string) (net.Conn, error) {
	if fn := meshDial.Load(); fn != nil {
		return (*fn)(ctx, network, addr)
	}
	return (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
}

func (s *connSet) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := dialMesh(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	t := &trackedConn{Conn: c, set: s}
	t.last.Store(time.Now().UnixNano())
	s.mu.Lock()
	s.conns[t] = struct{}{}
	s.mu.Unlock()
	return t, nil
}

// closeIdle closes connections that moved nothing for a while.
func (s *connSet) closeIdle(than time.Duration) {
	s.mu.Lock()
	var dead []*trackedConn
	for c := range s.conns {
		if time.Since(time.Unix(0, c.last.Load())) > than {
			dead = append(dead, c)
		}
	}
	s.mu.Unlock()
	for _, c := range dead {
		_ = c.Close()
	}
}

// pingClient opens a connection per ping: a kept one could look fine
// after the server went away.
var pingClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: dialMesh}}

// ping asks a server's agent for a sign of life over the mesh.
func ping(ctx context.Context, s store.RemoteServer) error {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, controlURL(s.MeshIndex)+"/passify/ping", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.ControlKey)
	res, err := pingClient.Do(req)
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("no answer over the mesh")
	}
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) {
			return op.Err
		}
		return err
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("its agent answers %s", res.Status)
	}
	return nil
}

// OnReachable is called when a server answers over the mesh again (or for
// the first time since the start).
func (f *Fleet) OnReachable(fn func(serverID string)) { f.onReachable = fn }

// Watch keeps track of which servers answer, until ctx ends.
func (f *Fleet) Watch(ctx context.Context) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		f.checkAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// checkAll asks every server at once, and waits for the answers.
func (f *Fleet) checkAll(ctx context.Context) {
	servers, err := f.st.RemoteServers(ctx)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	seen := map[string]bool{}
	for _, s := range servers {
		seen[s.ID] = true
		if s.ControlKey == "" {
			continue // it only reports
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := f.ping(ctx, s)
			if ctx.Err() == nil {
				f.record(s, err)
			}
		}()
	}
	wg.Wait()
	f.mu.Lock()
	for id := range f.reach {
		if !seen[id] {
			delete(f.reach, id)
			delete(f.conns, id)
			delete(f.clients, id)
			delete(f.state, id)
			delete(f.pushed, id)
			delete(f.pushing, id)
		}
	}
	f.mu.Unlock()
}

// record notes the outcome of one ping.
func (f *Fleet) record(s store.RemoteServer, err error) {
	f.mu.Lock()
	r := f.reach[s.ID]
	if r == nil || r.key != s.ControlKey {
		r = &reachState{key: s.ControlKey}
		f.reach[s.ID] = r
	}
	was := r.Reach
	now := time.Now()
	if err == nil {
		r.fails = 0
		r.Reach = Reach{Known: true, OK: true, LastOK: now}
	} else {
		r.fails++
		if r.fails >= pingFails && (!r.Known || r.OK) {
			r.Known, r.OK, r.Since = true, false, now
		}
		r.Err = err.Error()
	}
	is, fails := r.Reach, r.fails
	conns := f.conns[s.ID]
	if was.OK && !is.OK {
		// Its agent may have restarted without what it was last told.
		delete(f.pushed, s.ID)
	}
	f.mu.Unlock()
	switch {
	case is.OK && !was.OK:
		f.log.Info("mesh: server reachable", "server", s.Name)
		if f.onReachable != nil {
			go f.onReachable(s.ID)
		}
	case !is.OK && is.Known:
		if fails == pingFails {
			f.log.Warn("mesh: server unreachable", "server", s.Name, "err", err)
		}
		if conns != nil {
			conns.closeIdle(idleConn)
		}
	}
}

// Reach is whether a server answers over the mesh.
func (f *Fleet) Reach(serverID string) Reach {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.reach[serverID]; r != nil {
		return r.Reach
	}
	return Reach{}
}
