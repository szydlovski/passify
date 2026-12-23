package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"passify/internal/alert"
	"passify/internal/engine"
	"passify/internal/fleet"
	"passify/internal/store"
	"passify/internal/uptime"
)

// The checks behind three alerts: another server stopped reporting or can't
// be reached, a site
// doesn't answer, a certificate is about to expire.

const (
	serverSilence = 2 * time.Minute // agents report every 15 seconds
	bootQuiet     = 3 * time.Minute // everything looks late right after a start
	certDays      = 14 * 24 * time.Hour
)

// WatchLoop runs the checks until ctx ends.
func (s *Server) WatchLoop(ctx context.Context) {
	if s.alerts == nil {
		return
	}
	boot := time.Now()
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	hour := time.NewTicker(time.Hour)
	defer hour.Stop()
	go s.watchCertificates(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-hour.C:
			if u := s.uptimeChecker(); u != nil {
				_ = u.Prune(ctx, now)
			}
		case now := <-minute.C:
			if now.Sub(boot) >= bootQuiet {
				s.checkServers(ctx, now)
				s.checkSites(ctx)
			}
		}
	}
}

func (s *Server) alertLink(path string) string {
	if h := s.eng.PanelHost(context.Background()); h != "" {
		return "https://" + h + path
	}
	return ""
}

// ---- servers ----

const serverProblem = "server:"

func (s *Server) checkServers(ctx context.Context, now time.Time) {
	cfg, err := s.alerts.Config(ctx)
	if err != nil {
		return
	}
	servers, err := s.st.RemoteServers(ctx)
	if err != nil {
		return
	}
	s.alerts.KeepProblems(ctx, serverProblem, func(k string) bool {
		return cfg.ServerOffline && slices.ContainsFunc(servers, func(r store.RemoteServer) bool { return serverProblem+r.ID == k })
	})
	if !cfg.ServerOffline {
		return
	}
	for _, r := range servers {
		if r.LastSeen.IsZero() {
			continue // never joined
		}
		key := serverProblem + r.ID
		if now.Sub(r.LastSeen) <= serverSilence {
			if reach := s.reach(r.ID); reach.Known && !reach.OK {
				if now.Sub(reach.Since) > serverSilence {
					s.alerts.Raise(ctx, key, reach.Since, alert.Alert{Kind: "server_offline", Severity: "critical", Title: "Server " + r.Name + " can't be reached",
						Message: "It still reports, but the private network to it has been down since " + reach.Since.UTC().Format("2 Jan 15:04 UTC") + ". " + s.servicesThere(ctx, r), Link: s.alertLink("/servers/" + r.ID)})
				}
				continue // and one that was offline isn't back yet
			}
			s.alerts.Resolve(ctx, key, func(since time.Time) alert.Alert {
				return alert.Alert{Kind: "server_online", Severity: "info", Title: "Server " + r.Name + " is back",
					Message: "It was offline for " + lasted(now.Sub(since)) + ".", Link: s.alertLink("/servers/" + r.ID)}
			})
			continue
		}
		msg := "It hasn't reported since " + r.LastSeen.UTC().Format("2 Jan 15:04 UTC") + ". " + s.servicesThere(ctx, r)
		s.alerts.Raise(ctx, key, r.LastSeen, alert.Alert{Kind: "server_offline", Severity: "critical", Title: "Server " + r.Name + " is offline",
			Message: msg, Link: s.alertLink("/servers/" + r.ID)})
	}
}

// reach is whether a server answers over the private network.
func (s *Server) reach(id string) fleet.Reach {
	switch {
	case s.reachOf != nil:
		return s.reachOf(id)
	case s.fleet == nil:
		return fleet.Reach{}
	}
	return s.fleet.Reach(id)
}

func (s *Server) servicesThere(ctx context.Context, r store.RemoteServer) string {
	if names := s.runningOn(ctx, r); len(names) > 0 {
		return "Services there: " + listed(names, 10) + "."
	}
	return "No services run there."
}

