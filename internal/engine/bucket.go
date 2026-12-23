package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Buckets are single-node Garage servers: one bucket, one access key.

// garageConfig is the server's configuration. The RPC secret is derived
// from the secret key, so it never has to be stored on its own.
func garageConfig(b *spec.Bucket) string {
	return storageConfig(b.SecretKey, b.RegionName(), "0.0.0.0")
}

// webAddr is the address public files are served on: they need no key.
func storageConfig(secretKey, region, webAddr string) string {
	sum := sha256.Sum256([]byte("passify garage rpc " + secretKey))
	return fmt.Sprintf(`metadata_dir = "%[1]s/meta"
data_dir = "%[1]s/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "127.0.0.1:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "%[2]s"

[s3_api]
s3_region = "%[3]s"
api_bind_addr = "0.0.0.0:%[4]d"
root_domain = ".s3.passify.internal"

[s3_web]
bind_addr = "%[6]s:%[5]d"
root_domain = "%[7]s"
index = "index.html"
`, spec.BucketDataDir, hex.EncodeToString(sum[:]), region, spec.BucketAPIPort, spec.BucketWebPort, webAddr, bucketWebRoot)
}

// bucketWebRoot follows a bucket's name in the host its files answer to.
const bucketWebRoot = ".web.passify.internal"

// garage runs the Garage CLI in the server's container.
func (e *Engine) garage(ctx context.Context, ctr string, args ...string) (string, error) {
	out, code, err := e.execRun(ctx, ctr, append([]string{"/garage"}, args...), nil)
	if err != nil {
		return out, err
	}
	if code != 0 {
		// Only what was tried: the arguments may hold a key.
		return out, fmt.Errorf("storage %s: %s", strings.Join(args[:min(2, len(args))], " "), lastLine(out))
	}
	return out, nil
}

// setupBucket makes a fresh server usable and keeps an existing one in
// step: layout, key, bucket, permissions, quota, website hosts.
func (e *Engine) setupBucket(ctx context.Context, rep *ops.Reporter, s store.Service, ctr string, sp *spec.Service) error {
	if err := e.storageReady(ctx, rep, ctr); err != nil {
		return err
	}
	return e.setupOne(ctx, rep, s, ctr, sp)
}

