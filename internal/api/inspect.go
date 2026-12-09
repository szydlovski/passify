package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
)

func (s *Server) serviceStats(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	st, err := s.eng.Stats(r.Context(), v.ID)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "containers": st})
	return nil
}

func (s *Server) serviceVolumes(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	ms, err := s.eng.Mounts(r.Context(), v.ID, r.URL.Query().Get("size") == "1")
	if err != nil {
		return err
	}
	writeJSON(w, 200, ms)
	return nil
}

func (s *Server) certificates(w http.ResponseWriter, r *http.Request) error {
	cs, err := s.eng.Certificates(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, cs)
	return nil
}

func (s *Server) serviceContainers(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	names, err := s.eng.Containers(r.Context(), v.ID)
	if err != nil {
		return err
	}
	if names == nil {
		names = []string{}
	}
	writeJSON(w, 200, names)
	return nil
}

// terminal runs a shell in a service container over a WebSocket. Binary
// frames carry terminal bytes both ways; text frames carry control messages:
// {"resize":[cols,rows]} from the panel, {"exit":code} or {"error":"…"} to it.
func (s *Server) terminal(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	q := r.URL.Query()
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	if cols <= 0 || rows <= 0 {
		cols, rows = 120, 32
	}
	// Accept rejects cross-origin handshakes by default.
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil // Accept already answered
	}
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fail := func(msg string) {
		b, _ := json.Marshal(map[string]string{"error": msg})
		_ = c.Write(ctx, websocket.MessageText, b)
		c.Close(websocket.StatusNormalClosure, "")
	}

	sh, err := s.eng.OpenShell(ctx, v.ID, q.Get("container"), uint(cols), uint(rows))
	if err != nil {
		fail(err.Error())
		return nil
	}
	defer sh.Close()
	s.log.Info("terminal opened", "service", v.ID, "by", actor(r))

	// Shell → browser.
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 32<<10)
		for {
			n, err := sh.Read(buf)
			if n > 0 {
				if c.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// Browser → shell.
	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := sh.Write(data); err != nil {
					return
				}
				continue
			}
			var ctl struct {
				Resize []uint `json:"resize"`
			}
			if json.Unmarshal(data, &ctl) == nil && len(ctl.Resize) == 2 && ctl.Resize[0] > 0 && ctl.Resize[1] > 0 {
				_ = sh.Resize(ctx, ctl.Resize[0], ctl.Resize[1])
			}
		}
	}()

	select {
	case <-done:
		code := -1
		ictx, icancel := context.WithTimeout(context.Background(), 2*time.Second)
		if n, ok := sh.ExitCode(ictx); ok {
			code = n
		}
		icancel()
		b, _ := json.Marshal(map[string]int{"exit": code})
		_ = c.Write(ctx, websocket.MessageText, b)
		c.Close(websocket.StatusNormalClosure, "")
	case <-ctx.Done():
		c.Close(websocket.StatusNormalClosure, "")
	}
	s.log.Info("terminal closed", "service", v.ID)
	return nil
}
