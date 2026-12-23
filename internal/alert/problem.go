package alert

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// A problem is something that stays wrong for a while: a server that is
// offline, a site that is down. It is reported when it starts, once a day
// while it lasts, and once more when it is over. Problems are saved, so a
// restart of Passify neither repeats one nor forgets to say it is over.

const (
	keyProblems = "alerts.problems"
	repeatEvery = 23*time.Hour + 30*time.Minute // checks that run daily drift a little
	retryAfter  = 10 * time.Minute              // when nobody could be told
)

// Problem is one that is still open.
type Problem struct {
	Since time.Time `json:"since"`
	Sent  time.Time `json:"sent"` // last told
}

func (n *Notifier) loadProblems(ctx context.Context) map[string]Problem {
	if n.problems == nil {
		n.problems = map[string]Problem{}
		if b, err := n.st.Setting(context.WithoutCancel(ctx), keyProblems); err == nil {
			_ = json.Unmarshal(b, &n.problems)
		}
	}
	return n.problems
}

func (n *Notifier) saveProblems(ctx context.Context) {
	b, _ := json.Marshal(n.problems)
	if err := n.st.SetSetting(context.WithoutCancel(ctx), keyProblems, b); err != nil {
		n.log.Warn("save open problems", "err", err)
	}
}

// Open returns an open problem.
func (n *Notifier) Open(ctx context.Context, key string) (Problem, bool) {
	n.probMu.Lock()
	defer n.probMu.Unlock()
	p, ok := n.loadProblems(ctx)[key]
	return p, ok
}

// Raise reports a problem that has lasted since then: at once when it is
// new, then once a day.
func (n *Notifier) Raise(ctx context.Context, key string, since time.Time, a Alert) {
	n.probMu.Lock()
	p, open := n.loadProblems(ctx)[key]
	now := n.now()
	if open && now.Sub(p.Sent) < repeatEvery {
		n.probMu.Unlock()
		return
	}
	if !open {
		p.Since = since
	}
	p.Sent = now
	n.problems[key] = p
	n.saveProblems(ctx)
	n.probMu.Unlock()

	res, _ := n.deliver(ctx, a, Only{})
	if delivered(res) {
		return
	}
	n.probMu.Lock()
	defer n.probMu.Unlock()
	if p, ok := n.problems[key]; ok {
		p.Sent = now.Add(retryAfter - repeatEvery)
		n.problems[key] = p
		n.saveProblems(ctx)
	}
}

// Resolve ends a problem and sends the alert over makes, given since when
// it lasted. Nothing happens when it wasn't open.
func (n *Notifier) Resolve(ctx context.Context, key string, over func(since time.Time) Alert) {
	n.probMu.Lock()
	p, ok := n.loadProblems(ctx)[key]
	if ok {
		delete(n.problems, key)
		n.saveProblems(ctx)
	}
	n.probMu.Unlock()
	if !ok || over == nil {
		return
	}
	a := over(p.Since)
	if res, _ := n.deliver(ctx, a, Only{}); len(res) == 0 || delivered(res) {
		return
	}
	// The outage may have been the network's: try again for a while, since
	// nothing else will say that it is over.
	go func() {
		for _, d := range againAfter {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d):
			}
			if res, _ := n.deliver(ctx, a, Only{}); delivered(res) {
				return
			}
		}
	}()
}

var againAfter = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// delivered reports whether an alert reached anyone.
func delivered(rs []Result) bool {
	return slices.ContainsFunc(rs, func(r Result) bool { return r.OK })
}

// KeepProblems silently drops the open problems under prefix that keep
// doesn't want: a removed server, a check that was turned off.
func (n *Notifier) KeepProblems(ctx context.Context, prefix string, keep func(key string) bool) {
	n.probMu.Lock()
	defer n.probMu.Unlock()
	changed := false
	for k := range n.loadProblems(ctx) {
		if strings.HasPrefix(k, prefix) && !keep(k) {
			delete(n.problems, k)
			changed = true
		}
	}
	if changed {
		n.saveProblems(ctx)
	}
}
