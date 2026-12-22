package freetier

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/cloudbilling/v1"
)

func TestFreeAllowance(t *testing.T) {
	cases := []struct {
		name  string
		tiers []Tier
		want  float64
		ok    bool
	}{
		{"uptime checks", []Tier{{0, false}, {1000000, true}}, 1000000, true},
		{"metric volume, several paid tiers", []Tier{{0, false}, {150, true}, {100000, true}}, 150, true},
		{"unsorted", []Tier{{150, true}, {0, false}}, 150, true},
		{"two free tiers then paid", []Tier{{0, false}, {10, false}, {50, true}}, 50, true},
		{"paid from the first unit", []Tier{{0, true}}, 0, false},
		{"always free", []Tier{{0, false}}, 0, false},
		{"no tiers", nil, 0, false},
		{"first tier not at 0", []Tier{{5, false}, {10, true}}, 0, false},
	}
	for _, c := range cases {
		got, ok := FreeAllowance(c.tiers)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: FreeAllowance = %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestTiersOf(t *testing.T) {
	got := TiersOf([]*cloudbilling.TierRate{
		{StartUsageAmount: 0, UnitPrice: &cloudbilling.Money{}},
		nil,
		{StartUsageAmount: 1000000, UnitPrice: &cloudbilling.Money{Nanos: 27732375}},
		{StartUsageAmount: 5, UnitPrice: &cloudbilling.Money{Units: 23}},
	})
	want := []Tier{{0, false}, {1000000, true}, {5, true}}
	if len(got) != len(want) {
		t.Fatalf("TiersOf = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("tier %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

type fakeUsage struct {
	lines []Line
	err   error
	calls int
}

func (f *fakeUsage) MonthUsage(context.Context, time.Time, time.Time) ([]Line, error) {
	f.calls++
	return f.lines, f.err
}

type fakeCatalog struct {
	tiers map[string]map[string][]Tier
	fail  map[string]bool
	calls map[string]int
}

func (f *fakeCatalog) Tiers(_ context.Context, id string) (map[string][]Tier, error) {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[id]++
	if f.fail[id] {
		return nil, errors.New("catalog down")
	}
	return f.tiers[id], nil
}

func TestDiscover(t *testing.T) {
	u := &fakeUsage{lines: []Line{
		{ServiceID: "MON", Service: "Cloud Monitoring", SKUID: "UP", SKU: "Monitoring Uptime Checks", PricingUnit: "count", Usage: 1071060, Cost: 1507.48},
		{ServiceID: "MON", Service: "Cloud Monitoring", SKUID: "MV", SKU: "Metric Volume", PricingUnit: "mebibyte", Usage: 15},
		{ServiceID: "RUN", Service: "Cloud Run", SKUID: "CPU", SKU: "Services CPU", PricingUnit: "second", Usage: 9999}, // paid from 0
		{ServiceID: "MON", Service: "Cloud Monitoring", SKUID: "TS", SKU: "Time series billed count", Usage: 0},         // unused
		{ServiceID: "SM", Service: "Secret Manager", SKUID: "ACC", SKU: "Secret access operations", Usage: 45187},       // catalog fails
		{ServiceID: "", Service: "credits only", SKUID: "", Usage: 1},
	}}
	c := &fakeCatalog{
		tiers: map[string]map[string][]Tier{
			"MON": {"UP": {{0, false}, {1000000, true}}, "MV": {{0, false}, {150, true}}, "TS": {{0, false}, {1000000, true}}},
			"RUN": {"CPU": {{0, true}}},
		},
		fail: map[string]bool{"SM": true},
	}
	res, err := Discover(context.Background(), u, c, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Allowances) != 2 {
		t.Fatalf("allowances = %+v", res.Allowances)
	}
	if a := res.Allowances[0]; a.SKU != "Monitoring Uptime Checks" || a.Free != 1000000 || a.Cost != 1507.48 {
		t.Errorf("highest share first: %+v", a)
	}
	if a := res.Allowances[1]; a.SKU != "Metric Volume" || a.Free != 150 {
		t.Errorf("second: %+v", a)
	}
	if len(res.CatalogErrors) != 1 || res.CatalogErrors["Secret Manager"] == nil {
		t.Errorf("catalog errors = %v", res.CatalogErrors)
	}
	if c.calls["MON"] != 1 || c.calls["RUN"] != 1 {
		t.Errorf("each service's catalog is read once: %v", c.calls)
	}

	if _, err := Discover(context.Background(), &fakeUsage{err: errors.New("bq down")}, c, time.Time{}, time.Time{}); err == nil {
		t.Error("a usage error must fail discovery")
	}
}

func TestCaches(t *testing.T) {
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	c := &fakeCatalog{tiers: map[string]map[string][]Tier{"MON": {}}, fail: map[string]bool{}}
	cc := &CachedCatalog{C: c, TTL: time.Hour, Now: clock}
	for i := 0; i < 3; i++ {
		if _, err := cc.Tiers(context.Background(), "MON"); err != nil {
			t.Fatal(err)
		}
	}
	if c.calls["MON"] != 1 {
		t.Errorf("catalog calls within TTL = %d", c.calls["MON"])
	}
	now = now.Add(2 * time.Hour)
	_, _ = cc.Tiers(context.Background(), "MON")
	if c.calls["MON"] != 2 {
		t.Errorf("catalog calls after TTL = %d", c.calls["MON"])
	}
	c.fail["X"] = true
	_, _ = cc.Tiers(context.Background(), "X")
	_, _ = cc.Tiers(context.Background(), "X")
	if c.calls["X"] != 2 {
		t.Errorf("errors must not be cached: %d", c.calls["X"])
	}

	u := &fakeUsage{}
	cu := &CachedUsage{U: u, TTL: 15 * time.Minute, Now: clock}
	s, e := now.Add(-time.Hour), now
	_, _ = cu.MonthUsage(context.Background(), s, e)
	_, _ = cu.MonthUsage(context.Background(), s, e)
	_, _ = cu.MonthUsage(context.Background(), s, e.Add(time.Second)) // another window
	if u.calls != 2 {
		t.Errorf("usage calls = %d", u.calls)
	}
}

func TestBuildQuery_NoProjectFilterAndPartitioned(t *testing.T) {
	q := BuildQuery("p.d.t")
	if strings.Contains(q, "project.id") {
		t.Error("free tiers are per billing account: no project filter")
	}
	for _, s := range []string{"_PARTITIONTIME", "@usage_start", "@usage_end", "sku.id", "usage.pricing_unit", "`p.d.t`"} {
		if !strings.Contains(q, s) {
			t.Errorf("query lacks %s", s)
		}
	}
}
