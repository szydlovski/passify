package api

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"net/http"
	"strings"
	"sync"
)

// packable are the panel's files worth compressing, with their types.
var packable = map[string]string{
	".js":  "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8",
	".svg": "image/svg+xml",
}

// packedFiles keeps the panel's hashed files compressed. Each is compressed
// when first asked for; its name changes with its content, so it never gets
// stale.
type packedFiles struct{ files sync.Map } // name → func() []byte

// of returns the file compressed, or nil when it can't be read.
func (p *packedFiles) of(panel fs.FS, name string) []byte {
	pack, _ := p.files.LoadOrStore(name, sync.OnceValue(func() []byte {
		raw, err := fs.ReadFile(panel, name)
		if err != nil {
			return nil
		}
		var b bytes.Buffer
		z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
		_, _ = z.Write(raw) // a buffer takes everything
		_ = z.Close()
		return b.Bytes()
	}))
	return pack.(func() []byte)()
}

// takesGzip reports whether the browser accepts gzip.
func takesGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") {
			_, val, given := strings.Cut(q, "=")
			return !given || strings.Trim(val, " 0.") != "" // q=0 is a no
		}
	}
	return false
}
