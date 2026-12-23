package engine

import (
	"context"
	"testing"

	"passify/internal/proxy"
	"passify/internal/store"
)

// Before the API says how previews are protected they are closed, and when
// it can't be read which ones are previews, every generated address is.
func TestPreviewsStayShutAtBoot(t *testing.T) {
	e, st := testEngine(t, Config{})
	ctx := context.Background()
	routes := func() []proxy.Route {
		return []proxy.Route{{Host: "web.acme.dev", ServiceID: "svc_1"}, {Host: "web-pr-1-acme.apps.test", ServiceID: "svc_2", Generated: true}}
	}
	for _, r := range e.shutPreviews(ctx, []store.Service{{ID: "svc_1"}, {ID: "svc_2"}}, routes()) {
		if r.Handle != nil {
			t.Errorf("%s is shut without a preview in sight", r.Host)
		}
	}
	st.Close()
	if rs := e.shutPreviews(ctx, nil, routes()); rs[0].Handle != nil || rs[1].Handle == nil {
		t.Errorf("with the database unreadable: %+v", rs)
	}
}
