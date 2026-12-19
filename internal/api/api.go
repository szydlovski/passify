// Package api is Passify's HTTP API. The panel, the CLI and the MCP server
// are all clients of it; nothing is possible in the UI that isn't here.
package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"passify/internal/alert"
	"passify/internal/backup"
	"passify/internal/dns"
	"passify/internal/engine"
	"passify/internal/fleet"
	"passify/internal/github"
	"passify/internal/mcp"
	"passify/internal/metrics"
	"passify/internal/ops"
	"passify/internal/proxy"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/stack"
	"passify/internal/store"
	"passify/internal/traffic"
	"passify/internal/wildcard"
)

type Server struct {
	st      *store.Store
	eng     *engine.Engine
	runner  *ops.Runner
	hub     *ops.Hub
	gh      *github.Client
	log     *slog.Logger
	token   string
	hookKey string
	rel     releaseCache

	dns      *dns.Manager
	panel    fs.FS // built panel to serve, if any
	version  string
	started  time.Time
	limit    *limiter
	oidc     oidcCache
	withOIDC *oidcSettings // tests: provider settings without a store

	sessions      sessionStore
	trustProxy    func(netip.Addr) bool
	backups       *backup.Manager
	alerts        *alert.Notifier
	codes         codeStore
	metrics       *metrics.Collector
	traffic       *traffic.Collector
	mcp           func(api http.Handler) http.Handler
	wildcard      *wildcard.Issuer
	previews      *previewState
	fleet         *fleet.Fleet
	slots         slotStore
	registrations regLimit
	deliveries    deliverySeen
	viewer        viewerCache
}

// Options are the panel-facing settings of the API server.
type Options struct {
	Panel   fs.FS
	DNS     *dns.Manager
	Version string
	// TrustedProxy says whether a peer (besides loopback) may set
	// X-Forwarded-For and X-Forwarded-Proto: Passify's proxy containers and
	// PASSIFY_TRUSTED_PROXIES.
	TrustedProxy func(netip.Addr) bool
	Backups      *backup.Manager
	Alerts       *alert.Notifier
	// MCP builds the handler served at /mcp from the API handler it calls
	// in-process; nil serves no MCP.
	MCP func(api http.Handler) http.Handler
	// Metrics keeps the server's history; nil serves none.
	Metrics *metrics.Collector
	// Traffic counts requests per service; nil: no analytics.
	Traffic *traffic.Collector
	// Wildcard gets the platform domain's certificate; nil manages none.
	Wildcard *wildcard.Issuer
	// Fleet runs services on other servers; nil: one server only.
	Fleet *fleet.Fleet
}

func New(st *store.Store, eng *engine.Engine, runner *ops.Runner, hub *ops.Hub, gh *github.Client, log *slog.Logger, token, hookKey string) *Server {
	s := &Server{st: st, eng: eng, runner: runner, hub: hub, gh: gh, log: log, token: token, hookKey: hookKey,
		limit: &limiter{fails: map[string]*failState{}}, previews: newPreviewState()}
	if st != nil {
		s.sessions = st
	}
	if eng != nil {
		eng.SetRouteHook(s.routeHook)
	}
	return s
}

// With applies panel options.
func (s *Server) With(o Options) *Server {
	s.panel, s.dns, s.version, s.started = o.Panel, o.DNS, o.Version, time.Now().UTC()
	s.trustProxy = o.TrustedProxy
	s.backups, s.alerts = o.Backups, o.Alerts
	s.mcp = o.MCP
	s.metrics = o.Metrics
	s.traffic = o.Traffic
	s.wildcard = o.Wildcard
	s.fleet = o.Fleet
	return s
}

