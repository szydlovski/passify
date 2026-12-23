package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/store"
)

// upgradeDatabase: POST /api/v1/services/{id}/database/upgrade
// {"version": "18", "image": ""} copies a database into a new major
// version and runs that.
func (s *Server) upgradeDatabase(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var body struct {
		Version string `json:"version"`
		Image   string `json:"image"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if err := s.checkServiceLock(r.Context(), v, "to upgrade it, unlink the file, upgrade the database, set the new version in the file, and link the file again", false); err != nil {
		return err
	}
	if busy := s.runner.Busy(v.ID); busy != "" {
		op, _ := s.st.Op(r.Context(), busy)
		return &ops.BusyError{Op: op}
	}
	next, err := s.eng.CheckUpgrade(r.Context(), v, body.Version, body.Image)
	if err != nil {
		return errf(422, "cannot_upgrade", "", "%v", err)
	}
	who := actor(r)
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "upgrade database", Actor: who, Revision: v.Revision,
		Steps: engine.UpgradeSteps(next), IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		return s.eng.UpgradeDatabase(ctx, rep, v, next, who)
	})
	if err != nil {
		return err
	}
	writeJSON(w, 202, op)
	return nil
}

// WatchUpgrades puts right what a stop of Passify, or of the link to a
// server, interrupted (database upgrades and moves, deploys, starts and
// stops), brings a lost proxy back, and deletes old copies whose time is
// over. Runs until ctx ends.
func (s *Server) WatchUpgrades(ctx context.Context) {
	s.eng.OnDatabaseMoved(s.databaseMoved)
	s.eng.OnMoved(s.serviceMoved)
	began := time.Now()
	type retry struct {
		at    time.Time
		wait  time.Duration
		tries int
	}
	next := map[string]retry{} // service id → when to try again
	expire := time.Time{}
	for {
		for _, id := range s.eng.UnfinishedUpgrades(ctx) {
			r := next[id]
			if s.runner.Busy(id) != "" || s.eng.UpgradeUnreachable(ctx, id) || time.Now().Before(r.at) {
				continue
			}
			r.wait = min(max(2*r.wait, time.Minute), time.Hour)
			r.at = time.Now().Add(r.wait)
			next[id] = r
			s.resume(ctx, id, "finish upgrade", s.eng.ResumeUpgrade)
		}
		for _, id := range s.eng.UnfinishedConverts(ctx) {
			r := next[id]
			if s.runner.Busy(id) != "" || s.eng.ConvertUnreachable(ctx, id) || time.Now().Before(r.at) {
				continue
			}
			r.wait = min(max(2*r.wait, time.Minute), time.Hour)
			r.at = time.Now().Add(r.wait)
			next[id] = r
			s.resume(ctx, id, "finish moving a database", s.eng.ResumeConvert)
		}
		for _, id := range s.eng.UnfinishedMoves(ctx) {
			r := next[id]
			if s.runner.Busy(id) != "" || time.Now().Before(r.at) || s.eng.MoveMustWait(ctx, id, time.Since(began) < moveWait) {
				continue
			}
			r.wait = min(max(2*r.wait, time.Minute), time.Hour)
			r.at = time.Now().Add(r.wait)
			next[id] = r
			s.resume(ctx, id, "finish move", s.eng.ResumeMove)
		}
		cut := s.eng.CutOff(ctx)
		for id, r := range next {
			if r.tries > 0 && !slices.Contains(cut, id) && s.runner.Busy(id) == "" {
				delete(next, id) // put right, or away: the next time counts anew
			}
		}
		for _, id := range cut {
			r := next[id]
			if s.runner.Busy(id) != "" || time.Now().Before(r.at) || r.tries >= 6 {
				continue // after an hour or so, the owner has to look at it
			}
			r.tries++
			r.wait = min(max(2*r.wait, time.Minute), time.Hour)
			r.at = time.Now().Add(r.wait)
			next[id] = r
			s.resume(ctx, id, engine.CleanUpKind, s.eng.CleanUp)
		}
		s.redeployCallers(ctx)
		s.runLater(ctx)
		s.eng.KeepProxy(ctx)
		if time.Since(expire) > time.Hour {
			expire = time.Now()
			s.eng.ExpireKept(ctx, expire)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (s *Server) resume(ctx context.Context, id, kind string, job func(context.Context, *ops.Reporter, string) error) {
	v, err := s.st.Service(ctx, id)
	name := id
	if err == nil {
		name = target(v)
	} else if !errors.Is(err, store.ErrNotFound) {
		return
	}
	if _, err := s.runner.Start(ctx, ops.Request{ServiceID: id, ProjectID: v.ProjectID, Target: name, Kind: kind, Actor: "Passify", Revision: v.Revision, Brief: kind == engine.CleanUpKind},
		func(ctx context.Context, rep *ops.Reporter) error { return job(ctx, rep, id) }); err != nil {
		s.log.Warn(kind, "service", name, "err", err)
	}
}

// ---- old copies of a service's data ----

// listKept: GET /api/v1/services/{id}/kept
func (s *Server) listKept(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	list := s.eng.KeptCopies(r.Context(), v.ID)
	if list == nil {
		list = []engine.Kept{}
	}
	writeJSON(w, 200, list)
	return nil
}

// deleteKept: DELETE /api/v1/services/{id}/kept/{kept}
func (s *Server) deleteKept(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.eng.DropKept(r.Context(), v.ID, r.PathValue("kept")); errors.Is(err, engine.ErrNoKept) {
		return errf(404, "not_found", "", "%v", err)
	} else if err != nil {
		return err
	}
	s.log.Info("old copy of a service's data deleted", "service", target(v), "by", actor(r))
	w.WriteHeader(204)
	return nil
}

// restoreKept: POST /api/v1/services/{id}/kept/{kept}/restore runs the
// service on that copy again.
func (s *Server) restoreKept(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	for _, k := range s.eng.KeptCopies(r.Context(), v.ID) {
		if k.ID != r.PathValue("kept") {
			continue
		}
		if k.Kind == "move" {
			return errf(422, "other_server", "move the service with its current data, or change its server without the data: it then starts on this copy", "this copy is on another server")
		}
		if err := s.checkServiceLock(r.Context(), v, "to go back, unlink the file, go back, set the old version in the file, and link the file again", false); err != nil {
			return err
		}
		who := actor(r)
		op, err := s.runner.Start(r.Context(), ops.Request{
			ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "go back to " + k.Label, Actor: who, Revision: v.Revision,
			Steps: engine.DeploySteps(v.Spec), IdemKey: r.Header.Get("Idempotency-Key"),
		}, func(ctx context.Context, rep *ops.Reporter) error { return s.eng.SwitchBack(ctx, rep, v, k, who) })
		if err != nil {
			return err
		}
		writeJSON(w, 202, op)
		return nil
	}
	return errf(404, "not_found", "", "%v", engine.ErrNoKept)
}
