package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"passify/internal/ops"
	"passify/internal/store"
)

// A deploy that nobody waits for (a push, an applied passify.json) and that
// finds its service busy runs once the service is free: what is newest by
// then, once, however many asked for it.

// laterKey holds those services, id → who asked last. A restart of Passify
// must not lose them.
const laterKey = "api.deployLater"

// mustWait tells a start that was refused for now from one that failed.
func mustWait(err error) bool {
	var busy *ops.BusyError
	var ae *apiError
	return errors.As(err, &busy) || errors.Is(err, ops.ErrClosed) || errors.As(err, &ae) && ae.Code == "moving"
}

// deployLater notes that v is to be deployed when it is free. The channel
// gives the operation once it runs, or an empty one when its server is away:
// it still runs later, but that may take days. It closes without any when the
// service is gone or can't be deployed.
func (s *Server) deployLater(ctx context.Context, v store.Service, who string) (<-chan store.Operation, error) {
	ctx = context.WithoutCancel(ctx)
	ch := make(chan store.Operation, 1)
	s.laterMu.Lock()
	all, err := s.waitingDeploys(ctx)
	if err == nil {
		all[v.ID] = who
		err = s.saveWaiting(ctx, all)
	}
	if err == nil {
		if s.laterCh == nil {
			s.laterCh = map[string][]chan store.Operation{}
		}
		s.laterCh[v.ID] = append(s.laterCh[v.ID], ch)
	}
	s.laterMu.Unlock()
	if err != nil {
		return nil, err
	}
	s.runLater(ctx) // it may have become free just now
	return ch, nil
}

func (s *Server) waitingDeploys(ctx context.Context) (map[string]string, error) {
	all := map[string]string{}
	b, err := s.st.Setting(ctx, laterKey)
	if errors.Is(err, store.ErrNotFound) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	return all, json.Unmarshal(b, &all)
}

func (s *Server) saveWaiting(ctx context.Context, all map[string]string) error {
	if len(all) == 0 {
		return s.st.SetSetting(ctx, laterKey, nil)
	}
	b, _ := json.Marshal(all)
	return s.st.SetSetting(ctx, laterKey, b)
}

// runLater starts the waiting deploys whose services are free and whose
// servers answer. It runs when an operation ends, and every few seconds (WatchUpgrades).
func (s *Server) runLater(ctx context.Context) {
	s.laterMu.Lock()
	defer s.laterMu.Unlock()
	all, err := s.waitingDeploys(ctx)
	if err != nil {
		s.log.Warn("waiting deploys", "err", err)
		return
	}
	for id, who := range all {
		if s.runner.Busy(id) != "" {
			continue
		}
		if v, err := s.st.Service(ctx, id); err == nil && (s.eng.MoveMustWait(ctx, id, false) || s.eng.DeployMustWait(ctx, v)) {
			s.answerLater(id, &store.Operation{})
			continue
		}
		op, err := s.startDeployAs(ctx, store.Service{ID: id}, who)
		if err != nil && mustWait(err) {
			continue
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.log.Warn("waiting deploy", "service", id, "err", err)
		}
		s.dropWaiting(ctx, all, id, op)
	}
}

// dropWaiting takes a service off the list; op is what runs for it now, if
// anything. The caller holds laterMu.
func (s *Server) dropWaiting(ctx context.Context, all map[string]string, id string, op store.Operation) {
	delete(all, id)
	if err := s.saveWaiting(ctx, all); err != nil {
		s.log.Warn("waiting deploys", "err", err)
	}
	if op.ID != "" {
		s.answerLater(id, &op)
	} else {
		s.answerLater(id, nil)
	}
}

// answerLater tells those who wait for a deploy (deployLater) what became of
// it. The caller holds laterMu.
func (s *Server) answerLater(id string, op *store.Operation) {
	for _, ch := range s.laterCh[id] {
		if op != nil {
			ch <- *op
		}
		close(ch)
	}
	delete(s.laterCh, id)
}

// forgetLater drops the waiting deploy of a service that is being deleted.
func (s *Server) forgetLater(ctx context.Context, id string) {
	s.laterMu.Lock()
	defer s.laterMu.Unlock()
	if all, err := s.waitingDeploys(ctx); err == nil && all[id] != "" {
		s.dropWaiting(ctx, all, id, store.Operation{})
	}
}

// keepRequest lets a request's work go on after the client hung up: GitHub
// gives up after ten seconds.
func keepRequest(r *http.Request) *http.Request {
	return r.WithContext(context.WithoutCancel(r.Context()))
}
