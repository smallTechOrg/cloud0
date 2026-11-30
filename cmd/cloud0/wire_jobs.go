package main

import (
	"log/slog"
	"os"

	"cloud.google.com/go/bigquery"

	"github.com/smallTechOrg/cloud0/internal/config"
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
