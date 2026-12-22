package summary

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/attribution"
	"github.com/smallTechOrg/cloud0/internal/errorsrc"
	"github.com/smallTechOrg/cloud0/internal/runhealth"
	"github.com/smallTechOrg/cloud0/internal/spendcheck"
)

// Check ids, in the order the checkers are built.
const (
	IDCloudRun       = "cloud_run"
	IDIncidents      = "incidents"
	IDSpendIncreases = "spend_increases"
	IDBudgets        = "budgets"
	IDUnattributed   = "unattributed"
	IDCoverage       = "alert_coverage"
	IDInfraChanges   = "infra_changes"
	IDFreshness      = "data_freshness"
	IDErrors         = "errors"
	IDRightsizing    = "rightsizing"
)

// In-app links (the UI's hash routes).
const (
	LinkCost        = "#cost"
	LinkIncidents   = "#incidents"
	LinkTargets     = "#targets"
	LinkBudgets     = "#budgets"
	LinkAttribution = "#attribution"
	LinkAlerts      = "#alerts"
	LinkErrors      = "#errors"
	LinkRightsizing = "#rightsizing"
)

// Thresholds.
const (
	// MaxItems caps the detail lines of one check.
	MaxItems = 10
	// FreshnessMaxAge: the refresh job runs daily, so older data is stale.
	FreshnessMaxAge = 36 * time.Hour
	// SpendCheckMaxAge: an older spend check means the daily job stopped.
	SpendCheckMaxAge = 48 * time.Hour
	// UnattributedWarnPct: warn when more of the week has no product.
	UnattributedWarnPct = 10.0
	// UnattributedTop is how many unattributed resources are listed.
	UnattributedTop = 3
	// RightsizingMinShare: savings below this share of the monthly run-rate are
	// reported as OK (not worth a callout).
	RightsizingMinShare = 0.01
)

// Titles of the checks (also used when a source fails).
var Titles = map[string]string{
	IDCloudRun:       "Broken Cloud Run services and jobs",
	IDIncidents:      "Open alert incidents",
	IDSpendIncreases: "Spend increases",
	IDBudgets:        "Budget vs forecast",
	IDUnattributed:   "Unattributed cost",
	IDCoverage:       "Alert coverage gaps",
	IDInfraChanges:   "cloud0 changes stuck on the infra repo",
	IDFreshness:      "Cost data freshness",
	IDErrors:         "Top errors this week",
	IDRightsizing:    "Rightsizing savings",
}

func fp(v float64) *float64 { return &v }

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Money renders an amount with its currency code ("1,234.50 USD").
func Money(v float64, currency string) string {
	s := spendcheck.FormatMoney(v)
	if currency != "" {
		s += " " + currency
	}
	return s
}

// Ago renders a duration coarsely ("5 min", "3 h", "2 days").
func Ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d/time.Minute), "min", "min") + " ago"
	case d < 48*time.Hour:
		return plural(int(d/time.Hour), "h", "h") + " ago"
	}
	return plural(int(d/(24*time.Hour)), "day", "days") + " ago"
}

func capItems(items []Item) ([]Item, int) {
	if len(items) <= MaxItems {
		return items, 0
	}
	return items[:MaxItems], len(items) - MaxItems
}

func more(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" (+%d more)", n)
}

func base(id, link string) Check {
	return Check{ID: id, Title: Titles[id], Link: link, Items: []Item{}}
}

// ---- 1. broken Cloud Run resources -------------------------------------------

