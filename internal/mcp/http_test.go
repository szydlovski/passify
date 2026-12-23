package mcp

import (
	"io"
	"net/http"
	"testing"
)

// A handler that panics must fail its own request, not end the daemon.
func TestHandlerPanicFailsOnlyItsRequest(t *testing.T) {
	tr := handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/midway" {
			_, _ = io.WriteString(w, "half an ans")
		}
		panic("boom")
	})}
	req, _ := http.NewRequest("GET", "http://passify.internal/early", nil)
	res, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusInternalServerError {
		t.Errorf("a panic before the answer gives %d, want 500", res.StatusCode)
	}
	req, _ = http.NewRequest("GET", "http://passify.internal/midway", nil)
	if res, err = tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Error("an answer cut short by a panic reads as complete")
	}
}