func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	h := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		m.Handle(pattern, s.auth(s.wrap(fn)))
	}
	m.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]any{"ok": true}) })
	m.Handle("POST /api/v1/hooks/github", s.wrap(s.githubHook)) // authenticated by HMAC instead
	m.Handle("GET /api/v1/previews/signin", s.wrap(s.previewSignin))
	m.Handle("GET /api/v1/auth/session", s.wrap(s.sessionInfo))
	m.Handle("POST /api/v1/auth/login", s.wrap(s.login))
	m.Handle("POST /api/v1/auth/logout", s.wrap(s.logout))
	m.Handle("GET /api/v1/auth/oidc/start", s.wrap(s.oidcStart))
	m.Handle("GET /api/v1/auth/oidc/callback", s.wrap(s.oidcCallback))
	h("GET /api/v1/auth/sessions", s.listSessions)
	h("DELETE /api/v1/auth/sessions/{id}", s.revokeSession)
	h("POST /api/v1/auth/sessions/revoke", s.revokeSessions)
	h("GET /api/v1/auth/apps", s.listApps)
	h("DELETE /api/v1/auth/apps/{id}", s.revokeApp)
	h("GET /api/v1/oauth/authorize", s.authorizeInfo)
	h("POST /api/v1/oauth/authorize", s.authorize)
	open := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		m.Handle(pattern, cors(s.wrap(fn)))
	}
	open("GET /.well-known/oauth-protected-resource", s.resourceMetadata)
	open("GET /.well-known/oauth-protected-resource/mcp", s.resourceMetadata)
	open("GET /.well-known/oauth-authorization-server", s.authServerMetadata)
	open("POST /oauth/register", s.oauthRegister)
	open("POST /oauth/token", s.oauthToken)
	// Agents are programs, not browsers: no CORS.
	m.Handle("POST /api/v1/agent/report", s.wrap(s.agentReport))
	m.Handle("GET /api/v1/agent/binary", s.wrap(s.agentBinary))
	m.Handle("GET /install.sh", s.wrap(s.installScript))
	open("POST /oauth/revoke", s.oauthRevoke)
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-authorization-server", "/oauth/register", "/oauth/token", "/oauth/revoke"} {
		m.Handle("OPTIONS "+p, cors(http.NotFoundHandler()))
	}
	h("GET /api/v1/auth/viewer-token", s.getViewerToken)
	h("POST /api/v1/auth/viewer-token", s.createViewerToken)
	h("DELETE /api/v1/auth/viewer-token", s.deleteViewerToken)
	h("GET /api/v1/auth/oidc", s.getOIDC)
	h("PUT /api/v1/auth/oidc", s.putOIDC)
	h("DELETE /api/v1/auth/oidc", s.deleteOIDC)
	m.Handle("GET /api/v1/appearance", s.wrap(s.getAppearance))
	m.Handle("GET /brand/{file}", s.wrap(s.brandIcon))
	h("PUT /api/v1/appearance", s.putAppearance)
	h("PUT /api/v1/appearance/icon", s.putIcon)
	h("DELETE /api/v1/appearance/icon", s.deleteIcon)
	if s.panel != nil {
		m.Handle("GET /manifest.json", s.wrap(s.manifest))
		m.Handle("/", spa(s.panel, s.index))
	}

	h("GET /api/v1/projects", s.listProjects)
	h("POST /api/v1/projects", s.createProject)
	h("GET /api/v1/projects/{ref}", s.getProject)
	h("DELETE /api/v1/projects/{ref}", s.deleteProject)
	h("POST /api/v1/projects/{ref}/environments", s.createEnvironment)
	h("DELETE /api/v1/projects/{ref}/environments/{env}", s.deleteEnvironment)
	h("GET /api/v1/projects/{ref}/activity", s.projectActivity)
	h("GET /api/v1/projects/{ref}/previews", s.getPreviews)
	h("PUT /api/v1/projects/{ref}/previews", s.putPreviews)
	h("POST /api/v1/projects/{ref}/previews", s.createPreview)
	h("DELETE /api/v1/projects/{ref}/previews/{number}", s.deletePreview)
	h("POST /api/v1/projects/{ref}/previews/{number}/wake", s.wakePreviewHandler)
	h("POST /api/v1/projects/{ref}/previews/{number}/sleep", s.sleepPreviewHandler)
	h("GET /api/v1/projects/{ref}/environments/{env}/variables", s.getEnvVars)
	h("PUT /api/v1/projects/{ref}/environments/{env}/variables", s.putEnvVars)
	h("GET /api/v1/projects/{ref}/variables", s.getProjectVars)
	h("PUT /api/v1/projects/{ref}/variables", s.putProjectVars)
	h("POST /api/v1/projects/{ref}/variables/transfer", s.transferVars)
	h("PUT /api/v1/projects/{ref}/inputs/{name}", s.putInput)
	h("DELETE /api/v1/projects/{ref}/inputs/{name}", s.deleteInput)
	h("GET /api/v1/services/{id}/references", s.serviceRefs)
	h("GET /api/v1/projects/{ref}/environments/{env}/stack", s.getStack)
	h("PUT /api/v1/projects/{ref}/environments/{env}/stack", s.putStack)
	h("POST /api/v1/projects/{ref}/environments/{env}/stack/plan", s.planStackHandler)
	h("POST /api/v1/projects/{ref}/environments/{env}/stack/apply", s.applyStackHandler)
	h("GET /api/v1/projects/{ref}/environments/{env}/stack/export", s.exportStack)
	h("POST /api/v1/uploads", s.createUpload)
	h("POST /api/v1/services/{id}/upload-url", s.createUploadURL)
	m.Handle("PUT /api/v1/uploads/{token}", s.wrap(s.receiveUpload))  // the single-use token is the permission
	m.Handle("POST /api/v1/uploads/{token}", s.wrap(s.receiveUpload)) // (curl -T sends PUT; -X POST --data-binary works too)
	h("GET /api/v1/templates", s.listTemplates)
	h("POST /api/v1/templates", s.saveTemplate)
	h("DELETE /api/v1/templates/{id}", s.deleteTemplate)
	h("POST /api/v1/templates/{id}/use", s.useTemplate)
	h("GET /api/v1/services/{id}/env", s.serviceEnv)

	h("GET /api/v1/services", s.listServices)
	h("POST /api/v1/services", s.createService)
	h("GET /api/v1/services/{id}", s.getService)
	h("POST /api/v1/services/{id}/plan", s.planService)
	h("PUT /api/v1/services/{id}/spec", s.putSpec)
	h("GET /api/v1/services/{id}/revisions", s.revisions)
	h("GET /api/v1/services/{id}/compose", s.composeFile)
	h("GET /api/v1/github", s.githubInfo)
	h("POST /api/v1/github/manifest", s.githubManifest)
	h("POST /api/v1/github/connect", s.githubConnect)
	h("GET /api/v1/github/repos", s.githubRepos)
	h("GET /api/v1/github/detect", s.githubDetect)
	h("DELETE /api/v1/github", s.githubDisconnect)
	h("PUT /api/v1/github/webhook", s.githubWebhook)
	h("GET /api/v1/dns", s.getDNS)
	h("POST /api/v1/dns/connections", s.addDNSConnection)
	h("DELETE /api/v1/dns/connections/{id}", s.removeDNSConnection)
	h("PUT /api/v1/dns/address", s.setDNSAddress)
	h("POST /api/v1/dns/address/detect", s.detectDNSAddress)
	h("POST /api/v1/dns/sync", s.syncDNS)
	h("POST /api/v1/dns/takeover", s.takeOverDNS)
	h("GET /api/v1/dns/tunnel", s.getTunnel)
	h("POST /api/v1/dns/tunnel", s.enableTunnel)
	h("POST /api/v1/dns/tunnel/agent", s.restartTunnelAgent)
	h("DELETE /api/v1/dns/tunnel", s.disableTunnel)
	h("GET /api/v1/dns/zones/{zone}/records", s.zoneRecords)
	h("DELETE /api/v1/dns/zones/{zone}/records/{id}", s.deleteZoneRecord)
	h("POST /api/v1/services/{id}/deploy", s.deploy)
	h("POST /api/v1/services/{id}/rollback", s.rollback)
	h("GET /api/v1/services/{id}/deployments", s.deployments)
	h("POST /api/v1/services/{id}/rename", s.renameService)
	h("POST /api/v1/services/{id}/stop", s.lifecycle("stop"))
	h("POST /api/v1/services/{id}/start", s.lifecycle("start"))
	h("POST /api/v1/services/{id}/restart", s.lifecycle("restart"))
	h("DELETE /api/v1/services/{id}", s.deleteService)
	h("GET /api/v1/services/{id}/logs", s.serviceLogs)
	h("GET /api/v1/services/{id}/stats", s.serviceStats)
	h("GET /api/v1/services/{id}/traffic", s.serviceTraffic)
	h("GET /api/v1/projects/{ref}/traffic", s.projectTraffic)
	h("GET /api/v1/system/traffic", s.getTrafficSettings)
	h("PUT /api/v1/system/traffic", s.putTrafficSettings)
	h("GET /api/v1/services/{id}/volumes", s.serviceVolumes)
	h("GET /api/v1/services/{id}/containers", s.serviceContainers)
	h("GET /api/v1/services/{id}/terminal", s.terminal)
	h("GET /api/v1/services/{id}/jobs", s.serviceJobs)
	h("POST /api/v1/services/{id}/jobs/{job}/run", s.runJobNow)
	h("GET /api/v1/system/ports", s.getPorts)
	h("PUT /api/v1/system/ports", s.putPorts)

	h("GET /api/v1/operations", s.listOps)
	h("GET /api/v1/operations/{id}", s.getOp)
	h("GET /api/v1/operations/{id}/logs", s.opLogs)
	h("POST /api/v1/operations/{id}/cancel", s.cancelOp)
	h("POST /api/v1/operations/{id}/dismiss", s.dismissOp)

	h("GET /api/v1/routes", s.routes)
	h("GET /api/v1/registries", s.listRegistries)
	h("PUT /api/v1/registries/{host}", s.putRegistry)
	h("DELETE /api/v1/registries/{host}", s.deleteRegistry)
	h("GET /api/v1/deploy-tokens", s.listDeployTokens)
	h("POST /api/v1/deploy-tokens", s.createDeployToken)
	h("DELETE /api/v1/deploy-tokens/{id}", s.deleteDeployToken)
	h("GET /api/v1/certificates", s.certificates)
	h("POST /api/v1/certificates", s.issueCertificate)
	h("DELETE /api/v1/certificates/{host}", s.removeCertificate)
	h("GET /api/v1/servers", s.servers)
	h("GET /api/v1/servers/{id}/metrics", s.serverMetrics)
	h("POST /api/v1/servers", s.addServer)
	h("DELETE /api/v1/servers/{id}", s.removeServer)
	h("PATCH /api/v1/servers/{id}", s.renameServer)
	h("PUT /api/v1/servers/{id}/mesh", s.setServerMesh)
	h("GET /api/v1/system", s.getSystem)
	h("GET /api/v1/system/shared-postgres", s.getSharedPostgres)
	h("POST /api/v1/system/update", s.update)
	h("GET /api/v1/system/auto-update", s.getAutoUpdate)
	h("PUT /api/v1/system/auto-update", s.putAutoUpdate)
	h("PUT /api/v1/system/panel-domain", s.setPanelDomain)
	h("GET /api/v1/system/platform-domain", s.getPlatform)
	h("PUT /api/v1/system/platform-domain", s.putPlatform)
	h("POST /api/v1/system/platform-domain/certificate", s.renewPlatformCert)
	h("GET /api/v1/system/release", s.getRelease)
	h("PUT /api/v1/system/release-repo", s.setReleaseRepo)
	h("GET /api/v1/system/alerts", s.getAlerts)
	h("PUT /api/v1/system/alerts", s.putAlerts)
	h("POST /api/v1/system/alerts/test", s.testAlert)
	h("POST /api/v1/system/alerts/devices", s.subscribePush)
	h("DELETE /api/v1/system/alerts/devices/{id}", s.unsubscribePush)
	h("POST /api/v1/system/prune", s.pruneImages)
	h("GET /api/v1/backups", s.getBackups)
	h("PUT /api/v1/backups/system", s.putSystemBackups)
	h("PUT /api/v1/backups/apps", s.putAppBackups)
	h("PUT /api/v1/backups/apps/services/{id}", s.putBackupPolicy)
	h("GET /api/v1/services/{id}/databases", s.listComposeDatabases)
	h("PUT /api/v1/services/{id}/databases/{name}", s.adoptComposeDatabase)
	h("GET /api/v1/logs", s.getLogsIntegration)
	h("POST /api/v1/logs", s.setupLogs)
	h("DELETE /api/v1/logs", s.removeLogs)
	h("GET /api/v1/services/{id}/logs/history", s.logHistory)
	h("GET /api/v1/storage", s.listStorage)
	h("POST /api/v1/storage", s.saveStorage)
	h("POST /api/v1/storage/test", s.testStorage)
	h("PUT /api/v1/storage/{id}", s.saveStorage)
	h("DELETE /api/v1/storage/{id}", s.deleteStorage)
	h("GET /api/v1/backups/apps/services/{id}/sqlite", s.listSQLite)
	h("POST /api/v1/backups/run", s.runBackup)
	h("GET /api/v1/backups/key", s.backupKey)
	h("GET /api/v1/backups/{kind}/runs/{run}/files/{file}", s.downloadBackup)
	h("POST /api/v1/backups/restore", s.restoreBackup)
	h("GET /api/v1/backups/drills", s.getDrills)
	h("PUT /api/v1/backups/drills", s.putDrills)
	h("POST /api/v1/backups/drills/run", s.runDrill)
	h("GET /api/v1/events", s.events)
	if s.mcp != nil {
		internal := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			m.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), internalKey{}, true)))
		})
		mh := cors(s.mcpAuth(s.mcp(internal)))
		m.Handle(mcpPath, mh)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The proxy sends preview hosts here for sign-in and waking; such a
		// host never reaches the panel or the API.
		if ph, ok := s.previewHostInfo(r.Host); ok {
			s.previewFront(w, r, ph)
			return
		}
		m.ServeHTTP(w, r)
	})
}

