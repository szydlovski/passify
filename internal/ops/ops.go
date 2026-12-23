// Package ops runs operations: every action that changes a service is an
// Operation with an id, ordered steps and a log. One service runs at most
// one operation at a time, which is what makes double-clicks harmless.
package ops

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"passify/internal/store"
)

// ---- event hub ----

type Event struct {
	Type      string           `json:"type"` // op, log, service
	ServiceID string           `json:"serviceId,omitempty"`
	Op        *store.Operation `json:"op,omitempty"`
	OpID      string           `json:"opId,omitempty"`
	Log       *store.LogLine   `json:"log,omitempty"`
}

type Hub struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func NewHub() *Hub { return &Hub{subs: map[chan Event]struct{}{}} }

func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 256)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

// Publish never blocks: a subscriber that falls behind loses events and
// is expected to refetch state (the API resends a snapshot on reconnect).
func (h *Hub) Publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

// ---- runner ----

// BusyError is returned when a service already has an operation running.
type BusyError struct{ Op store.Operation }

func (e *BusyError) Error() string {
	return fmt.Sprintf("service is busy with %s (%s)", e.Op.ID, e.Op.Kind)
}

// ErrClosed is returned while Passify is about to restart.
var ErrClosed = errors.New("Passify is restarting for an update; try again in a minute")

type Job func(ctx context.Context, r *Reporter) error

type Runner struct {
	st  *store.Store
	hub *Hub
	log *slog.Logger

	mu      sync.Mutex
	busy    map[string]string // service id → op id
	cancels map[string]context.CancelFunc
	brief   map[string]chan struct{} // service id → closed when its brief operation ends
	wg      sync.WaitGroup

	onFinish func(store.Operation)
	onFree   func()
	refuse   func(context.Context, Request) error
	explain  func(string) string
	closed   bool
}

// Close waits until no operation runs and lets none start from then on: the
// caller ends Passify. When ctx ends first, nothing has changed.
func (r *Runner) Close(ctx context.Context) error {
	for {
		r.mu.Lock()
		n := len(r.busy)
		if n == 0 {
			r.closed = true
		}
		r.mu.Unlock()
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d operation(s) still running", n)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Stop lets no operation start from now on: Passify is ending.
func (r *Runner) Stop() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
}

// Reopen undoes Close.
func (r *Runner) Reopen() {
	r.mu.Lock()
	r.closed = false
	r.mu.Unlock()
}

// Refuse registers fn to say why a request can't start now.
func (r *Runner) Refuse(fn func(context.Context, Request) error) {
	r.mu.Lock()
	r.refuse = fn
	r.mu.Unlock()
}

// Explain registers fn to say more about why an operation failed.
func (r *Runner) Explain(fn func(string) string) {
	r.mu.Lock()
	r.explain = fn
	r.mu.Unlock()
}

// OnFinish registers fn to run after every operation ends (alerts).
func (r *Runner) OnFinish(fn func(store.Operation)) {
	r.mu.Lock()
	r.onFinish = fn
	r.mu.Unlock()
}

// OnFree registers fn to run when an operation has ended and another one can
// start.
func (r *Runner) OnFree(fn func()) {
	r.mu.Lock()
	r.onFree = fn
	r.mu.Unlock()
}

func NewRunner(st *store.Store, hub *Hub, log *slog.Logger) *Runner {
	return &Runner{st: st, hub: hub, log: log, busy: map[string]string{}, cancels: map[string]context.CancelFunc{}, brief: map[string]chan struct{}{}}
}

type Request struct {
	ServiceID string
	ProjectID string
	Target    string // "project.environment.service"
	Kind      string // deploy, stop, start, restart, rollback, delete, ...
	Actor     string // "you", "Claude via MCP", "GitHub push"
	Revision  int
	Steps     []string
	IdemKey   string
	// Lock is what the operation holds while it runs; default ServiceID.
	// Cron job runs lock the job, so they never block a deploy.
	Lock string
	// Brief operations are Passify's own tidying: another one for the
	// same service waits a moment for them instead of being refused.
	Brief bool
}

// briefWait is how long an operation waits for a brief one.
// Tidying a database up waits for a stop that may still go on, half a minute
// and more.
const briefWait = 45 * time.Second

// afterBrief waits until no brief operation holds a lock any more.
func (r *Runner) afterBrief(ctx context.Context, lock string) {
	r.mu.Lock()
	done := r.brief[lock]
	r.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	case <-time.After(briefWait):
	}
}

