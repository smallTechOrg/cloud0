package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/attribution"
	"github.com/smallTechOrg/cloud0/internal/errorsrc"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/monthcost"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/summary"
)

// GET /api/v1/summary (spec/api.md → Summary): the home page's health
// checklist. Every check is computed independently and concurrently; a failing
// source turns only its check "unknown", so the endpoint always answers 200.

func (d Deps) registerSummary(r *router) {
	r.handle(http.MethodGet, apiPrefix+"/summary", d.handleSummary)
}

func (d Deps) handleSummary(w http.ResponseWriter, r *http.Request) *APIError {
	now := d.now()
	timeout := d.SummaryTimeout
	if timeout <= 0 {
		timeout = summary.DefaultTimeout
	}
	writeJSON(w, http.StatusOK, summary.Run(r.Context(), now, d.Config.Currency, timeout, d.summaryCheckers(r, now)))
	return nil
}

// summaryErr turns an envelope error into the check's error text (message and
// hint; the internal cause is logged by the endpoints, never shown here).
func summaryErr(aerr *APIError) error {
	msg := aerr.Message
	if aerr.Hint != nil && *aerr.Hint != "" {
		msg += " " + *aerr.Hint
	}
	return errors.New(msg)
}

var errAlertsOff = errors.New("Alerts are not configured on this server (see GET /api/v1/health and the startup log).")

// settledWeek is the newest week whose cost is final (the export lag has
// elapsed), never before first_week.
func (d Deps) settledWeek(now time.Time) isoweek.Week {
	w := isoweek.LastComplete(now)
	for i := 0; i < 2 && isoweek.StatusAt(w, now, d.settle()) != isoweek.StatusFinal; i++ {
		w = w.Prev()
	}
	if isoweek.Compare(w, d.Config.FirstWeek) < 0 {
		return d.Config.FirstWeek
	}
	return w
}

