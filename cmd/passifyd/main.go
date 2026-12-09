// passifyd is the Passify daemon: API, engine and proxy control in one binary.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"passify/internal/api"
	"passify/internal/dns"
	"passify/internal/engine"
	"passify/internal/github"
	"passify/internal/ops"
	"passify/internal/proxy"
	"passify/internal/secret"
	"passify/internal/store"
	"passify/web"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		fmt.Println(version)
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(log); err != nil {
		log.Error("passifyd stopped", "err", err)
		os.Exit(1)
	}
}

// githubToken lets Passify read private repositories and ghcr.io images until
// the GitHub App exists: PASSIFY_GITHUB_TOKEN, or data/github-token.
func githubToken(dataDir string) string {
	if t := os.Getenv("PASSIFY_GITHUB_TOKEN"); t != "" {
		return t
	}
	b, _ := os.ReadFile(filepath.Join(dataDir, "github-token"))
	return strings.TrimSpace(string(b))
}

// panelPassword is the panel's sign-in password: PASSIFY_PASSWORD, or the
// first line of data/panel-password. Without one, sign in with the API token.
func panelPassword(dataDir string) string {
	if p := os.Getenv("PASSIFY_PASSWORD"); p != "" {
		return p
	}
	b, _ := os.ReadFile(filepath.Join(dataDir, "panel-password"))
	p, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(p)
}

// panel is the built panel to serve: PASSIFY_PANEL, the copy built into
// the binary, or web/dist when running from a checkout.
func panel() fs.FS {
	if d := os.Getenv("PASSIFY_PANEL"); d != "" {
		return os.DirFS(d)
	}
	if p := web.Panel(); p != nil {
		return p
	}
	if _, err := os.Stat(filepath.Join("web", "dist", "index.html")); err == nil {
		return os.DirFS(filepath.Join("web", "dist"))
	}
	return nil
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return n
	}
	return def
}

func run(log *slog.Logger) error {
	dataDir, err := filepath.Abs(env("PASSIFY_DATA", "data"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	_, inDocker := os.Stat("/.dockerenv")

	box, err := secret.Open(filepath.Join(dataDir, "master.key"))
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(dataDir, "passify.db"), box)
	if err != nil {
		return err
	}
	defer st.Close()

	token, err := loadOrCreate(filepath.Join(dataDir, "api-token"))
	if err != nil {
		return err
	}

	adminPort := envInt("PASSIFY_ADMIN_PORT", 2019)
	pcfg := proxy.Config{
		AdminURL:  env("PASSIFY_CADDY_ADMIN", fmt.Sprintf("http://127.0.0.1:%d", adminPort)),
		HTTPPort:  envInt("PASSIFY_HTTP_PORT", 80),
		HTTPSPort: envInt("PASSIFY_HTTPS_PORT", 443),
		ACMEEmail: os.Getenv("PASSIFY_ACME_EMAIL"),
	}
	caddy := proxy.New(pcfg)
	gh := github.New(st)
	dnsm := dns.New(st, log)
	listen := env("PASSIFY_LISTEN", "127.0.0.1:7171")
	eng, err := engine.New(engine.Config{
		Listen:       listen,
		DataDir:      dataDir,
		CaddyImage:   env("PASSIFY_CADDY_IMAGE", "caddy:2"),
		HTTPPort:     pcfg.HTTPPort,
		HTTPSPort:    pcfg.HTTPSPort,
		AdminPort:    adminPort,
		GitHubToken:  githubToken(dataDir),
		GitHubTokens: gh.TokenFor,
		DNS:          dnsm,
		// On Linux the host reaches container IPs; Docker Desktop can't.
		ProbeDirect: env("PASSIFY_PROBE_DIRECT", strconv.FormatBool(inDocker == nil || runtime.GOOS == "linux")) == "true",
	}, st, caddy, log)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bootCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	err = eng.Boot(bootCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("boot: %w", err)
	}

	hub := ops.NewHub()
	runner := ops.NewRunner(st, hub, log)
	apiSrv := api.New(st, eng, runner, hub, gh, log, token, os.Getenv("PASSIFY_WEBHOOK_SECRET")).With(api.Options{
		Password: panelPassword(dataDir),
		Panel:    panel(),
		DNS:      dnsm,
		Version:  version,
	})
	apiSrv.FinishUpdate(ctx)
	srv := &http.Server{
		Addr:              listen,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Self-heal: re-push routes periodically, e.g. after Caddy restarts.
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := eng.SyncRoutes(ctx); err != nil {
					log.Warn("route sync failed", "err", err)
				}
			}
		}
	}()

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	log.Info("passifyd ready", "version", version, "api", "http://"+srv.Addr, "data", dataDir, "token_file", filepath.Join(dataDir, "api-token"),
		"http_port", pcfg.HTTPPort, "https_port", pcfg.HTTPSPort)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("waiting for running operations")
	runner.Wait()
	return nil
}

func loadOrCreate(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		return strings.TrimSpace(string(b)), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	tok := "pfy_" + secret.Token(32)
	return tok, os.WriteFile(path, []byte(tok+"\n"), 0o600)
}
