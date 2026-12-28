package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alertlog"
	"github.com/smallTechOrg/cloud0/internal/billing"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/limits"
	"github.com/smallTechOrg/cloud0/internal/oidc"
	"github.com/smallTechOrg/cloud0/internal/spendcheck"
	"github.com/smallTechOrg/cloud0/internal/store"
)

// jobsPrefix is outside /api/v1 and outside the Zer0 sign-in gate: job endpoints
// are called by Cloud Scheduler with a Google OIDC ID token instead.
const jobsPrefix = "/api/jobs"

const (
	maxJobsBodyBytes   = 64 << 10
	jobsNotConfigHint  = "Set CLOUD0_JOBS_AUDIENCE (the audience Cloud Scheduler puts in its OIDC token, e.g. this endpoint's URL; comma-separated when several jobs use different audiences) and CLOUD0_JOBS_INVOKERS (comma-separated service-account emails allowed to call it), then restart."
	jobsAuthHint       = "Call it from Cloud Scheduler with an OIDC token: --oidc-service-account-email=<an email in CLOUD0_JOBS_INVOKERS> --oidc-token-audience=<one of CLOUD0_JOBS_AUDIENCE>."
	defaultThresholdPc = 20
)

// TokenVerifier checks a Google ID token (oidc.Verifier in production).
type TokenVerifier interface {
	Verify(ctx context.Context, raw string) (oidc.Claims, error)
}

// JobsDeps wires /api/jobs/*. Fetcher nil means BigQuery is unavailable
// (spend-check answers 503); Stdout nil means os.Stdout.
type JobsDeps struct {
	Verifier TokenVerifier
	Fetcher  spendcheck.Fetcher
	Stdout   io.Writer
}

func (d Deps) registerJobs(r *router) {
	r.handle(http.MethodPost, jobsPrefix+"/spend-check", d.handleSpendCheck)
	r.handle(http.MethodPost, jobsPrefix+"/refresh", d.handleJobRefresh)
	r.mux.Handle(jobsPrefix+"/", wrap(r.deps.Logger, func(_ http.ResponseWriter, req *http.Request) *APIError {
		return ErrNotFound("No job at " + req.URL.Path + ".")
	}))
}

func errJobsUnauthorized(msg string) *APIError {
	return (&APIError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: msg}).WithHint(jobsAuthHint)
}

