package api

import (
	"context"
	"net/http"
	"time"

	"github.com/robfig/cron/v3"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// keepJobRuns is how many runs of each cron job stay in history.
const keepJobRuns = 100

// CronLoop starts cron jobs of deployed, running services when they are
// due. Jobs follow the deployed revision, so a schedule change applies
// when it is saved and deployed (a routes-only update: nothing restarts).
func (s *Server) CronLoop(ctx context.Context) {
	for {
		now := time.Now()
		next := now.Truncate(time.Minute).Add(time.Minute)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		s.runDue(ctx, next)
	}
}

func (s *Server) runDue(ctx context.Context, minute time.Time) {
	svcs, err := s.st.AllDeployed(ctx)
	if err != nil {
		s.log.Warn("cron", "err", err)
		return
	}
	for _, v := range svcs {
		if v.Desired != "running" || v.Spec == nil {
			continue
		}
		for _, j := range v.Spec.Cron {
			if j.Paused || !due(j.Schedule, minute) {
				continue
			}
			if _, err := s.startJob(ctx, v, j, "schedule"); err != nil {
				s.log.Warn("cron job not started", "service", target(v), "job", j.Name, "err", err)
			}
		}
	}
}

// due reports whether a schedule fires at minute (a whole minute).
func due(expr string, minute time.Time) bool {
	sched, err := spec.ParseSchedule(expr)
	if err != nil {
		return false
	}
	if every, ok := sched.(cron.ConstantDelaySchedule); ok {
		n := int64(every.Delay / time.Minute)
		if n < 1 {
			n = 1
		}
		return (minute.Unix()/60)%n == 0
	}
	return sched.Next(minute.Add(-time.Second)).Equal(minute)
}

// startJob runs a job as an operation of its own, locked per job: a run
// still going when the next is due makes the next one skip.
func (s *Server) startJob(ctx context.Context, v store.Service, j spec.CronJob, who string) (store.Operation, error) {
	if busy := s.runner.Busy(v.ID); busy != "" {
		if op, err := s.st.Op(ctx, busy); err == nil && op.Kind == "delete" {
			return op, &ops.BusyError{Op: op}
		}
	}
	return s.runner.Start(ctx, ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "job:" + j.Name, Actor: who,
		Revision: v.DeployedRevision, Steps: []string{"Run " + j.Name}, Lock: "job:" + v.ID + ":" + j.Name,
	}, func(ctx context.Context, rep *ops.Reporter) error {
		defer func() {
			if err := s.st.PruneJobRuns(context.WithoutCancel(ctx), v.ID, j.Name, keepJobRuns); err != nil {
				s.log.Warn("prune job runs", "err", err)
			}
		}()
		return s.eng.RunJob(ctx, rep, v, v.Spec, j)
	})
}

// endJobs cancels the running jobs of a service that is being deleted and
// waits until they are gone: they hold on to its volumes.
func (s *Server) endJobs(ctx context.Context, serviceID string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s.runner.EndLocks(ctx, "job:"+serviceID+":")
}

// JobView is one cron job with its next and latest runs.
type JobView struct {
	spec.CronJob
	Next    string            `json:"next,omitempty"`
	Running string            `json:"running,omitempty"` // op id
	Last    []store.Operation `json:"last"`
	// Deployed is false for a job that is saved but not deployed yet.
	Deployed bool `json:"deployed"`
}

// serviceJobs lists the service's cron jobs (saved and deployed) with
// their recent runs.
func (s *Server) serviceJobs(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	deployed := map[string]bool{}
	if v.DeployedRevision > 0 {
		if dsp, err := s.st.Spec(r.Context(), v.ID, v.DeployedRevision); err == nil {
			for _, j := range dsp.Cron {
				deployed[j.Name+"\x00"+j.Schedule+"\x00"+j.Command] = true
			}
		}
	}
	out := []JobView{}
	for _, j := range v.Spec.Cron {
		jv := JobView{CronJob: j, Deployed: deployed[j.Name+"\x00"+j.Schedule+"\x00"+j.Command], Last: []store.Operation{}}
		if sched, err := spec.ParseSchedule(j.Schedule); err == nil && !j.Paused {
			jv.Next = sched.Next(time.Now()).UTC().Format(time.RFC3339)
		}
		jv.Running = s.runner.Busy("job:" + v.ID + ":" + j.Name)
		if runs, err := s.st.Ops(r.Context(), store.OpFilter{ServiceID: v.ID, Job: j.Name}, 10); err == nil {
			jv.Last = runs
		}
		out = append(out, jv)
	}
	tz := time.Now().Location().String()
	if tz == "Local" {
		tz, _ = time.Now().Zone()
	}
	writeJSON(w, 200, map[string]any{"jobs": out, "timezone": tz, "zoneOffset": zoneOffset()})
	return nil
}

func zoneOffset() string {
	_, off := time.Now().Zone()
	sign := "+"
	if off < 0 {
		sign, off = "-", -off
	}
	return sign + time.Duration(off*int(time.Second)).String()
}

// runJobNow starts a job by hand, with the deployed revision's command.
func (s *Server) runJobNow(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if v.DeployedRevision == 0 {
		return errf(409, "not_deployed", "deploy the service first", "%s isn't deployed", v.Name)
	}
	dsp, err := s.st.Spec(r.Context(), v.ID, v.DeployedRevision)
	if err != nil {
		return err
	}
	name := r.PathValue("job")
	for _, j := range dsp.Cron {
		if j.Name == name {
			v.Spec = dsp
			op, err := s.startJob(r.Context(), v, j, actor(r))
			if err != nil {
				return err
			}
			writeJSON(w, 202, op)
			return nil
		}
	}
	hint := "list jobs with GET /services/{id}/jobs"
	for _, j := range v.Spec.Cron {
		if j.Name == name {
			hint = "it is saved but not deployed: deploy the service first"
		}
	}
	return errf(404, "not_found", hint, "%s has no deployed cron job %q", v.Name, name)
}