func (d Deps) summaryCheckers(r *http.Request, now time.Time) []summary.Checker {
	mk := func(id, link string, run func(ctx context.Context) (summary.Check, error)) summary.Checker {
		return summary.Checker{ID: id, Title: summary.Titles[id], Link: link, Run: run}
	}
	runLink := "https://console.cloud.google.com/run"
	if len(d.Config.Projects) > 0 {
		runLink += "?project=" + url.QueryEscape(d.Config.Projects[0])
	}
	week := d.settledWeek(now)
	return []summary.Checker{
		mk(summary.IDCloudRun, runLink, func(ctx context.Context) (summary.Check, error) {
			if d.CloudRun == nil {
				return summary.Check{}, errors.New("The Cloud Run reader is not configured on this server (see the startup log).")
			}
			rep, err := d.CloudRun.Report(ctx)
			if err != nil {
				return summary.Check{}, err
			}
			return summary.CloudRun(rep, runLink), nil
		}),
		mk(summary.IDIncidents, summary.LinkIncidents, func(ctx context.Context) (summary.Check, error) {
			if d.Alerts == nil || d.Alerts.Incidents == nil {
				return summary.Check{}, errAlertsOff
			}
			res := perProject(ctx, d.Config.Projects, func(ctx context.Context, p string) ([]alerting.Incident, error) {
				return d.Alerts.Incidents.List(ctx, p, alerting.IncidentFilter{State: "open"})
			})
			var incs []alerting.Incident
			var failed []string
			var firstErr error
			for _, p := range res {
				if p.err != nil {
					failed = append(failed, p.project)
					if firstErr == nil {
						firstErr = p.err
					}
					continue
				}
				for _, in := range p.val {
					if in.State == "open" {
						incs = append(incs, in)
					}
				}
			}
			if len(res) > 0 && len(failed) == len(res) {
				return summary.Check{}, summaryErr(d.alertErr(firstErr))
			}
			return summary.Incidents(incs, failed, now), nil
		}),
		mk(summary.IDSpendIncreases, summary.LinkCost, func(ctx context.Context) (summary.Check, error) {
			run, err := store.LatestSpendCheckRun(ctx, d.Store.DB)
			if errors.Is(err, store.ErrNotFound) {
				return summary.SpendIncreases(nil, now), nil
			}
			if err != nil {
				return summary.Check{}, err
			}
			sr := &summary.SpendRun{RanAt: run.RanAt, ThresholdPct: run.ThresholdPct, MinAmount: run.MinAmount, Currency: run.Currency, Checked: run.Checked}
			if err := json.Unmarshal(run.Findings, &sr.Findings); err != nil {
				return summary.Check{}, fmt.Errorf("stored spend check %d is unreadable: %w", run.ID, err)
			}
			return summary.SpendIncreases(sr, now), nil
		}),
		mk(summary.IDBudgets, summary.LinkTargets, func(ctx context.Context) (summary.Check, error) {
			return d.summaryBudgets(ctx, now)
		}),
		mk(summary.IDUnattributed, summary.LinkAttribution, func(ctx context.Context) (summary.Check, error) {
			ad, aerr := d.attrDeps()
			if aerr != nil {
				return summary.Check{}, summaryErr(aerr)
			}
			ac, aerr := d.attrLoad(ctx, ad, week.String(), store.ScopeAll)
			if aerr != nil {
				return summary.Check{}, summaryErr(aerr)
			}
			in := summary.UnattributedInput{Week: week.String(), HasSnapshot: ac.snap != nil, Currency: d.Config.Currency}
			if ac.snap != nil {
				in.Items, in.UnattributedNet, in.TotalNet = d.attrUnattributed(ad, ac, false)
				for _, cr := range ac.cost {
					if ac.eng.Evaluate(cr.Row).Shared {
						in.SharedNet += cr.Net
					}
				}
			}
			return summary.Unattributed(in), nil
		}),
		mk(summary.IDCoverage, summary.LinkAlerts, func(ctx context.Context) (summary.Check, error) {
			if d.Alerts == nil || d.Alerts.Coverage == nil {
				return summary.Check{}, errAlertsOff
			}
			rows, err := d.Alerts.Coverage.Coverage(ctx)
			if err != nil {
				return summary.Check{}, summaryErr(d.alertErr(err))
			}
			return summary.CoverageGaps(rows), nil
		}),
		mk(summary.IDInfraChanges, summary.LinkAlerts, func(ctx context.Context) (summary.Check, error) {
			if d.Alerts == nil || d.Alerts.Changes == nil {
				return summary.InfraChanges(alerting.ChangesResult{Configured: false}), nil
			}
			res, err := d.Alerts.Changes.Changes(ctx)
			if err != nil {
				return summary.Check{}, summaryErr(d.alertErr(err))
			}
			return summary.InfraChanges(res), nil
		}),
		mk(summary.IDFreshness, summary.LinkCost, func(ctx context.Context) (summary.Check, error) {
			run, err := store.LatestSuccessfulRun(ctx, d.Store.DB)
			if errors.Is(err, store.ErrNotFound) {
				return summary.Freshness(nil, now, summary.FreshnessMaxAge), nil
			}
			if err != nil {
				return summary.Check{}, err
			}
			return summary.Freshness(&summary.LastRun{ID: run.ID, FinishedAt: *run.FinishedAt, Status: string(run.Status), From: run.From, To: run.To}, now, summary.FreshnessMaxAge), nil
		}),
		mk(summary.IDErrors, summary.LinkErrors, func(ctx context.Context) (summary.Check, error) {
			req := r.WithContext(ctx)
			cur := isoweek.Current(now)
			resp, fetched, aerr := d.errorsTable(req, cur, store.ScopeAll, now)
			if aerr == nil && !fetched && isoweek.Compare(cur.Prev(), d.Config.FirstWeek) >= 0 {
				cur = cur.Prev()
				resp, fetched, aerr = d.errorsTable(req, cur, store.ScopeAll, now)
			}
			if aerr != nil {
				return summary.Check{}, summaryErr(aerr)
			}
			return summary.TopErrors(summaryErrorsInput(cur.String(), fetched, resp)), nil
		}),
		mk(summary.IDRightsizing, summary.LinkRightsizing, func(ctx context.Context) (summary.Check, error) {
			resp, aerr := d.rightsizing(ctx, week, store.ScopeAll, now)
			if aerr != nil {
				return summary.Check{}, summaryErr(aerr)
			}
			in := summary.RightsizingInput{Week: week.String(), Total: resp.Totals.EstimatedMonthlySaving, Count: resp.Totals.Count,
				Currency: d.Config.Currency, Candidates: resp.Candidates}
			if latest, err := store.LatestPerWeek(ctx, d.Store.DB, week, week); err == nil {
				if snap, ok := latest[week]; ok {
					if rows, err := store.SnapshotRows(ctx, d.Store.DB, snap.ID, store.ScopeAll); err == nil {
						net := 0.0
						for _, row := range rows {
							net += row.Net
						}
						in.MonthlyCost = net * attribution.MonthlyFactor
					}
				}
			}
			return summary.Rightsizing(in), nil
		}),
	}
}

