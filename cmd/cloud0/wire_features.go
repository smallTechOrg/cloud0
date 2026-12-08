package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"google.golang.org/api/cloudresourcemanager/v3"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/alerting/budgets"
	"github.com/smallTechOrg/cloud0/internal/alerting/monclient"
	"github.com/smallTechOrg/cloud0/internal/attribution"
	"github.com/smallTechOrg/cloud0/internal/config"
	"github.com/smallTechOrg/cloud0/internal/httpapi"
	"github.com/smallTechOrg/cloud0/internal/iac"
	"github.com/smallTechOrg/cloud0/internal/iac/github"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/labeler"
	"github.com/smallTechOrg/cloud0/internal/runhealth"
	"github.com/smallTechOrg/cloud0/internal/store"
	"google.golang.org/api/option"
)

// buildAlerts wires the /alerts and /budgets endpoints. GCP calls use the
// service's own credentials (ADC). cloud0 never writes alerting config to GCP:
// Apply opens a pull request on the Terraform infra repo through a GitHub App
// (CLOUD0_IAC_REPO, CLOUD0_GITHUB_APP_*), and a background tracker auto-merges
// the safe ones. Snoozes are the one exception: short-lived operational state
// that cloud0 creates and ends directly in Cloud Monitoring (the service
// account needs roles/monitoring.snoozeEditor). A client that cannot be built is logged and
// leaves its endpoints answering with the classified error; the server always
// starts.
func buildAlerts(ctx context.Context, cfg config.Config, st *store.Store, logger *slog.Logger, onClose func(func())) *httpapi.AlertsDeps {
	creds := monclient.Creds{} // reads only
	fail := func(what string, err error) *httpapi.AlertsDeps {
		logger.Error("alerts."+what, slog.String("error", err.Error()))
		return nil
	}

	policies, err := monclient.NewPolicies(ctx, creds)
	if err != nil {
		return fail("policies_client", err)
	}
	channels, err := monclient.NewChannels(ctx, creds)
	if err != nil {
		return fail("channels_client", err)
	}
	uptime, err := monclient.NewUptimeClient(ctx, creds)
	if err != nil {
		return fail("uptime_client", err)
	}
	// The only writer: an explicit option makes the snooze client write with
	// ADC (an empty Writer means "writes disabled").
	snoozes, err := monclient.NewSnoozeClient(ctx, monclient.Creds{
		Writer: []option.ClientOption{option.WithScopes("https://www.googleapis.com/auth/monitoring")},
	})
	if err != nil {
		return fail("snooze_client", err)
	}
	incidents, err := monclient.NewIncidentClient(ctx, creds)
	if err != nil {
		return fail("incidents_client", err)
	}

	quotaProject := ""
	if len(cfg.Projects) > 0 {
		quotaProject = cfg.Projects[0]
	}
	// Passing an option makes the client read with ADC; with none it is
	// "not configured" and every budget read failed.
	bc, err := budgets.New(ctx, cfg.BillingAccountID, quotaProject,
		option.WithScopes("https://www.googleapis.com/auth/cloud-platform"))
	if err != nil {
		return fail("budgets_client", err)
	}
	bc = bc.WithCurrency(cfg.Currency).WithProjectNames(projectNumbers(ctx, cfg.Projects, logger))

	builder := alerting.NewBuilder()
	router := alerting.NewRouter(st, channels, cfg.Projects)
	engDeps := alerting.EngineDeps{
		Builder: builder, Policies: policies, Channels: channels, Uptime: uptime, Snoozes: snoozes,
		Budgets: bc, Router: router, Store: st, Now: time.Now,
		BillingAccount: cfg.BillingAccountID, BudgetProject: quotaProject,
	}
	repo, tracker := buildIaC(ctx, cfg, logger)
	if repo != nil {
		engDeps.IaC = repo
		engDeps.OnProposed = tracker.Kick
	}
	engine := alerting.NewEngine(engDeps)

	deps := &httpapi.AlertsDeps{
		Writable: repo != nil, SnoozeWritable: true, Builder: builder, Policies: policies, Channels: channels, Uptime: uptime,
		Incidents: incidents, Snoozes: snoozes, Budgets: bc, Engine: engine, Router: router,
		History: alerting.NewHistoryProvider(incidents, cfg.Projects, func(week string) (time.Time, time.Time, error) {
			w, err := isoweek.Parse(week)
			if err != nil {
				return time.Time{}, time.Time{}, err
			}
			s, e := isoweek.Bounds(w)
			return s, e, nil
		}, time.Now),
		Suggestions: budgets.NewSuggesterWithBudgets(st, "target.monthly_total", time.Now, bc),
	}
	if tracker != nil {
		deps.Changes = tracker
	}
	if inv, err := monclient.NewInventory(ctx, cfg.Projects, creds, policies); err != nil {
		logger.Error("alerts.inventory_client", slog.String("error", err.Error()))
	} else {
		deps.Coverage = alerting.NewCoverageProvider(inv)
		onClose(func() { _ = inv.Close() })
	}
	logger.Info("alerts.ready", slog.Bool("writable", repo != nil), slog.String("writes", "iac_pull_request"), slog.String("snooze_writes", "cloud_monitoring_direct"))
	return deps
}

