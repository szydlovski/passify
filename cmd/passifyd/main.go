// passifyd is the Passify daemon: API, engine and proxy control in one binary.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"passify/internal/alert"
	"passify/internal/api"
	"passify/internal/backup"
	"passify/internal/brand"
	"passify/internal/dns"
	"passify/internal/engine"
	"passify/internal/fleet"
	"passify/internal/github"
	"passify/internal/mcp"
	"passify/internal/metrics"
	"passify/internal/ops"
	"passify/internal/proxy"
	"passify/internal/secret"
	"passify/internal/sqlitefile"
	"passify/internal/store"
	"passify/internal/swapbin"
	"passify/internal/tcpfwd"
	"passify/internal/traffic"
	"passify/internal/wildcard"
	"passify/web"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		fmt.Println(version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == mcp.ScriptChildArg {
		// A run_script child (see mcp.ServeScriptChild): no daemon here.
		mcp.ServeScriptChild()
		return
	}
	if len(os.Args) == 3 && os.Args[1] == sqlitefile.DumpArg {
		// Run by the engine in a container with an app's volume.
		if err := sqlitefile.Dump(context.Background(), os.Args[2], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "agent" {
		if err := agentCLI(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "passifyd agent:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == backup.HelperCommand {
		os.Exit(backup.RunHelper(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		if err := backupCLI(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "passifyd backup:", err)
			os.Exit(1)
		}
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

// warnPassword: the panel password was removed in favour of the one API
// token; say so where an old setup still sets it.
func warnPassword(dataDir string, log *slog.Logger) {
	_, err := os.Stat(filepath.Join(dataDir, "panel-password"))
	if os.Getenv("PASSIFY_PASSWORD") != "" || err == nil {
		log.Warn("PASSIFY_PASSWORD and data/panel-password are no longer used: sign in with the API token (data/api-token) or your identity provider")
	}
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
	// First of all, so that whatever stops this version, it is counted.
	if exe, err := os.Executable(); err == nil {
		back, err := swapbin.GiveUp(exe, version, time.Now())
		if err != nil {
			log.Warn("check of the last update", "err", err)
		} else if back {
			return fmt.Errorf("%s kept failing to start: the previous version is back and starts next", version)
		}
	}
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
	// Caddy's admin API is a unix socket in data/caddy-admin. Setting
	// PASSIFY_CADDY_ADMIN (e.g. "tcp" on Docker Desktop) publishes it on
	// 127.0.0.1:PASSIFY_ADMIN_PORT instead, where apps on the edge network
	// can reach it too: development only.
	adminDir := filepath.Join(dataDir, "caddy-admin")
	adminURL := os.Getenv("PASSIFY_CADDY_ADMIN")
	if adminURL != "" {
		if !strings.HasPrefix(adminURL, "http") {
			adminURL = fmt.Sprintf("http://127.0.0.1:%d", adminPort)
		}
		log.Warn("Caddy's admin API is on TCP (PASSIFY_CADDY_ADMIN): any app on the edge network can reconfigure the proxy; use this for development only")
		adminDir = ""
	}
	pcfg := proxy.Config{
		AdminSocket: proxy.AdminSocketPath(adminDir),
		AdminURL:    adminURL,
		HTTPPort:    envInt("PASSIFY_HTTP_PORT", 80),
		HTTPSPort:   envInt("PASSIFY_HTTPS_PORT", 443),
		ACMEEmail:   os.Getenv("PASSIFY_ACME_EMAIL"),
	}
	caddy := proxy.New(pcfg)
	gh := github.New(st)
	dnsm := dns.New(st, log)
	// Test installations point these at fakes.
	if u := os.Getenv("PASSIFY_GITHUB_API"); u != "" {
		gh.SetAPIBase(u)
	}
	if u := os.Getenv("PASSIFY_CLOUDFLARE_API"); u != "" {
		dnsm.SetCloudflareBase(u)
	}
	listen := env("PASSIFY_LISTEN", "127.0.0.1:7171")
	trusted, err := parseCIDRs(os.Getenv("PASSIFY_TRUSTED_PROXIES"))
	if err != nil {
		return fmt.Errorf("PASSIFY_TRUSTED_PROXIES: %w", err)
	}

	front := make([]string, len(trusted))
	for i, p := range trusted {
		front[i] = p.String()
	}
	caddy.SetFrontProxies(front)
	eng, err := engine.New(engine.Config{
		Listen:       listen,
		DataDir:      dataDir,
		CaddyImage:   env("PASSIFY_CADDY_IMAGE", "caddy:2"),
		HTTPPort:     pcfg.HTTPPort,
		HTTPSPort:    pcfg.HTTPSPort,
		AdminPort:    adminPort,
		AdminDir:     adminDir,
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

	// Published TCP ports: passifyd listens and forwards to containers.
	fwd := tcpfwd.New(log)
	defer fwd.Close()
	eng.SetForwarder(fwd)

	eng.HoldRoutes() // until the API has its say in them

	// Other servers: the WireGuard mesh, agents' Docker, the registry.
	var fl *fleet.Fleet
	if env("PASSIFY_MESH", "on") != "off" {
		fl = fleet.New(st, eng.Docker(), dataDir, log)
		defer fl.Close()
		eng.SetFleet(fl)
		fl.OnReport(func(id string) {
			eng.CleanLeftovers(ctx, id)
			eng.DiscoverServer(ctx, id)
		})
		fl.OnReachable(func(id string) { eng.ServerBack(ctx, id) })
		if err := fl.Ensure(ctx); err != nil {
			log.Warn("mesh: can't bring up WireGuard; services on other servers won't work", "err", err)
		}
		go fl.Watch(ctx)
	}

	bootCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	err = eng.Boot(bootCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("boot: %w", err)
	}

	// The proxy container can't reach loopback: give it a listener of its
	// own on the Docker bridge, which only containers on this host reach.
	var proxyLn net.Listener
	if addr := proxyListenAddr(ctx, eng, listen, log); addr != "" {
		if ln, err := net.Listen("tcp", addr); err != nil {
			log.Warn("can't open the proxy listener; the panel domain won't work", "addr", addr, "err", err)
		} else {
			proxyLn = ln
			eng.SetProxyListen(addr)
		}
	}
	warnPassword(dataDir, log)
	hub := ops.NewHub()
	runner := ops.NewRunner(st, hub, log)
	alerts := alert.New(st, log)
	backups, err := backup.New(st, eng, dataDir, log)
	if err != nil {
		return err
	}
	panelLink := func(path string) string {
		if h := eng.PanelHost(context.Background()); h != "" {
			return "https://" + h + path
		}
		return ""
	}
	alerts.PanelURL = func() string { return panelLink("") }
	alerts.Instance = func() string {
		a, _ := brand.Load(context.Background(), st)
		return a.Name
	}
	diskPaths := func(ctx context.Context) []string {
		paths := []string{dataDir}
		if d := eng.DockerRootDir(ctx); d != "" && d != dataDir {
			paths = append(paths, d)
		}
		return paths
	}
	nameFullDisk := func(why string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return alert.NameFullDisk(why, diskPaths(ctx), alert.StatFS)
	}
	runner.Explain(nameFullDisk)
	backups.Explain = nameFullDisk
	runner.OnFinish(func(op store.Operation) {
		if op.State != "failed" || op.Error == "cancelled" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if cfg, err := alerts.Config(ctx); err != nil || !cfg.FailedOperations {
			return
		}
		title := fmt.Sprintf("%s of %s failed", capitalize(op.Kind), op.Target)
		if job, ok := strings.CutPrefix(op.Kind, "job:"); ok {
			title = fmt.Sprintf("Cron job %s of %s failed", job, op.Target)
		}
		_ = alerts.Send(ctx, alert.Alert{Kind: "operation_failed", Severity: "warning",
			Title:   title,
			Message: fmt.Sprintf("%s (by %s, %s). Where a previous version was running, it still is.", op.Error, op.Actor, op.ID),
			Link:    panelLink("/activity"),
		}, "", 0)
	})
	backups.OnFinish = func(r backup.Run) {
		if r.State != "failed" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = alerts.Send(ctx, alert.Alert{Kind: "backup_failed", Severity: "critical",
			Title: map[backup.Kind]string{backup.System: "Passify backup ", backup.Apps: "App backup "}[r.Kind] + r.ID + " failed", Message: r.Error, Link: panelLink("/backups")}, "", 0)
	}
	// One storage location that is down is one problem, however many backups
	// it misses: they stay on this server and are sent later.
	backups.OnTarget = func(e backup.TargetEvent) {
		key := "storage:" + e.ID
		switch e.State {
		case "failing":
			alerts.Raise(ctx, key, e.Since, alert.Alert{Kind: "backup_failed", Severity: "critical",
				Title: "Backups can't be copied to " + e.Name, Message: e.Error + ". New backups are still made; Passify keeps trying and sends the missing copies later.", Link: panelLink("/backups")})
		case "working":
			alerts.Resolve(ctx, key, func(time.Time) alert.Alert {
				return alert.Alert{Kind: "backup_failed", Severity: "info", Title: "Backups reach " + e.Name + " again", Message: "Copies that are still missing are sent as long as this server has them.", Link: panelLink("/backups")}
			})
		default:
			alerts.Resolve(ctx, key, nil)
		}
	}
	backups.OnDrill = func(d backup.Drill) {
		if d.State != "failed" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = alerts.Send(ctx, alert.Alert{Kind: "drill_failed", Severity: "critical",
			Title: "Restore drill " + d.ID + " failed", Message: d.Error + " Automatic updates wait until a drill passes.", Link: panelLink("/backups")}, "", 0)
	}
	go eng.RemoveDrillLeftovers(ctx)
	go backups.Loop(ctx)
	go alerts.WatchDisk(ctx, diskPaths, alert.StatFS, 5*time.Minute)
	collector := metrics.New()
	collector.Store, collector.Log = st, log
	collector.Disks, collector.DiskUsage = diskPaths, alert.StatFS
	collector.Containers = func(ctx context.Context) (metrics.Containers, error) {
		u, restarting, err := eng.Usage(ctx)
		out := metrics.Containers{Usage: map[string]metrics.Usage{}, Restarting: restarting}
		for id, v := range u {
			out.Usage[id] = metrics.Usage{CPU: v.CPU, Memory: v.Memory}
		}
		return out, err
	}
	collector.Rules = func(ctx context.Context) metrics.Rules {
		c, err := alerts.Config(ctx)
		if err != nil {
			return metrics.Rules{}
		}
		return metrics.Rules{CPUPercent: c.CPUPercent, MemoryPercent: c.MemoryPercent, Restarts: c.Restarts}
	}
	collector.Names = func(ctx context.Context) map[string]string {
		out := map[string]string{}
		if svcs, err := st.Services(ctx, store.ServiceFilter{}); err == nil {
			for _, v := range svcs {
				out[v.ID] = v.Project + "." + v.Environment + "." + v.Name
			}
		}
		return out
	}
	collector.Alert = func(ctx context.Context, a metrics.Alert) {
		_ = alerts.Send(ctx, alert.Alert{Kind: a.Kind, Severity: a.Severity, Title: a.Title, Message: a.Message,
			Link: panelLink("/servers/local")}, "", 0)
	}
	go collector.Run(ctx)
	// Daily image cleanup, the first a while after boot.
	go func() {
		wait := 15 * time.Minute
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = 24 * time.Hour
			pctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
			if _, err := eng.PruneImages(pctx, api.KeepImages); err != nil {
				log.Warn("image cleanup failed", "err", err)
			}
			cancel()
		}
	}()
	issuer := &wildcard.Issuer{St: st, Eng: eng, DNS: dnsm, Log: log, Email: pcfg.ACMEEmail,
		Directory: os.Getenv("PASSIFY_ACME_CA")}
	if os.Getenv("PASSIFY_ACME_INSECURE") == "1" { // a test CA (Pebble)
		issuer.HTTPClient = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
		issuer.Propagation = time.Second
	}
	go issuer.Run(ctx)
	// Traffic analytics from the proxy's access log.
	trafficC, err := traffic.New(st.DB(), func() traffic.Resolver {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		routes, err := eng.Routes(ctx)
		if err != nil {
			return nil
		}
		return traffic.NewResolver(routes)
	}, log)
	if err != nil {
		log.Error("traffic analytics", "err", err)
		os.Exit(1)
	}
	trafficC.SetEnabled(api.TrafficEnabled(ctx, st))
	trafficEvents := make(chan traffic.Event, 4096)
	go trafficC.Run(ctx, trafficEvents)
	apiSrv := api.New(st, eng, runner, hub, gh, log, token, os.Getenv("PASSIFY_WEBHOOK_SECRET")).With(api.Options{
		Panel:    panel(),
		DNS:      dnsm,
		Version:  version,
		Backups:  backups,
		Alerts:   alerts,
		MCP:      mcp.HTTPHandler,
		Metrics:  collector,
		Traffic:  trafficC,
		Wildcard: issuer,
		Fleet:    fl,
		TrustedProxy: func(ip netip.Addr) bool {
			for _, p := range trusted {
				if p.Contains(ip) {
					return true
				}
			}
			return eng.IsProxy(ip)
		},
	})
	apiSrv.FinishUpdate(ctx)
	go apiSrv.PreviewLoop(ctx)
	go eng.WatchDocker(ctx)
	go apiSrv.WatchUpgrades(ctx)
	go apiSrv.WatchLoop(ctx) // servers, sites and certificates
	// Now that the API's hook (previews, access logs for analytics) is in place.
	go func() {
		if err := eng.ReleaseRoutes(ctx); err != nil {
			log.Warn("load the proxy's routes", "err", err)
		}
	}()
	go eng.FollowAccessLogs(ctx, func(ev traffic.Event) {
		apiSrv.Seen(ev.Host) // previews: idle detection
		select {
		case trafficEvents <- ev:
		default: // a burst beyond the buffer goes uncounted rather than slowing the reader
		}
	})
	eng.CleanOneOffs(ctx)
	go apiSrv.CronLoop(ctx)
	go apiSrv.AutoUpdateLoop(ctx)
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
		runner.Stop()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	if proxyLn != nil {
		go func() {
			if err := srv.Serve(proxyLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("proxy listener stopped", "err", err)
			}
		}()
	}
	log.Info("passifyd ready", "version", version, "api", "http://"+srv.Addr, "proxy_listener", proxyAddr(proxyLn),
		"data", dataDir, "token_file", filepath.Join(dataDir, "api-token"),
		"http_port", pcfg.HTTPPort, "https_port", pcfg.HTTPSPort)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("waiting for running operations")
	runner.Wait()
	return nil
}

// proxyListenAddr is where the proxy container reaches passifyd:
// PASSIFY_PROXY_LISTEN ("off" for none), or, when PASSIFY_LISTEN is
// loopback only, the Docker bridge gateway on the same port.
func proxyListenAddr(ctx context.Context, eng *engine.Engine, listen string, log *slog.Logger) string {
	v := strings.TrimSpace(os.Getenv("PASSIFY_PROXY_LISTEN"))
	switch {
	case v == "off":
		return ""
	case v != "":
		return v
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return "" // already reachable from containers
	}
	gw, err := eng.HostGatewayIP(ctx)
	if err != nil {
		log.Warn("can't find Docker's bridge gateway; the panel domain won't work", "err", err)
		return ""
	}
	return net.JoinHostPort(gw.String(), port)
}

func proxyAddr(ln net.Listener) string {
	if ln == nil {
		return ""
	}
	return ln.Addr().String()
}

// parseCIDRs reads a comma-separated list of addresses or CIDRs.
func parseCIDRs(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(v, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.Contains(f, "/") {
			a, err := netip.ParseAddr(f)
			if err != nil {
				return nil, err
			}
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Masked())
	}
	return out, nil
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

// capitalize upper-cases the first letter, for alert titles that start
// with an operation kind ("deploy" → "Deploy").
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
