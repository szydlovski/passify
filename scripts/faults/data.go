package main

import (
	"fmt"
	"strings"
	"time"
)

type backupRun struct {
	ID, State, Error string
	Items            []struct{ Name string } // the file's name
}

func (l *lab) runs(kind string) ([]backupRun, error) {
	var raw struct {
		System, Apps struct {
			Running string
			Runs    []backupRun
		}
	}
	err := l.API("GET", "/backups", nil, &raw)
	if kind == "system" {
		return raw.System.Runs, err
	}
	return raw.Apps.Runs, err
}

// runningBackup is the run that is really in progress, if any.
func (l *lab) runningBackup(kind string) string {
	var a struct{ System, Apps struct{ Running string } }
	_ = l.API("GET", "/backups", nil, &a)
	if kind == "system" {
		return a.System.Running
	}
	return a.Apps.Running
}

// startBackup begins a backup and returns the newest run before it.
func (l *lab) startBackup(kind string) (string, error) {
	rs, err := l.runs(kind)
	if err != nil {
		return "", err
	}
	last := ""
	if len(rs) > 0 {
		last = rs[0].ID
	}
	// Runs are named after the second they start in.
	time.Sleep(1100 * time.Millisecond)
	return last, l.API("POST", "/backups/run", map[string]string{"kind": kind}, nil)
}

func (l *lab) finishBackup(kind, last string) (backupRun, error) {
	var r backupRun
	err := within(90*time.Second, func() error {
		rs, err := l.runs(kind)
		if err != nil {
			return err
		}
		if len(rs) == 0 || rs[0].ID == last || rs[0].State == "running" {
			return fmt.Errorf("the %s backup doesn't end", kind)
		}
		r = rs[0]
		return nil
	})
	if err == nil && r.State != "succeeded" {
		err = fmt.Errorf("the %s backup %s: %s", kind, r.State, r.Error)
	}
	return r, err
}

// fillData makes a database of some size and an app with a volume, both in
// the backup, and returns their ids.
func (l *lab) fillData() (db, app string, err error) {
	if err = l.project(); err != nil {
		return
	}
	if db, err = l.create("db", postgres()); err != nil {
		return
	}
	var out string
	if out, err = l.psql(db, "create table t(v text); insert into t values ('kept'); create table big as select i, md5(i::text) m, repeat(md5(i::text), 8) r from generate_series(1,400000) i"); err != nil {
		return db, "", fmt.Errorf("%w %s", err, out)
	}
	spec := web("web.faults.test", "here.")
	spec["volumes"] = []map[string]any{{"name": "data", "target": "/data"}}
	if app, err = l.create("web", spec); err != nil {
		return
	}
	if err = l.inApp(app, "echo kept > /data/file; head -c 100000000 /dev/urandom > /data/big"); err != nil {
		return
	}
	for id, what := range map[string]map[string]any{db: {"databases": []string{"app"}}, app: {"volumes": []string{"data"}}} {
		what["enabled"], what["hour"] = true, 2
		if err = l.API("PUT", "/backups/apps/services/"+id, what, nil); err != nil {
			return
		}
	}
	return
}

func (l *lab) inApp(id, cmd string) error {
	out, err := l.Sh("main", `docker exec $(docker ps -q --filter label=dev.passify.service=`+id+` | head -1) sh -c '`+cmd+`'`)
	if err != nil {
		return fmt.Errorf("%w %s", err, out)
	}
	return nil
}

