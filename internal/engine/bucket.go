package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Buckets are single-node Garage servers: one bucket, one access key.

// garageConfig is the server's configuration. The RPC secret is derived
// from the secret key, so it never has to be stored on its own.
func garageConfig(b *spec.Bucket) string {
	sum := sha256.Sum256([]byte("passify garage rpc " + b.SecretKey))
	return fmt.Sprintf(`metadata_dir = "%[1]s/meta"
data_dir = "%[1]s/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "0.0.0.0:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "%[2]s"

[s3_api]
s3_region = "%[3]s"
api_bind_addr = "0.0.0.0:%[4]d"
root_domain = ".s3.passify.internal"

[s3_web]
bind_addr = "0.0.0.0:%[5]d"
root_domain = ".web.passify.internal"
index = "index.html"
`, spec.BucketDataDir, hex.EncodeToString(sum[:]), b.RegionName(), spec.BucketAPIPort, spec.BucketWebPort)
}

// garage runs the Garage CLI in the server's container.
func (e *Engine) garage(ctx context.Context, ctr string, args ...string) (string, error) {
	out, code, err := e.execRun(ctx, ctr, append([]string{"/garage"}, args...), nil)
	if err != nil {
		return out, err
	}
	if code != 0 {
		return out, fmt.Errorf("storage %s: %s", strings.Join(args, " "), lastLine(out))
	}
	return out, nil
}

// setupBucket makes a fresh server usable and keeps an existing one in
// step: layout, key, bucket, permissions, quota, website hosts.
func (e *Engine) setupBucket(ctx context.Context, rep *ops.Reporter, s store.Service, ctr string, sp *spec.Service) error {
	b := sp.Bucket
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
		time.Sleep(time.Second)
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
	return e.bucketWebsite(ctx, rep, s, ctr, sp)
}

// bucketWebsite serves the bucket's files at every domain on the web
// port: Garage picks the bucket by host name, so each host becomes an
// alias of the bucket.
func (e *Engine) bucketWebsite(ctx context.Context, rep *ops.Reporter, s store.Service, ctr string, sp *spec.Service) error {
	b := sp.Bucket
	platform := e.PlatformDomain(ctx)
	var hosts []string
	for _, d := range sp.Served() {
		if d.Port == spec.BucketWebPort {
			if h := domainHost(d, s, platform); h != "" {
				hosts = append(hosts, h)
			}
		}
	}
	if len(hosts) == 0 {
		_, _ = e.garage(ctx, ctr, "bucket", "website", "--deny", b.Name)
		return nil
	}
	if _, err := e.garage(ctx, ctr, "bucket", "website", "--allow", b.Name); err != nil {
		return err
	}
	for _, h := range hosts {
		if _, err := e.garage(ctx, ctr, "bucket", "info", h); err == nil {
			continue
		}
		if _, err := e.garage(ctx, ctr, "bucket", "alias", b.Name, h); err != nil {
			if rep != nil {
				rep.Logf("warning: %s: %v", h, err)
			}
			continue
		}
		if rep != nil {
			rep.Logf("public files at %s", h)
		}
	}
	return nil
}

// syncBucketWebsites keeps website hosts in step after a routes-only
// change of a bucket's domains.
func (e *Engine) syncBucketWebsites(ctx context.Context, svcs []store.Service) {
	for _, s := range svcs {
		if s.Kind != spec.KindBucket || s.Spec == nil || s.Spec.Bucket == nil || s.Desired != "running" {
			continue
		}
		if live := e.Live(s.ID); live != "" {
			x, err := e.at(ctx, s.ID)
			if err != nil {
				continue
			}
			if err := x.bucketWebsite(ctx, nil, s, live, s.Spec); err != nil {
				e.log.Warn("bucket website", "service", s.Name, "err", err)
			}
		}
	}
}

// bucketRef resolves ${{files.<field>}}.
func (e *Engine) bucketRef(ctx context.Context, s store.Service, sp *spec.Service, field string) (string, error) {
	b := sp.Bucket
	endpoint := fmt.Sprintf("http://%s:%d", s.Name, spec.BucketAPIPort)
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