// ---- plumbing ----

// apiError is what every failure looks like: a stable code an agent can
// branch on, a sentence for people, and a hint when there is a fix.
type apiError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	OpID    string `json:"operationId,omitempty"`
}

func (e *apiError) Error() string { return e.Message }

func errf(status int, code, hint, format string, a ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, a...), Hint: hint}
}

func (s *Server) wrap(fn func(http.ResponseWriter, *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := fn(w, r)
		if err == nil {
			return
		}
		var ae *apiError
		var busy *ops.BusyError
		switch {
		case errors.As(err, &ae):
		case errors.As(err, &busy):
			ae = &apiError{Status: 409, Code: "busy", Message: busy.Error(), OpID: busy.Op.ID,
				Hint: "wait for the running operation, or cancel it"}
		case errors.Is(err, store.ErrNotFound):
			ae = errf(404, "not_found", "", "not found")
		case errors.Is(err, store.ErrConflict):
			ae = errf(409, "conflict", "pick another name", "a resource with that name already exists")
		case errors.Is(err, store.ErrStale):
			ae = errf(409, "stale_revision", "fetch the service again and reapply your edit", "%s", err.Error())
		default:
			ref := randomString(6)
			s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err, "ref", ref)
			if _, signedIn := identityOf(r.Context()); signedIn {
				ae = errf(500, "internal", "", "%s", err.Error())
			} else {
				// Someone not signed in never sees internals (paths,
				// queries, addresses); the log has them under ref.
				ae = errf(500, "internal", "the server log has the details under ref "+ref, "internal error")
			}
		}
		writeJSON(w, ae.Status, map[string]any{"error": ae})
	})
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Deploy tokens are known here only: never to the panel's sign-in,
		// the MCP server or previews, which go by identify.
		if id, ok := s.deployTokenIdentity(r.Context(), bearer(r)); ok {
			if err := s.deployTokenAllowed(r, id); err != nil {
				writeJSON(w, err.Status, map[string]any{"error": err})
				return
			}
			rw := &redactWriter{ResponseWriter: w}
			next.ServeHTTP(rw, r.WithContext(context.WithValue(r.Context(), identityKey{}, id)))
			rw.finish()
			return
		}
		if id, ok := s.identify(r, r.Context().Value(internalKey{}) != nil); ok {
			r = r.WithContext(context.WithValue(r.Context(), identityKey{}, id))
			if !id.ReadOnly {
				next.ServeHTTP(w, r)
				return
			}
			if !viewerAllowed(r) {
				writeJSON(w, 403, map[string]any{"error": readOnlyError()})
				return
			}
			rw := &redactWriter{ResponseWriter: w}
			next.ServeHTTP(rw, r)
			rw.finish()
			return
		}
		writeJSON(w, 401, map[string]any{"error": errf(401, "unauthorized", "sign in to the panel, or send Authorization: Bearer <token>", "not signed in")})
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errf(400, "bad_request", "check the field names against the API docs", "invalid JSON body: %v", err)
	}
	return nil
}

// readOptionalJSON is readJSON for requests that may come without a body.
func readOptionalJSON(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return readJSON(r, v)
}

// actor says who did something: the signed-in person (their provider
// email, or "you" for the API token), the approved app and who approved it,
// or, for the API token, what the agent calls itself ("Claude via MCP").
func actor(r *http.Request) string {
	if id, ok := identityOf(r.Context()); ok && id.Actor != "" {
		return id.Actor
	}
	if a := strings.TrimSpace(r.Header.Get("X-Passify-Actor")); a != "" && len(a) < 80 {
		return a
	}
	return "you"
}

