package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/store"
)

// moveService: POST /api/v1/services/{id}/move
// {"server": "node2", "plan": true, "replace": false} runs a service on
// another server together with its data ("" is the main server). With plan
// it only says how much that is.
func (s *Server) moveService(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var req struct {
		Server  string `json:"server"`
		Plan    bool   `json:"plan"`
		Replace bool   `json:"replace"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	next := *v.Spec
	next.Server = req.Server
	if err := s.serverCheck(r.Context(), &next); err != nil {
		return err
	}
	if err := s.checkServiceLock(r.Context(), v, "to move it with its data, unlink the file, move the service, set its server in the file, and link the file again", false); err != nil {
		return err
	}
	if busy := s.runner.Busy(v.ID); busy != "" {
		op, _ := s.st.Op(r.Context(), busy)
		return &ops.BusyError{Op: op}
	}
	p, err := s.eng.PlanMove(r.Context(), v, req.Server)
	if errors.Is(err, engine.ErrNoData) {
		return errf(422, "no_data", "set spec.server and deploy", "%v", err)
	}
	if err != nil {
		return errf(422, "cannot_move", "", "%v", err)
	}
	if req.Plan {
		writeJSON(w, 200, p)
		return nil
	}
	if len(p.Replaces) > 0 && !req.Replace {
		return errf(409, "older_data", "to delete that data and move, set replace", "the new server still has data of this service from before")
	}
	who := actor(r)
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "move", Actor: who, Revision: v.Revision,
		Steps: engine.MoveSteps(v.Spec), IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		return s.eng.MoveWithData(ctx, rep, v, req.Server, req.Replace, who)
	})
	if err != nil {
		return err
	}
	writeJSON(w, 202, op)
	return nil
}

// redeployKey holds the services to deploy again after a move: id → the name
// of the one that moved. A restart of Passify must not lose them.
const redeployKey = "api.redeploy"

func (s *Server) editRedeploys(ctx context.Context, fn func(map[string]string)) map[string]string {
	s.redeployMu.Lock()
	defer s.redeployMu.Unlock()
	all := map[string]string{}
	if b, err := s.st.Setting(ctx, redeployKey); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	if fn != nil {
		fn(all)
		b, _ := json.Marshal(all)
		if err := s.st.SetSetting(ctx, redeployKey, b); err != nil {
			s.log.Warn("after a move", "err", err)
		}
	}
	return all
}

// serviceMoved notes the services that knew a moved one by its old address.
func (s *Server) serviceMoved(ctx context.Context, id string, callers []string) {
	v, err := s.st.Service(ctx, id)
	if err != nil || len(callers) == 0 {
		return
	}
	list, err := s.st.Services(ctx, store.ServiceFilter{EnvID: v.EnvID})
	if err != nil {
		s.log.Warn("after a move", "service", target(v), "err", err)
		return
	}
	s.editRedeploys(ctx, func(all map[string]string) {
		for _, o := range list {
			if slices.Contains(callers, o.Name) {
				all[o.ID] = v.Name
				s.redeployTurn[o.ID]++
			}
		}
	})
	go s.redeployCallers(context.WithoutCancel(ctx))
}

// redeployCallers deploys them, except those that are busy: a deploy that
// began before the move may still have the old address, so they come next
// time. Only one that Passify's own stop cut off is repeated: a deploy that
// fails is the owner's to look at, as always.
func (s *Server) redeployCallers(ctx context.Context) {
	for id, moved := range s.editRedeploys(ctx, nil) {
		s.redeployMu.Lock()
		turn := s.redeployTurn[id]
		s.redeployMu.Unlock()
		forget := func() {
			s.editRedeploys(ctx, func(all map[string]string) {
				if s.redeployTurn[id] == turn { // else another move followed meanwhile
					delete(all, id)
				}
			})
		}
		o, err := s.st.Service(ctx, id)
		if errors.Is(err, store.ErrNotFound) || err == nil && (o.Desired != "running" || o.DeployedRevision == 0) {
			forget()
			continue
		}
		if err != nil || s.runner.Busy(id) != "" || s.eng.MovePending(ctx, id) != nil || s.eng.Unreachable(ctx, id) != nil {
			continue
		}
		_, err = s.redeploySame(ctx, o, "deploy", "Passify", "", moved+" runs on another server now: deploying again to reach it there", forget)
		if busy := (*ops.BusyError)(nil); err != nil && !errors.As(err, &busy) {
			s.log.Warn("deploy again after a move", "service", target(o), "moved", moved, "err", err)
			forget()
		}
	}
}

// refuseWhileMoving keeps everything else away from a service whose move is
// under way or waits to be put right: a cron job would write to the volume
// that is being copied, and a stop or a restore would be undone or lost.
func (s *Server) refuseWhileMoving(ctx context.Context, req ops.Request) error {
	switch req.Kind {
	case "finish move", "delete", engine.CleanUpKind:
		return nil
	}
	if req.ServiceID == "" {
		return nil
	}
	if err := s.eng.MovePending(ctx, req.ServiceID); err != nil {
		return errf(409, "moving", "", "%v", err)
	}
	return nil
}

// moveWait is how long after a start of Passify a cut-off move waits for the
// new server before it is undone.
const moveWait = 2 * time.Minute