func killBackup(l *lab) error {
	db, app, err := l.fillData()
	if err != nil {
		return err
	}
	for _, kind := range []string{"apps", "system"} {
		if kind == "system" { // enough that a backup of it takes a while
			if _, err := l.Sh("main", "head -c 200000000 /dev/urandom > /data/extra"); err != nil {
				return err
			}
		}
		last, err := l.startBackup(kind)
		if err != nil {
			return err
		}
		began := time.Now()
		if _, err := l.finishBackup(kind, last); err != nil {
			return err
		}
		took := time.Since(began)
		before, err := l.stuff()
		if err != nil {
			return err
		}
		const kills = 6
		for i := range kills {
			wait := took * time.Duration(i) / kills
			when := fmt.Sprintf("%s backup, killed after %dms of %dms", kind, wait.Milliseconds(), took.Milliseconds())
			last, err := l.startBackup(kind)
			if err != nil {
				l.problem("%s: it can't be started: %v", when, err)
				return nil
			}
			time.Sleep(wait)
			if err := l.kill(); err != nil {
				return err
			}
			if !l.back(when) {
				return fmt.Errorf("Passify doesn't start again")
			}
			if err := within(5*time.Second, func() error {
				rs, err := l.runs(kind)
				if err != nil {
					return err
				}
				for _, r := range rs {
					if r.ID > last && r.State == "running" && r.ID != l.runningBackup(kind) {
						return fmt.Errorf("run %s is shown as running for ever", r.ID)
					}
				}
				return nil
			}); err != nil {
				l.problem("%s: %v", when, err)
			}
			rs, err := l.runs(kind)
			if err != nil {
				return err
			}
			if len(rs) > 0 && rs[0].ID != last && rs[0].State == "succeeded" {
				l.miss(when)
			}
			if len(rs) == 0 || rs[0].ID == last {
				l.problem("%s: nothing in the list says that a backup was cut short", when)
			}
			if err := within(20*time.Second, l.rows(db, "kept")); err != nil {
				l.problem("%s: %v", when, err)
			}
			if err := l.inApp(app, "grep -q kept /data/file"); err != nil {
				l.problem("%s: the volume: %v", when, err)
			}
		}
		last, err = l.startBackup(kind)
		if err == nil {
			_, err = l.finishBackup(kind, last)
		}
		if err != nil {
			l.problem("the next %s backup after %d kills: %v", kind, kills, err)
		}
		l.say("%s backup: killed %d times", kind, kills)
		if err := l.grown(before, kills); err != nil {
			return err
		}
		if out, err := l.Sh("main", `cd /data/backups 2>/dev/null && find . \( -name '*.tmp' -o -name '*.part*' -o -name '*partial*' \) | head`); err == nil && strings.TrimSpace(out) != "" {
			l.problem("unfinished files stay with the backups: %s", strings.Join(strings.Fields(out), " "))
		}
	}
	return nil
}

func killRestore(l *lab) error {
	db, app, err := l.fillData()
	if err != nil {
		return err
	}
	last, err := l.startBackup("apps")
	if err != nil {
		return err
	}
	run, err := l.finishBackup("apps", last)
	if err != nil {
		return err
	}
	file := map[string]string{}
	for _, it := range run.Items {
		if strings.HasPrefix(it.Name, "vol-") {
			file["volume"] = it.Name
		} else {
			file["database"] = it.Name
		}
	}
	// What was there before a restore must survive one that is cut short,
	// or the restore must be repeatable: the backup still has it.
	restoreDB := func() (string, error) {
		return l.begin("POST", "/backups/restore", map[string]any{"run": run.ID, "file": file["database"], "service": db, "database": "app"})
	}
	restoreVol := func() (string, error) {
		return l.begin("POST", "/backups/restore", map[string]any{"run": run.ID, "file": file["volume"], "service": app, "volume": "data"})
	}
	again := func(when string, start func() (string, error)) {
		op, err := start()
		if err == nil {
			_, err = l.Follow(op, 3*time.Minute)
		}
		if err != nil {
			l.problem("%s: restoring again fails: %v", when, err)
		}
	}
	if err := l.killEverywhere("database restore", db,
		func(int) error { _, err := l.psql(db, "delete from t"); return err }, restoreDB,
		func(when string) error {
			if err := within(30*time.Second, func() error { _, err := l.psql(db, "select 1"); return err }); err != nil {
				l.serves(when, db, 0, func() error { return err })
			}
			again(when, restoreDB)
			if err := within(20*time.Second, l.rows(db, "kept")); err != nil {
				l.problem("%s, then restored again: %v", when, err)
			}
			if n, err := l.psql(db, "select count(*) from big"); err != nil || n != "400000" {
				l.problem("%s, then restored again: %s rows of 400000 (%v)", when, n, err)
			}
			return nil
		}); err != nil {
		return err
	}
	// A volume can only be restored while its app is stopped.
	return l.killEverywhere("volume restore", app,
		func(int) error {
			if err := l.inApp(app, "echo changed > /data/file"); err != nil {
				return err
			}
			op, err := l.begin("POST", "/services/"+app+"/stop", nil)
			if err == nil {
				_, err = l.Follow(op, time.Minute)
			}
			return err
		}, restoreVol,
		func(when string) error {
			again(when, restoreVol)
			if err := l.Deploy(app); err != nil {
				l.problem("%s, then restored again: the app doesn't deploy: %v", when, err)
			}
			l.serves(when+", then restored again", app, 30*time.Second, l.says("web.faults.test", "here."))
			if err := l.inApp(app, "grep -q kept /data/file && [ $(wc -c < /data/big) = 100000000 ]"); err != nil {
				l.problem("%s, then restored again: the volume isn't as it was: %v", when, err)
			}
			return nil
		})
}

