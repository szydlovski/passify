package backup

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Signatures computed independently with botocore's S3SigV4Auth for the
// same requests, credentials and time (the PUT with
// s3={"payload_signing_enabled": False}, as Passify sends UNSIGNED-PAYLOAD).
func TestSigV4MatchesBotocore(t *testing.T) {
	c := newS3(S3Config{Endpoint: "https://acct.r2.example.com", Region: "auto", Bucket: "my-bucket", Prefix: "passify/",
		AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"})
	c.now = func() time.Time { return time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC) }
	var got []string
	c.http = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.Method+" "+r.URL.String()+" "+strings.Split(r.Header.Get("Authorization"), "Signature=")[1])
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	ctx := context.Background()
	_, _ = c.request(ctx, "GET", "", url.Values{"list-type": {"2"}, "prefix": {"passify/"}, "continuation-token": {"a+b"}}, nil, 0)
	_, _ = c.request(ctx, "PUT", "passify/20261210-030000/pg-a.b.c-d x.dump.pfyb", nil, strings.NewReader("hello"), 5)
	_, _ = c.request(ctx, "DELETE", "passify/x", nil, nil, 0)
	want := []string{
		"GET https://acct.r2.example.com/my-bucket?continuation-token=a%2Bb&list-type=2&prefix=passify%2F ab586a3a5e9461cc4017bcd24b84b4ae9ee72e6f219517e14980989f995d9326",
		"PUT https://acct.r2.example.com/my-bucket/passify/20261210-030000/pg-a.b.c-d%20x.dump.pfyb 8356485a5739aa105da4e3a6156ca9b0eca3ad532936841acfe31b41b52a3225",
		"DELETE https://acct.r2.example.com/my-bucket/passify/x 8300eba3b701c8d99fe9401ab8f694909f7ce55ea33e5f6ed895abf2cae48ccc",
	}
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Errorf("request %d:\n got %v\nwant %s", i, got, want[i])
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// fakeS3 is an in-memory bucket speaking enough of the S3 API.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	bucket  string
}

func newFakeS3(t *testing.T) (*fakeS3, *httptest.Server) {
	f := &fakeS3{objects: map[string][]byte{}, bucket: "b"}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeS3) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=key/") {
		w.WriteHeader(403)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"+f.bucket), "/")
	switch {
	case r.Method == "PUT":
		b, _ := io.ReadAll(r.Body)
		if int64(len(b)) != r.ContentLength {
			w.WriteHeader(400)
			return
		}
		f.objects[key] = b
	case r.Method == "GET" && key == "":
		prefix := r.URL.Query().Get("prefix")
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		io.WriteString(w, `<ListBucketResult>`)
		for _, k := range keys {
			io.WriteString(w, `<Contents><Key>`+k+`</Key><Size>`+strconv.Itoa(len(f.objects[k]))+`</Size><LastModified>2026-12-10T03:00:00Z</LastModified></Contents>`)
		}
		io.WriteString(w, `<IsTruncated>false</IsTruncated></ListBucketResult>`)
	case r.Method == "GET":
		b, ok := f.objects[key]
		if !ok {
			w.WriteHeader(404)
			io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>gone</Message></Error>`)
			return
		}
		w.Write(b)
	case r.Method == "DELETE":
		delete(f.objects, key)
		w.WriteHeader(204)
	}
}

func (f *fakeS3) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestS3PutListGetDelete(t *testing.T) {
	f, srv := newFakeS3(t)
	c := newS3(S3Config{Endpoint: srv.URL, Bucket: "b", Prefix: "p/", AccessKeyID: "key", SecretAccessKey: "s"})
	p := filepath.Join(t.TempDir(), "x")
	os.WriteFile(p, []byte("payload"), 0o600)
	ctx := context.Background()
	if err := c.Put(ctx, "run/x.pfyb", p); err != nil {
		t.Fatal(err)
	}
	if k := f.keys(); len(k) != 1 || k[0] != "p/run/x.pfyb" {
		t.Fatalf("stored %v", k)
	}
	objs, err := c.List(ctx)
	if err != nil || len(objs) != 1 || objs[0].Key != "run/x.pfyb" {
		t.Fatalf("list %v %v", objs, err)
	}
	rc, err := c.Open(ctx, "run/x.pfyb")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "payload" {
		t.Fatalf("got %q", b)
	}
	if _, err := c.Open(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "NoSuchKey") {
		t.Fatalf("missing object: %v", err)
	}
	if err := c.Delete(ctx, "run/x.pfyb"); err != nil || len(f.keys()) != 0 {
		t.Fatalf("delete: %v %v", err, f.keys())
	}
}

func TestS3ConfigValidate(t *testing.T) {
	good := S3Config{Endpoint: "https://s3.example.com", Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []S3Config{
		{Endpoint: "http://s3.example.com", Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s"},
		{Endpoint: "s3.example.com", Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s"},
		{Endpoint: "https://s3.example.com", AccessKeyID: "k", SecretAccessKey: "s"},
		{Endpoint: "https://s3.example.com", Bucket: "b"},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
