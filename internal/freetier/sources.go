package freetier

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cloud.google.com/go/bigquery"
	"cloud.google.com/go/civil"
	"google.golang.org/api/cloudbilling/v1"
	"google.golang.org/api/iterator"

	"github.com/smallTechOrg/cloud0/internal/config"
)

// QueryTimeout bounds the BigQuery job.
const QueryTimeout = 60 * time.Second

// BuildQuery is the usage and gross cost per SKU of the whole billing export
// in a window, bucketed by usage_start_time (UTC), partition-filtered. There
// is no project filter on purpose: free tiers are per billing account.
func BuildQuery(table string) string {
	return "SELECT\n" +
		"  service.id          AS service_id,\n" +
		"  service.description AS service,\n" +
		"  sku.id              AS sku_id,\n" +
		"  sku.description     AS sku,\n" +
		"  usage.pricing_unit  AS pricing_unit,\n" +
		"  SUM(usage.amount_in_pricing_units) AS amount,\n" +
		"  SUM(cost)           AS cost\n" +
		"FROM `" + table + "`\n" +
		"WHERE DATE(_PARTITIONTIME) BETWEEN @part_start AND @part_end\n" +
		"  AND usage_start_time >= @usage_start\n" +
		"  AND usage_start_time <  @usage_end\n" +
		"GROUP BY 1, 2, 3, 4, 5"
}

// BQUsage reads Lines from the billing export table.
type BQUsage struct {
	Client     *bigquery.Client
	Table      string
	MarginDays int
}

// MonthUsage implements UsageFetcher.
func (b BQUsage) MonthUsage(ctx context.Context, start, end time.Time) ([]Line, error) {
	if b.Client == nil {
		return nil, errors.New("freetier: nil BigQuery client")
	}
	if !config.TablePattern.MatchString(b.Table) {
		return nil, fmt.Errorf("freetier: invalid table id (want project.dataset.table, see CLOUD0_BILLING_EXPORT_TABLE)")
	}
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	q := b.Client.Query(BuildQuery(b.Table))
	q.Parameters = []bigquery.QueryParameter{
		{Name: "part_start", Value: civil.DateOf(start.UTC().AddDate(0, 0, -b.MarginDays))},
		{Name: "part_end", Value: civil.DateOf(end.UTC().AddDate(0, 0, b.MarginDays))},
		{Name: "usage_start", Value: start.UTC()},
		{Name: "usage_end", Value: end.UTC()},
	}
	it, err := q.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("freetier: run query: %w", err)
	}
	var out []Line
	for {
		var r struct {
			ServiceID   bigquery.NullString  `bigquery:"service_id"`
			Service     bigquery.NullString  `bigquery:"service"`
			SKUID       bigquery.NullString  `bigquery:"sku_id"`
			SKU         bigquery.NullString  `bigquery:"sku"`
			PricingUnit bigquery.NullString  `bigquery:"pricing_unit"`
			Amount      bigquery.NullFloat64 `bigquery:"amount"`
			Cost        bigquery.NullFloat64 `bigquery:"cost"`
		}
		err := it.Next(&r)
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("freetier: read results: %w", err)
		}
		out = append(out, Line{ServiceID: r.ServiceID.StringVal, Service: r.Service.StringVal, SKUID: r.SKUID.StringVal,
			SKU: r.SKU.StringVal, PricingUnit: r.PricingUnit.StringVal, Usage: r.Amount.Float64, Cost: r.Cost.Float64})
	}
	return out, nil
}

// APICatalog reads tiered rates from the Cloud Billing Catalog API
// (services.skus.list; any authenticated caller, Cloud Billing API enabled
// in the quota project).
type APICatalog struct {
	Svc *cloudbilling.APIService
}

// Tiers implements Catalog.
func (a APICatalog) Tiers(ctx context.Context, serviceID string) (map[string][]Tier, error) {
	if a.Svc == nil {
		return nil, errors.New("freetier: nil Cloud Billing client")
	}
	out := map[string][]Tier{}
	err := a.Svc.Services.Skus.List("services/"+serviceID).PageSize(5000).Pages(ctx, func(p *cloudbilling.ListSkusResponse) error {
		for _, s := range p.Skus {
			if s == nil || len(s.PricingInfo) == 0 || s.PricingInfo[0].PricingExpression == nil {
				continue
			}
			out[s.SkuId] = TiersOf(s.PricingInfo[0].PricingExpression.TieredRates)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("freetier: catalog services/%s: %w", serviceID, err)
	}
	return out, nil
}

// TiersOf converts the catalog's tiered rates.
func TiersOf(rates []*cloudbilling.TierRate) []Tier {
	out := make([]Tier, 0, len(rates))
	for _, r := range rates {
		if r == nil {
			continue
		}
		paid := r.UnitPrice != nil && (r.UnitPrice.Units > 0 || r.UnitPrice.Nanos > 0)
		out = append(out, Tier{Start: r.StartUsageAmount, Paid: paid})
	}
	return out
}
