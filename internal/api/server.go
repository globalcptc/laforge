// Package api is the one service humans, the CLI, and GitHub talk to:
// register a repository, configure a build (branch, environment file,
// builder config, follow mode, the competition-started lock), receive
// GitHub's push webhook (per-commit validation and follow-mode
// reconciliation, webhook.go), and the two
// operator write actions that turn a tracked commit into a running
// build: handleTriggerBuild (build_triggers.go) resolves a configured
// build's tracked commit into a real `planned` build, and
// handleDeployBuild flips it to `deploying`.
//
// Nothing here talks to a hypervisor -- that's internal/orchestrator and
// internal/runner. "Auto-build" and "build" remain distinct concepts (a push
// advancing configured_build.current_content_revision_id vs. turning that into
// a real build row), but both paths exist now: handleTriggerBuild is the manual
// one, and webhook.go's reconcile auto-builds on a passing push (triggerBuild)
// and, when AutoDeployEnabled, auto-deploys it (applyUpcoming) -- see
// webhook.go's reconcileConfiguredBuilds.
package api

import (
	"crypto/rsa"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/globalcptc/laforge/internal/checkout"
	"github.com/globalcptc/laforge/internal/db"
	"github.com/globalcptc/laforge/internal/ghclient"
)

type Server struct {
	Queries *db.Queries
	// live is the one shared LISTEN behind every live stream (livehub.go).
	live *liveHub
	// shared lets every viewer of a build share one computation of the
	// build-wide reads open pages poll (sharedread.go).
	shared sharedReads
	charts chartCache
	// auth caches the answers access checks need (authcache.go).
	auth authCache
	// Pool is used only where a transaction spans more than one query --
	// today, that's internal/ingest.ValidateAndStore, called from
	// webhook.go's reconcile. Every other handler goes through Queries.
	Pool          *pgxpool.Pool
	GH            *ghclient.Client
	WebhookSecret string
	// ServiceToken is used for the server's OWN calls to GitHub (reading
	// check-runs/status on a commit, posting LaForge's own validation
	// result back) -- separate from a signed-in person's own bearer token,
	// which is only ever used to check THEIR permission on a repository,
	// never stored.
	ServiceToken string

	// GitHubClientID/Secret are the registered OAuth App's credentials for
	// the browser sign-in flow (see oauth.go) -- separate from
	// ServiceToken, which is the server's OWN token, not an OAuth App.
	GitHubClientID     string
	GitHubClientSecret string
	// PublicBaseURL is this API's own externally-reachable origin, used
	// to build the OAuth callback's redirect_uri (must exactly match what
	// the GitHub OAuth App has registered). UIBaseURL is where the
	// browser is sent after a successful login -- the React app's own
	// origin, which is not necessarily the same origin as the API.
	PublicBaseURL string
	UIBaseURL     string
	// CrossOriginCookies is the real fix for a cross-domain deployment:
	// the session cookie defaults to SameSite=Lax, correct for local dev
	// and for a same-registrable-domain production split (api.laforge.example
	// + laforge.example), but a genuinely cross-domain UI/API deployment
	// (two unrelated origins) needs SameSite=None; Secure -- Lax cookies
	// are simply never attached to a cross-site fetch()/XHR at all (only
	// a top-level GET navigation), so every authenticated API call from
	// such a UI would otherwise silently arrive with no session cookie.
	// Off by default; set true only when PublicBaseURL and UIBaseURL are
	// genuinely different origins and both serve HTTPS (SameSite=None
	// without Secure is rejected by every modern browser outright).
	CrossOriginCookies bool

	// RepoRoot is a real git checkout path content can be loaded from --
	// the same pattern cmd/laforge-orchestrator and cmd/laforge-runner
	// already use (their own `-repo` flag). Used directly when Checkouts
	// is nil (the original, still-supported single-repository mode); once
	// Checkouts is configured, handleRenderObject resolves each build's
	// own repository/commit through it instead, and RepoRoot stops
	// mattering. Only handleRenderObject
	// (render.go) reads either field; every other handler reads
	// persisted content from Postgres instead.
	RepoRoot  string
	Checkouts *checkout.Cache

	// GitHub App identity, for the installation-token flow (see
	// internal/ghclient/app.go and webhook.go's resolveCloneURL) --
	// separate from GitHubClientID/Secret above, which is the SAME
	// App's user-to-server OAuth credentials (a GitHub App exposes both
	// under one App registration; GitHubClientID/Secret didn't need to
	// change when this was added). AppPrivateKey being nil is a
	// supported, real configuration: every content-fetch path falls
	// back to ServiceToken, so a deployment can run with no App
	// configured at all.
	AppID         string
	AppPrivateKey *rsa.PrivateKey
	// AppSlug builds "Install on GitHub" links in the admin UI
	// (github.com/apps/<slug>/installations/new) -- cosmetic, never
	// used for an auth decision.
	AppSlug string

	// AdminLogins are GitHub logins with instance-wide admin: full access
	// to every repository, plus the actions that aren't scoped to one
	// (approving an installed repository, builders, registry credentials,
	// and this list itself). It is the in-memory copy of the
	// instance_admin table, loaded by SeedInstanceAdmins at startup and
	// re-read after every change made through the API (admins.go); read
	// it through isAdminLogin, which takes adminMu.
	AdminLogins []string
	adminMu     sync.RWMutex

	// CACertPath/ServerCertPath are the agent mTLS CA and gateway server
	// certificate files (the same ones the gateway/runner use), read only to
	// report their expiry via GET /cert-status so the UI can warn before the
	// agent trust anchor lapses. Empty when not configured -- the endpoint then
	// reports the cert as unconfigured rather than failing.
	CACertPath     string
	ServerCertPath string

	// MCP is the read-only MCP endpoint (internal/mcp), served at /mcp ahead
	// of the REST routes: none of the REST middleware, CORS, logging or cache
	// busting below applies to it, and no REST handler can be reached through
	// it. Nil when the MCP server isn't configured (no MCP_DATABASE_URL).
	MCP http.Handler
	// MCPKeysChanged is called after an API key is revoked, so the MCP
	// server drops its cached copy at once rather than within seconds.
	MCPKeysChanged func()
	// OAuthRedirectHosts are the hosts an OAuth client's redirect URI may
	// point at (oauth_server.go), lowercase. Nil means the default: the
	// hosted apps that need OAuth (claude.ai, claude.com, chatgpt.com).
	OAuthRedirectHosts []string
	// oauth holds pending OAuth sign-ins and their codes (oauth_server.go).
	oauth oauthState

	mux *http.ServeMux
	// readMux holds only the read routes the MCP server may reach, actionMux
	// its one action, power (mcp_bridge.go).
	readMux   *http.ServeMux
	actionMux *http.ServeMux
}