// storageReady waits for a storage server and gives a fresh one its layout.
func (e *Engine) storageReady(ctx context.Context, rep *ops.Reporter, ctr string) error {
	var id string
	deadline := time.Now().Add(60 * time.Second)
	for {
		out, err := e.garage(ctx, ctr, "node", "id", "-q")
		if err == nil {
			id, _, _ = strings.Cut(strings.TrimSpace(lastLine(out)), "@")
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the storage server did not start: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	status, err := e.garage(ctx, ctr, "status")
	if err != nil {
		return err
	}
	if strings.Contains(status, "NO ROLE ASSIGNED") {
		short := id
		if len(short) > 16 {
			short = short[:16]
		}
		if _, err := e.garage(ctx, ctr, "layout", "assign", "-z", "local", "-c", "1T", short); err != nil {
			return err
		}
		show, err := e.garage(ctx, ctr, "layout", "show")
		if err != nil {
			return err
		}
		version := 1
		for _, l := range strings.Split(show, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Current cluster layout version:"); ok {
				fmt.Sscanf(strings.TrimSpace(v), "%d", &version)
				version++
			}
		}
		if _, err := e.garage(ctx, ctr, "layout", "apply", "--version", fmt.Sprint(version)); err != nil {
			return err
		}
		rep.Logf("storage layout ready")
	}
	return nil
}

// setupOne keeps one bucket on a server in step with its service.
func (e *Engine) setupOne(ctx context.Context, rep *ops.Reporter, s store.Service, ctr string, sp *spec.Service) error {
	b := sp.Bucket
	if _, err := e.garage(ctx, ctr, "key", "info", b.AccessKey); err != nil {
		if _, err := e.garage(ctx, ctr, "key", "import", "--yes", "-n", "passify", b.AccessKey, b.SecretKey); err != nil {
			return err
		}
		rep.Logf("access key %s created", b.AccessKey)
	}
	if _, err := e.garage(ctx, ctr, "bucket", "info", b.Name); err != nil {
		if _, err := e.garage(ctx, ctr, "bucket", "create", b.Name); err != nil {
			return err
		}
		rep.Logf("bucket %s created", b.Name)
	}
	if _, err := e.garage(ctx, ctr, "bucket", "allow", "--read", "--write", "--owner", b.Name, "--key", b.AccessKey); err != nil {
		return err
	}
	quota := "none"
	if b.Quota > 0 {
		quota = fmt.Sprintf("%dGiB", b.Quota)
	}
	if _, err := e.garage(ctx, ctr, "bucket", "set-quotas", "--max-size", quota, b.Name); err != nil {
		rep.Logf("warning: quota: %v", err)
	}
	if b.Shared {
		websiteMu.Lock()
		defer websiteMu.Unlock()
		e.main.websites.Delete(s.ID) // the server may be a new one
		return e.sharedWebsite(ctx, s, sp)
	}
	return e.bucketWebsite(ctx, rep, s, ctr, sp)
}

// websiteMu is held while the shared server's websites change, so an older
// list of services can't undo what a newer one did.
var websiteMu sync.Mutex

// websiteHosts are the domains that serve a bucket's files.
func (e *Engine) websiteHosts(ctx context.Context, s store.Service, sp *spec.Service) []string {
	platform := e.PlatformDomain(ctx)
	var hosts []string
	for _, d := range sp.Served() {
		if d.Port == spec.BucketWebPort {
			if h := domainHost(d, s, platform); h != "" && !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
	}
	return hosts
}

// sharedWebsite serves a shared bucket's files while it has a domain for
// them. The proxy asks for them by the bucket's own name (bucketWebHost):
// the storage server never learns of domains, so no bucket can take
// another's.
func (e *Engine) sharedWebsite(ctx context.Context, s store.Service, sp *spec.Service) error {
	access := "--deny"
	if len(e.websiteHosts(ctx, s, sp)) > 0 {
		access = "--allow"
	}
	if e.websiteState(s.ID, "") == access {
		return nil
	}
	if _, err := e.garage(ctx, SharedStorageName, "bucket", "website", access, sp.Bucket.Name); err != nil {
		return err
	}
	e.websiteState(s.ID, access)
	return nil
}

// bucketWebHost is the host the shared storage server knows a bucket's
// public files by.
func bucketWebHost(b *spec.Bucket) string { return b.Name + bucketWebRoot }

// bucketWebsite serves a dedicated bucket's files at every domain on the
// web port: the server picks the bucket by host name, so each host becomes
// an alias of the bucket.
func (e *Engine) bucketWebsite(ctx context.Context, rep *ops.Reporter, s store.Service, ctr string, sp *spec.Service) error {
	b, hosts := sp.Bucket, e.websiteHosts(ctx, s, sp)
	// Asked with every change of routes, and most change nothing here.
	state := ctr + " " + strings.Join(hosts, " ")
	if rep == nil && e.websiteState(s.ID, "") == state {
		return nil
	}
	if len(hosts) == 0 {
		if _, err := e.garage(ctx, ctr, "bucket", "website", "--deny", b.Name); err == nil {
			e.websiteState(s.ID, state)
		}
		return nil
	}
	if _, err := e.garage(ctx, ctr, "bucket", "website", "--allow", b.Name); err != nil {
		return err
	}
	failed := false
	for _, h := range hosts {
		if _, err := e.garage(ctx, ctr, "bucket", "info", h); err == nil {
			continue
		}
		if _, err := e.garage(ctx, ctr, "bucket", "alias", b.Name, h); err != nil {
			failed = true
			if rep != nil {
				rep.Logf("warning: %s: %v", h, err)
			}
			continue
		}
		if rep != nil {
			rep.Logf("public files at %s", h)
		}
	}
	if !failed {
		e.websiteState(s.ID, state)
	}
	return nil
}

// websiteState reads, or with state sets, what bucketWebsite did last for a
// service.
func (e *Engine) websiteState(id, state string) string {
	if state != "" {
		e.main.websites.Store(id, state)
		return state
	}
	v, _ := e.main.websites.Load(id)
	was, _ := v.(string)
	return was
}

// bucketStats is what the storage server says about a bucket.
type bucketStats struct {
	ID            string   `json:"id"`
	GlobalAliases []string `json:"globalAliases"`
	Objects       int64    `json:"objects"`
	Bytes         int64    `json:"bytes"`
	// Unfinished counts uploads that were never completed.
	Unfinished int64 `json:"unfinishedMultipartUploads"`
}

func (e *Engine) bucketInfo(ctx context.Context, ctr, name string) (bucketStats, error) {
	var info bucketStats
	ask, _ := json.Marshal(map[string]string{"globalAlias": name})
	return info, e.garageJSON(ctx, ctr, "GetBucketInfo", string(ask), &info)
}

// garageJSON calls the server's admin API through its command line.
func (e *Engine) garageJSON(ctx context.Context, ctr, call, payload string, out any) error {
	args := []string{"json-api", call}
	if payload != "" {
		args = append(args, payload)
	}
	text, err := e.garage(ctx, ctr, args...)
	if err != nil {
		return err
	}
	// Log lines may come first.
	for i, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "{") || strings.HasPrefix(l, "[") {
			lines := strings.SplitN(text, "\n", i+1)
			return json.Unmarshal([]byte(lines[i]), out)
		}
	}
	return errors.New("the storage server gave no answer")
}