// CloudRun evaluates a runhealth report. link is the check's link (e.g. the
// Cloud Run console of the first project).
func CloudRun(rep runhealth.Report, link string) Check {
	c := base(IDCloudRun, link)
	crit, warn := 0, 0
	for _, p := range rep.Problems {
		if p.Severity == runhealth.SeverityCritical {
			crit++
		} else {
			warn++
		}
		detail := p.Project
		if p.Region != "" {
			detail += " · " + p.Region
		}
		detail += " — " + p.Message
		if p.Since != nil {
			detail += " (since " + p.Since.Format("2006-01-02") + ")"
		}
		c.Items = append(c.Items, Item{Label: p.Kind + " " + p.Name, Detail: detail, Link: p.ConsoleURL})
	}
	c.Value = fp(float64(crit + warn))
	c.Unit = UnitCount
	scanned := fmt.Sprintf("%s and %s checked", plural(rep.Services, "service", "services"), plural(rep.Jobs, "job", "jobs"))
	var parts []string
	if crit > 0 {
		parts = append(parts, plural(crit, "resource cannot run", "resources cannot run"))
	}
	if warn > 0 {
		parts = append(parts, plural(warn, "had its latest revision or execution fail", "had their latest revision or execution fail"))
	}
	failed := ""
	if len(rep.ProjectsFailed) > 0 {
		names := make([]string, len(rep.ProjectsFailed))
		for i, f := range rep.ProjectsFailed {
			names[i] = f.Project
		}
		failed = " Could not list " + strings.Join(names, ", ") + ": " + rep.ProjectsFailed[0].Error + "."
	}
	var n int
	c.Items, n = capItems(c.Items)
	switch {
	case crit > 0:
		c.Status = StatusCritical
	case warn > 0:
		c.Status = StatusWarning
	case len(rep.ProjectsFailed) > 0:
		c.Status = StatusUnknown
		c.Detail = "No broken resources in the projects listed (" + scanned + ")." + failed
		c.Error = rep.ProjectsFailed[0].Error
		return c
	default:
		c.Status = StatusOK
		c.Detail = "Every service and job is ready (" + scanned + ")."
		return c
	}
	c.Detail = strings.Join(parts, "; ") + more(n) + " (" + scanned + ")." + failed
	return c
}

// ---- 2. open incidents -------------------------------------------------------

// Incidents evaluates the open incidents of every project; failed lists the
// projects whose incidents could not be read.
func Incidents(incs []alerting.Incident, failed []string, now time.Time) Check {
	c := base(IDIncidents, LinkIncidents)
	sorted := append([]alerting.Incident(nil), incs...)
	sevRank := func(s string) int {
		switch strings.ToUpper(s) {
		case alerting.SevCritical:
			return 0
		case alerting.SevError:
			return 1
		case alerting.SevWarning:
			return 2
		}
		return 3
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		if sevRank(sorted[i].Severity) != sevRank(sorted[j].Severity) {
			return sevRank(sorted[i].Severity) < sevRank(sorted[j].Severity)
		}
		return sorted[i].OpenedAt.After(sorted[j].OpenedAt)
	})
	severe := 0
	for _, in := range sorted {
		if sevRank(in.Severity) <= 1 {
			severe++
		}
		label := in.PolicyDisplayName
		if label == "" {
			label = in.PolicyName
		}
		detail := in.Project
		if in.ResourceName != "" {
			detail += " · " + in.ResourceName
		}
		if in.Severity != "" {
			detail += " · " + strings.ToLower(in.Severity)
		}
		if !in.OpenedAt.IsZero() {
			detail += " — opened " + Ago(now.Sub(in.OpenedAt))
		}
		c.Items = append(c.Items, Item{Label: label, Detail: detail, Link: in.URL})
	}
	c.Value = fp(float64(len(sorted)))
	c.Unit = UnitCount
	note := ""
	if len(failed) > 0 {
		note = " Could not read " + strings.Join(failed, ", ") + "."
	}
	var n int
	c.Items, n = capItems(c.Items)
	switch {
	case len(sorted) == 0 && len(failed) > 0:
		c.Status = StatusUnknown
		c.Detail = "No open incidents in the projects read." + note
		c.Error = note
	case len(sorted) == 0:
		c.Status = StatusOK
		c.Detail = "Nothing firing."
	case severe > 0:
		c.Status = StatusCritical
		c.Detail = plural(len(sorted), "alert is open", "alerts are open") + fmt.Sprintf(", %d critical or error", severe) + more(n) + "." + note
	default:
		c.Status = StatusWarning
		c.Detail = plural(len(sorted), "alert is open", "alerts are open") + more(n) + "." + note
	}
	return c
}

