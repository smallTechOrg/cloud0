package freetier

import (
	"context"
	"os"
	"testing"
	"time"

	"cloud.google.com/go/bigquery"
	"golang.org/x/oauth2"
	"google.golang.org/api/cloudbilling/v1"
	"google.golang.org/api/option"

	"github.com/smallTechOrg/cloud0/internal/testenv"
)

// TestDiscover_Real runs discovery for the current month against the real
// billing export and catalog: it must find at least one free tier, every
// allowance positive.
func TestDiscover_Real(t *testing.T) {
	testenv.RequireBigQuery(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	// CLOUD0_TEST_ACCESS_TOKEN (e.g. $(gcloud auth print-access-token)) stands
	// in for Application Default Credentials when those are unavailable.
	var opts []option.ClientOption
	if tok := os.Getenv("CLOUD0_TEST_ACCESS_TOKEN"); tok != "" {
		opts = append(opts, option.WithTokenSource(oauth2.StaticTokenSource(&oauth2.Token{AccessToken: tok})),
			option.WithQuotaProject(os.Getenv("CLOUD0_BIGQUERY_PROJECT")))
	}
	client, err := bigquery.NewClient(ctx, os.Getenv("CLOUD0_BIGQUERY_PROJECT"), opts...)
	if err != nil {
		t.Fatalf("bigquery.NewClient: %v", err)
	}
	defer client.Close()
	svc, err := cloudbilling.NewService(ctx, opts...)
	if err != nil {
		t.Fatalf("cloudbilling.NewService: %v", err)
	}
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	res, err := Discover(ctx, BQUsage{Client: client, Table: os.Getenv("CLOUD0_BILLING_EXPORT_TABLE"), MarginDays: 1}, APICatalog{Svc: svc}, start, now)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	for s, e := range res.CatalogErrors {
		t.Errorf("catalog %s: %v", s, e)
	}
	if len(res.Allowances) == 0 {
		t.Fatal("no free tier discovered")
	}
	for _, a := range res.Allowances {
		if !(a.Free > 0) {
			t.Errorf("%s / %s: free %v", a.Service, a.SKU, a.Free)
		}
		t.Logf("%-22s %-55s %14.2f / %12.2f %-16s %6.1f%%", a.Service, a.SKU, a.Usage, a.Free, a.PricingUnit, a.Usage/a.Free*100)
	}
}
