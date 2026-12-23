package engine

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// Docker goes on making a container after the request for it was given up on:
// a cancelled deploy must know how that ended before it cleans up.
func TestCancelledCreateWaitsForDocker(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	asked, made := make(chan struct{}), make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		time.Sleep(200 * time.Millisecond)
		close(made)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id":"c1"}`))
	})}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()
	dc, err := client.New(client.WithHost("unix://"+sock), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{docker: dc}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-asked
		cancel()
	}()
	opts := client.ContainerCreateOptions{Name: "web", Config: &container.Config{Image: "app"}}
	res, err := e.create(ctx, opts)
	select {
	case <-made:
	default:
		t.Fatal("returned while Docker was still making the container")
	}
	if err != nil || res.ID != "c1" {
		t.Errorf("created %q, %v", res.ID, err)
	}
	// Cancelled before: Docker isn't asked at all.
	if _, err := e.create(ctx, opts); err == nil {
		t.Error("a cancelled deploy made a container")
	}
}
