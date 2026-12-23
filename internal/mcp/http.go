package mcp

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// HTTPHandler serves MCP over Streamable HTTP inside passifyd. Each request
// gets a server whose API client calls api in-process with the caller's own
// bearer token, so the API checks it and records who acted. The caller is
// already authenticated (api.Server wraps this in its token check).
func HTTPHandler(api http.Handler) http.Handler {
	hc := &http.Client{Transport: handlerTransport{api}}
	return sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		c := &Client{BaseURL: "http://passify.internal", Token: strings.TrimSpace(tok), HTTP: hc}
		return newServerWith(&tools{c: c, poll: time.Second, maxWait: RemoteMaxWait, isolate: true})
	}, &sdk.StreamableHTTPOptions{
		// No session state to keep: every request carries its token.
		Stateless: true,
		// Bearer tokens only, never cookies, so DNS rebinding gains nothing;
		// and requests arrive through the proxy on loopback with the panel's
		// own Host.
		DisableLocalhostProtection: true,
	})
}

// handlerTransport answers requests by calling a handler directly; the body
// streams through a pipe so long answers don't sit in memory twice.
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	pr, pw := io.Pipe()
	rw := &pipeWriter{header: http.Header{}, pw: pw, ready: make(chan struct{})}
	in := req.Clone(req.Context())
	in.RequestURI = req.URL.RequestURI()
	in.RemoteAddr = "127.0.0.1:0"
	if in.Body == nil {
		in.Body = http.NoBody
	}
	go func() {
		defer func() {
			// net/http catches a handler's panic for requests from outside.
			// Here nothing else would, and it would end all of Passify.
			if p := recover(); p != nil {
				if p != http.ErrAbortHandler {
					slog.Error("request failed", "method", in.Method, "path", in.URL.Path, "panic", p, "stack", string(debug.Stack()))
				}
				rw.start(http.StatusInternalServerError)
				_ = pw.CloseWithError(errors.New("internal error"))
				return
			}
			rw.start(http.StatusOK)
			_ = pw.Close()
		}()
		t.h.ServeHTTP(rw, in)
	}()
	<-rw.ready
	return &http.Response{
		Status: http.StatusText(rw.status), StatusCode: rw.status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: rw.sent, Body: pr, ContentLength: -1, Request: req,
	}, nil
}

type pipeWriter struct {
	header http.Header
	sent   http.Header
	pw     *io.PipeWriter
	once   sync.Once
	ready  chan struct{}
	status int
}

func (w *pipeWriter) Header() http.Header { return w.header }

func (w *pipeWriter) start(code int) {
	w.once.Do(func() {
		w.status = code
		w.sent = w.header.Clone()
		close(w.ready)
	})
}

func (w *pipeWriter) WriteHeader(code int) { w.start(code) }

func (w *pipeWriter) Write(b []byte) (int, error) {
	w.start(http.StatusOK)
	return w.pw.Write(b)
}

func (w *pipeWriter) Flush() {}
