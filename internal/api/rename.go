package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// renameOpPrefix marks the operation a rename starts; Activity lists them.
const renameOpPrefix = "rename from "

// renameService gives a service a new name, then redeploys what is running
// under it: the container name and the environment's network alias (what
// ${{name.host}} resolves to) follow the name.
func (s *Server) renameService(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	v, err := s.loadService(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	name := strings.TrimSpace(body.Name)
	if !spec.ValidName(name) {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid service name %q", name)
	}
	if name == v.Name {
		writeJSON(w, 200, map[string]any{"service": v.Name})
		return nil
	}
	if err := s.checkServiceLock(ctx, v, "rename it in the file", false); err != nil {
		return err
	}
	if v.Kind == spec.KindCompose {
		return errf(409, "compose_rename", "create a new service with the new name and the same compose file, then delete this one",
			"a compose service's stack and its volumes are named after it, so it can't be renamed in place")
	}
	if users, err := s.referencedBy(ctx, v); err != nil {
		return err
	} else if len(users) > 0 {
		return errf(409, "referenced", "change those references first, or rename after removing them",
			"%s still use ${{%s.…}}: %s", plural(len(users), "service"), v.Name, strings.Join(users, ", "))
	}
	if busy := s.runner.Busy(v.ID); busy != "" {
		op, _ := s.st.Op(ctx, busy)
		return &ops.BusyError{Op: op}
	}
	old := v.Name
	if err := s.st.RenameService(ctx, v.ID, name); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return errf(409, "name_taken", "pick another name", "%s already has a service called %s", v.Environment, name)
		}
		return err
	}
	v, err = s.loadService(ctx, v.ID)
	if err != nil {
		return err
	}
	out := map[string]any{"service": v.Name, "previous": old}
	if v.DeployedRevision > 0 {
		op, err := s.redeploySame(ctx, v, renameOpPrefix+old, actor(r), r.Header.Get("Idempotency-Key"),
			fmt.Sprintf("renamed %s → %s; redeploying r%d under the new name", old, v.Name, v.DeployedRevision))
		if err != nil { // something else came first: nothing has changed then
			if back := s.st.RenameService(context.WithoutCancel(ctx), v.ID, old); back != nil {
				s.log.Warn("undo a rename", "service", target(v), "err", back)
			}
			return err
		}
		out["operation"] = op
	}
	writeJSON(w, 200, out)
	return nil
}

// referencedBy lists the other services in v's environment whose settings
// use ${{<v.Name>.…}}.
func (s *Server) referencedBy(ctx context.Context, v store.Service) ([]string, error) {
	list, err := s.st.Services(ctx, store.ServiceFilter{EnvID: v.EnvID})
	if err != nil {
		return nil, err
	}
	needle := "${{" + v.Name + "."
	var out []string
	for _, o := range list {
		if o.ID == v.ID {
			continue
		}
		full, err := s.st.Service(ctx, o.ID)
		if err != nil || full.Spec == nil {
			continue
		}
		raw, _ := json.Marshal(full.Spec)
		// JSON escapes nothing in "${{name." but keep it exact.
		if strings.Contains(string(raw), needle) {
			out = append(out, o.Name)
		}
	}
	sort.Strings(out)
	return out, nil
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// redeploySame deploys what a service runs once more, from the same build
// when it is still there; why is the first line of its log, and done runs
// when it has ended, well or not.
func (s *Server) redeploySame(ctx context.Context, v store.Service, kind, who, idem, why string, done ...func()) (store.Operation, error) {
	rev := v.DeployedRevision
	sp, err := s.st.Spec(ctx, v.ID, rev)
	if err != nil {
		return store.Operation{}, err
	}
	reuse, steps := "", engine.DeploySteps(sp)
	if s.reusable(ctx, v, v.LiveImage) {
		reuse, steps = v.LiveImage, engine.ReuseSteps(sp)
	}
	return s.runner.Start(ctx, ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: kind, Actor: who, Revision: rev,
		Steps: steps, IdemKey: idem,
	}, func(ctx context.Context, rep *ops.Reporter) error {
		if reuse != "" {
			ctx = engine.WithReuse(ctx, reuse)
		}
		rep.Logf("%s", why)
		err := s.eng.Deploy(ctx, rep, v, sp, rev)
		for _, fn := range done {
			fn()
		}
		return err
	})
}
