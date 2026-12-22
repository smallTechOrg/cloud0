package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"cloud.google.com/go/bigquery"
	"google.golang.org/api/cloudbilling/v1"

	"github.com/smallTechOrg/cloud0/internal/config"
	"github.com/smallTechOrg/cloud0/internal/freetier"
	"github.com/smallTechOrg/cloud0/internal/httpapi"
	"github.com/smallTechOrg/cloud0/internal/oidc"
	"github.com/smallTechOrg/cloud0/internal/spendcheck"
)

// buildJobs wires /api/jobs/* (Cloud Scheduler with a Google OIDC token). A
// nil BigQuery client leaves spend-check answering 503 bigquery_unavailable;
// unset CLOUD0_JOBS_* leaves every job answering 503 jobs_not_configured.
func buildJobs(cfg config.Config, bq *bigquery.Client, logger *slog.Logger) *httpapi.JobsDeps {
	deps := &httpapi.JobsDeps{Verifier: oidc.NewGoogle(cfg.JobsAudiences...), Stdout: os.Stdout}
	if bq != nil {
		deps.Fetcher = spendcheck.BQFetcher{Client: bq, Table: cfg.BillingExportTable, MarginDays: cfg.PartitionMarginDays}
	}
	logger.Info("jobs.ready", slog.Bool("configured", cfg.JobsConfigured()), slog.Bool("bigquery", bq != nil))
	return deps
}

// buildFreeTier wires free-tier discovery (billing export usage + Cloud
// Billing catalog). Nil when BigQuery or the catalog client is unavailable:
// GET /limits then reports free_tier_error and lists the seeded rows only.
func buildFreeTier(ctx context.Context, cfg config.Config, bq *bigquery.Client, logger *slog.Logger) *httpapi.FreeTierDeps {
	if bq == nil {
		logger.Warn("free_tier.disabled", slog.String("reason", "no BigQuery client"))
		return nil
	}
	svc, err := cloudbilling.NewService(ctx)
	if err != nil {
		logger.Warn("free_tier.disabled", slog.String("reason", "Cloud Billing client: "+err.Error()))
		return nil
	}
	return &httpapi.FreeTierDeps{
		Usage:   &freetier.CachedUsage{U: freetier.BQUsage{Client: bq, Table: cfg.BillingExportTable, MarginDays: cfg.PartitionMarginDays}, TTL: 15 * time.Minute},
		Catalog: &freetier.CachedCatalog{C: freetier.APICatalog{Svc: svc}, TTL: 24 * time.Hour},
	}
}
