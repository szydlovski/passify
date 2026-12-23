package backup

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// A small S3 client: enough to put, list, get and delete backups on AWS S3,
// Cloudflare R2, Backblaze B2, MinIO or RustFS. Requests are signed with
// AWS Signature V4 and use path-style URLs (endpoint/bucket/key).

// S3Config is where off-server copies go.
type S3Config struct {
	Endpoint        string `json:"endpoint"` // https://<account>.r2.cloudflarestorage.com, https://s3.eu-central-1.amazonaws.com
	Region          string `json:"region"`   // "auto" for R2
	Bucket          string `json:"bucket"`
	Prefix          string `json:"prefix,omitempty"` // e.g. "passify/"
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
}

func (c S3Config) Validate() error {
	u, err := url.Parse(c.Endpoint)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return errors.New("the endpoint must be a URL like https://s3.eu-central-1.amazonaws.com")
	case u.Scheme == "http" && !isLocalHost(u.Hostname()):
		return errors.New("use an https:// endpoint: backups carry every secret")
	case c.Bucket == "":
		return errors.New("the bucket is missing")
	case c.AccessKeyID == "" || c.SecretAccessKey == "":
		return errors.New("the access key ID and secret are missing")
	}
	return nil
}

func isLocalHost(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// s3Client is the bucket target.
type s3Client struct {
	cfg   S3Config
	http  *http.Client
	now   func() time.Time
	stall time.Duration
}

// s3HTTP has no overall time limit: a slow upload may take hours, and one
// that hangs is cut by its watchdog.
var s3HTTP = &http.Client{}

func newS3(cfg S3Config) *s3Client {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	cfg.Endpoint = strings.TrimSuffix(cfg.Endpoint, "/")
	return &s3Client{cfg: cfg, http: s3HTTP, now: time.Now, stall: stallAfter}
}

// escapePath encodes a key for the URL and the canonical request alike.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = uriEncode(s, true)
	}
	return strings.Join(parts, "/")
}

// uriEncode is SigV4's encoding: everything but A-Z a-z 0-9 - _ . ~.
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

const emptySHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func (c *s3Client) request(ctx context.Context, method, key string, query url.Values, body io.Reader, size int64) (*http.Response, error) {
	u, err := url.Parse(c.cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	path := u.Path + "/" + uriEncode(c.cfg.Bucket, true)
	if key != "" {
		path += "/" + escapePath(key)
	}
	// Canonical query: sorted keys, SigV4-encoded.
	keys := make([]string, 0, len(query))
	for k := range query {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var qs []string
	for _, k := range keys {
		for _, v := range query[k] {
			qs = append(qs, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	rawQuery := strings.Join(qs, "&")
	full := u.Scheme + "://" + u.Host + path
	if rawQuery != "" {
		full += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(ctx, method, full, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	payload := emptySHA
	if body != nil {
		// TLS protects the body in transit; signing its hash would mean
		// reading a multi-gigabyte dump twice.
		payload = "UNSIGNED-PAYLOAD"
	}
	c.sign(req, path, rawQuery, payload)
	res, err := c.http.Do(req)
	if err != nil && ctx.Err() == nil {
		return nil, &targetError{code: codeUnreachable, msg: "can't reach the storage", err: err}
	}
	return res, err
}

func (c *s3Client) sign(req *http.Request, path, rawQuery, payload string) {
	t := c.now().UTC()
	amzDate := t.Format("20060102T150405Z")
	day := t.Format("20060102")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payload)
	host := req.URL.Host
	signed := "host;x-amz-content-sha256;x-amz-date"
	canonical := strings.Join([]string{
		req.Method, path, rawQuery,
		"host:" + host + "\nx-amz-content-sha256:" + payload + "\nx-amz-date:" + amzDate + "\n",
		signed, payload,
	}, "\n")
	scope := day + "/" + c.cfg.Region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	k := hmacSHA256([]byte("AWS4"+c.cfg.SecretAccessKey), day)
	k = hmacSHA256(k, c.cfg.Region)
	k = hmacSHA256(k, "s3")
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.cfg.AccessKeyID+"/"+scope+
		", SignedHeaders="+signed+", Signature="+sig)
}

func hmacSHA256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

func s3Error(res *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var e struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	err := fmt.Errorf("storage answered HTTP %d", res.StatusCode)
	if xml.Unmarshal(b, &e) == nil && e.Code != "" {
		err = fmt.Errorf("storage returned %s: %s (HTTP %d)", e.Code, e.Message, res.StatusCode)
	}
	switch {
	case res.StatusCode == 404 && e.Code != "NoSuchBucket":
		return fmt.Errorf("%w: %w", errNotThere, err)
	case res.StatusCode == 401 || res.StatusCode == 403:
		return &targetError{code: codeDenied, msg: "access denied", err: err}
	case res.StatusCode == 507 || strings.Contains(e.Code, "Quota") || strings.Contains(e.Code, "StorageFull"):
		return &targetError{code: codeFull, msg: "the storage is full", err: err}
	case res.StatusCode >= 500 || res.StatusCode == 429:
		return &targetError{code: codeUnreachable, msg: "the storage has a problem", err: err}
	}
	return err
}

func (c *s3Client) key(name string) string { return c.cfg.Prefix + name }

func (c *s3Client) Close() error { return nil }

// watch gives a request a context that ends when the storage makes no
// progress for a while. done turns the resulting error into a clear one.
func (c *s3Client) watch(ctx context.Context) (context.Context, *watchdog, func(error) error) {
	ctx, cancel := context.WithCancel(ctx)
	w := newWatchdog(c.stall, cancel)
	return ctx, w, func(err error) error {
		fired := w.stop()
		cancel()
		if fired {
			return w.err("the storage")
		}
		return err
	}
}

// Put uploads the file at path as name. S3 shows an object only once all
// of it has arrived.
func (c *s3Client) Put(ctx context.Context, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	ctx, w, done := c.watch(ctx)
	res, err := c.request(ctx, "PUT", c.key(name), nil, progressReader{f, w}, st.Size())
	if err != nil {
		return done(err)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		err = s3Error(res)
	}
	return done(err)
}

// Open downloads name. Close the reader.
func (c *s3Client) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	ctx, w, done := c.watch(ctx)
	res, err := c.request(ctx, "GET", c.key(name), nil, nil, 0)
	if err != nil {
		return nil, done(err)
	}
	if res.StatusCode/100 != 2 {
		defer res.Body.Close()
		return nil, done(s3Error(res))
	}
	w.pause()
	return &watchedBody{r: res.Body, w: w, what: "the storage", end: func() error {
		err := res.Body.Close()
		return done(err)
	}}, nil
}

// Delete removes name.
func (c *s3Client) Delete(ctx context.Context, name string) error {
	ctx, _, done := c.watch(ctx)
	res, err := c.request(ctx, "DELETE", c.key(name), nil, nil, 0)
	if err != nil {
		return done(err)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 && res.StatusCode != 404 {
		return done(s3Error(res))
	}
	return done(nil)
}

// Check writes, lists, reads back and deletes a small file.
func (c *s3Client) Check(ctx context.Context) error { return probe(ctx, c) }

// List returns every object under the prefix, names relative to it.
func (c *s3Client) List(ctx context.Context) ([]Object, error) {
	ctx, w, done := c.watch(ctx)
	out, err := c.list(ctx, w)
	return out, done(err)
}

func (c *s3Client) list(ctx context.Context, w *watchdog) ([]Object, error) {
	var out []Object
	token := ""
	for {
		w.touch()
		q := url.Values{"list-type": {"2"}, "prefix": {c.cfg.Prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		res, err := c.request(ctx, "GET", "", q, nil, 0)
		if err != nil {
			return nil, err
		}
		if res.StatusCode/100 != 2 {
			err := s3Error(res)
			res.Body.Close()
			return nil, err
		}
		var page struct {
			Contents []struct {
				Key          string    `xml:"Key"`
				Size         int64     `xml:"Size"`
				LastModified time.Time `xml:"LastModified"`
			} `xml:"Contents"`
			IsTruncated bool   `xml:"IsTruncated"`
			NextToken   string `xml:"NextContinuationToken"`
		}
		err = xml.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&page)
		res.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("unreadable listing: %w", err)
		}
		for _, o := range page.Contents {
			out = append(out, Object{Key: strings.TrimPrefix(o.Key, c.cfg.Prefix), Size: o.Size, LastModified: o.LastModified})
		}
		if !page.IsTruncated || page.NextToken == "" {
			return out, nil
		}
		token = page.NextToken
	}
}