// syncBucketWebsites keeps websites in step after a routes-only change of a
// bucket's domains.
func (e *Engine) syncBucketWebsites(ctx context.Context, svcs []store.Service) {
	shared := false
	for _, s := range svcs {
		if s.Kind != spec.KindBucket || s.Spec == nil || s.Spec.Bucket == nil || s.Desired != "running" {
			continue
		}
		if s.Spec.IsSharedBucket() {
			shared = true
			continue
		}
		live := e.Live(s.ID)
		if live == "" {
			continue
		}
		x, err := e.at(ctx, s.ID)
		if err != nil {
			continue
		}
		if err := x.bucketWebsite(ctx, nil, s, live, s.Spec); err != nil {
			e.log.Warn("bucket website", "service", s.Name, "err", err)
		}
	}
	if shared {
		e.main.syncSharedWebsites(ctx)
	}
}

func (e *Engine) syncSharedWebsites(ctx context.Context) {
	websiteMu.Lock()
	defer websiteMu.Unlock()
	// Read again: the caller's list may be older than another sync's.
	svcs, err := e.st.AllDeployed(ctx)
	if err != nil || !e.storageRunning(ctx) {
		return
	}
	for _, s := range svcs {
		// A closed one is being stopped or deleted; opening it is setupOne's.
		if s.Spec == nil || !s.Spec.IsSharedBucket() || s.Desired != "running" || e.websiteState(s.ID, "") == websiteClosed {
			continue
		}
		if err := e.sharedWebsite(ctx, s, s.Spec); err != nil {
			e.log.Warn("bucket website", "service", s.Name, "err", err)
		}
	}
}

// websiteClosed is the state of a bucket that was closed.
const websiteClosed = "closed"

// bucketRef resolves ${{files.<field>}}.
func (e *Engine) bucketRef(ctx context.Context, s store.Service, sp *spec.Service, field string) (string, error) {
	b := sp.Bucket
	host := s.Name
	if b.Shared {
		host = spec.SharedBucketHost
	}
	endpoint := fmt.Sprintf("http://%s:%d", host, spec.BucketAPIPort)
	public := func(port int) (string, error) {
		for _, d := range sp.Served() {
			if d.Port == port {
				one := *sp
				one.Domains = []spec.Domain{d}
				return e.publicURL(ctx, s, &one)
			}
		}
		if port == spec.BucketAPIPort {
			return "", fmt.Errorf("%s has no domain for its S3 API (port %d)", s.Name, spec.BucketAPIPort)
		}
		return "", fmt.Errorf("%s has no domain for public files (port %d)", s.Name, spec.BucketWebPort)
	}
	switch field {
	case "endpoint", "S3_ENDPOINT", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3":
		return endpoint, nil
	case "bucket", "name", "S3_BUCKET", "BUCKET":
		return b.Name, nil
	case "accessKeyId", "accessKey", "AWS_ACCESS_KEY_ID", "S3_ACCESS_KEY_ID":
		return b.AccessKey, nil
	case "secretAccessKey", "secretKey", "AWS_SECRET_ACCESS_KEY", "S3_SECRET_ACCESS_KEY":
		return b.SecretKey, nil
	case "region", "AWS_REGION", "AWS_DEFAULT_REGION", "S3_REGION":
		return b.RegionName(), nil
	case "port":
		return fmt.Sprint(spec.BucketAPIPort), nil
	case "publicEndpoint":
		return public(spec.BucketAPIPort)
	case "url", "publicUrl":
		return public(spec.BucketWebPort)
	}
	return "", fmt.Errorf("unknown field %q (use endpoint, bucket, accessKeyId, secretAccessKey, region, publicEndpoint, publicUrl or host)", field)
}