// ---- projects ----

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) error {
	ps, err := s.st.Projects(r.Context())
	if err != nil {
		return err
	}
	if ps == nil {
		ps = []store.Project{}
	}
	writeJSON(w, 200, ps)
	return nil
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) error {
	var body struct{ Name string }
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if !spec.ValidName(body.Name) {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid project name %q", body.Name)
	}
	p, err := s.st.CreateProject(r.Context(), body.Name)
	if err != nil {
		return err
	}
	writeJSON(w, 201, p)
	return nil
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	svcs, err := s.servicesView(r.Context(), store.ServiceFilter{ProjectID: p.ID})
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"project": p, "services": svcs})
	return nil
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	svcs, err := s.st.Services(r.Context(), store.ServiceFilter{ProjectID: p.ID})
	if err != nil {
		return err
	}
	if len(svcs) > 0 {
		return errf(409, "not_empty", "delete its services first", "project %s still has %d service(s)", p.Name, len(svcs))
	}
	if err := s.st.DeleteProject(r.Context(), p.ID); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

// ---- services ----

// ServiceView is a service as clients see it: stored state plus live
// container status, the running operation, and computed extras.
type ServiceView struct {
	store.Service
	Status     engine.Status `json:"status"`
	ActiveOpID string        `json:"activeOperationId,omitempty"`
	Pending    bool          `json:"pendingChanges"` // spec edited since the last deploy
	Connection string        `json:"connection,omitempty"`
	// URLs are the addresses the service answers on, custom and generated.
	URLs []string `json:"urls,omitempty"`
	// Provides lists the references other services of the environment can
	// use for this one, e.g. ${{db.url}} (single-service answers only).
	Provides []string `json:"provides,omitempty"`
}

// serviceURLs maps service IDs to their routed addresses.
func (s *Server) serviceURLs(ctx context.Context) map[string][]string {
	routes, err := s.eng.Routes(ctx)
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	seen := map[string]bool{}
	for _, r := range routes {
		if r.ServiceID == "" || r.ServiceID == PreviewRouteID {
			continue
		}
		scheme := "http://"
		if r.TLS || r.Edge { // edge: Cloudflare serves HTTPS in front of the tunnel
			scheme = "https://"
		}
		path := ""
		if len(r.Paths) > 0 && r.Paths[0] != "/" {
			path = strings.TrimSuffix(strings.TrimSuffix(r.Paths[0], "*"), "/")
		}
		u := scheme + r.Host + path
		if !seen[r.ServiceID+u] {
			seen[r.ServiceID+u] = true
			out[r.ServiceID] = append(out[r.ServiceID], u)
		}
	}
	return out
}

func (s *Server) view(v store.Service, statuses map[string]engine.Status) ServiceView {
	st, ok := statuses[v.ID]
	if !ok {
		st = engine.Status{State: "missing"}
		if v.DeployedRevision == 0 {
			st.State = "new"
		}
	}
	out := ServiceView{Service: v, Status: st, ActiveOpID: s.runner.Busy(v.ID),
		Pending: v.DeployedRevision != 0 && v.Revision != v.DeployedRevision}
	if v.Spec != nil && v.Spec.Kind == spec.KindDatabase && v.Spec.Database != nil {
		d := v.Spec.Database
		host := v.Name
		if v.Spec.IsShared() {
			host = spec.SharedPostgresHost
		}
		out.Connection = d.URL(host, d.Database, d.User, d.Password)
	}
	return out
}

func (s *Server) servicesView(ctx context.Context, f store.ServiceFilter) ([]ServiceView, error) {
	svcs, err := s.st.Services(ctx, f)
	if err != nil {
		return nil, err
	}
	statuses, err := s.eng.Statuses(ctx)
	if err != nil {
		s.log.Warn("docker status unavailable", "err", err)
		statuses = map[string]engine.Status{}
	}
	out := make([]ServiceView, 0, len(svcs))
	urls := s.serviceURLs(ctx)
	for _, v := range svcs {
		// Lists carry the spec too: the panel shows sources and domains in
		// tables, and the API is owner-only anyway.
		if v.Spec, err = s.st.Spec(ctx, v.ID, v.Revision); err != nil {
			return nil, err
		}
		sv := s.view(v, statuses)
		sv.URLs = urls[v.ID]
		out = append(out, sv)
	}
	return out, nil
}

func (s *Server) listServices(w http.ResponseWriter, r *http.Request) error {
	f := store.ServiceFilter{}
	if ref := r.URL.Query().Get("project"); ref != "" {
		p, err := s.st.Project(r.Context(), ref)
		if err != nil {
			return err
		}
		f.ProjectID = p.ID
		if en := r.URL.Query().Get("environment"); en != "" {
			for _, e := range p.Environments {
				if e.Name == en || e.ID == en {
					f.EnvID = e.ID
				}
			}
			if f.EnvID == "" {
				return errf(404, "not_found", "", "environment %q not found in %s", en, p.Name)
			}
		}
	}
	out, err := s.servicesView(r.Context(), f)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) loadService(ctx context.Context, id string) (store.Service, error) {
	// Accept "project.environment.name" as well as ids: easier for people and
	// agents. Names cannot contain dots, so this is unambiguous.
	if parts := strings.Split(id, "."); len(parts) == 3 {
		return s.st.ServiceByPath(ctx, parts[0], parts[1], parts[2])
	}
	return s.st.Service(ctx, id)
}

func (s *Server) getService(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	statuses, _ := s.eng.Statuses(r.Context())
	sv := s.view(v, statuses)
	sv.URLs = s.serviceURLs(r.Context())[v.ID]
	sv.Provides = v.Spec.RefFields(v.Name)
	writeJSON(w, 200, sv)
	return nil
}

func validSpec(sp *spec.Service, name string) error {
	sp.Normalize(name)
	if err := sp.Validate(); err != nil {
		return &apiError{Status: 422, Code: "invalid_spec", Message: err.Error(), Hint: "fix every listed problem and resend"}
	}
	return nil
}

