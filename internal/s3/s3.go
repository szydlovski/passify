// Package s3 is a small client for the buckets Passify runs itself: it
// lists, reads, writes and deletes objects, path-style, signed with AWS
// Signature V4.
package s3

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
	"slices"
	"strings"
	"time"
)

// Client reaches one bucket.
type Client struct {
	Endpoint string // http://host:port
	Region   string
	Bucket   string
	Key      string
	Secret   string
	HTTP     *http.Client
}

// Object is one object of a listing.
type Object struct {
	Key  string `xml:"Key"`
	Size int64  `xml:"Size"`
	ETag string `xml:"ETag"`
}

// Error is what the server answered instead of 2xx.
type Error struct {
	Status  int
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("the storage answered HTTP %d", e.Status)
	}
	return fmt.Sprintf("the storage answered %s: %s", e.Code, e.Message)
}

// NotFound reports whether an object isn't there (any more).
func NotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// Walk calls fn for every object, in the order of their keys.
func (c *Client) Walk(ctx context.Context, fn func(Object) error) error {
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "max-keys": {"1000"}, "encoding-type": {"url"}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		res, err := c.do(ctx, http.MethodGet, "", q, nil, nil, 0)
		if err != nil {
			return err
		}
		var page struct {
			Contents  []Object `xml:"Contents"`
			Truncated bool     `xml:"IsTruncated"`
			Next      string   `xml:"NextContinuationToken"`
		}
		err = xml.NewDecoder(res.Body).Decode(&page)
		res.Body.Close()
		if err != nil {
			return fmt.Errorf("read the list of objects: %w", err)
		}
		for _, o := range page.Contents {
			// Keys may hold what XML can't, so they are asked for encoded.
			if o.Key, err = url.QueryUnescape(o.Key); err != nil {
				return fmt.Errorf("read the list of objects: %w", err)
			}
			if err := fn(o); err != nil {
				return err
			}
		}
		if !page.Truncated {
			return nil
		}
		if page.Next == "" || page.Next == token {
			return errors.New("the list of objects doesn't end")
		}
		token = page.Next
	}
}

// Get opens an object. Close its body.
func (c *Client) Get(ctx context.Context, key string) (*http.Response, error) {
	return c.do(ctx, http.MethodGet, key, nil, nil, nil, 0)
}

// Head asks for an object's headers.
func (c *Client) Head(ctx context.Context, key string) (http.Header, error) {
	res, err := c.do(ctx, http.MethodHead, key, nil, nil, nil, 0)
	if err != nil {
		return nil, err
	}
	res.Body.Close()
	return res.Header, nil
}

// Put writes an object of a known size. h may set Content-Type, x-amz-meta-…
// and the like.
func (c *Client) Put(ctx context.Context, key string, h http.Header, body io.Reader, size int64) error {
	if size == 0 {
		body = http.NoBody
	}
	res, err := c.do(ctx, http.MethodPut, key, nil, h, body, size)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// Delete deletes an object.
func (c *Client) Delete(ctx context.Context, key string) error {
	res, err := c.do(ctx, http.MethodDelete, key, nil, nil, nil, 0)
	if NotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	return res.Body.Close()
}

// encode is Signature V4's encoding: everything but A-Z a-z 0-9 - _ . ~.
func encode(s string, slash bool) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_', c == '.', c == '~', c == '/' && !slash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (c *Client) do(ctx context.Context, method, key string, q url.Values, h http.Header, body io.Reader, size int64) (*http.Response, error) {
	path := "/" + encode(c.Bucket, true)
	if key != "" {
		path += "/" + encode(key, false)
	}
	var qs []string
	for k, vs := range q {
		for _, v := range vs {
			qs = append(qs, encode(k, true)+"="+encode(v, true))
		}
	}
	slices.Sort(qs)
	query := strings.Join(qs, "&")
	base, err := url.Parse(c.Endpoint)
	if err != nil {
		return nil, err
	}
	raw := path
	if query != "" {
		raw += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Endpoint+"/", body)
	if err != nil {
		return nil, err
	}
	// Opaque keeps keys such as "a//b" and "../x" as they are.
	req.URL = &url.URL{Scheme: base.Scheme, Host: base.Host, Opaque: "//" + base.Host + raw}
	for k, v := range h {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if body != nil {
		req.ContentLength = size
	}
	// So the bytes arrive as stored, not unpacked on the way.
	req.Header.Set("Accept-Encoding", "identity")
	c.sign(req, base.Host, path, query)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode/100 == 2 {
		return res, nil
	}
	defer res.Body.Close()
	e := &Error{}
	b, _ := io.ReadAll(io.LimitReader(res.Body, 8<<10))
	_ = xml.Unmarshal(b, e)
	e.Status = res.StatusCode
	return nil, e
}

func (c *Client) sign(req *http.Request, host, path, query string) {
	const payload = "UNSIGNED-PAYLOAD"
	now := time.Now().UTC()
	at, day := now.Format("20060102T150405Z"), now.Format("20060102")
	req.Header.Set("X-Amz-Date", at)
	req.Header.Set("X-Amz-Content-Sha256", payload)
	canon := map[string]string{"host": host}
	for k, v := range req.Header {
		if k = strings.ToLower(k); strings.HasPrefix(k, "x-amz-") {
			canon[k] = strings.Join(strings.Fields(strings.Join(v, ",")), " ")
		}
	}
	names := make([]string, 0, len(canon))
	for k := range canon {
		names = append(names, k)
	}
	slices.Sort(names)
	var hs strings.Builder
	for _, k := range names {
		hs.WriteString(k + ":" + canon[k] + "\n")
	}
	signed := strings.Join(names, ";")
	sum := sha256.Sum256([]byte(strings.Join([]string{req.Method, path, query, hs.String(), signed, payload}, "\n")))
	scope := day + "/" + c.Region + "/s3/aws4_request"
	k := mac([]byte("AWS4"+c.Secret), day)
	for _, part := range []string{c.Region, "s3", "aws4_request"} {
		k = mac(k, part)
	}
	sig := hex.EncodeToString(mac(k, "AWS4-HMAC-SHA256\n"+at+"\n"+scope+"\n"+hex.EncodeToString(sum[:])))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.Key+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func mac(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}
