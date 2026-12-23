package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"passify/internal/metrics"
	"passify/internal/store"
	"passify/internal/traffic"
	"passify/scripts/internal/testserver"
)

// writeHistory puts n finished operations with their logs, and as many
// metrics and as much traffic as Passify ever keeps, into the database of a
// stopped server.
func (l *lab) writeHistory(n int) error {
	dir, err := os.MkdirTemp("", "stress-db")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "passify.db")
	box := l.Name + "-main"
	// Stopping folded the write-ahead log into the file.
	if _, err := testserver.Run("docker", "cp", "-q", box+":/data/passify.db", path); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rnd := rand.New(rand.NewPCG(1, 2)) // the same history every time
	if err := l.writeOps(tx, rnd, n); err != nil {
		return err
	}
	if err := l.writeMetrics(tx, rnd); err != nil {
		return err
	}
	if err := l.writeTraffic(tx, rnd); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	if _, err := testserver.Run("docker", "cp", "-q", path, box+":/data/passify.db"); err != nil {
		return err
	}
	_, err = l.Sh("main", "rm -f /data/passify.db-wal /data/passify.db-shm")
	return err
}

func (l *lab) writeOps(tx *sql.Tx, rnd *rand.Rand, n int) error {
	now := time.Now().UTC()
	stamp := func(t time.Time) string { return t.Format(time.RFC3339Nano) }
	kinds := []string{"deploy", "deploy", "deploy", "restart", "stop", "start"}
	for i := range n {
		svc := rnd.IntN(len(l.ids))
		at := now.Add(-time.Duration(n-i) * 365 * 24 * time.Hour / time.Duration(n))
		var steps []store.Step
		for _, s := range []string{"Pull image", "Start container", "Wait until healthy", "Switch traffic", "Remove old container"} {
			steps = append(steps, store.Step{Name: s, State: "done", Started: stamp(at), Finished: stamp(at.Add(time.Second))})
		}
		raw, _ := json.Marshal(steps)
		state, failure := "succeeded", ""
		if i%50 == 0 {
			state, failure = "failed", "container exited with code 1"
		}
		id := store.NewID("op")
		var project string
		if err := tx.QueryRow(`SELECT e.project_id FROM services s JOIN environments e ON e.id=s.env_id WHERE s.id=?`, l.ids[svc]).Scan(&project); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO operations(id,service_id,project_id,target,kind,state,steps,error,actor,revision,image,created_at,started_at,finished_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, l.ids[svc], project, fmt.Sprintf("%s.production.app-%03d", l.projects[svc/5], svc),
			kinds[rnd.IntN(len(kinds))], state, string(raw), failure, "GitHub push", 1, appImage, stamp(at), stamp(at), stamp(at.Add(20*time.Second))); err != nil {
			return err
		}
		for seq := range 30 {
			if _, err := tx.Exec(`INSERT INTO op_logs(op_id,seq,ts,line) VALUES(?,?,?,?)`, id, seq+1, stamp(at),
				"#12 [build 4/9] RUN npm ci --no-audit --no-fund and a line about as long as builds print"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *lab) writeMetrics(tx *sql.Tx, rnd *rand.Rand) error {
	now := time.Now().Unix()
	for _, r := range []struct{ res, keep int64 }{{15, 26 * 3600}, {300, 31 * 24 * 3600}} {
		for ts := now - r.keep; ts < now; ts += r.res {
			s := metrics.Sample{T: ts, CPU: rnd.Float64() * 100, Load1: rnd.Float64() * 4, MemUsed: 3 << 30, MemTotal: 4 << 30,
				Net:      map[string]metrics.Rate{"eth0": {Rx: rnd.Float64() * 1e6, Tx: rnd.Float64() * 1e6}},
				Disks:    map[string]metrics.Disk{"/data": {Used: 30 << 30, Total: 42 << 30}},
				Services: map[string]metrics.Usage{}}
			for _, id := range l.ids {
				s.Services[id] = metrics.Usage{CPU: rnd.Float64() * 10, Memory: 50 << 20}
			}
			b, _ := json.Marshal(s)
			if _, err := tx.Exec(`INSERT OR REPLACE INTO metrics(server,res,ts,data) VALUES('local',?,?,?)`, r.res, ts, string(b)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *lab) writeTraffic(tx *sql.Tx, rnd *rand.Rand) error {
	now := time.Now().UTC()
	counts := func() traffic.Counts {
		n := int64(100 + rnd.IntN(1000))
		c := traffic.Counts{Requests: n, S2xx: n * 9 / 10, S4xx: n - n*9/10, Bytes: n * 20_000, DurMS: float64(n) * 30, Latency: make([]int64, len(traffic.LatencyBounds)+1)}
		c.Latency[3] = n
		return c
	}
	put := func(table, column, id string, at time.Time, v any) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO `+table+`(service_id, ts, `+column+`) VALUES(?,?,?)`, id, at.Unix(), v)
		return err
	}
	for _, id := range l.ids {
		for at := now.Add(-48 * time.Hour).Truncate(time.Minute); at.Before(now); at = at.Add(time.Minute) {
			b, _ := json.Marshal(counts())
			if err := put("traffic_minutes", "data", id, at, string(b)); err != nil {
				return err
			}
		}
		for at := now.Add(-90 * 24 * time.Hour).Truncate(time.Hour); at.Before(now); at = at.Add(time.Hour) {
			h := traffic.Hour{Counts: counts(), Paths: map[string]*traffic.PathCount{}, Referrers: map[string]int64{"example.com": 5}}
			for p := range 60 {
				h.Paths[fmt.Sprintf("/section-%d/page-%d", p%7, p)] = &traffic.PathCount{Requests: 5, DurMS: 100}
			}
			b, _ := json.Marshal(h)
			if err := put("traffic_hours", "data", id, at, string(b)); err != nil {
				return err
			}
		}
		for at := now.Add(-90 * 24 * time.Hour).Truncate(24 * time.Hour); at.Before(now); at = at.Add(24 * time.Hour) {
			v := traffic.NewHLL()
			for i := range 200 {
				v.Add([]byte("salt"), fmt.Sprint(i, rnd.Int()))
			}
			if err := put("traffic_days", "visitors", id, at, v.Bytes()); err != nil {
				return err
			}
		}
	}
	return nil
}