// runningOn names the services that run on a server.
func (s *Server) runningOn(ctx context.Context, r store.RemoteServer) []string {
	svcs, err := s.st.AllDeployed(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, v := range svcs {
		if v.Desired == "running" && (s.eng.Placement(v.ID) == r.ID || v.Spec != nil && v.Spec.Server == r.Name) {
			out = append(out, target(v))
		}
	}
	return out
}

func listed(names []string, most int) string {
	if len(names) <= most {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
}

func lasted(d time.Duration) string {
	unit := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	m := int(d.Round(time.Minute).Minutes())
	switch {
	case m < 1:
		return "under a minute"
	case m < 60:
		return unit(m, "minute")
	case m < 48*60:
		if m%60 == 0 {
			return unit(m/60, "hour")
		}
		return unit(m/60, "hour") + " " + unit(m%60, "minute")
	}
	return unit(m/60/24, "day")
}

// ---- sites ----

const siteProblem = "site:"

func siteKey(t uptime.Target) string { return siteProblem + t.ServiceID + " " + t.Key() }

func uptimeKey(t engine.UptimeTarget) string { return t.Host + t.Path }

func (s *Server) uptimeChecker() *uptime.Checker {
	s.previews.mu.Lock()
	defer s.previews.mu.Unlock()
	if s.previews.uptime == nil {
		c, err := uptime.New(s.st.DB(), uptime.Changes{Down: s.siteDown, Up: s.siteUp})
		if err != nil {
			s.log.Error("uptime checks", "err", err)
			return nil
		}
		s.previews.uptime = c
	}
	return s.previews.uptime
}

func (s *Server) checkSites(ctx context.Context) {
	c := s.uptimeChecker()
	ts, err := s.eng.UptimeTargets(ctx)
	if err != nil || c == nil {
		return
	}
	wanted := map[string]bool{}
	var ask []uptime.Target
	for _, t := range ts {
		x := uptime.Target{ServiceID: t.Service.ID, Service: target(t.Service), Host: t.Host, Path: t.Path, Status: t.Status,
			HTTPS: t.HTTPS, Edge: t.Edge, Addr: s.eng.ProxyAddr(t.HTTPS)}
		wanted[siteKey(x)] = true
		if t.Asleep || s.runner.Busy(t.Service.ID) != "" {
			continue // being deployed, restarted or woken
		}
		if !t.Routed {
			x.Down = "nothing of the service is running"
		}
		if tok := s.ProbeToken(ctx, t.Service.ID, t.Host); tok != "" {
			x.Cookie = &http.Cookie{Name: probeCookie, Value: tok}
		}
		ask = append(ask, x)
	}
	s.alerts.KeepProblems(ctx, siteProblem, func(k string) bool { return wanted[k] })
	c.Check(ctx, ask)
}

func (s *Server) siteDown(ctx context.Context, t uptime.Target, since time.Time, r uptime.Result) {
	s.alerts.Raise(ctx, siteKey(t), since, alert.Alert{Kind: "site_down", Severity: "critical", Title: t.Host + " is down",
		Message: fmt.Sprintf("%s has failed since %s: %s. It is served by %s.", t.URL(), since.UTC().Format("2 Jan 15:04 UTC"), r.Error, t.Service),
		Link:    s.alertLink(servicePath(t.Service))})
}

// servicePath is a service's page in the panel.
func servicePath(ref string) string { return "/p/" + strings.ReplaceAll(ref, ".", "/") }

func (s *Server) siteUp(ctx context.Context, t uptime.Target, r uptime.Result) {
	s.alerts.Resolve(ctx, siteKey(t), func(since time.Time) alert.Alert {
		return alert.Alert{Kind: "site_up", Severity: "info", Title: t.Host + " is up again",
			Message: fmt.Sprintf("%s answers again. It was down for %s.", t.URL(), lasted(r.At.Sub(since))),
			Link:    s.alertLink(servicePath(t.Service))}
	})
}

// serviceUptime: GET /api/v1/services/{id}/uptime?range=24h|7d|30d, one
// report per checked domain.
func (s *Server) serviceUptime(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	span := trafficRange(r)
	if _, ok := uptime.Ranges[span]; !ok {
		return errf(400, "bad_range", "", "range must be 24h, 7d or 30d")
	}
	c := s.uptimeChecker()
	if c == nil {
		return errf(503, "uptime_unavailable", "", "uptime checks are not available on this server")
	}
	out := []uptime.Report{}
	if v.DeployedRevision > 0 {
		sp, err := s.st.Spec(r.Context(), v.ID, v.DeployedRevision)
		if err != nil {
			return err
		}
		v.Spec = sp
		for _, t := range s.eng.UptimeTargetsOf(r.Context(), v) {
			rep, err := c.Report(r.Context(), v.ID, uptimeKey(t), span, time.Now())
			if err != nil {
				return err
			}
			out = append(out, rep)
		}
	}
	writeJSON(w, 200, map[string]any{"range": span, "targets": out})
	return nil
}

// ---- certificates ----

const certProblem = "cert:"

// watchCertificates looks at every certificate once a day, the first time
// half an hour after the start or after the alert was turned on.
func (s *Server) watchCertificates(ctx context.Context) {
	var last time.Time
	for sleep(ctx, 30*time.Minute) {
		cfg, err := s.alerts.Config(ctx)
		if err != nil {
			continue
		}
		if !cfg.Certificates {
			s.alerts.KeepProblems(ctx, certProblem, func(string) bool { return false })
			last = time.Time{}
			continue
		}
		if time.Since(last) < 24*time.Hour-time.Minute {
			continue
		}
		hosts, err := s.eng.CertificateHosts(ctx)
		if err != nil {
			continue
		}
		s.alerts.KeepProblems(ctx, certProblem, func(k string) bool { return slices.Contains(hosts, strings.TrimPrefix(k, certProblem)) })
		last = time.Now()
		again := s.checkCertificates(ctx, hosts, false)
		if len(again) == 0 {
			continue
		}
		// A domain added a minute ago has none yet: look twice.
		if !sleep(ctx, 15*time.Minute) {
			return
		}
		if now, err := s.eng.CertificateHosts(ctx); err == nil {
			again = slices.DeleteFunc(again, func(h string) bool { return !slices.Contains(now, h) })
		}
		s.checkCertificates(ctx, again, true)
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// checkCertificates alerts about hosts whose certificate runs out soon,
// and, when sure, about those with none; else it returns the latter.
func (s *Server) checkCertificates(ctx context.Context, hosts []string, sure bool) (none []string) {
	var why map[string]string
	reason := func(host string) string {
		if why == nil {
			if why = s.eng.CertificateErrors(ctx); why == nil {
				why = map[string]string{}
			}
			if own, err := s.eng.Certificates(ctx); err == nil {
				for h, c := range own {
					if c.State == "error" && c.Message != "" {
						why[h] = c.Message
					}
				}
			}
		}
		if m := why[host]; m != "" {
			return " The last attempt failed: " + m
		}
		return " Check that the domain points at this server and that ports 80 and 443 reach it."
	}
	for _, h := range hosts {
		c, err := s.eng.ServedCertificate(ctx, h)
		if err != nil {
			return nil // the proxy doesn't answer: that isn't about certificates
		}
		now := time.Now()
		a := alert.Alert{Kind: "certificate", Severity: "warning", Link: s.alertLink("/settings/domains")}
		switch {
		case c.NotAfter.IsZero():
			if !sure {
				none = append(none, h)
				continue
			}
			a.Title = h + " has no certificate"
			a.Message = "Visitors can't open it over HTTPS." + reason(h)
		case !expiresSoon(c, now):
			s.alerts.Resolve(ctx, certProblem+h, nil)
			continue
		case c.NotAfter.Before(now):
			a.Severity = "critical"
			a.Title = "The certificate of " + h + " has expired"
			a.Message = "Browsers warn every visitor since " + c.NotAfter.UTC().Format("2 Jan") + "." + reason(h)
		default:
			a.Title = fmt.Sprintf("The certificate of %s expires in %s", h, lasted(c.NotAfter.Sub(now)))
			a.Message = "It should have been renewed by now." + reason(h)
		}
		s.alerts.Raise(ctx, certProblem+h, now, a)
	}
	return none
}

// expiresSoon: under 14 days left, or under a quarter of its life for
// certificates that never last that long.
func expiresSoon(c engine.ServedCertificate, now time.Time) bool {
	return c.NotAfter.Sub(now) < min(certDays, c.NotAfter.Sub(c.NotBefore)/4)
}
