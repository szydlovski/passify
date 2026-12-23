package s3

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fake is a bucket in memory, listed three keys at a time.
type fake struct {
	mu      sync.Mutex
	objects map[string][]byte
	headers map[string]http.Header
	onGet   func(key string, w http.ResponseWriter) bool
	full    int // refuse writes from this many objects on
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _, _ := strings.Cut(r.RequestURI, "?")
	raw = strings.TrimPrefix(raw, "http://"+r.Host)
	key, _ := url.PathUnescape(strings.TrimPrefix(strings.TrimPrefix(raw, "/b"), "/"))
	switch {
	case !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=k/"):
		w.WriteHeader(403)
	case r.Method == http.MethodPut:
		if f.full > 0 && len(f.objects) >= f.full {
			w.WriteHeader(403)
			fmt.Fprint(w, "<Error><Code>AccessDenied</Code><Message>Bucket size quota is reached</Message></Error>")
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.objects[key], f.headers[key] = b, storedHeaders(r.Header)
	case key == "":
		var keys []string
		for k := range f.objects {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		from, _ := url.QueryUnescape(r.URL.Query().Get("continuation-token"))
		i, _ := slices.BinarySearch(keys, from)
		page := keys[i:min(i+3, len(keys))]
		fmt.Fprintf(w, "<R><IsTruncated>%t</IsTruncated>", i+3 < len(keys))
		if i+3 < len(keys) {
			fmt.Fprint(w, "<NextContinuationToken>")
			_ = xml.EscapeText(w, []byte(url.QueryEscape(keys[i+3])))
			fmt.Fprint(w, "</NextContinuationToken>")
		}
		for _, k := range page {
			fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", url.QueryEscape(k), len(f.objects[k]))
		}
		fmt.Fprint(w, "</R>")
	default:
		if f.onGet != nil && f.onGet(key, w) {
			return
		}
		b, ok := f.objects[key]
		if !ok {
			w.WriteHeader(404)
			return
		}
		for k, v := range f.headers[key] {
			w.Header()[k] = v
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		_, _ = w.Write(b)
	}
}

func bucket(t *testing.T) (*fake, *Client) {
	f := &fake{objects: map[string][]byte{}, headers: map[string]http.Header{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, &Client{Endpoint: srv.URL, Region: "r", Bucket: "b", Key: "k", Secret: "s", HTTP: srv.Client()}
}

func TestDumpAndRestore(t *testing.T) {
	ctx := context.Background()
	f, c := bucket(t)
	keys := []string{"index.html", "a//b", "../up", "/rooted", "dir/", "ż ó+%&?#=.txt", "line\nbreak", `back\slash`, strings.Repeat("long/", 60) + "x"}
	for i, k := range keys {
		h := http.Header{"Content-Type": {"text/x-" + fmt.Sprint(i)}, "Cache-Control": {"max-age=5"}, "X-Amz-Meta-Who": {"me"}}
		body := strings.Repeat("x", i*1000) // the first is empty
		if err := c.Put(ctx, k, h, strings.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
	}
	var file bytes.Buffer
	if err := Dump(ctx, c, &file); err != nil {
		t.Fatal(err)
	}
	if n, err := Check(bytes.NewReader(file.Bytes())); err != nil || n.Files != int64(len(keys)) || n.Bytes != 36000 {
		t.Fatalf("check %+v %v", n, err)
	}

	to, tc := bucket(t)
	to.objects["other"], to.objects["index.html"] = []byte("stays"), []byte("newer")
	if n, err := Restore(ctx, tc, bytes.NewReader(file.Bytes())); err != nil || n.Files != int64(len(keys)) {
		t.Fatalf("restore %+v %v", n, err)
	}
	if string(to.objects["other"]) != "stays" || len(to.objects) != len(keys)+1 {
		t.Errorf("%d objects, other=%q", len(to.objects), to.objects["other"])
	}
	for _, k := range keys {
		if !bytes.Equal(to.objects[k], f.objects[k]) || fmt.Sprint(to.headers[k]) != fmt.Sprint(f.headers[k]) {
			t.Errorf("%q came back different: %v, was %v", k, to.headers[k], f.headers[k])
		}
	}

	// Cut short, it is no backup.
	for _, cut := range []int{0, 10, file.Len() / 2, file.Len() - 1} {
		if _, err := Check(bytes.NewReader(file.Bytes()[:cut])); err == nil {
			t.Errorf("%d of %d bytes pass", cut, file.Len())
		}
	}

	// A full bucket says so, and how far it got.
	small, sc := bucket(t)
	small.full = 4
	n, err := Restore(ctx, sc, bytes.NewReader(file.Bytes()))
	if err == nil || !strings.Contains(err.Error(), "quota") || n.Files != 4 {
		t.Errorf("full bucket: %+v %v", n, err)
	}
}

func TestDumpWhileThingsChange(t *testing.T) {
	ctx := context.Background()
	f, c := bucket(t)
	for i := range 7 {
		f.objects[fmt.Sprint(i)] = []byte("hello")
	}
	// Deleted between the listing and the read: left out.
	f.onGet = func(key string, _ http.ResponseWriter) bool {
		if key == "2" {
			delete(f.objects, key)
		}
		return false
	}
	var file bytes.Buffer
	if err := Dump(ctx, c, &file); err != nil {
		t.Fatal(err)
	}
	if n, err := Check(&file); err != nil || n.Files != 6 {
		t.Errorf("%+v %v", n, err)
	}
	// Cut off in the middle of an object: no backup at all.
	f.onGet = func(key string, w http.ResponseWriter) bool {
		if key != "4" {
			return false
		}
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, "part")
		return true
	}
	if err := Dump(ctx, c, io.Discard); err == nil || !strings.Contains(err.Error(), "4:") {
		t.Errorf("a broken read passed: %v", err)
	}
}
