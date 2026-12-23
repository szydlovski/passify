package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/s3"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// Two shared buckets in two environments: each key opens its own bucket
// and nothing of the other; stop closes the key, delete keeps the files,
// purge deletes them.
func TestE2ESharedBucket(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if exec.Command("docker", "container", "inspect", SharedStorageName).Run() == nil {
		t.Skip("a passify-storage already runs on this Docker; not touching it")
	}
	image(t, (&spec.Bucket{Version: spec.GarageVersion}).Image())
	image(t, volumeHelperImage)
	st := e.st
	runner := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	var envs []store.Environment
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", SharedStorageName).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", sharedStorageVolume).Run()
		for _, env := range envs {
			_ = exec.Command("docker", "network", "rm", envNetwork(env.ID)).Run()
		}
		_ = exec.Command("docker", "network", "rm", sharedStorageNetwork).Run()
	})
	p, err := st.CreateProject(ctx, "sharedbucket")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ = st.Environments(ctx, p.ID)
	staging, err := st.CreateEnvironment(ctx, p.ID, "staging")
	if err != nil {
		t.Fatal(err)
	}
	envs = append(envs, staging)
	op := func(s store.Service, job ops.Job) {
		t.Helper()
		o, err := runner.Start(ctx, ops.Request{ServiceID: s.ID, Kind: "test"}, job)
		if err != nil {
			t.Fatal(err)
		}
		runner.Wait()
		// There is no proxy here, and nothing else may fail.
		if o, _ = st.Op(ctx, o.ID); o.State != "succeeded" && !strings.Contains(o.Error, "caddy admin") {
			t.Fatalf("%s: %s", o.State, o.Error)
		}
	}
	add := func(envID string) (store.Service, *s3.Client) {
		t.Helper()
		// Whatever name and key someone asks for, they get their own.
		sp := &spec.Service{Kind: spec.KindBucket, Bucket: &spec.Bucket{Shared: true, Name: "files", AccessKey: "GK000000000000000000000000", SecretKey: "s"},
			Domains: []spec.Domain{{Host: envID[len(envID)-5:] + ".example.com", Port: spec.BucketWebPort}}}
		sp.Normalize("files")
		if err := sp.Validate(); err != nil {
			t.Fatal(err)
		}
		s, err := st.CreateService(ctx, envID, "files", "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		op(s, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, s.Spec, 1) })
		if s, err = st.Service(ctx, s.ID); err != nil || s.DeployedRevision != 1 {
			t.Fatalf("not deployed: %v", err)
		}
		b := s.Spec.Bucket
		return s, &s3.Client{Endpoint: "http://" + storageIP(t, SharedStorageName) + ":3900", Region: b.RegionName(), Bucket: b.Name, Key: b.AccessKey, Secret: b.SecretKey, HTTP: http.DefaultClient}
	}
	a, ac := add(envs[0].ID)
	b, bc := add(staging.ID)
	if ac.Bucket == bc.Bucket || ac.Key == bc.Key || ac.Key == "GK000000000000000000000000" {
		t.Fatalf("they share a name or key: %s %s", ac.Bucket, bc.Bucket)
	}
	put := func(c *s3.Client, key, text string) error {
		return c.Put(ctx, key, http.Header{"Content-Type": {"text/plain"}}, strings.NewReader(text), int64(len(text)))
	}
	get := func(c *s3.Client, key string) (string, error) {
		res, err := c.Get(ctx, key)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		return string(b), err
	}
	odd := []string{"index.html", "a b/ż+%.txt", "x//y", "é&?#=.bin"}
	for _, k := range odd {
		if err := put(ac, k, "hello "+k); err != nil {
			t.Fatalf("put %q: %v", k, err)
		}
		if got, err := get(ac, k); err != nil || got != "hello "+k {
			t.Fatalf("get %q: %q %v", k, got, err)
		}
	}
	var keys []string
	if err := ac.Walk(ctx, func(o s3.Object) error { keys = append(keys, o.Key); return nil }); err != nil || len(keys) != len(odd) {
		t.Fatalf("list %q %v", keys, err)
	}

	// Staging's key on production's bucket: no reading, listing, writing or
	// deleting, and no new buckets.
	thief := *bc
	thief.Bucket = ac.Bucket
	denied := func(what string, err error) {
		t.Helper()
		var se *s3.Error
		if !errors.As(err, &se) || se.Status != http.StatusForbidden {
			t.Errorf("%s with another service's key: %v", what, err)
		}
	}
	_, err = get(&thief, "index.html")
	denied("read", err)
	denied("list", thief.Walk(ctx, func(s3.Object) error { return nil }))
	denied("write", put(&thief, "evil", "x"))
	denied("delete", thief.Delete(ctx, "index.html"))
	fresh := *bc
	fresh.Bucket = "brand-new"
	if err := put(&fresh, "", ""); err == nil {
		t.Error("a key made a bucket of its own")
	}

	// Public files are served to the proxy alone, by the bucket's own name.
	addr := e.storageAddr(ctx).String()
	web := func(at, host string) (int, string) {
		out, err := exec.Command("docker", "run", "--rm", "--network", at, volumeHelperImage, "wget", "-T", "3", "-qO-", "--header", "Host: "+host, "http://"+addr+":3902/").CombinedOutput()
		if err != nil {
			return 0, string(out)
		}
		return 200, string(out)
	}
	if code, body := web(sharedStorageNetwork, bucketWebHost(a.Spec.Bucket)); code != 200 || body != "hello index.html" {
		t.Errorf("website: %d %s", code, body)
	}
	if code, body := web(envNetwork(staging.ID), bucketWebHost(a.Spec.Bucket)); code == 200 {
		t.Errorf("another environment gets around the proxy: %s", body)
	}
	if c, err := net.DialTimeout("tcp", net.JoinHostPort(envIP(t, staging.ID), "3902"), time.Second); err == nil {
		c.Close()
		t.Error("public files are served in the environments")
	}
	routes, err := e.Routes(ctx)
	if err != nil || len(routes) != 2 {
		t.Fatalf("routes %+v %v", routes, err)
	}
	for _, r := range routes {
		want := a
		if r.ServiceID == b.ID {
			want = b
		}
		if r.Upstream != addr+":3902" || r.UpstreamHost != bucketWebHost(want.Spec.Bucket) {
			t.Errorf("route %+v", r)
		}
	}

	// A dedicated bucket: public files by domain, and backups of either kind
	// go into the other. Files that aren't in a backup stay.
	own := &spec.Service{Kind: spec.KindBucket, Bucket: &spec.Bucket{Name: "own", AccessKey: "GK" + secret.Hex(12), SecretKey: secret.Hex(32)}, Domains: []spec.Domain{{Host: "own.example.com", Port: spec.BucketWebPort}}}
	own.Normalize("own")
	c, err := st.CreateService(ctx, envs[0].ID, "own", "test", own)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("sh", "-c", "docker rm -f $(docker ps -aq --filter label="+LabelService+"="+c.ID+"); docker volume rm "+volumeName(c.ID, "data")+"; docker network rm "+envNetwork(envs[0].ID)).Run()
	})
	for range 2 { // the second time on the volume of the first
		op(c, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, c, c.Spec, 1) })
	}
	var file bytes.Buffer
	if err := e.DumpBucket(ctx, a.ID, a.Spec.Bucket, &file); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	if err := e.RestoreBucket(ctx, c.ID, c.Spec.Bucket, bytes.NewReader(file.Bytes()), &said); err != nil || !strings.HasPrefix(said.String(), "4 files") {
		t.Fatalf("restore into a dedicated one: %v %s", err, said.String())
	}
	req, _ := http.NewRequest(http.MethodGet, "http://"+storageIP(t, e.Live(c.ID))+":3902/", nil)
	req.Host = "own.example.com"
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/plain" {
		t.Errorf("a dedicated bucket's website: %v %+v", err, res)
	}
	file.Reset()
	if err := e.DumpBucket(ctx, c.ID, c.Spec.Bucket, &file); err != nil {
		t.Fatal(err)
	}
	if err := put(ac, "since", "then"); err != nil {
		t.Fatal(err)
	}
	if err := ac.Delete(ctx, odd[1]); err != nil {
		t.Fatal(err)
	}
	if err := e.RestoreBucket(ctx, a.ID, a.Spec.Bucket, &file, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, err := get(ac, odd[1]); err != nil || got != "hello "+odd[1] {
		t.Errorf("not back: %q %v", got, err)
	}
	if got, err := get(ac, "since"); err != nil || got != "then" {
		t.Errorf("a restore took a newer file away: %q %v", got, err)
	}
	if err := ac.Delete(ctx, "since"); err != nil {
		t.Fatal(err)
	}

	// A size limit holds.
	limited := cloneSpec(b.Spec)
	limited.Bucket.Quota = 1
	op(b, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, b, limited, 1) })
	if err := bc.Put(ctx, "big", nil, io.LimitReader(zeros{}, 1<<30+1), 1<<30+1); err == nil {
		t.Error("wrote more than the limit")
	}

	// Stop closes it for its own key as well, and only it.
	op(a, func(ctx context.Context, rep *ops.Reporter) error { return e.Stop(ctx, rep, a, a.Spec) })
	_, err = get(ac, "index.html")
	denied("a stopped bucket's", err)
	if err := put(bc, "x", "y"); err != nil {
		t.Errorf("the other bucket: %v", err)
	}
	sts, _ := e.Statuses(ctx)
	if sts[a.ID].State != "stopped" || sts[b.ID].State != "running" {
		t.Errorf("states %+v %+v", sts[a.ID], sts[b.ID])
	}
	op(a, func(ctx context.Context, rep *ops.Reporter) error { return e.Start(ctx, rep, a, a.Spec) })
	if got, err := get(ac, "index.html"); err != nil || got != "hello index.html" {
		t.Errorf("after a start: %q %v", got, err)
	}
	if running, use := e.SharedStorage(ctx); !running || use[ac.Bucket].Objects != 4 {
		t.Errorf("use %v %+v", running, use)
	}

	// A bucket being deleted isn't opened again by someone else's deploy.
	if err := e.closeBucket(ctx, a, a.Spec.Bucket); err != nil {
		t.Fatal(err)
	}
	e.syncSharedWebsites(ctx)
	if code, body := web(sharedStorageNetwork, bucketWebHost(a.Spec.Bucket)); code == 200 {
		t.Errorf("a closed bucket is public again: %s", body)
	}

	// Killed while it was made, the server has no configuration: the next
	// deploy puts it in.
	recreateWithoutConfig(t, e)
	op(b, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, b, b.Spec, 1) })
	if got, err := get(bc, "index.html"); err == nil {
		t.Errorf("staging has an index: %s", got)
	}

	// Deleted without purge the files stay, closed; with purge they go.
	op(a, func(ctx context.Context, rep *ops.Reporter) error { return e.Remove(ctx, rep, a, a.Spec, false, false) })
	if _, err := get(ac, "index.html"); err == nil {
		t.Error("a deleted service's key still works")
	}
	if info, err := e.bucketInfo(ctx, SharedStorageName, ac.Bucket); err != nil || info.Objects != 4 || len(info.GlobalAliases) != 1 {
		t.Errorf("kept bucket %+v %v", info, err)
	}
	for i := range 30 {
		if err := put(bc, strings.Repeat("d/", i)+"f", "x"); err != nil {
			t.Fatal(err)
		}
	}
	op(b, func(ctx context.Context, rep *ops.Reporter) error { return e.Remove(ctx, rep, b, b.Spec, true, false) })
	names, err := e.bucketNames(ctx)
	if err != nil || names[bc.Bucket] || !names[ac.Bucket] {
		t.Errorf("buckets %v %v", names, err)
	}
	if n, err := e.DropBucket(ctx, ac.Bucket); err != nil || n != 4 {
		t.Errorf("delete the kept files: %d %v", n, err)
	}
	if _, err := e.DropBucket(ctx, ac.Bucket); !errors.Is(err, ErrNoBucket) {
		t.Errorf("again: %v", err)
	}
	out, err := e.garage(ctx, SharedStorageName, "key", "list")
	if err != nil || strings.Contains(out, "GK") {
		t.Errorf("keys are left: %s %v", out, err)
	}
	var left []byte
	for range 20 {
		if left, _ = exec.Command("docker", "ps", "-aq", "--filter", "name=passify-pipe-").Output(); len(bytes.TrimSpace(left)) == 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if len(bytes.TrimSpace(left)) > 0 {
		t.Errorf("helper containers are left: %s", left)
	}
	e.RemoveEnvNetwork(ctx, staging.ID)
	if exec.Command("docker", "network", "inspect", envNetwork(staging.ID)).Run() == nil {
		t.Error("the shared server kept staging's network alive")
	}
}

// recreateWithoutConfig leaves the storage server as a passifyd killed in
// the middle of making it would.
func recreateWithoutConfig(t *testing.T, e *Engine) {
	t.Helper()
	image := (&spec.Bucket{Version: spec.GarageVersion}).Image()
	for _, args := range [][]string{{"rm", "-f", SharedStorageName},
		{"create", "--name", SharedStorageName, "--network", sharedStorageNetwork, "--ip", e.storageAddr(context.Background()).String(),
			"-v", sharedStorageVolume + ":" + spec.BucketDataDir, image}} {
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", args, out)
		}
	}
}

func envIP(t *testing.T, env string) string {
	t.Helper()
	out, err := exec.Command("docker", "inspect", "-f", `{{(index .NetworkSettings.Networks "`+envNetwork(env)+`").IPAddress}}`, SharedStorageName).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func storageIP(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", name).Output()
	if err != nil || len(strings.Fields(string(out))) == 0 {
		t.Fatalf("no address: %v", err)
	}
	return strings.Fields(string(out))[0]
}