func (s *Server) createService(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Project     string        `json:"project"`
		Environment string        `json:"environment"`
		Name        string        `json:"name"`
		Spec        *spec.Service `json:"spec"`
		Deploy      bool          `json:"deploy"`
		// Inputs declares required project inputs (name -> description)
		// before the service is created, typically the names its env
		// references as ${{env.NAME}}.
		Inputs map[string]string `json:"inputs"`
		// Upload (true or {"context","output"}) creates the service to
		// receive a folder: no other source is needed, and the answer
		// carries a single-use upload URL that deploys it.
		Upload json.RawMessage `json:"upload"`
		// IgnoreStackFile creates a Git service by hand even though its
		// repository has a passify.json (which is otherwise refused: the
		// environment should follow the file).
		IgnoreStackFile bool `json:"ignoreStackFile"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if err := readJSON(r, &body); err != nil {
		return err
	}
	// A Git service deploys on push unless the spec says otherwise, as the
	// panel's form does: an omitted autoDeploy used to mean off, silently.
	gitAutoDeploy(raw, nil, body.Spec)
	upload, err := parseUploadOptions(body.Upload)
	if err != nil {
		return err
	}
	if upload != nil && body.Spec != nil && body.Spec.Git == nil && body.Spec.Image == "" &&
		(body.Spec.Kind == spec.KindStatic || body.Spec.Kind == spec.KindApp || body.Spec.Kind == "") {
		body.Spec.Git = &spec.Git{Repo: engine.UploadWaiting}
		body.Deploy = false
	}
	for k := range body.Inputs {
		if !varName.MatchString(k) {
			return errf(422, "invalid_name", "names use letters, digits and _, and don't start with a digit", "invalid input name %q", k)
		}
	}
	if !spec.ValidName(body.Name) {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid service name %q", body.Name)
	}
	if body.Spec == nil {
		return errf(400, "bad_request", "", "spec is required")
	}
	p, err := s.st.Project(r.Context(), body.Project)
	if err != nil {
		return err
	}
	envName := body.Environment
	if envName == "" {
		envName = "production"
	}
	var envID string
	for _, e := range p.Environments {
		if e.Name == envName || e.ID == envName {
			envID = e.ID
		}
	}
	if envID == "" {
		return errf(404, "not_found", "", "environment %q not found in %s", envName, p.Name)
	}
	if err := s.checkEnvLock(r.Context(), envID, p.Name+"."+envName); err != nil {
		return err
	}
	if g := body.Spec.Git; !body.IgnoreStackFile && g != nil && s.repoStackFile(r.Context(), g) {
		repo := stack.NormRepo(g.Repo)
		return errf(409, "repo_has_stack_file",
			fmt.Sprintf(`follow the file instead: stack.link {"repo":%q,"branch":%q} on %s.%s, then stack.plan and stack.apply (CLI: passify link, then passify up; panel: Follow passify.json). To create this one service by hand anyway, resend with "ignoreStackFile": true`,
				repo, g.Branch, p.Name, envName),
			"%s has a passify.json, so %s.%s should follow it instead of getting services one by one", repo, p.Name, envName)
	}
	keepSecrets(nil, body.Spec)
	if err := validSpec(body.Spec, body.Name); err != nil {
		return err
	}
	if err := s.domainClash(r.Context(), "", body.Spec); err != nil {
		return err
	}
	for k, d := range body.Inputs {
		if err := s.st.SetInput(r.Context(), p.ID, k, strings.TrimSpace(d), actor(r)); err != nil {
			return err
		}
	}
	v, err := s.st.CreateService(r.Context(), envID, body.Name, actor(r), body.Spec)
	if err != nil {
		return err
	}
	resp := map[string]any{"service": s.view(v, nil)}
	ws := s.domainWarnings(r.Context(), nil, body.Spec)
	if g := body.Spec.Git; g != nil && !strings.HasPrefix(g.Repo, engine.UploadPrefix) && g.Repo != engine.UploadWaiting {
		switch {
		case !body.Spec.AutoDeploy:
			ws = append(ws, "autoDeploy is off: pushes to "+g.Repo+"@"+body.Spec.Git.Branch+" won't deploy; set autoDeploy true to deploy on push")
		case s.gh != nil && !s.gh.Info(r.Context()).Webhooks:
			ws = append(ws, "autoDeploy is on, but GitHub can't deliver pushes to this Passify yet (connect the GitHub App with a public URL in Settings → Integrations), so pushes won't deploy until then")
		}
	}
	if len(ws) > 0 {
		resp["warnings"] = ws
	}
	if upload != nil {
		slot, err := s.newUploadSlot(r, v, upload.Context, upload.Output)
		if err != nil {
			return err
		}
		resp["upload"] = slot
	}
	missing, err := s.missingInputs(r.Context(), v, body.Spec)
	if err != nil {
		return err
	}
	broken := s.brokenRefs(r.Context(), envID, body.Spec)
	if len(broken) > 0 {
		// Saved as written (the service it points at may come next), but
		// a deploy would fail on them, so say so now.
		resp["brokenReferences"] = broken
		resp["hint"] = "fix these with update_spec (patch), or create the services they point at, then deploy; get_service on the target lists its fields under provides"
	}
	if len(missing) > 0 {
		// Created, but it waits for its inputs instead of failing to deploy.
		resp["missingInputs"] = missing
	} else if len(broken) > 0 && body.Deploy {
		resp["deploySkipped"] = "not deployed: it has broken references"
	} else if body.Deploy {
		op, err := s.startDeploy(r, v, v.Revision, "deploy")
		if err != nil {
			return err
		}
		resp["operation"] = op
	}
	writeJSON(w, 201, resp)
	return nil
}

// planService previews a spec without saving it.
func (s *Server) planService(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var body struct {
		Spec *spec.Service `json:"spec"`
	}
	raw, err := readSpecBody(r, &body)
	if err != nil {
		return err
	}
	if body.Spec == nil {
		return errf(400, "bad_request", "", "spec is required")
	}
	gitAutoDeploy(raw, v.Spec, body.Spec)
	keepSecrets(v.Spec, body.Spec)
	if err := sharedSwitch(v.Spec, body.Spec); err != nil {
		return err
	}
	if err := validSpec(body.Spec, v.Name); err != nil {
		return err
	}
	if err := s.domainClash(r.Context(), v.ID, body.Spec); err != nil {
		return err
	}
	plan := spec.Diff(v.Spec, body.Spec)
	plan.Warnings = s.moveWarnings(r.Context(), v, body.Spec)
	for _, b := range s.brokenRefs(r.Context(), v.EnvID, body.Spec) {
		plan.Warnings = append(plan.Warnings, "broken reference, a deploy would fail: "+b)
	}
	writeJSON(w, 200, plan)
	return nil
}

// getSharedPostgres says how the shared Postgres server is doing.
func (s *Server) getSharedPostgres(w http.ResponseWriter, r *http.Request) error {
	st := s.eng.SharedPostgres(r.Context())
	svcs, err := s.st.Services(r.Context(), store.ServiceFilter{})
	if err != nil {
		return err
	}
	list := []map[string]any{}
	for _, v := range svcs {
		if v.Kind != spec.KindDatabase {
			continue
		}
		full, err := s.st.Service(r.Context(), v.ID)
		if err != nil || !full.Spec.IsShared() {
			continue
		}
		d := full.Spec.Database
		list = append(list, map[string]any{"id": v.ID, "service": target(v), "database": d.Database, "connections": d.Connections, "deployed": v.DeployedRevision > 0})
	}
	writeJSON(w, 200, map[string]any{"running": st.Running, "version": st.Version, "databases": st.Databases, "sizeBytes": st.SizeBytes, "services": list})
	return nil
}

// sharedSwitch refuses turning a database between shared and dedicated:
// the data would stay behind on the other server.
func sharedSwitch(old, new *spec.Service) error {
	if old == nil || new == nil || old.Database == nil || new.Database == nil || old.Database.Shared == new.Database.Shared {
		return nil
	}
	return errf(422, "invalid_spec", "create a new database service, then restore a backup of this one into it",
		"a database can't switch between shared and dedicated after it is created")
}

// keepSecrets lets clients omit database passwords they never saw: an
// empty one keeps the saved value, or is generated for something new.
func keepSecrets(old, new *spec.Service) {
	new.Upgrade()
	if new.Kind == spec.KindBucket {
		if new.Bucket == nil {
			new.Bucket = &spec.Bucket{}
		}
		b := new.Bucket
		if old != nil && old.Bucket != nil {
			if b.AccessKey == "" {
				b.AccessKey = old.Bucket.AccessKey
			}
			if b.SecretKey == "" {
				b.SecretKey = old.Bucket.SecretKey
			}
			if b.Region == "" {
				b.Region = old.Bucket.Region // "" stays the legacy region
			}
		} else if b.Region == "" {
			b.Region = spec.BucketRegion
		}
		if b.AccessKey == "" {
			b.AccessKey = "GK" + randHex(12)
		}
		if b.SecretKey == "" {
			b.SecretKey = randHex(32)
		}
	}
	if new.Database == nil {
		return
	}
	var prev *spec.DB
	if old != nil {
		prev = old.Database
	}
	if prev != nil && prev.Shared && new.Database.Shared {
		// Passify named them when the database was created.
		new.Database.Database, new.Database.User = prev.Database, prev.User
	}
	if new.Database.Password == "" {
		if prev != nil && prev.Password != "" {
			new.Database.Password = prev.Password
		} else {
			new.Database.Password = secret.Token(24)
		}
	}
	for i := range new.Database.Databases {
		d := &new.Database.Databases[i]
		if d.Password != "" {
			continue
		}
		if prev != nil {
			for _, o := range prev.Databases {
				if o.Name == d.Name && o.Password != "" {
					d.Password = o.Password
				}
			}
		}
		if d.Password == "" {
			d.Password = secret.Token(24)
		}
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// domainClash refuses a spec that routes a host and path another service
// already routes: Caddy would send the traffic to whichever comes first.
func (s *Server) domainClash(ctx context.Context, selfID string, sp *spec.Service) error {
	if err := s.serverCheck(ctx, sp); err != nil {
		return err
	}
	// Published TCP ports: fill in the free ones, refuse taken ones.
	if err := s.eng.AssignPorts(ctx, selfID, sp); err != nil {
		return &apiError{Status: 409, Code: "port_taken", Message: err.Error(), Hint: "leave public at 0 to let Passify pick a free port"}
	}
	mine := map[string]bool{}
	for _, d := range sp.Domains {
		if d.Platform() {
			continue
		}
		for _, p := range routePaths(d) {
			mine[d.Host+p] = true
		}
	}
	if len(mine) == 0 {
		return nil
	}
	all, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return err
	}
	var clashes []string
	for _, o := range all {
		if o.ID == selfID {
			continue
		}
		full, err := s.st.Service(ctx, o.ID)
		if err != nil || full.Spec == nil {
			continue
		}
		for _, d := range full.Spec.Domains {
			for _, p := range routePaths(d) {
				if mine[d.Host+p] {
					clashes = append(clashes, fmt.Sprintf("%s%s is already routed to %s.%s.%s", d.Host, p, o.Project, o.Environment, o.Name))
				}
			}
		}
	}
	if ph := s.eng.PanelHost(ctx); ph != "" {
		for _, d := range sp.Domains {
			if strings.EqualFold(d.Host, ph) {
				clashes = append(clashes, d.Host+" is the Passify panel's own domain")
			}
		}
	}
	if len(clashes) > 0 {
		return &apiError{Status: 409, Code: "domain_taken", Message: strings.Join(clashes, "; "),
			Hint: "use another path on the same host (for example /api), or remove it from the other service first"}
	}
	return nil
}

func routePaths(d spec.Domain) []string {
	if len(d.Paths) == 0 {
		return []string{"/"}
	}
	out := make([]string, len(d.Paths))
	for i, p := range d.Paths {
		out[i] = strings.TrimSuffix(p, "/")
		if out[i] == "" {
			out[i] = "/"
		}
	}
	return out
}

// gitAutoDeploy turns autoDeploy on when a spec gains a Git source (a new
// service, or one first made from an upload or image that now builds from
// a repository) and the request didn't mention autoDeploy: Git services
// deploy on push unless told otherwise. raw is the request body holding
// "spec"; old is the current spec, nil for a new service.
func gitAutoDeploy(raw []byte, old, sp *spec.Service) {
	if sp == nil || sp.Git == nil || (old != nil && old.Git != nil) {
		return
	}
	var probe struct {
		Spec map[string]json.RawMessage `json:"spec"`
	}
	_ = json.Unmarshal(raw, &probe)
	if _, said := probe.Spec["autoDeploy"]; !said {
		sp.AutoDeploy = true
	}
}

// readSpecBody reads a JSON body into v and also returns its bytes.
func readSpecBody(r *http.Request, v any) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return raw, readJSON(r, v)
}

// putSpec saves a new revision. With ?deploy=1 it also deploys it.
func (s *Server) putSpec(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var body struct {
		Spec     *spec.Service `json:"spec"`
		Revision int           `json:"revision"` // the revision you edited; guards concurrent edits
	}
	raw, err := readSpecBody(r, &body)
	if err != nil {
		return err
	}
	if body.Spec == nil {
		return errf(400, "bad_request", "", "spec is required")
	}
	if err := s.checkServiceLock(r.Context(), v, "change its settings in the file", false); err != nil {
		return err
	}
	body.Spec.Upgrade()
	gitAutoDeploy(raw, v.Spec, body.Spec)
	if body.Spec.Kind != v.Spec.Kind {
		return errf(422, "invalid_spec", "create a new service instead", "kind cannot change from %s to %s", v.Kind, body.Spec.Kind)
	}
	keepSecrets(v.Spec, body.Spec)
	if err := sharedSwitch(v.Spec, body.Spec); err != nil {
		return err
	}
	if err := validSpec(body.Spec, v.Name); err != nil {
		return err
	}
	if err := s.domainClash(r.Context(), v.ID, body.Spec); err != nil {
		return err
	}
	plan := spec.Diff(v.Spec, body.Spec)
	plan.Warnings = s.moveWarnings(r.Context(), v, body.Spec)
	for _, b := range s.brokenRefs(r.Context(), v.EnvID, body.Spec) {
		plan.Warnings = append(plan.Warnings, "broken reference, a deploy would fail: "+b)
	}
	resp := map[string]any{"plan": plan}
	if plan.Effect != "none" {
		if v, err = s.st.UpdateSpec(r.Context(), v.ID, body.Revision, actor(r), body.Spec); err != nil {
			return err
		}
	}
	resp["service"] = s.view(v, nil)
	if r.URL.Query().Get("deploy") == "1" && plan.Effect != "none" {
		var op store.Operation
		if plan.Effect == "routes" && v.DeployedRevision != 0 {
			op, err = s.startRoutesOnly(r, v)
		} else {
			op, err = s.startDeploy(r, v, v.Revision, "deploy")
		}
		if err != nil {
			return err
		}
		resp["operation"] = op
	}
	writeJSON(w, 200, resp)
	return nil
}

func (s *Server) revisions(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	revs, err := s.st.Revisions(r.Context(), v.ID)
	if err != nil {
		return err
	}
	for i := range revs {
		revs[i].Instant = s.reusable(r.Context(), v, revs[i].Image)
	}
	writeJSON(w, 200, map[string]any{"current": v.Revision, "deployed": v.DeployedRevision, "revisions": revs})
	return nil
}

func (s *Server) composeFile(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if v.Spec.Kind != spec.KindCompose {
		return errf(400, "not_compose", "only compose stacks have a compose file", "%s is not a compose stack", v.Name)
	}
	f, err := s.eng.ComposeFile(r.Context(), v)
	if err != nil {
		return err
	}
	if readOnly(r) && f.Source == "inline" && f.Content != "" {
		f.Content = mcp.Hidden // the file is where its passwords are
	}
	writeJSON(w, 200, f)
	return nil
}

// ---- operations that change services ----

// reusable reports whether a revision's build is still on the server, so
// a rollback to it can skip fetching and building. Only builds Passify
// made count: a pulled tag may have moved since.
func (s *Server) reusable(ctx context.Context, v store.Service, image string) bool {
	switch {
	case image == "":
		return false
	case strings.HasPrefix(image, engine.SitePrefix):
		return s.eng.SiteExists(v.ID, image)
	case strings.HasPrefix(image, "passify/"):
		return s.eng.ImageExists(ctx, image)
	}
	return false
}

func (s *Server) startDeploy(r *http.Request, v store.Service, rev int, kind string) (store.Operation, error) {
	return s.startDeployReuse(r, v, rev, kind, "")
}

// startDeployReuse deploys rev; with image set it runs that earlier build
// instead of fetching and building (an instant rollback).
func (s *Server) startDeployReuse(r *http.Request, v store.Service, rev int, kind, image string) (store.Operation, error) {
	sp, err := s.st.Spec(r.Context(), v.ID, rev)
	if err != nil {
		return store.Operation{}, err
	}
	if sp.Git != nil && sp.Git.Repo == engine.UploadWaiting {
		return store.Operation{}, errf(409, "waiting_for_upload", "send a folder first: POST /api/v1/services/{id}/upload-url (MCP: deploy upload=true)", "%s has no source yet: it waits for an upload", target(v))
	}
	missing, err := s.missingInputs(r.Context(), v, sp)
	if err != nil {
		return store.Operation{}, err
	}
	if len(missing) > 0 {
		return store.Operation{}, missingInputsError(v, missing)
	}
	steps := engine.DeploySteps(sp)
	if image != "" {
		steps = engine.ReuseSteps(sp)
	}
	must, _ := r.Context().Value(mustPull{}).(bool)
	return s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: kind, Actor: actor(r), Revision: rev,
		Steps: steps, IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		if kind == "rebuild" {
			ctx = engine.WithNoCache(ctx)
		}
		if image != "" {
			ctx = engine.WithReuse(ctx, image)
		}
		if must {
			ctx = engine.WithMustPull(ctx)
		}
		return s.eng.Deploy(ctx, rep, v, sp, rev)
	})
}

// startRoutesOnly applies a domain-only change without touching containers.
func (s *Server) startRoutesOnly(r *http.Request, v store.Service) (store.Operation, error) {
	return s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "update routes", Actor: actor(r), Revision: v.Revision,
		Steps: []string{"Update routes"}, IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		rep.Step("Update routes")
		if err := s.st.MarkDeployed(ctx, v.ID, v.Revision, v.LiveImage); err != nil {
			return err
		}
		_ = s.st.SetOpImage(ctx, rep.OpID(), v.LiveImage)
		return s.eng.SyncRoutes(ctx)
	})
}

func (s *Server) deploy(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	kind := "deploy"
	if r.URL.Query().Get("rebuild") == "1" {
		kind = "rebuild"
	}
	var body struct {
		// Image deploys this image: another tag or digest of the one the
		// service runs, saved as a new revision.
		Image string `json:"image"`
	}
	if err := readOptionalJSON(r, &body); err != nil {
		return err
	}
	ctx := r.Context()
	if body.Image = strings.TrimSpace(body.Image); body.Image != "" {
		if v, err = s.setImage(r, v, body.Image); err != nil {
			return err
		}
		kind = "deploy " + imageTag(body.Image)
		ctx = context.WithValue(ctx, mustPull{}, true)
	}
	op, err := s.startDeploy(r.WithContext(ctx), v, v.Revision, kind)
	if err != nil {
		return err
	}
	writeJSON(w, 202, op)
	return nil
}

// mustPull marks a request whose deploy fails when its image can't be
// pulled, whatever copy the server has.
type mustPull struct{}

// setImage points an image service at another tag or digest of its image.
func (s *Server) setImage(r *http.Request, v store.Service, image string) (store.Service, error) {
	sp := copySpec(v.Spec)
	if sp.Kind != spec.KindApp || sp.Image == "" {
		return v, errf(422, "not_an_image", "deploy it without image to build its source again", "%s doesn't run an image: image can't be set", target(v))
	}
	if sp.Image == image {
		return v, nil
	}
	if id, ok := identityOf(r.Context()); ok && id.Services != nil && engine.ImageRepository(image) != engine.ImageRepository(sp.Image) {
		return v, errf(403, "other_image", "a deploy token picks the tag or digest; change the image itself in the panel",
			"%s runs %s, and a deploy token can't switch it to another image", target(v), engine.ImageRepository(sp.Image))
	}
	if err := s.checkServiceLock(r.Context(), v, "change its image in the file", false); err != nil {
		return v, err
	}
	sp.Image = image
	if err := validSpec(sp, v.Name); err != nil {
		return v, err
	}
	return s.st.UpdateSpec(r.Context(), v.ID, v.Revision, actor(r), sp)
}

// imageTag is the short name of an image's version: its tag, or the start
// of its digest.
func imageTag(image string) string {
	if _, d, ok := strings.Cut(image, "@sha256:"); ok {
		return d[:min(len(d), 12)]
	}
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[i+1:]
	}
	return "latest"
}

// rollback re-applies an earlier revision as a new one, so history only
// ever moves forward and the rollback itself can be rolled back. Going back
// to a deployment whose build is still on the server skips fetching and
// building: the earlier image (or site build) goes live again.
func (s *Server) rollback(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var body struct {
		Revision   int    `json:"revision"`
		Deployment string `json:"deployment"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	var image, label string
	switch {
	case body.Deployment != "":
		op, err := s.st.Op(r.Context(), body.Deployment)
		if err != nil || op.ServiceID != v.ID || op.State != "succeeded" || op.Image == "" {
			return errf(404, "not_found", "list deployments with GET /services/{id}/deployments", "deployment %s not found", body.Deployment)
		}
		body.Revision, image = op.Revision, op.Image
	case body.Revision == 0:
		// The last deployment that put something else live.
		deps, err := s.st.Deployments(r.Context(), v.ID, 50)
		if err != nil {
			return err
		}
		for _, d := range deps {
			if d.Image != v.LiveImage && d.Revision > 0 {
				body.Revision, image = d.Revision, d.Image
				break
			}
		}
		if body.Revision == 0 {
			body.Revision = v.DeployedRevision - 1
			image = s.st.RevisionImage(r.Context(), v.ID, body.Revision)
		}
	default:
		image = s.st.RevisionImage(r.Context(), v.ID, body.Revision)
	}
	old, err := s.st.Spec(r.Context(), v.ID, body.Revision)
	if err != nil {
		return errf(404, "not_found", "list revisions with GET /services/{id}/revisions", "revision %d not found", body.Revision)
	}
	if busy := s.runner.Busy(v.ID); busy != "" {
		op, _ := s.st.Op(r.Context(), busy)
		return &ops.BusyError{Op: op}
	}
	if !s.reusable(r.Context(), v, image) {
		image = ""
	}
	if env, err := s.st.Environment(r.Context(), v.EnvID); err == nil {
		if st := lockedEnv(env); st != nil {
			// The file manages these settings: go back to the earlier
			// build, not to settings the file has since replaced.
			if fields, named := st.Managed[v.Name]; named {
				if old, err = keepFields(old, v.Spec, fields); err != nil {
					return err
				}
			}
		}
	}
	label = fmt.Sprintf("r%d", body.Revision)
	if c := buildCommit(image); c != "" {
		label += " @ " + c
	}
	v, err = s.st.UpdateSpec(r.Context(), v.ID, 0, actor(r)+" (rollback to "+label+")", old)
	if err != nil {
		return err
	}
	op, err := s.startDeployReuse(r, v, v.Revision, "rollback to "+label, image)
	if err != nil {
		return err
	}
	writeJSON(w, 202, op)
	return nil
}