func killUpgrade(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	// Each kill needs a database on the old version.
	fresh := func(i int) (string, error) {
		id, err := l.create(fmt.Sprintf("db-%d", i), postgres())
		if err != nil {
			return "", err
		}
		out, err := l.psql(id, "create table t(v text); insert into t values ('kept'); create table big as select i, md5(i::text) m from generate_series(1,200000) i")
		if err != nil {
			return "", fmt.Errorf("%w %s", err, out)
		}
		return id, nil
	}
	upgrade := func(id string) func() (string, error) {
		return func() (string, error) {
			return l.begin("POST", "/services/"+id+"/database/upgrade", map[string]string{"version": "17-alpine"})
		}
	}
	remove := func(id string) error {
		op, err := l.begin("DELETE", "/services/"+id+"?purge=1", nil)
		if err == nil {
			_, err = l.Follow(op, time.Minute)
		}
		return err
	}
	// The project's network stays for its next service.
	if _, err := l.create("stays", web("stays.faults.test", "here.")); err != nil {
		return err
	}
	before, err := l.stuff()
	if err != nil {
		return err
	}
	id, err := fresh(0)
	if err != nil {
		return err
	}
	ms, err := l.moments(id, upgrade(id))
	if err != nil {
		if strings.Contains(err.Error(), ": 404") || strings.Contains(err.Error(), ": 405") {
			l.say("this build has no database upgrades")
			return nil
		}
		return err
	}
	if v, err := l.psql(id, "show server_version"); err != nil || !strings.HasPrefix(v, "17") {
		l.problem("an undisturbed upgrade leaves version %q (%v)", v, err)
	}
	if err := remove(id); err != nil {
		return err
	}
	for i, m := range ms {
		when := "upgrade, killed " + m.String()
		if id, err = fresh(i + 1); err != nil {
			return err
		}
		op, err := l.killAt(id, m, upgrade(id))
		if err != nil {
			return err
		}
		if !l.back(when) {
			return fmt.Errorf("Passify doesn't start again")
		}
		l.ended(when, op)
		l.serves(when, id, 90*time.Second, l.rows(id, "kept"))
		if n, err := l.psql(id, "select count(*) from big"); err != nil || n != "200000" {
			l.problem("%s: %s rows of 200000 (%v)", when, n, err)
		}
		// Whichever version it is on now, the owner can go on.
		if v, _ := l.psql(id, "show server_version"); strings.HasPrefix(v, "16") {
			var op string
			err := within(60*time.Second, func() (err error) { op, err = upgrade(id)(); return err })
			if err == nil {
				_, err = l.Follow(op, 3*time.Minute)
			}
			if err != nil {
				l.problem("%s: upgrading again fails: %v", when, err)
			}
		} else if err := within(60*time.Second, func() error { return l.Deploy(id) }); err != nil {
			l.problem("%s: the next deploy fails: %v", when, err)
		}
		if err := within(20*time.Second, l.rows(id, "kept")); err != nil {
			l.problem("%s, then upgraded: %v", when, err)
		}
		if err := remove(id); err != nil {
			l.problem("%s: it can't be deleted: %v", when, err)
			return nil
		}
	}
	l.say("upgrade: killed at %d moments", len(ms))
	return l.grown(before, len(ms))
}