// ---- 3. spend increases ------------------------------------------------------

// SpendRun is the latest stored spend-check run.
type SpendRun struct {
	RanAt        time.Time
	ThresholdPct float64
	MinAmount    float64
	Currency     string
	Checked      int
	Findings     []spendcheck.Finding
}

var periodWord = map[string]string{
	spendcheck.PeriodDay:   "day-on-day",
	spendcheck.PeriodWeek:  "week-on-week",
	spendcheck.PeriodMonth: "month-to-date",
}

// SpendIncreases evaluates the latest spend check (nil = never ran).
func SpendIncreases(run *SpendRun, now time.Time) Check {
	c := base(IDSpendIncreases, LinkCost)
	if run == nil {
		c.Status = StatusUnknown
		c.Detail = "No spend check has run yet: schedule POST /api/jobs/spend-check daily (see README → Spend-increase job)."
		return c
	}
	when := "ran " + Ago(now.Sub(run.RanAt)) + " (" + run.RanAt.UTC().Format("2006-01-02 15:04") + " UTC)"
	c.Value = fp(float64(len(run.Findings)))
	c.Unit = UnitCount
	for _, f := range run.Findings {
		label := f.Project + " total"
		if f.Service != "" {
			label = f.Service + " in " + f.Project
		}
		word := periodWord[f.Period]
		if word == "" {
			word = f.Period
		}
		detail := fmt.Sprintf("%s +%.1f%%: %s vs %s", word, f.IncreasePct, Money(f.Current, f.Currency), Money(f.Previous, f.Currency))
		if f.New {
			detail = fmt.Sprintf("%s new spend: %s vs none", word, Money(f.Current, f.Currency))
		}
		if len(f.WindowStart) >= 10 {
			detail += " (from " + f.WindowStart[:10] + ")"
		}
		c.Items = append(c.Items, Item{Label: label, Detail: detail, Link: LinkCost})
	}
	var n int
	c.Items, n = capItems(c.Items)
	switch {
	case len(run.Findings) > 0:
		c.Status = StatusWarning
		c.Detail = fmt.Sprintf("%s over %g%% in the latest check, which %s.", plural(len(run.Findings), "increase", "increases"), run.ThresholdPct, when) + more(n)
	case now.Sub(run.RanAt) > SpendCheckMaxAge:
		c.Status = StatusUnknown
		c.Detail = "The latest spend check " + when + "; the daily job may have stopped."
	default:
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("No day, week or month increase over %g%% (%s compared); the check %s.", run.ThresholdPct, plural(run.Checked, "pair", "pairs"), when)
	}
	return c
}

// ---- 4. budget vs forecast ---------------------------------------------------

// BudgetLine is one budget or target and the month's forecast it covers.
type BudgetLine struct {
	Label     string
	Kind      string // "target" | "budget"
	Amount    float64
	Projected float64
	Link      string
}