func New(q *db.Queries, pool *pgxpool.Pool, gh *ghclient.Client, webhookSecret, serviceToken string) *Server {
	s := &Server{Queries: q, Pool: pool, GH: gh, WebhookSecret: webhookSecret, ServiceToken: serviceToken, live: newLiveHub(pool, q)}
	s.live.changed = s.shared.forgetBuild
	s.routes()
	return s
}

// ServeHTTP wraps the route table with CORS. The browser UI and this API
// are two different origins in every real deployment (a Vite dev server
// on one port, the built app served from wherever it's hosted, against
// this API on its own) -- and it has to be credentialed CORS
// specifically, not "allow *", because session auth is a cookie
// (oauth.go): a wildcard origin is incompatible with
// Access-Control-Allow-Credentials by the CORS spec itself, so the
// allowed origin has to be echoed back exactly, checked against
// s.UIBaseURL.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/mcp" {
		if s.MCP == nil {
			writeError(w, http.StatusNotFound, errors.New("the MCP server isn't enabled on this LaForge"))
			return
		}
		s.MCP.ServeHTTP(w, r)
		return
	}
	// OAuth discovery, registration, authorize and token: for MCP clients,
	// outside the cookie CORS below.
	if s.serveOAuth(w, r) {
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && s.UIBaseURL != "" && origin == s.UIBaseURL {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Vary", "Origin")
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		// Reads are logged only when they fail or are slow -- the ones an
		// operator goes looking for when a page won't load. Streams (live
		// updates, terminals) are long by design and aren't timed.
		// The writer goes to them unwrapped (they need its Flusher/Hijacker).
		if strings.HasSuffix(r.URL.Path, "/live") || strings.HasSuffix(r.URL.Path, "/terminal") {
			s.mux.ServeHTTP(w, r)
			return
		}
		started := time.Now()
		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		s.mux.ServeHTTP(rw, r)
		took := time.Since(started)
		if rw.status >= 400 || took > slowRequest {
			log.Printf("api: %s %s -> %d in %s (by %s from %s)", r.Method, r.URL.Path, rw.status, took.Round(time.Millisecond), s.actorFor(r), clientAddr(r))
		}
		return
	}
	// Every request that changes something is a line in the api's log --
	// who, what, the answer and how long -- so an operator's action
	// (deploy, rebuild, restart, teardown, a command) can be found in the
	// log next to what the orchestrator and runner then did about it.
	started := time.Now()
	rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	s.mux.ServeHTTP(rw, r)
	// A change to a build shows on the next read, not up to sharedReadMaxAge
	// later.
	// Sessions and access levels are re-read after any change: a logout or
	// an access grant takes effect on the next request.
	s.auth.forgetAccess()
	if rest, ok := strings.CutPrefix(r.URL.Path, "/builds/"); ok {
		id, _, _ := strings.Cut(rest, "/")
		s.shared.forgetBuild(id)
	}
	log.Printf("api: %s %s -> %d in %s (by %s from %s)", r.Method, r.URL.Path, rw.status, time.Since(started).Round(time.Millisecond), s.actorFor(r), clientAddr(r))
}

