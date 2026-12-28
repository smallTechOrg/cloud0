package spendcheck

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cloud.google.com/go/bigquery"
	"cloud.google.com/go/civil"
	"github.com/smallTechOrg/cloud0/internal/config"
	"google.golang.org/api/iterator"
)

// Fetcher returns the daily net cost per (project, service) for usage in
// [start, end) of the given projects.
type Fetcher interface {
	DailyCosts(ctx context.Context, start, end time.Time, projects []string) ([]DailyCost, error)
}

// Request is one check run.
type Request struct {
	Now          time.Time
	Settle       time.Duration
	Periods      []string
	Projects     []string
	ThresholdPct float64
	MinAmount    float64
	MinIncrease  map[string]float64
	Currency     string
}

// Result is the response of POST /api/jobs/spend-check.
type Result struct {
	GeneratedAt  time.Time          `json:"generated_at"`
	SettledUntil time.Time          `json:"settled_until"`
	ThresholdPct float64            `json:"threshold_pct"`
	MinAmount    float64            `json:"min_amount"`
	MinIncrease  map[string]float64 `json:"min_increase,omitempty"`
	Currency     string             `json:"currency"`
	Periods      []PeriodWindows    `json:"periods"`
	Findings     []Finding          `json:"findings"`
	Checked      int                `json:"checked"`
}

// Run computes the windows, reads the costs once for their span and evaluates.
func Run(ctx context.Context, f Fetcher, req Request) (Result, error) {
	windows := Windows(req.Now, req.Settle, req.Periods)
	res := Result{
		GeneratedAt: req.Now.UTC().Truncate(time.Second), SettledUntil: SettledUntil(req.Now, req.Settle),
		ThresholdPct: req.ThresholdPct, MinAmount: req.MinAmount, MinIncrease: req.MinIncrease, Currency: req.Currency,
		Periods: windows, Findings: []Finding{},
	}
	span := Span(windows)
	if span.Start.IsZero() || len(req.Projects) == 0 {
		return res, nil
	}
	costs, err := f.DailyCosts(ctx, span.Start, span.End, req.Projects)
	if err != nil {
		return Result{}, err
	}
	res.Findings, res.Checked = Evaluate(costs, windows, Options{ThresholdPct: req.ThresholdPct, MinAmount: req.MinAmount, MinIncrease: req.MinIncrease, Currency: req.Currency})
	return res, nil
}

// QueryTimeout bounds the BigQuery job.
const QueryTimeout = 120 * time.Second

// ExcludedService is left out of the spend check: the billing export's
// "Invoice" service is the month's tax (and rounding), booked on the 1st for
// the whole previous month. It is not usage, follows the other services, and
// would alert as new spend on the 1st of every month.
const ExcludedService = "Invoice"

// BuildQuery is the daily net cost per (day, project, service), bucketed by
// usage_start_time (UTC) like every other cloud0 query, with the
// _PARTITIONTIME filter and credits summed per line item (never a JOIN).
func BuildQuery(table string) string {
	return "SELECT\n" +
		"  DATE(usage_start_time) AS usage_date,\n" +
		"  project.id             AS project_id,\n" +
		"  service.description    AS service,\n" +
		"  SUM(cost)              AS gross,\n" +
		"  SUM((SELECT IFNULL(SUM(c.amount), 0) FROM UNNEST(credits) AS c)) AS credits\n" +
		"FROM `" + table + "`\n" +
		"WHERE DATE(_PARTITIONTIME) BETWEEN @part_start AND @part_end\n" +
		"  AND usage_start_time >= @usage_start\n" +
		"  AND usage_start_time <  @usage_end\n" +
		"  AND project.id IN UNNEST(@projects)\n" +
		"  AND service.description != '" + ExcludedService + "'\n" +
		"GROUP BY 1, 2, 3"
}

// BQFetcher reads DailyCosts from the billing export table.
type BQFetcher struct {
	Client     *bigquery.Client
	Table      string
	MarginDays int
}

type bqRow struct {
	UsageDate bigquery.NullDate    `bigquery:"usage_date"`
	ProjectID bigquery.NullString  `bigquery:"project_id"`
	Service   bigquery.NullString  `bigquery:"service"`
	Gross     bigquery.NullFloat64 `bigquery:"gross"`
	Credits   bigquery.NullFloat64 `bigquery:"credits"`
}

// DailyCosts implements Fetcher.
func (b BQFetcher) DailyCosts(ctx context.Context, start, end time.Time, projects []string) ([]DailyCost, error) {
	if b.Client == nil {
		return nil, errors.New("spendcheck: nil BigQuery client")
	}
	if !config.TablePattern.MatchString(b.Table) {
		return nil, fmt.Errorf("spendcheck: invalid table id (want project.dataset.table, see CLOUD0_BILLING_EXPORT_TABLE)")
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	q := b.Client.Query(BuildQuery(b.Table))
	q.Parameters = []bigquery.QueryParameter{
		{Name: "part_start", Value: civil.DateOf(start.UTC().AddDate(0, 0, -b.MarginDays))},
		{Name: "part_end", Value: civil.DateOf(end.UTC().AddDate(0, 0, b.MarginDays))},
		{Name: "usage_start", Value: start.UTC()},
		{Name: "usage_end", Value: end.UTC()},
		{Name: "projects", Value: projects},
	}
	it, err := q.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("spendcheck: run query: %w", err)
	}
	var out []DailyCost
	for {
		var r bqRow
		err := it.Next(&r)
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("spendcheck: read results: %w", err)
		}
		if !r.UsageDate.Valid {
			continue
		}
		d := r.UsageDate.Date
		out = append(out, DailyCost{
			Date:    time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, time.UTC),
			Project: r.ProjectID.StringVal,
			Service: r.Service.StringVal,
			Net:     r.Gross.Float64 + r.Credits.Float64,
		})
	}
	return out, nil
}