// buildCommit is the short commit a built image or site build came from.
func buildCommit(image string) string {
	tag := image
	if b, ok := strings.CutPrefix(image, engine.SitePrefix); ok {
		tag = b // r12-<sha12>
	} else if i := strings.LastIndex(image, ":"); i >= 0 && strings.HasPrefix(image, "passify/") {
		tag = image[i+1:] // <sha12>-r12
	} else {
		return ""
	}
	for _, part := range strings.Split(tag, "-") {
		if len(part) == 12 && strings.Trim(part, "0123456789abcdef") == "" {
			return part[:7]
		}
	}
	return ""
}

// deploymentView is one successful deploy and whether going back to it
// skips the build.
type deploymentView struct {
	store.Operation
	Commit  string `json:"commit,omitempty"`
	Live    bool   `json:"live"`
	Instant bool   `json:"instant"`
}

func (s *Server) deployments(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	deps, err := s.st.Deployments(r.Context(), v.ID, 30)
	if err != nil {
		return err
	}
	out := make([]deploymentView, 0, len(deps))
	live := false
	for _, d := range deps {
		dv := deploymentView{Operation: d, Commit: buildCommit(d.Image), Instant: s.reusable(r.Context(), v, d.Image)}
		if !live && d.Image == v.LiveImage && d.Revision == v.DeployedRevision {
			dv.Live, live = true, true
		}
		out = append(out, dv)
	}
	writeJSON(w, 200, map[string]any{"deployments": out})
	return nil
}

