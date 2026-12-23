package s3

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// A bucket's backup is a tar.gz: bucket.json first, then every object as
// objects/<key>. The exact key and the object's headers are in PAX records,
// because a key may be anything ("a//b", "../x") and a path may not.
const (
	manifestName  = "bucket.json"
	objectsDir    = "objects/"
	recordKey     = "PASSIFY.key"
	recordHeaders = "PASSIFY.headers"
)

type manifest struct {
	Format int       `json:"format"`
	Bucket string    `json:"bucket"`
	At     time.Time `json:"at"`
}

// Contents is what a backup holds.
type Contents struct {
	Files int64
	Bytes int64
}

// kept are the headers an object is stored with, besides x-amz-meta-….
var kept = []string{"Content-Type", "Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Language", "Expires"}

func storedHeaders(h http.Header) http.Header {
	out := http.Header{}
	for _, k := range kept {
		if v := h.Get(k); v != "" {
			out.Set(k, v)
		}
	}
	for k, v := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-amz-meta-") {
			out[k] = v
		}
	}
	return out
}

// Dump writes a backup of the bucket to w. Objects written or deleted
// meanwhile may or may not be in it; each one that is, is whole.
func Dump(ctx context.Context, c *Client, w io.Writer) error {
	gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	tw := tar.NewWriter(gz)
	m, _ := json.Marshal(manifest{Format: 1, Bucket: c.Bucket, At: time.Now().UTC()})
	if err := tw.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(m)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(m); err != nil {
		return err
	}
	err := c.Walk(ctx, func(o Object) error {
		res, err := c.Get(ctx, o.Key)
		if NotFound(err) {
			return nil // deleted since it was listed
		}
		if err != nil {
			return fmt.Errorf("%s: %w", o.Key, err)
		}
		defer res.Body.Close()
		if res.ContentLength < 0 {
			return fmt.Errorf("%s: the storage didn't say how long it is", o.Key)
		}
		hs, _ := json.Marshal(storedHeaders(res.Header))
		h := &tar.Header{Name: objectsDir + readable(o.Key), Mode: 0o600, Size: res.ContentLength, Typeflag: tar.TypeReg, Format: tar.FormatPAX,
			PAXRecords: map[string]string{recordKey: url.QueryEscape(o.Key), recordHeaders: string(hs)}}
		if t, err := http.ParseTime(res.Header.Get("Last-Modified")); err == nil {
			h.ModTime = t
		}
		if err := tw.WriteHeader(h); err != nil {
			return fmt.Errorf("%s: %w", o.Key, err)
		}
		if _, err := io.Copy(tw, res.Body); err != nil {
			return fmt.Errorf("%s: %w", o.Key, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// readable is a key as a path that is safe to unpack.
func readable(key string) string {
	p := strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == '\\' {
			return '_'
		}
		return r
	}, key)
	if p = strings.TrimPrefix(path.Clean("/"+p), "/"); p == "" {
		p = "_"
	}
	return p
}

// Check reads a backup to the end and says what it holds.
func Check(r io.Reader) (Contents, error) {
	return each(r, func(_ string, _ http.Header, body io.Reader, _ int64) error {
		_, err := io.Copy(io.Discard, body)
		return err
	})
}

// Restore writes every object of a backup into the bucket, over the ones
// with the same key. Other objects stay as they are. It says what was
// written also when it fails midway.
func Restore(ctx context.Context, c *Client, r io.Reader) (Contents, error) {
	return each(r, func(key string, h http.Header, body io.Reader, size int64) error {
		if err := c.Put(ctx, key, h, body, size); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		return nil
	})
}

func each(r io.Reader, fn func(key string, h http.Header, body io.Reader, size int64) error) (n Contents, err error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return n, err
	}
	tr := tar.NewReader(gz)
	first, err := tr.Next()
	if err != nil && !errors.Is(err, io.EOF) {
		return n, err
	}
	var m manifest
	if err != nil || first.Name != manifestName || json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&m) != nil {
		return n, errors.New("this is not a backup of a bucket")
	}
	if m.Format != 1 {
		return n, errors.New("this backup was made by a newer Passify")
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return n, err
		}
		key, err := url.QueryUnescape(h.PAXRecords[recordKey])
		if err != nil || key == "" {
			return n, fmt.Errorf("the backup is damaged: %s has no key", h.Name)
		}
		hs := http.Header{}
		if err := json.Unmarshal([]byte(h.PAXRecords[recordHeaders]), &hs); err != nil {
			return n, fmt.Errorf("the backup is damaged: %s: %w", h.Name, err)
		}
		if err := fn(key, hs, tr, h.Size); err != nil {
			return n, err
		}
		n.Files++
		n.Bytes += h.Size
	}
	_, err = io.Copy(io.Discard, gz)
	return n, err
}