// authorizeJob verifies the bearer ID token: signature, issuer, audience,
// expiry (oidc.Verifier), then a verified email listed in CLOUD0_JOBS_INVOKERS.
func (d Deps) authorizeJob(r *http.Request) (string, *APIError) {
	authz := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(authz, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(tok) == "" {
		return "", errJobsUnauthorized("A Google OIDC bearer token is required.")
	}
	c, err := d.Jobs.Verifier.Verify(r.Context(), strings.TrimSpace(tok))
	if err != nil {
		if errors.Is(err, oidc.ErrInvalidToken) {
			return "", errJobsUnauthorized("The OIDC token was rejected: " + strings.TrimPrefix(err.Error(), "oidc: invalid token: ") + ".")
		}
		return "", (&APIError{Status: http.StatusServiceUnavailable, Code: "jobs_auth_unavailable",
			Message: "Google's token signing keys could not be loaded.", Cause: err}).WithHint("Retry; the server needs outbound HTTPS to www.googleapis.com.")
	}
	if !c.EmailVerified || c.Email == "" {
		return "", errJobsUnauthorized("The OIDC token carries no verified email.")
	}
	for _, e := range d.Config.JobsInvokers {
		if strings.EqualFold(e, c.Email) {
			return c.Email, nil
		}
	}
	return "", errJobsUnauthorized("This caller is not in CLOUD0_JOBS_INVOKERS.")
}

type spendCheckBody struct {
	ThresholdPct *float64 `json:"threshold_pct"`
	MinAmount    *float64 `json:"min_amount"`
	Periods      []string `json:"periods"`
	// MinIncrease is the smallest rise in money that counts, per period
	// (e.g. {"day": 100, "week": 200, "month": 300}); a missing period is 0.
	MinIncrease map[string]float64 `json:"min_increase"`
	// Limits (default true) also checks every free-tier allowance and logs a
	// limit_warning line for each at or above the warn threshold.
	Limits *bool `json:"limits"`
}

// spendCheckResponse is the spend check plus the free-tier limit check, and
// the alert lines this run logged (one per kind, only what is new).
type spendCheckResponse struct {
	spendcheck.Result
	LimitWarnings   []limits.Warning `json:"limit_warnings"`
	LimitCheckError *string          `json:"limit_check_error"`
	Alerts          []alertlog.Line  `json:"alerts"`
}

func (b spendCheckBody) minIncrease() (map[string]float64, *APIError) {
	if len(b.MinIncrease) == 0 {
		return nil, nil
	}
	out := map[string]float64{}
	for p, v := range b.MinIncrease {
		if !spendcheck.ValidPeriod(p) {
			return nil, ErrInvalidRequest("min_increase may only have the keys day, week and month.")
		}
		if !(v >= 0) || math.IsInf(v, 0) {
			return nil, ErrInvalidRequest("min_increase values must be 0 or more.")
		}
		out[p] = v
	}
	return out, nil
}

func (b spendCheckBody) resolve() (float64, float64, []string, *APIError) {
	x, min := float64(defaultThresholdPc), 0.0
	if b.ThresholdPct != nil {
		x = *b.ThresholdPct
		if !(x > 0 && x <= 10000) || math.IsNaN(x) {
			return 0, 0, nil, ErrInvalidRequest("threshold_pct must be greater than 0 and at most 10000.")
		}
	}
	if b.MinAmount != nil {
		min = *b.MinAmount
		if !(min >= 0) || math.IsInf(min, 0) {
			return 0, 0, nil, ErrInvalidRequest("min_amount must be 0 or more.")
		}
	}
	periods := spendcheck.AllPeriods
	if b.Periods != nil {
		if len(b.Periods) == 0 {
			return 0, 0, nil, ErrInvalidRequest("periods must not be empty; omit it to check day, week and month.")
		}
		seen := map[string]bool{}
		periods = nil
		for _, p := range b.Periods {
			if !spendcheck.ValidPeriod(p) {
				return 0, 0, nil, ErrInvalidRequest("periods may only contain day, week and month.")
			}
			if !seen[p] {
				seen[p] = true
				periods = append(periods, p)
			}
		}
	}
	return x, min, periods, nil
}

// jobCaller answers 503 jobs_not_configured when the jobs are off, else
// authorizes the request (authorizeJob) and returns the caller's email.
func (d Deps) jobCaller(r *http.Request) (string, *APIError) {
	if !d.Config.JobsConfigured() || d.Jobs == nil || d.Jobs.Verifier == nil {
		return "", (&APIError{Status: http.StatusServiceUnavailable, Code: "jobs_not_configured",
			Message: "Scheduled jobs are not configured on this server."}).WithHint(jobsNotConfigHint)
	}
	return d.authorizeJob(r)
}

func (d Deps) handleSpendCheck(w http.ResponseWriter, r *http.Request) *APIError {
	caller, aerr := d.jobCaller(r)
	if aerr != nil {
		return aerr
	}
	var body spendCheckBody
	if aerr := decodeJobsBody(w, r, &body, `Send {"threshold_pct": 20, "min_amount": 100, "min_increase": {"day": 100, "week": 200, "month": 300}, "periods": ["day", "week", "month"], "limits": true} (every field optional).`); aerr != nil {
		return aerr
	}
	x, min, periods, aerr := body.resolve()
	if aerr != nil {
		return aerr
	}
	minInc, aerr := body.minIncrease()
	if aerr != nil {
		return aerr
	}
	if d.Jobs.Fetcher == nil {
		return (&APIError{Status: http.StatusServiceUnavailable, Code: "bigquery_unavailable",
			Message: "The billing export cannot be queried: the BigQuery client failed to start."}).
			WithHint("Check GET /api/v1/health (bigquery) and the startup log, fix the BigQuery setup, then restart.")
	}
	res, err := spendcheck.Run(r.Context(), d.Jobs.Fetcher, spendcheck.Request{
		Now: d.now(), Settle: time.Duration(d.Config.SettleHours) * time.Hour, Periods: periods,
		Projects: d.Config.Projects, ThresholdPct: x, MinAmount: min, MinIncrease: minInc, Currency: d.Config.Currency,
	})
	if err != nil {
		f := billing.Classify(err)
		return (&APIError{Status: http.StatusBadGateway, Code: string(f.Code), Message: "The billing export query failed: " + f.Message, Cause: err}).WithHint(f.Hint)
	}
	out := d.Jobs.Stdout
	if out == nil {
		out = os.Stdout
	}
	d.markSpendAlerts(r.Context(), res.Findings, d.now())
	d.storeSpendCheck(r.Context(), res, caller)
	resp := spendCheckResponse{Result: res, LimitWarnings: []limits.Warning{}}
	if body.Limits == nil || *body.Limits {
		resp.LimitWarnings, resp.LimitCheckError = d.limitWarnings(r.Context(), d.now())
	}
	resp.Alerts = append(spendcheck.AlertLines(res.Findings), limits.AlertLines(resp.LimitWarnings)...)
	if resp.Alerts == nil {
		resp.Alerts = []alertlog.Line{}
	}
	if err := alertlog.Write(out, resp.Alerts...); err != nil && d.Logger != nil {
		d.Logger.ErrorContext(r.Context(), "jobs.spend_check.log", slog.String("error", err.Error()))
	}
	if d.Logger != nil {
		d.Logger.InfoContext(r.Context(), "jobs.spend_check", slog.String("caller", caller),
			slog.Int("findings", len(res.Findings)), slog.Int("checked", res.Checked),
			slog.Int("limit_warnings", len(resp.LimitWarnings)), slog.Int("alerts", len(resp.Alerts)))
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

// limitWarnings evaluates every allowance (seeded and catalog-discovered) for
// the current month and returns those at or above the warn threshold. A
// failure never fails the job: it is returned as the limit_check_error text
// (and logged), with the warnings that could still be computed.
func (d Deps) limitWarnings(ctx context.Context, now time.Time) ([]limits.Warning, *string) {
	out := []limits.Warning{}
	if d.Store == nil {
		msg := "Limits cannot be checked: no store."
		return out, &msg
	}
	lim, err := d.evaluateLimits(ctx, isoweek.Of(now), now, true)
	if err != nil {
		if d.Logger != nil {
			d.Logger.ErrorContext(ctx, "jobs.limit_check", slog.String("error", err.Error()))
		}
		msg := "Limits could not be evaluated: " + err.Error()
		return out, &msg
	}
	alerted, err := store.GetSettingsWithPrefix(ctx, d.Store.DB, limits.AlertedSettingPrefix)
	if err != nil {
		msg := "Limits could not be checked: " + err.Error()
		return out, &msg
	}
	update := map[string]string{}
	for _, e := range lim.Limits {
		if e.Stub || e.Used == nil || e.Projected == nil || e.Pct == nil || !limits.Warns(e.Level) {
			continue
		}
		st := limits.Status{ID: e.ID, Used: *e.Used, Projected: *e.Projected, Allowance: e.Allowance, Pct: *e.Pct, Level: e.Level}
		w := limits.NewWarning(e.ID, e.Service, e.Label, e.Unit, lim.Month, e.Source, st, lim.WarnPct, e.BilledCost, d.Config.Currency)
		key := limits.AlertedSettingPrefix + e.ID
		if limits.ShouldAlert(alerted[key], lim.Month, e.Level) {
			w.Alerted = true
			update[key] = lim.Month + ":" + e.Level
		}
		out = append(out, w)
	}
	if len(update) > 0 {
		if err := store.PutSettings(ctx, d.Store.DB, update, now); err != nil && d.Logger != nil {
			d.Logger.ErrorContext(ctx, "jobs.limit_check.store", slog.String("error", err.Error()))
		}
	}
	return out, lim.FreeTierError
}

// markSpendAlerts sets Alerted on each finding not yet alerted for its window
// (spendcheck.AlertKey: once per day, ISO week or month; new spend once per
// month) and records it, so the daily run does not repeat yesterday's alert.
// Without a store, or when the record cannot be read, every finding alerts:
// a repeated alert is better than a missing one.
func (d Deps) markSpendAlerts(ctx context.Context, fs []spendcheck.Finding, now time.Time) {
	stored := map[string]string{}
	if d.Store != nil {
		got, err := store.GetSettingsWithPrefix(ctx, d.Store.DB, spendcheck.AlertedSettingPrefix)
		if err == nil {
			stored = got
		} else if d.Logger != nil {
			d.Logger.ErrorContext(ctx, "jobs.spend_check.alerted", slog.String("error", err.Error()))
		}
	}
	update := map[string]string{}
	for i := range fs {
		k, v := spendcheck.AlertKey(fs[i])
		if stored[k] == v || update[k] == v {
			continue
		}
		fs[i].Alerted = true
		update[k] = v
	}
	if d.Store != nil && len(update) > 0 {
		if err := store.PutSettings(ctx, d.Store.DB, update, now); err != nil && d.Logger != nil {
			d.Logger.ErrorContext(ctx, "jobs.spend_check.alerted", slog.String("error", err.Error()))
		}
	}
}

// storeSpendCheck keeps the run (and its breaches) for the Summary page. A
// failure is logged and never fails the job: the log lines are already out.
func (d Deps) storeSpendCheck(ctx context.Context, res spendcheck.Result, caller string) {
	if d.Store == nil {
		return
	}
	findings, err := json.Marshal(res.Findings)
	if err == nil {
		_, err = store.InsertSpendCheckRun(ctx, d.Store.DB, store.SpendCheckRun{
			RanAt: res.GeneratedAt, SettledUntil: res.SettledUntil, ThresholdPct: res.ThresholdPct, MinAmount: res.MinAmount,
			Currency: res.Currency, Checked: res.Checked, Findings: findings, Caller: caller,
		})
	}
	if err != nil && d.Logger != nil {
		d.Logger.ErrorContext(ctx, "jobs.spend_check.store", slog.String("error", err.Error()))
	}
}

// decodeJobsBody reads at most one JSON object (≤ 64 KiB, no unknown
// fields); an empty body leaves v at its zero value (all defaults).
func decodeJobsBody(w http.ResponseWriter, r *http.Request, v any, hint string) *APIError {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJobsBodyBytes))
	if err != nil {
		return ErrInvalidRequest("The request body is larger than 64 KiB.")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return ErrInvalidRequest("The request body is not valid JSON for this endpoint.").
			WithHint(hint)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ErrInvalidRequest("The request body must contain exactly one JSON object.")
	}
	return nil
}
