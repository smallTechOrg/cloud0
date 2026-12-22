// Package httpapi is the HTTP surface of cloud0: the /api/v1 JSON API
// (spec/api.md) and the embedded web UI mounted on the same origin.
package httpapi

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/smallTechOrg/cloud0/internal/config"
	"github.com/smallTechOrg/cloud0/internal/errorsrc"
	"github.com/smallTechOrg/cloud0/internal/labeler"
	"github.com/smallTechOrg/cloud0/internal/logging"
	"github.com/smallTechOrg/cloud0/internal/refresh"
	"github.com/smallTechOrg/cloud0/internal/runhealth"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/webui"
	"github.com/smallTechOrg/cloud0/internal/zer0"
)

// Deps is everything the handlers need; main wires it once.
type Deps struct {
	Config  config.Config
	Store   *store.Store
	Logger  *slog.Logger
	Version string
	// Now is injected so tests control the clock; nil means time.Now.
	Now func() time.Time
	// UI serves the embedded frontend; nil means webui.Handler().
	UI http.Handler
	// UIMode is reported by /health; empty means webui.CurrentMode().
	UIMode webui.Mode
	// BigQuery reports the startup dry-run result for /health; nil means
	// "bigquery": null.
	BigQuery func() *BigQueryHealth
	// Refresh runs POST /refresh; main builds it with the real BigQuery source.
	Refresh *refresh.Runner
	// Samples reads Cloud Logging for GET /errors/samples; nil answers
	// 503 samples_unavailable.
	Samples errorsrc.LogEntrySource
	// Alerts wires the /alerts and /budgets endpoints; nil answers 503 alerts_not_configured.
	Alerts *AlertsDeps
	// Attribution wires the Phase 3 endpoints; nil answers 503 attribution_not_configured.
	Attribution *AttributionDeps
	// Labeler writes GCP labels for /labels/preview and /labels/apply; nil
	// answers 503 labels_not_configured (the UI then shows gcloud commands only).
	Labeler labeler.Client
	// Jobs wires /api/jobs/* (Cloud Scheduler, Google OIDC auth, outside the
	// Zer0 sign-in gate); nil or CLOUD0_JOBS_* unset answers 503 jobs_not_configured.
	Jobs *JobsDeps
	// FreeTier discovers catalog free tiers for GET /limits and the daily
	// limit check; nil leaves them out (free_tier_error says so).
	FreeTier *FreeTierDeps
	// CloudRun reports broken Cloud Run services and jobs for GET /summary;
	// nil makes that check "unknown".
	CloudRun runhealth.Source
	// SummaryTimeout bounds each GET /summary check; 0 means summary.DefaultTimeout.
	SummaryTimeout time.Duration
	// Zer0 verifies Zer0 tokens (X-Zer0-Identity on /mcp, ID tokens of web
	// sign-in); nil means one built from CLOUD0_ZER0_ISSUER/_TENANT when set.
	Zer0 *zer0.Verifier

	web *zer0Web // Zer0 web sign-in; set by NewHandler when configured
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

// NewHandler builds the full routing tree: request logging around the
// sign-in gate (auth.go: Zer0 sign-in, the only way in), around the API
// and the UI. Exposed for httptest-based tests.
func NewHandler(deps Deps) http.Handler {
	if deps.Zer0 == nil && deps.Config.Zer0IdentityConfigured() {
		deps.Zer0 = zer0.NewVerifier(deps.Config.Zer0Issuer, deps.Config.Zer0Tenant)
		deps.Zer0.Now = deps.now
	}
	if deps.Config.Zer0WebConfigured() && deps.Zer0 != nil {
		deps.web = newZer0Web(deps.Config, deps.Zer0, deps.now, deps.Logger)
	}
	if deps.UI == nil {
		deps.UI = webui.Handler()
	}
	if deps.UIMode == "" {
		deps.UIMode = webui.CurrentMode()
	}
	mux := http.NewServeMux()
	registerRoutes(mux, deps)
	mux.Handle(mcpPath, deps.mcpHandler())
	mux.Handle("/", deps.UI)
	if deps.web != nil {
		mux.HandleFunc(zer0StartPath, deps.web.handleStart)
		mux.HandleFunc(zer0CallbackURL, deps.web.handleCallback)
	}
	var h http.Handler = mux
	h = (&authGate{web: deps.web}).wrap(h)
	return logging.Requests(deps.Logger)(h)
}

// New returns the configured *http.Server listening on Config.Addr().
func New(deps Deps) *http.Server {
	return &http.Server{
		Addr:              deps.Config.Addr(),
		Handler:           NewHandler(deps),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       130 * time.Second,
		WriteTimeout:      130 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}