func (s *Server) lifecycle(kind string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.loadService(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		if v.DeployedRevision == 0 {
			return errf(409, "not_deployed", "deploy it first", "%s has never been deployed", v.Name)
		}
		sp, err := s.st.Spec(r.Context(), v.ID, v.DeployedRevision)
		if err != nil {
			return err
		}
		deployed := v
		deployed.Spec = sp
		op, err := s.runner.Start(r.Context(), ops.Request{
			ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: kind, Actor: actor(r), IdemKey: r.Header.Get("Idempotency-Key"),
		}, func(ctx context.Context, rep *ops.Reporter) error {
			switch kind {
			case "stop":
				return s.eng.Stop(ctx, rep, deployed, sp)
			case "start":
				return s.eng.Start(ctx, rep, deployed, sp)
			default:
				return s.eng.Restart(ctx, rep, deployed, sp)
			}
		})
		if err != nil {
			return err
		}
		writeJSON(w, 202, op)
		return nil
	}
}

func (s *Server) deleteService(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.checkServiceLock(r.Context(), v, "to delete it, take it out of the file and apply, then delete it here", true); err != nil {
		return err
	}
	purge := r.URL.Query().Get("purge") == "1"
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "delete", Actor: actor(r), IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		if err := s.eng.Remove(ctx, rep, v, v.Spec, purge); err != nil {
			return err
		}
		if err := s.st.DeleteService(ctx, v.ID); err != nil {
			return err
		}
		if s.traffic != nil {
			_ = s.traffic.Forget(ctx, v.ID)
		}
		return s.eng.SyncRoutes(ctx)
	})
	if err != nil {
		return err
	}
	writeJSON(w, 202, op)
	return nil
}