// BudgetForecast warns for every line whose forecast exceeds its amount.
// hasData false means no month snapshot exists to forecast from; notes are
// appended to the detail (e.g. budgets that could not be compared).
func BudgetForecast(month string, lines []BudgetLine, hasData bool, currency string, notes []string) Check {
	c := base(IDBudgets, LinkTargets)
	note := ""
	if len(notes) > 0 {
		note = " " + strings.Join(notes, " ")
	}
	if !hasData {
		c.Status = StatusUnknown
		c.Detail = "No cost data for " + month + " yet: refresh the month (Month tab) to forecast it." + note
		return c
	}
	if len(lines) == 0 {
		c.Status = StatusOK
		c.Detail = "No budget or monthly target is set for " + month + "." + note
		return c
	}
	type over struct {
		l   BudgetLine
		pct float64
	}
	var overs []over
	for _, l := range lines {
		if l.Amount >= 0 && l.Projected > l.Amount {
			pct := math.Inf(1)
			if l.Amount > 0 {
				pct = (l.Projected - l.Amount) / l.Amount * 100
			}
			overs = append(overs, over{l, pct})
		}
	}
	sort.SliceStable(overs, func(i, j int) bool { return overs[i].pct > overs[j].pct })
	for _, o := range overs {
		pct := "over"
		if !math.IsInf(o.pct, 1) {
			pct = fmt.Sprintf("+%.0f%%", o.pct)
		}
		c.Items = append(c.Items, Item{Label: o.l.Label,
			Detail: fmt.Sprintf("%s: forecast %s vs %s %s", pct, Money(o.l.Projected, currency), o.l.Kind, Money(o.l.Amount, currency)), Link: o.l.Link})
	}
	c.Value = fp(float64(len(overs)))
	c.Unit = UnitCount
	if len(overs) == 0 {
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("The %s forecast is within %s.", month, plural(len(lines), "budget or target", "budgets and targets")) + note
		return c
	}
	c.Status = StatusWarning
	c.Detail = fmt.Sprintf("The %s forecast exceeds %s of %d.", month, plural(len(overs), "budget or target", "budgets or targets"), len(lines)) + note
	return c
}

// ---- 5. unattributed cost ----------------------------------------------------

// UnattributedInput is the last settled week's attribution.
type UnattributedInput struct {
	Week            string
	HasSnapshot     bool
	TotalNet        float64
	UnattributedNet float64
	SharedNet       float64
	Items           []attribution.UnattributedItem // sorted by net desc
	Currency        string
}

// Unattributed reports the share of the week with no product.
func Unattributed(in UnattributedInput) Check {
	c := base(IDUnattributed, LinkAttribution)
	if !in.HasSnapshot {
		c.Status = StatusUnknown
		c.Detail = "No cost snapshot for " + in.Week + ": refresh that week."
		return c
	}
	pct := 0.0
	if in.TotalNet > 0 {
		pct = math.Round(in.UnattributedNet/in.TotalNet*1000) / 10
	}
	c.Value, c.Unit = fp(pct), UnitPercent
	for i, it := range in.Items {
		if i >= UnattributedTop {
			break
		}
		label := it.Key
		if it.Kind == "sku" {
			label = it.Service + " · " + it.Key
		}
		c.Items = append(c.Items, Item{Label: label, Detail: fmt.Sprintf("%s · %s (%.1f%% of the week)", it.ProjectID, Money(it.Net, in.Currency), it.SharePct), Link: LinkAttribution})
	}
	shared := ""
	if in.SharedNet > 0 {
		shared = " Shared cost (product common or shared) is attributed on purpose and not counted: " + Money(in.SharedNet, in.Currency) + "."
	}
	c.Detail = fmt.Sprintf("%.1f%% of %s (%s of %s) has no product.", pct, in.Week, Money(in.UnattributedNet, in.Currency), Money(in.TotalNet, in.Currency)) + shared
	if pct >= UnattributedWarnPct {
		c.Status = StatusWarning
	} else {
		c.Status = StatusOK
	}
	return c
}

// ---- 6. alert coverage gaps --------------------------------------------------

// CoverageGaps lists the resources with at least one signal no alert covers.
func CoverageGaps(rows []alerting.CoverageRow) Check {
	c := base(IDCoverage, LinkAlerts)
	gaps := 0
	for _, r := range rows {
		var missing, reasons []string
		for _, s := range r.Signals {
			if s.Covered {
				continue
			}
			missing = append(missing, s.Signal)
			if s.Reason != "" && len(reasons) == 0 {
				reasons = append(reasons, s.Reason)
			}
		}
		if len(missing) == 0 {
			continue
		}
		gaps++
		detail := r.Project + " · no alert for " + strings.Join(missing, ", ")
		if len(reasons) > 0 {
			detail += " (" + reasons[0] + ")"
		}
		c.Items = append(c.Items, Item{Label: r.ResourceType + " " + r.Resource, Detail: detail, Link: LinkAlerts})
	}
	c.Value, c.Unit = fp(float64(gaps)), UnitCount
	var n int
	c.Items, n = capItems(c.Items)
	if gaps == 0 {
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("Every alertable signal of the %s is covered by an alert.", plural(len(rows), "resource", "resources"))
		return c
	}
	c.Status = StatusWarning
	verb := "have"
	if gaps == 1 {
		verb = "has"
	}
	c.Detail = fmt.Sprintf("%d of %s %s a signal no alert covers", gaps, plural(len(rows), "resource", "resources"), verb) + more(n) + "."
	return c
}