// buildIaC builds the infra-repo client and starts the pull-request tracker
// when the GitHub App is configured; (nil, nil) otherwise, with the missing
// variables logged. The key file's path and content are never logged.
func buildIaC(ctx context.Context, cfg config.Config, logger *slog.Logger) (*iac.Repo, *iac.Tracker) {
	if missing := cfg.IaCMissing(); len(missing) > 0 {
		logger.Info("iac.disabled", slog.String("missing", strings.Join(missing, ",")))
		return nil, nil
	}
	key, err := github.LoadKey(cfg.GitHubAppKeyFile)
	if err != nil {
		logger.Error("iac.github_key", slog.String("error", err.Error()))
		return nil, nil
	}
	gh, err := github.New(github.Config{AppID: cfg.GitHubAppID, InstallationID: cfg.GitHubInstallationID, PrivateKeyPEM: key, Repo: cfg.IaCRepo})
	if err != nil {
		logger.Error("iac.github_client", slog.String("error", err.Error()))
		return nil, nil
	}
	repo := iac.NewRepo(gh, cfg.IaCBranch, cfg.IaCDir, time.Now)
	tracker := iac.NewTracker(gh, iac.TrackerConfig{Base: cfg.IaCBranch, Automerge: cfg.IaCAutomerge, Logger: logger})
	go tracker.Run(ctx)
	logger.Info("iac.ready", slog.String("repo", cfg.IaCRepo), slog.String("branch", cfg.IaCBranch), slog.Bool("automerge", cfg.IaCAutomerge))
	return repo, tracker
}

// projectNumbers maps project numbers to ids (the Budgets API returns numbers).
func projectNumbers(ctx context.Context, projects []string, logger *slog.Logger) map[string]string {
	out := map[string]string{}
	svc, err := cloudresourcemanager.NewService(ctx)
	if err != nil {
		logger.Warn("alerts.project_numbers", slog.String("error", err.Error()))
		return out
	}
	for _, id := range projects {
		p, err := svc.Projects.Get("projects/" + id).Context(ctx).Do()
		if err != nil {
			logger.Warn("alerts.project_number", slog.String("project", id), slog.String("error", err.Error()))
			continue
		}
		out[strings.TrimPrefix(p.Name, "projects/")] = id
	}
	return out
}

// buildAttribution wires the Phase 3 endpoints.
func buildAttribution(ctx context.Context, cfg config.Config, logger *slog.Logger, onClose func(func())) *httpapi.AttributionDeps {
	deps := &httpapi.AttributionDeps{
		NewEngine: attribution.NewEngine,
		Seeder:    attribution.NewSeeder(),
		Allocator: attribution.NewAllocator(),
		Labels:    attribution.NewLabelSuggester(),
		Detector:  attribution.NewDetector(),
		Proposer:  attribution.NoopProposer{},
	}
	if cfg.LLMAPIKey != "" {
		deps.Proposer = attribution.NewRouter0Proposer(cfg.LLMAPIKey, cfg.LLMBaseURL, cfg.LLMModel, nil)
	}
	if inv, closeFn, err := attribution.NewInventory(ctx); err != nil {
		logger.Error("attribution.inventory_client", slog.String("error", err.Error()))
	} else {
		deps.Inventory = inv
		onClose(func() { _ = closeFn() })
	}
	return deps
}

// buildLabeler wires GCP label writes as a separate least-privilege account: impersonated through the service's own
// credentials (CLOUD0_LABELS_IMPERSONATE, recommended) or, for local development, a key file
// (CLOUD0_LABELS_CREDENTIALS). Without either the endpoints answer 503 labels_not_configured and the UI shows
// gcloud commands only. Only the mode and the account email are logged, never credential material.
func buildLabeler(ctx context.Context, logger *slog.Logger) labeler.Client {
	cfg, err := labeler.ConfigFromEnv(os.Getenv)
	if err != nil {
		logger.Error("labels.config", slog.String("error", err.Error()))
		return nil
	}
	if cfg.Mode == labeler.AuthNone {
		logger.Info("labels.ready", slog.Bool("writable", false))
		return nil
	}
	c, err := labeler.New(ctx, cfg)
	if err != nil {
		logger.Error("labels.client", slog.String("mode", string(cfg.Mode)), slog.String("error", err.Error()))
		return nil
	}
	attrs := []any{slog.Bool("writable", true), slog.String("mode", string(cfg.Mode))}
	if cfg.Mode == labeler.AuthImpersonate {
		attrs = append(attrs, slog.String("account", cfg.Impersonate))
	} else {
		logger.Warn("labels.key_file", slog.String("hint", "service-account keys are for local development; set "+labeler.EnvImpersonate+" instead"))
	}
	logger.Info("labels.ready", attrs...)
	return c
}

// runHealthTTL is how long GET /summary reuses one Cloud Run scan.
const runHealthTTL = 3 * time.Minute

// buildCloudRun wires the broken-Cloud-Run check of GET /summary: reads only,
// with the server's credentials (roles/run.viewer). A client that cannot be
// built leaves that check "unknown".
func buildCloudRun(ctx context.Context, cfg config.Config, logger *slog.Logger) runhealth.Source {
	c, err := runhealth.New(ctx, cfg.Projects)
	if err != nil {
		logger.Error("cloudrun.client", slog.String("error", err.Error()))
		return nil
	}
	return runhealth.NewCached(c, runHealthTTL)
}
