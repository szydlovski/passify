package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"passify/internal/store"
)

func TestDismissFailedOperation(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	h := New(st, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), "tok_123", "").With(Options{}).Handler()
	for _, o := range []store.Operation{
		{ID: "op_failed", ServiceID: "svc_1", Target: "a.production.web", Kind: "deploy", State: "running", Actor: "ci", CreatedAt: "2026-12-19T02:00:00Z"},
		{ID: "op_ok", ServiceID: "svc_1", Target: "a.production.web", Kind: "deploy", State: "running", Actor: "ci", CreatedAt: "2026-12-19T01:00:00Z"},
	} {
		if _, _, err := st.InsertOp(ctx, o, ""); err != nil {
			t.Fatal(err)
		}
	}
	st.SaveOp(ctx, store.Operation{ID: "op_failed", State: "failed", Error: "container exited with code 0"})
	st.SaveOp(ctx, store.Operation{ID: "op_ok", State: "succeeded"})

	post := func(id string) (int, store.Operation) {
		r := httptest.NewRequest("POST", "/api/v1/operations/"+id+"/dismiss", nil)
		r.Header.Set("Authorization", "Bearer tok_123")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var op store.Operation
		_ = json.Unmarshal(rec.Body.Bytes(), &op)
		return rec.Code, op
	}
	code, op := post("op_failed")
	if code != 200 || op.DismissedAt == "" {
		t.Fatalf("dismiss: %d %+v", code, op)
	}
	again, op2 := post("op_failed")
	if again != 200 || op2.DismissedAt != op.DismissedAt {
		t.Fatalf("second dismiss changed it: %d %+v", again, op2)
	}
	if code, _ := post("op_ok"); code != 409 {
		t.Fatalf("dismissing a succeeded operation: %d", code)
	}
}