// slowRequest is how long a read can take before it's logged.
const slowRequest = 2 * time.Second

// statusRecorder remembers the status a handler wrote, for the request log.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the real writer (flushing,
// hijacking for WebSockets) through the recorder.
func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// actorFor names who made a request, for the log: the session's or token's
// GitHub login, the agent or site for machine callers, or "anonymous".
func (s *Server) actorFor(r *http.Request) string {
	if id, ok := mcpIdentityFrom(r.Context()); ok {
		return id.login + " (via MCP)"
	}
	if sess, err := s.sessionFromRequest(r); err == nil && sess.GithubLogin != "" {
		return sess.GithubLogin
	}
	if auth := r.Header.Get("Authorization"); auth != "" {
		scheme, _, _ := strings.Cut(auth, " ")
		return strings.ToLower(scheme) + " token"
	}
	return "anonymous"
}

// clientAddr is the request's peer address without the port.
func clientAddr(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func (s *Server) routes() {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /config", s.handleGetConfig)

	mux.HandleFunc("POST /webhook/github", s.handleWebhook)

	mux.HandleFunc("POST /repos", s.handleCreateRepo)
	mux.HandleFunc("GET /repos", s.handleListRepos)
	mux.HandleFunc("GET /home", s.handleGetHome)
	mux.HandleFunc("POST /home/attention/dismiss", s.handleDismissAttention)
	mux.HandleFunc("POST /home/attention/undismiss", s.handleUndismissAttention)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/terminal", s.handleTerminal)
	mux.HandleFunc("GET /agent-binary/{id}", s.handleGetAgentBinary)
	mux.HandleFunc("GET /builders", s.handleListBuilders)
	mux.HandleFunc("GET /repos/{id}", s.handleGetRepo)

	mux.HandleFunc("POST /repos/{id}/configured-builds", s.handleCreateConfiguredBuild)
	mux.HandleFunc("GET /repos/{id}/configured-builds", s.handleListConfiguredBuilds)

	mux.HandleFunc("GET /configured-builds/{id}", s.handleGetConfiguredBuild)
	mux.HandleFunc("DELETE /configured-builds/{id}", s.handleDeleteConfiguredBuild)
	mux.HandleFunc("POST /configured-builds/{id}/auto-deploy", s.handleSetConfiguredBuildAutoDeploy)
	mux.HandleFunc("POST /configured-builds/{id}/hold-on-step-change", s.handleSetConfiguredBuildHoldOnStepChange)
	mux.HandleFunc("POST /configured-builds/{id}/lock", s.handleSetLock)
	mux.HandleFunc("POST /configured-builds/{id}/sync", s.handleSyncConfiguredBuild)
	mux.HandleFunc("POST /configured-builds/{id}/builds", s.handleTriggerBuild)
	mux.HandleFunc("POST /configured-builds/{id}/favorite", s.handleSetConfiguredBuildFavorite)
	mux.HandleFunc("DELETE /configured-builds/{id}/favorite", s.handleSetConfiguredBuildFavorite)

	mux.HandleFunc("GET /content-revisions/{id}/environments", s.handleListRevisionEnvironments)

	mux.HandleFunc("GET /installations", s.handleListInstallations)
	mux.HandleFunc("POST /installations/sync", s.handleSyncInstallations)
	mux.HandleFunc("GET /installations/repositories", s.handleListUnapprovedInstalledRepositories)
	mux.HandleFunc("POST /installations/repositories/approve", s.handleApproveInstalledRepository)
	mux.HandleFunc("DELETE /installations/{id}", s.handleDeleteInstallation)

	mux.HandleFunc("GET /builder-configs", s.handleListBuilderConfigs)
	mux.HandleFunc("GET /builder-configs/{name}", s.handleGetBuilderConfig)
	mux.HandleFunc("POST /builder-config-vlan-check", s.handleVLANCheck)
	mux.HandleFunc("GET /builder-configs/{name}/available-images", s.handleListBuilderConfigImages)
	mux.HandleFunc("GET /builder-configs/{name}/stats", s.handleGetBuilderConfigStats)
	mux.HandleFunc("GET /builder-configs/{name}/usage", s.handleGetBuilderConfigUsage)
	mux.HandleFunc("GET /content-networks", s.handleListContentNetworks)
	mux.HandleFunc("POST /builder-configs/{name}", s.handleCreateBuilderConfig)
	mux.HandleFunc("PUT /builder-configs/{name}", s.handleUpdateBuilderConfig)
	mux.HandleFunc("DELETE /builder-configs/{name}", s.handleDeleteBuilderConfig)
	mux.HandleFunc("POST /builder-connections", s.handleConnectBuilder)
	mux.HandleFunc("POST /builder-connections/check", s.handleCheckBuilderToken)
	mux.HandleFunc("GET /builder-connections/{id}", s.handleGetBuilderConnection)

	mux.HandleFunc("POST /builder-configs/{name}/image-builds", s.handleRebuildBuilderImage)
	mux.HandleFunc("GET /builder-configs/{name}/image-builds", s.handleListBuilderImageBuilds)
	mux.HandleFunc("GET /image-builds/{id}/log", s.handleImageBuildLog)

	mux.HandleFunc("GET /instance-admins", s.handleListInstanceAdmins)
	mux.HandleFunc("POST /instance-admins", s.handleAddInstanceAdmin)
	mux.HandleFunc("DELETE /instance-admins/{login}", s.handleDeleteInstanceAdmin)

	mux.HandleFunc("GET /registry-credentials", s.handleListRegistryCredentials)
	mux.HandleFunc("PUT /registry-credentials", s.handleUpsertRegistryCredential)
	mux.HandleFunc("POST /registry-credentials/{host}/test", s.handleTestRegistryCredential)
	mux.HandleFunc("GET /registry-credentials/{host}/images", s.handleListRegistryImages)
	mux.HandleFunc("DELETE /registry-credentials/{host}", s.handleDeleteRegistryCredential)

	mux.HandleFunc("GET /auth/client-id", s.handleClientID)
	mux.HandleFunc("GET /auth/github/login", s.handleLoginStart)
	mux.HandleFunc("GET /auth/github/callback", s.handleCallback)
	mux.HandleFunc("POST /auth/github/refresh", s.handleGithubRefresh)
	mux.HandleFunc("POST /auth/logout", s.handleLogout)
	mux.HandleFunc("GET /auth/me", s.handleMe)
	mux.HandleFunc("POST /auth/me/timezone", s.handleSetTimezone)
	mux.HandleFunc("GET /auth/api-keys", s.handleListAPIKeys)
	mux.HandleFunc("POST /auth/api-keys", s.handleCreateAPIKey)
	mux.HandleFunc("GET /auth/api-keys/activity", s.handleListAPIKeyActivity)
	mux.HandleFunc("GET /auth/api-keys/activity/{id}", s.handleGetAPIKeyActivity)
	mux.HandleFunc("DELETE /auth/api-keys/{id}", s.handleRevokeAPIKey)
	mux.HandleFunc("GET /admin/api-keys", s.handleAdminListAPIKeys)
	mux.HandleFunc("GET /admin/api-keys/activity", s.handleAdminListAPIKeyActivity)
	mux.HandleFunc("GET /admin/api-keys/activity/{id}", s.handleAdminGetAPIKeyActivity)
	mux.HandleFunc("DELETE /admin/api-keys/{id}", s.handleAdminRevokeAPIKey)
	mux.HandleFunc("GET /oauth/requests/{id}", s.handleGetOAuthRequest)
	mux.HandleFunc("POST /oauth/requests/{id}", s.handleDecideOAuthRequest)

	mux.HandleFunc("GET /repos/{id}/builds", s.handleListBuilds)
	mux.HandleFunc("GET /repos/{id}/access", s.handleListRepositoryAccess)
	mux.HandleFunc("GET /repos/{id}/my-access", s.handleGetMyRepositoryAccess)
	mux.HandleFunc("PUT /repos/{id}/access/{login}", s.handleSetRepositoryAccess)
	mux.HandleFunc("DELETE /repos/{id}/access/{login}", s.handleDeleteRepositoryAccess)
	mux.HandleFunc("GET /repos/{id}/people", s.handleListPeople)
	mux.HandleFunc("GET /repos/{id}/branches", s.handleListBranches)
	mux.HandleFunc("GET /repos/{id}/environment-files", s.handleListEnvironmentFiles)

	mux.HandleFunc("GET /builds/{id}", s.handleGetBuild)
	mux.HandleFunc("POST /builds/{id}/deploy", s.handleDeployBuild)
	mux.HandleFunc("POST /builds/{id}/teardown", s.handleTeardownBuild)
	// A teardown that stopped on a permanent builder error: retry after fixing
	// the builder (levelManage), or declare the build torn down without any
	// hoster call (instance-admin-only; the infrastructure is already gone).
	mux.HandleFunc("POST /builds/{id}/teardown/retry", s.handleRetryTeardown)
	mux.HandleFunc("POST /builds/{id}/teardown/force", s.handleForceTornDown)
	// Admin-only, buried "force remove from database" for a dead build whose real
	// infrastructure is already gone (teardown can never complete). DB-only.
	mux.HandleFunc("DELETE /builds/{id}", s.handleForceDeleteBuild)
	mux.HandleFunc("GET /builds/{id}/drift", s.handleDetectDrift)
	mux.HandleFunc("GET /builds/{id}/readiness", s.handleGetBuildReadiness)
	mux.HandleFunc("GET /builds/{id}/objects", s.handleListDeployedObjects)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/events", s.handleListObjectEvents)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/heartbeats", s.handleListObjectHeartbeats)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/render", s.handleRenderObject)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/cloud-init", s.handleObjectCloudInit)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/steps", s.handleListObjectSteps)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/infra", s.handleObjectInfra)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/config", s.handleObjectConfig)
	mux.HandleFunc("GET /builds/{id}/events", s.handleListEvents)
	mux.HandleFunc("GET /builds/{id}/events/summary", s.handleEventsSummary)
	mux.HandleFunc("GET /builds/{id}/live", s.handleLiveStatus)
	mux.HandleFunc("POST /builds/{id}/tasks", s.handleCreateAdHocTask)
	mux.HandleFunc("POST /builds/{id}/power", s.handlePowerAction)
	mux.HandleFunc("POST /builds/{id}/rebuild", s.handleRebuild)
	mux.HandleFunc("POST /builds/{id}/revalidate", s.handleRevalidate)
	mux.HandleFunc("GET /builds/{id}/validation-reports", s.handleListValidationReports)
	mux.HandleFunc("GET /builds/{id}/validation-reports/{reportId}", s.handleGetValidationReport)
	mux.HandleFunc("GET /builds/{id}/objects/{objectId}/validation-runs", s.handleListObjectValidationRuns)
	mux.HandleFunc("POST /builds/{id}/restart-steps", s.handleRestartSteps)
	mux.HandleFunc("GET /cert-status", s.handleCertStatus)
	mux.HandleFunc("POST /builds/{id}/scheduled-tasks", s.handleCreateScheduledTask)
	mux.HandleFunc("POST /builds/{id}/scheduled-tasks/preview", s.handlePreviewScheduledTask)
	mux.HandleFunc("GET /builds/{id}/scheduled-tasks", s.handleListScheduledTasks)
	mux.HandleFunc("GET /builds/{id}/scheduled-tasks/{taskId}/runs", s.handleListScheduledTaskRuns)
	mux.HandleFunc("POST /builds/{id}/scheduled-tasks/{taskId}/cancel", s.handleCancelScheduledTask)
	mux.HandleFunc("POST /builds/{id}/teams/{team}/access", s.handleSetTeamAccess)
	mux.HandleFunc("GET /builds/{id}/findings", s.handleListFindings)
	mux.HandleFunc("GET /builds/{id}/dashboard", s.handleGetDashboard)
	mux.HandleFunc("GET /builds/{id}/topology", s.handleGetTopology)
	mux.HandleFunc("GET /builds/{id}/external-access", s.handleListExternalAccess)
	mux.HandleFunc("GET /builds/{id}/external-access/export", s.handleExportExternalAccess)
	mux.HandleFunc("GET /builds/{id}/credentials", s.handleListCredentials)
	mux.HandleFunc("GET /builds/{id}/artifacts", s.handleGetArtifacts)
	mux.HandleFunc("POST /builds/{id}/artifacts/purge", s.handlePurgeArtifacts)
	mux.HandleFunc("GET /builds/{id}/upcoming", s.handleGetUpcoming)
	mux.HandleFunc("POST /builds/{id}/apply-upcoming", s.handleApplyUpcoming)

	s.mux = mux
	s.readMux = s.readRoutes()
	s.actionMux = s.actionRoutes()
}