// ---- 7. cloud0 changes stuck on the infra repo --------------------------------

var stuckWord = map[string]string{
	alerting.ChangePlanFailed:   "plan failed",
	alerting.ChangeMergeBlocked: "not merged by cloud0",
	alerting.ChangeApplyFailed:  "apply failed",
}

// InfraChanges lists cloud0 pull requests whose plan or apply failed or that
// cloud0 would not merge.
func InfraChanges(res alerting.ChangesResult) Check {
	c := base(IDInfraChanges, LinkAlerts)
	if !res.Configured {
		c.Status = StatusOK
		c.Detail = "The infra repo is not configured, so cloud0 opens no pull requests."
		return c
	}
	seen := map[int]bool{}
	for _, list := range [][]alerting.ChangeView{res.Open, res.Recent} {
		for _, ch := range list {
			word, ok := stuckWord[ch.Status]
			if !ok || seen[ch.Number] {
				continue
			}
			seen[ch.Number] = true
			detail := word
			if ch.Reason != "" {
				detail += ": " + ch.Reason
			}
			link := ch.URL
			if ch.ChecksURL != "" && ch.Status != alerting.ChangeMergeBlocked {
				link = ch.ChecksURL
			}
			c.Items = append(c.Items, Item{Label: fmt.Sprintf("#%d %s", ch.Number, ch.Title), Detail: detail, Link: link})
		}
	}
	c.Value, c.Unit = fp(float64(len(c.Items))), UnitCount
	var n int
	c.Items, n = capItems(c.Items)
	switch {
	case len(seen) > 0:
		c.Status = StatusWarning
		c.Detail = plural(len(seen), "pull request needs", "pull requests need") + " a human on " + res.Repo + more(n) + "."
	case res.Error != "":
		c.Status = StatusUnknown
		c.Detail = "The last sync with " + res.Repo + " failed: " + res.Error
		c.Error = res.Error
	default:
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("No stuck pull requests on %s (%d open).", res.Repo, len(res.Open))
	}
	return c
}

// ---- 8. stale data -----------------------------------------------------------

// LastRun is the newest successful refresh run.
type LastRun struct {
	ID         int64
	FinishedAt time.Time
	Status     string // ok | partial
	From, To   string
}

// Freshness warns when the newest successful refresh is older than maxAge
// (nil = no refresh ever succeeded).
func Freshness(last *LastRun, now time.Time, maxAge time.Duration) Check {
	c := base(IDFreshness, LinkCost)
	if last == nil {
		c.Status = StatusWarning
		c.Detail = "No refresh has succeeded yet: click Refresh all weeks, or schedule POST /api/jobs/refresh."
		return c
	}
	age := now.Sub(last.FinishedAt)
	c.Value, c.Unit = fp(math.Round(age.Hours()*10)/10), UnitHours
	weeks := last.From
	if last.To != "" && last.To != last.From {
		weeks += " → " + last.To
	}
	partial := ""
	if last.Status == "partial" {
		partial = " Some sources failed in that run (see the run log)."
	}
	c.Detail = fmt.Sprintf("The last successful refresh (run %d, %s) finished %s, at %s UTC.", last.ID, weeks, Ago(age), last.FinishedAt.UTC().Format("2006-01-02 15:04")) + partial
	if age > maxAge {
		c.Status = StatusWarning
		c.Detail = fmt.Sprintf("Cost data is stale: the last successful refresh (run %d, %s) finished %s, at %s UTC; the daily refresh job may have stopped.",
			last.ID, weeks, Ago(age), last.FinishedAt.UTC().Format("2006-01-02 15:04")) + partial
		return c
	}
	c.Status = StatusOK
	return c
}