// Start records the operation and runs job in the background. It returns
// at once with the operation in state "running".
func (r *Runner) Start(ctx context.Context, req Request, job Job) (store.Operation, error) {
	r.afterBrief(ctx, cmp.Or(req.Lock, req.ServiceID))
	r.mu.Lock()
	defer r.mu.Unlock()
	// A retry of a request we already accepted returns that operation,
	// running or finished, and is never a conflict.
	if req.IdemKey != "" {
		if prev, err := r.st.OpByIdemKey(ctx, req.IdemKey); err == nil {
			return prev, nil
		}
	}
	lock := req.Lock
	if lock == "" {
		lock = req.ServiceID
	}
	if id, ok := r.busy[lock]; ok {
		cur, err := r.st.Op(ctx, id)
		if err != nil {
			return cur, err
		}
		return cur, &BusyError{Op: cur}
	}
	if r.closed {
		return store.Operation{}, ErrClosed
	}
	if r.refuse != nil {
		if err := r.refuse(ctx, req); err != nil {
			return store.Operation{}, err
		}
	}
	steps := make([]store.Step, len(req.Steps))
	for i, n := range req.Steps {
		steps[i] = store.Step{Name: n, State: "pending"}
	}
	op := store.Operation{
		ID: store.NewID("op"), ServiceID: req.ServiceID, ProjectID: req.ProjectID, Target: req.Target, Kind: req.Kind, State: "running",
		Steps: steps, Actor: req.Actor, Revision: req.Revision,
		CreatedAt: stamp(), StartedAt: stamp(),
	}
	op, created, err := r.st.InsertOp(ctx, op, req.IdemKey)
	if err != nil || !created {
		return op, err
	}
	jobCtx, cancel := context.WithCancel(context.Background())
	r.busy[lock] = op.ID
	r.cancels[op.ID] = cancel
	done := make(chan struct{})
	if req.Brief {
		r.brief[lock] = done
	}
	r.publishOp(op)

	// The job updates its own copy of the steps; op goes back to the
	// caller, who may encode it while the job runs.
	mine := op
	mine.Steps = append([]store.Step(nil), op.Steps...)
	rep := &Reporter{r: r, op: mine}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer cancel()
		err := safeRun(jobCtx, rep, job)
		// Free the service before announcing the result: clients refetch on
		// that event and must not see the service as still busy.
		r.mu.Lock()
		delete(r.busy, lock)
		delete(r.cancels, op.ID)
		if req.Brief {
			delete(r.brief, lock)
		}
		close(done)
		fn, free := r.onFinish, r.onFree
		r.mu.Unlock()
		rep.finish(err)
		if fn != nil {
			rep.mu.Lock()
			final := rep.snapshot()
			rep.mu.Unlock()
			fn(final)
		}
		if free != nil {
			free()
		}
	}()
	return op, nil
}

func safeRun(ctx context.Context, rep *Reporter, job Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("internal error: %v", p)
		}
	}()
	return job(ctx, rep)
}

// Cancel stops a running operation. The job sees a cancelled context.
func (r *Runner) Cancel(opID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.cancels[opID]; ok {
		c()
		return true
	}
	return false
}