func summaryErrorsInput(week string, fetched bool, resp errorsTableResponse) summary.ErrorsInput {
	in := summary.ErrorsInput{Week: week, Fetched: fetched, Summary: resp.Summary}
	rows := slices.Clone(resp.Rows)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Rank < rows[j].Rank })
	for _, row := range rows {
		if row.Verdict != errorsrc.VerdictNeedsAttention {
			continue
		}
		label := row.Service
		if label == "" {
			label = row.Source
		}
		link := summary.LinkErrors
		if row.LogsURL != nil {
			link = *row.LogsURL
		}
		in.Top = append(in.Top, summary.Item{Label: label + " (" + row.Project + ")", Detail: strings.Join(row.Reasons, "; "), Link: link})
	}
	return in
}

// summaryBudgets compares the month's forecast with cloud0 targets (account
// and per product) and with GCP budgets of a fixed amount whose projects are
// all configured here (a budget filtered by service or on last period's
// spend cannot be compared and is noted instead).
func (d Deps) summaryBudgets(ctx context.Context, now time.Time) (summary.Check, error) {
	m := monthcost.Of(now)
	tg, aerr := d.buildTargets(ctx, m, store.ScopeAll, now)
	if aerr != nil {
		return summary.Check{}, summaryErr(aerr)
	}
	hasData := tg.Account.Status != attribution.StatusNoData
	var lines []summary.BudgetLine
	if tg.Account.Target != nil {
		lines = append(lines, summary.BudgetLine{Label: "Monthly target (all products)", Kind: "target", Amount: *tg.Account.Target, Projected: tg.Account.Projected, Link: summary.LinkTargets})
	}
	for _, p := range tg.Products {
		if p.Target != nil && p.Status != attribution.StatusNoData {
			lines = append(lines, summary.BudgetLine{Label: p.Product + " target", Kind: "target", Amount: *p.Target, Projected: p.Projected, Link: summary.LinkTargets})
		}
	}
	var notes []string
	if d.Alerts != nil && d.Alerts.Budgets != nil && hasData {
		budgets, err := d.Alerts.Budgets.List(ctx)
		if err != nil {
			notes = append(notes, "GCP budgets could not be read: "+summaryErr(d.alertErr(err)).Error())
		}
		projected := map[string]float64{store.ScopeAll: tg.Account.Projected}
		projectedFor := func(scope string) (float64, error) {
			if v, ok := projected[scope]; ok {
				return v, nil
			}
			t, aerr := d.buildTargets(ctx, m, scope, now)
			if aerr != nil {
				return 0, summaryErr(aerr)
			}
			projected[scope] = t.Account.Projected
			return t.Account.Projected, nil
		}
		skipped := 0
	budgets:
		for _, b := range budgets {
			if b.Amount == nil || b.AmountKind == "last_period" || len(b.ServiceIDs) > 0 {
				skipped++
				continue
			}
			scopes := b.Projects
			if len(scopes) == 0 {
				scopes = []string{store.ScopeAll}
			}
			total := 0.0
			for _, s := range scopes {
				if s != store.ScopeAll && !slices.Contains(d.Config.Projects, s) {
					skipped++
					continue budgets
				}
				v, err := projectedFor(s)
				if err != nil {
					return summary.Check{}, err
				}
				total += v
			}
			name := b.DisplayName
			if name == "" {
				name = b.Name
			}
			lines = append(lines, summary.BudgetLine{Label: "Budget " + name, Kind: "budget", Amount: *b.Amount, Projected: total, Link: summary.LinkBudgets})
		}
		if skipped > 0 {
			notes = append(notes, fmt.Sprintf("%d GCP budget(s) filter services, track last period's spend or cover projects not configured here, and are not compared.", skipped))
		}
	}
	return summary.BudgetForecast(m.String(), lines, hasData, d.Config.Currency, notes), nil
}
