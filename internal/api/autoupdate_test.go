package api

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"passify/internal/backup"
)

func TestAutoUpdateWaitsForDrill(t *testing.T) {
	s := testServer(t)
	ctx := context.Background()
	m, err := backup.New(s.st, nil, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.backups = m
	s.version = "0.9.0"
	oldU, oldC := selfUpdatable, checkRelease
	t.Cleanup(func() { selfUpdatable, checkRelease = oldU, oldC })
	selfUpdatable = func() (bool, string) { return true, "" }
	checkRelease = func(*Server, context.Context) ReleaseInfo {
		return ReleaseInfo{Current: "0.9.0", Latest: "1.0.0", Available: true}
	}
	at := time.Date(2026, 12, 13, 4, 5, 0, 0, time.Local)

	// Off: nothing happens.
	s.autoUpdateTick(ctx, at)
	if _, st := s.autoUpdate(ctx); st.Day != "" {
		t.Fatalf("decided while off: %+v", st)
	}
	if err := s.st.SetSetting(ctx, keyAutoUpdate, []byte(`{"enabled":true,"hour":4}`)); err != nil {
		t.Fatal(err)
	}
	s.autoUpdateTick(ctx, at.Add(-time.Hour)) // not the hour
	if _, st := s.autoUpdate(ctx); st.Day != "" {
		t.Fatalf("decided outside the hour: %+v", st)
	}
	// No drill has run: the update waits, and says why.
	s.autoUpdateTick(ctx, at)
	_, st := s.autoUpdate(ctx)
	if st.State != "waiting" || st.Version != "1.0.0" || st.Message != "no restore drill has run yet" || st.Day != "2026-12-13" {
		t.Fatalf("status %+v", st)
	}
	// Once a day.
	checkRelease = func(*Server, context.Context) ReleaseInfo { t.Fatal("checked twice in a day"); return ReleaseInfo{} }
	s.autoUpdateTick(ctx, at.Add(10*time.Minute))

	// Development builds don't update themselves.
	checkRelease = func(*Server, context.Context) ReleaseInfo {
		return ReleaseInfo{Current: "dev", Latest: "1.0.0", Available: true, DevBuild: true}
	}
	s.autoUpdateTick(ctx, at.Add(24*time.Hour))
	if _, st := s.autoUpdate(ctx); st.State != "current" {
		t.Fatalf("dev build: %+v", st)
	}
}