// ---- 9. top errors -----------------------------------------------------------

// ErrorsInput is the triaged Errors table of one week.
type ErrorsInput struct {
	Week    string
	Fetched bool
	Summary errorsrc.TriageSummary
	Top     []Item // needs-attention rows, most severe first
}

// TopErrors reports the services whose errors need attention.
func TopErrors(in ErrorsInput) Check {
	c := base(IDErrors, LinkErrors)
	if !in.Fetched {
		c.Status = StatusUnknown
		c.Detail = "No error data fetched for " + in.Week + " yet: refresh that week."
		return c
	}
	c.Value, c.Unit = fp(float64(in.Summary.NeedsAttention)), UnitCount
	c.Items, _ = capItems(append([]Item{}, in.Top...))
	if in.Summary.NeedsAttention > 0 {
		c.Status = StatusWarning
		c.Detail = in.Week + ": " + plural(in.Summary.NeedsAttention, "service needs", "services need") + " attention"
		if in.Summary.Watch > 0 {
			c.Detail += fmt.Sprintf(", %d to watch", in.Summary.Watch)
		}
		c.Detail += "."
		if in.Summary.Headline != "" {
			c.Detail += " " + in.Summary.Headline
		}
		return c
	}
	c.Status = StatusOK
	c.Detail = in.Week + ": no service needs attention"
	if in.Summary.Watch > 0 {
		c.Detail += fmt.Sprintf(" (%d to watch)", in.Summary.Watch)
	}
	c.Detail += "."
	return c
}

// ---- 10. rightsizing ---------------------------------------------------------

// RightsizingInput is the rightsizing view of one week.
type RightsizingInput struct {
	Week        string
	Total       float64 // estimated monthly saving
	Count       int
	MonthlyCost float64 // the week's net × monthly factor (0 = unknown)
	Currency    string
	Candidates  []attribution.Candidate
}

// Rightsizing calls out savings worth at least RightsizingMinShare of the
// monthly run-rate (any saving when the run-rate is unknown).
func Rightsizing(in RightsizingInput) Check {
	c := base(IDRightsizing, LinkRightsizing)
	c.Value, c.Unit = fp(math.Round(in.Total*100)/100), UnitCurrency
	cands := append([]attribution.Candidate(nil), in.Candidates...)
	saving := func(x attribution.Candidate) float64 {
		if x.EstimatedMonthlySaving == nil {
			return 0
		}
		return *x.EstimatedMonthlySaving
	}
	sort.SliceStable(cands, func(i, j int) bool { return saving(cands[i]) > saving(cands[j]) })
	for i, x := range cands {
		if i >= 3 || saving(x) <= 0 {
			break
		}
		c.Items = append(c.Items, Item{Label: strings.ReplaceAll(x.Kind, "_", " ") + " " + x.ResourceName,
			Detail: x.ProjectID + " · ≈ " + Money(saving(x), in.Currency) + " / month", Link: LinkRightsizing})
	}
	threshold := RightsizingMinShare * in.MonthlyCost
	if in.Total <= 0 {
		c.Status = StatusOK
		c.Detail = "No rightsizing candidates with an estimated saving in " + in.Week + "."
		return c
	}
	if in.Total < threshold {
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("≈ %s / month from %s, under %.0f%% of the monthly run-rate.", Money(in.Total, in.Currency), plural(in.Count, "candidate", "candidates"), RightsizingMinShare*100)
		return c
	}
	c.Status = StatusWarning
	c.Detail = fmt.Sprintf("≈ %s / month could be saved across %s (%s).", Money(in.Total, in.Currency), plural(in.Count, "candidate", "candidates"), in.Week)
	return c
}