// EndLocks cancels the operations whose lock starts with prefix and waits
// until they have ended, or ctx has.
func (r *Runner) EndLocks(ctx context.Context, prefix string) {
	for {
		n := 0
		r.mu.Lock()
		for lock, id := range r.busy {
			if strings.HasPrefix(lock, prefix) {
				r.cancels[id]()
				n++
			}
		}
		r.mu.Unlock()
		if n == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Busy reports the running operation id for a service, if any.
func (r *Runner) Busy(serviceID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.busy[serviceID]
}

// Wait blocks until running operations finish (used on shutdown).
func (r *Runner) Wait() { r.wg.Wait() }

func (r *Runner) publishOp(op store.Operation) {
	o := op
	r.hub.Publish(Event{Type: "op", ServiceID: op.ServiceID, Op: &o})
}

func stamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// ---- reporter ----

// Reporter is how a job tells the world what it is doing.
type Reporter struct {
	r   *Runner
	mu  sync.Mutex
	op  store.Operation
	seq int
}

func (p *Reporter) OpID() string { return p.op.ID }

// Step marks name as running and the previous running step as done.
func (p *Reporter) Step(name string) {
	p.mu.Lock()
	ts := stamp()
	found := false
	for i := range p.op.Steps {
		s := &p.op.Steps[i]
		if s.State == "running" {
			s.State, s.Finished = "done", ts
		}
		if s.Name == name && !found && s.State == "pending" {
			s.State, s.Started = "running", ts
			found = true
		}
	}
	if !found {
		p.op.Steps = append(p.op.Steps, store.Step{Name: name, State: "running", Started: ts})
	}
	op := p.snapshot()
	p.mu.Unlock()
	p.save(op)
	p.Logf("▸ %s", name)
}

func (p *Reporter) Logf(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	p.mu.Lock()
	p.seq++
	seq := p.seq
	p.mu.Unlock()
	l, err := p.r.st.AppendLog(context.Background(), p.op.ID, seq, line)
	if err != nil {
		p.r.log.Error("append log", "op", p.op.ID, "err", err)
		return
	}
	p.r.hub.Publish(Event{Type: "log", ServiceID: p.op.ServiceID, OpID: p.op.ID, Log: &l})
}

// Writer returns an io.Writer that logs each line written to it.
func (p *Reporter) Writer() *LineWriter { return &LineWriter{p: p} }

// snapshot copies the operation with steps of its own, so it can be saved
// and published while the job goes on. The caller holds p.mu.
func (p *Reporter) snapshot() store.Operation {
	op := p.op
	op.Steps = append([]store.Step(nil), p.op.Steps...)
	return op
}

func (p *Reporter) save(op store.Operation) {
	if err := p.r.st.SaveOp(context.Background(), op); err != nil {
		p.r.log.Error("save op", "op", op.ID, "err", err)
	}
	p.r.publishOp(op)
}

func (p *Reporter) finish(err error) {
	why := ""
	if err != nil {
		why = err.Error()
		p.r.mu.Lock()
		explain := p.r.explain
		p.r.mu.Unlock()
		if explain != nil && !errors.Is(err, context.Canceled) {
			why = explain(why)
		}
	}
	p.mu.Lock()
	ts := stamp()
	p.op.FinishedAt = ts
	if err == nil {
		p.op.State = "succeeded"
		for i := range p.op.Steps {
			if p.op.Steps[i].State == "running" {
				p.op.Steps[i].State, p.op.Steps[i].Finished = "done", ts
			}
			if p.op.Steps[i].State == "pending" {
				p.op.Steps[i].State = "skipped"
			}
		}
	} else {
		p.op.State = "failed"
		if errors.Is(err, context.Canceled) {
			p.op.Error = "cancelled"
		} else {
			p.op.Error = why
		}
		for i := range p.op.Steps {
			if p.op.Steps[i].State == "running" {
				p.op.Steps[i].State, p.op.Steps[i].Finished = "failed", ts
			}
		}
	}
	op := p.snapshot()
	p.mu.Unlock()
	if err != nil {
		p.Logf("✗ %s", op.Error)
	} else {
		p.Logf("✓ done")
	}
	p.save(op)
}

// LineWriter splits a byte stream (build output, compose output) into log lines.
type LineWriter struct {
	p   *Reporter
	buf bytes.Buffer
}

func (w *LineWriter) Write(b []byte) (int, error) {
	w.buf.Write(b)
	for {
		line, err := w.buf.ReadString('\n')
		if err != nil {
			w.buf.WriteString(line) // incomplete; keep for next write
			break
		}
		if l := strings.TrimRight(line, "\r\n"); l != "" {
			w.p.Logf("%s", l)
		}
	}
	return len(b), nil
}

func (w *LineWriter) Flush() {
	if l := strings.TrimSpace(w.buf.String()); l != "" {
		w.p.Logf("%s", l)
	}
	w.buf.Reset()
}

// Running counts operations in progress.
func (r *Runner) Running() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.busy)
}