// ---- reads ----

func (s *Server) serviceLogs(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 || tail > 5000 {
		tail = 200
	}
	follow := r.URL.Query().Get("follow") == "1"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	fw := &flushWriter{w: w}
	if f, ok := w.(http.Flusher); ok {
		fw.f = f
	}
	if err := s.eng.Logs(r.Context(), v, tail, follow, fw); err != nil && r.Context().Err() == nil {
		if fw.n == 0 {
			return errf(409, "no_logs", "deploy the service first", "%s", err.Error())
		}
		fmt.Fprintf(fw, "\n[passify] log stream ended: %v\n", err)
	}
	return nil
}

type flushWriter struct {
	w io.Writer
	f http.Flusher
	n int
}

func (f *flushWriter) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	f.n += n
	if f.f != nil {
		f.f.Flush()
	}
	return n, err
}

func (s *Server) listOps(w http.ResponseWriter, r *http.Request) error {
	svc := r.URL.Query().Get("service")
	if svc != "" {
		v, err := s.loadService(r.Context(), svc)
		if err != nil {
			return err
		}
		svc = v.ID
	}
	f := store.OpFilter{ServiceID: svc, Job: r.URL.Query().Get("job"), State: r.URL.Query().Get("state")}
	if ref := r.URL.Query().Get("project"); ref != "" {
		p, err := s.st.Project(r.Context(), ref)
		if err != nil {
			return err
		}
		f.ProjectID = p.ID
	}
	f.Offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	out, err := s.st.Ops(r.Context(), f, limit)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) getOp(w http.ResponseWriter, r *http.Request) error {
	op, err := s.st.Op(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, op)
	return nil
}

func (s *Server) opLogs(w http.ResponseWriter, r *http.Request) error {
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	lines, err := s.st.Logs(r.Context(), r.PathValue("id"), after)
	if err != nil {
		return err
	}
	writeJSON(w, 200, lines)
	return nil
}

func (s *Server) cancelOp(w http.ResponseWriter, r *http.Request) error {
	op, err := s.st.Op(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if !s.runner.Cancel(op.ID) {
		return errf(409, "not_running", "", "operation %s is %s", op.ID, op.State)
	}
	writeJSON(w, 202, map[string]any{"cancelling": op.ID})
	return nil
}

// dismissOp marks a failed operation as seen, so the overview stops
// listing it. Its history and logs stay.
func (s *Server) dismissOp(w http.ResponseWriter, r *http.Request) error {
	op, err := s.st.Op(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if op.State != "failed" {
		return errf(409, "not_failed", "only failed operations can be dismissed", "operation %s is %s", op.ID, op.State)
	}
	if op.DismissedAt == "" {
		op.DismissedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := s.st.DismissOp(r.Context(), op.ID, op.DismissedAt); err != nil {
			return err
		}
		s.log.Info("operation dismissed", "id", op.ID, "target", op.Target, "by", actor(r))
	}
	writeJSON(w, 200, op)
	return nil
}

func (s *Server) routes(w http.ResponseWriter, r *http.Request) error {
	rs, err := s.eng.Routes(r.Context())
	if err != nil {
		return err
	}
	if rs == nil {
		rs = []proxy.Route{}
	}
	writeJSON(w, 200, rs)
	return nil
}

func target(v store.Service) string { return v.Project + "." + v.Environment + "." + v.Name }

// events is a Server-Sent Events stream of operation updates and log
// lines: the panel's live view, and an agent's way to wait for a deploy.
func (s *Server) events(w http.ResponseWriter, r *http.Request) error {
	f, ok := w.(http.Flusher)
	if !ok {
		return errf(500, "internal", "", "streaming unsupported")
	}
	filter := r.URL.Query().Get("service")
	opFilter := r.URL.Query().Get("operation")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	fmt.Fprint(w, ": connected\n\n")
	f.Flush()

	ch, cancel := s.hub.Subscribe()
	defer cancel()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			f.Flush()
		case e, ok := <-ch:
			if !ok {
				return nil
			}
			if filter != "" && e.ServiceID != filter {
				continue
			}
			if opFilter != "" && e.OpID != opFilter && (e.Op == nil || e.Op.ID != opFilter) {
				continue
			}
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, b)
			f.Flush()
		}
	}
}
