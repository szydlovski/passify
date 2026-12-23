package backup

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"passify/internal/spec"
)

// addApp makes one more app with a volume that is backed up.
func (w *two) addApp(t *testing.T, name, vol string) string {
	t.Helper()
	ctx := context.Background()
	a, err := w.st.Service(ctx, w.app)
	if err != nil {
		t.Fatal(err)
	}
	sp := &spec.Service{Kind: spec.KindApp, Image: "nginx", Volumes: []spec.Volume{{Name: vol, Target: "/srv"}}}
	sp.Normalize(name)
	if err := sp.Validate(); err != nil {
		t.Fatal(err)
	}
	s, err := w.st.CreateService(ctx, a.EnvID, name, "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.st.MarkDeployed(ctx, s.ID, 1, "nginx"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: s.ID, Enabled: true, Volumes: []string{vol}}); err != nil {
		t.Fatal(err)
	}
	return s.ID
}

// Files a place refuses hold up no others.
func TestRefusedFilesBlockNothing(t *testing.T) {
	for name, refusal := range map[string]error{
		"refused":       errors.New("the file is too large (HTTP 400)"),
		"server errors": &targetError{code: codeUnreachable, msg: "the storage has a problem"},
	} {
		w := twoTargets(t, true)
		ctx := context.Background()
		w.m.SetPolicy(ctx, Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}})
		w.cloud.fail = func(n string) error {
			if strings.Contains(n, "/pg-") {
				return refusal
			}
			return nil
		}
		for range 3 {
			w.m.RunNow(ctx, Apps, "test", nil)
			w.m.sendTo(ctx, w.cloudID, nil) // the next try
		}
		n := 0
		for _, f := range w.cloud.names() {
			if strings.Contains(f, "/vol-") {
				n++
			}
		}
		if n != 3 {
			t.Errorf("%s: %d of 3 volumes arrived: %v", name, n, w.cloud.names())
		}
	}
}

// "shop" with "api-data" and "shop-api" with "data" have a file each.
func TestNamesDontCollide(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	one, two := w.addApp(t, "shop", "api-data"), w.addApp(t, "shop-api", "data")
	run, err := w.m.RunNow(ctx, Apps, "test", []string{one, two})
	if err != nil || run.State != "succeeded" || len(run.Items) != 2 {
		t.Fatalf("%v %s %+v", err, run.State, run.Items)
	}
	if run.Items[0].Name == run.Items[1].Name {
		t.Fatal("two services, one file")
	}
	for _, it := range run.Items {
		rc, err := w.m.Open(ctx, Apps, run.ID, it.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Error(err)
		}
		rc.Close()
	}
}

// Older versions named files another way: old and new ones of a volume are
// counted together, and two services that shared a name are not.
func TestRetentionAcrossNames(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	one, two := w.addApp(t, "shop", "api-data"), w.addApp(t, "shop-api", "data")
	const shared = "vol-acme.production.shop-api-data.tar.gz.pfyb"
	for d := 20; d < 26; d++ { // older than the 14 days
		at := time.Now().UTC().AddDate(0, 0, -d)
		id, svc, vol := at.Format(runIDFormat), one, "api-data"
		if d%2 == 0 {
			svc, vol = two, "data"
		}
		w.nas.files["apps/"+id+"/"+shared] = []byte("x")
		w.m.saveRun(ctx, Run{ID: id, Kind: Apps, State: "succeeded", StartedAt: at, Items: []Item{{Kind: "volume", Volume: vol, Name: shared, ServiceID: svc, Verified: true, Size: 1, Copies: []Copy{{Storage: w.nasID, OK: true}}}}})
	}
	w.m.RunNow(ctx, Apps, "test", []string{one})
	old := func() (n int) {
		for _, f := range w.nas.names() {
			if strings.HasSuffix(f, "/"+shared) {
				n++
			}
		}
		return n
	}
	// The three newest of each stay: one's new copy and two old ones, and all
	// three of two's.
	if got := old(); got != 5 {
		t.Errorf("%d old copies left: %v", got, w.nas.names())
	}
}

// Copies of a service with a long rule of its own keep it when the service
// or its backup job goes.
func TestLongRuleOutlivesPolicy(t *testing.T) {
	for _, how := range []string{"service deleted", "policy removed"} {
		w := twoTargets(t, true)
		ctx := context.Background()
		p := Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}, Targets: []Target{{Storage: w.nasID, KeepDays: 14, KeepMonths: 24}}}
		w.m.SetPolicy(ctx, p)
		run, _ := w.m.RunNow(ctx, Apps, "test", []string{w.app})
		it := run.Items[0]
		for m := 1; m <= 12; m++ {
			at := time.Now().UTC().AddDate(0, 0, -31*m)
			id := at.Format(runIDFormat)
			w.nas.files["apps/"+id+"/"+it.Name] = []byte("x")
			o := it
			o.Size, o.Copies = 1, []Copy{{Storage: w.nasID, OK: true}}
			w.m.saveRun(ctx, Run{ID: id, Kind: Apps, State: "succeeded", StartedAt: at, Items: []Item{o}})
		}
		count := func() (n int) {
			for _, k := range w.nas.names() {
				if strings.HasSuffix(k, it.Name) {
					n++
				}
			}
			return
		}
		w.m.RunNow(ctx, Apps, "test", nil)
		before := count()
		if how == "service deleted" {
			if err := w.st.DeleteService(ctx, w.app); err != nil {
				t.Fatal(err)
			}
		} else if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: w.app}); err != nil {
			t.Fatal(err)
		}
		w.m.RunNow(ctx, Apps, "test", nil)
		w.reopen(t) // it is saved, too
		w.hook()
		w.m.RunNow(ctx, Apps, "test", nil)
		if after := count(); after != before || before < 12 {
			t.Errorf("%s: %d copies before, %d after", how, before, after)
		}
		// It holds the location no longer than the others do.
		if slices.Contains(w.m.UsedBy(ctx, w.cloudID), System) {
			t.Error("unexpected use")
		}
		if how == "policy removed" {
			p.Targets = nil // back, with the usual rule
			c, err := w.m.SetPolicy(ctx, p)
			if err != nil || len(c.Retired) != 0 {
				t.Errorf("%v %+v", err, c.Retired)
			}
		}
	}
}
