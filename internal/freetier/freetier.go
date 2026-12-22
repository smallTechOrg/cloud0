// Package freetier discovers the free-tier allowance of every billing SKU
// the billing account used this month and measures month-to-date usage
// against it, so no allowance has to be listed by hand.
//
// The billing export gives the usage per SKU (usage.amount_in_pricing_units,
// the whole billing account: free tiers are per billing account). The Cloud
// Billing Catalog gives each SKU's tiered rates: when the first tier is free
// (price 0 from usage 0) and a later tier is paid, the paid tier's start is
// the monthly free allowance, in the same unit as the export's usage.
//
// Free tiers granted as credits (not as a price-0 tier) are not discovered
// here; the hand-kept allowances in package limits cover those.
package freetier

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Line is one SKU's month-to-date usage across the billing account.
type Line struct {
	ServiceID   string // export service.id (catalog service id), e.g. 58CD-E7C3-72CA
	Service     string // service.description
	SKUID       string // sku.id
	SKU         string // sku.description
	PricingUnit string // usage.pricing_unit
	Usage       float64
	Cost        float64 // gross cost, before credits
}

// Tier is one tiered rate: the price per unit applies from Start (in the
// SKU's usage unit, which is the export's pricing unit).
type Tier struct {
	Start float64
	Paid  bool // unit price > 0
}

// UsageFetcher returns the per-SKU usage of [start, end).
type UsageFetcher interface {
	MonthUsage(ctx context.Context, start, end time.Time) ([]Line, error)
}

// Catalog returns the tiered rates of every SKU of a catalog service, keyed
// by SKU id.
type Catalog interface {
	Tiers(ctx context.Context, serviceID string) (map[string][]Tier, error)
}

// FreeAllowance returns the free quantity of a tiered rate: the start of the
// first paid tier, when usage from 0 is free. SKUs that are paid from the
// first unit, or never paid, have no allowance.
func FreeAllowance(tiers []Tier) (float64, bool) {
	ts := append([]Tier(nil), tiers...)
	sort.SliceStable(ts, func(i, j int) bool { return ts[i].Start < ts[j].Start })
	if len(ts) == 0 || ts[0].Start != 0 || ts[0].Paid {
		return 0, false
	}
	for _, t := range ts[1:] {
		if t.Paid {
			if t.Start > 0 {
				return t.Start, true
			}
			return 0, false
		}
	}
	return 0, false
}

// Allowance is a discovered free tier with its month-to-date usage.
type Allowance struct {
	Line
	Free float64
}

// Result is a discovery: the allowances found, and the services whose
// catalog could not be read (their SKUs are missing from Allowances).
type Result struct {
	Allowances    []Allowance
	CatalogErrors map[string]error // service description → error
}

// Discover reads the usage of [start, end) and the catalog of every service
// used, and returns the SKUs that have a free tier, ordered by usage share
// (highest first). A usage error fails the discovery; a catalog error only
// drops that service.
func Discover(ctx context.Context, uf UsageFetcher, cat Catalog, start, end time.Time) (Result, error) {
	lines, err := uf.MonthUsage(ctx, start, end)
	if err != nil {
		return Result{}, err
	}
	res := Result{CatalogErrors: map[string]error{}}
	tiers := fetchTiers(ctx, cat, lines, res.CatalogErrors)
	for _, l := range lines {
		if l.ServiceID == "" || l.SKUID == "" || l.Usage <= 0 {
			continue
		}
		free, ok := FreeAllowance(tiers[l.ServiceID][l.SKUID])
		if !ok {
			continue
		}
		res.Allowances = append(res.Allowances, Allowance{Line: l, Free: free})
	}
	sort.SliceStable(res.Allowances, func(i, j int) bool {
		a, b := res.Allowances[i], res.Allowances[j]
		ra, rb := a.Usage/a.Free, b.Usage/b.Free
		if ra != rb {
			return ra > rb
		}
		if a.Service != b.Service {
			return a.Service < b.Service
		}
		return a.SKU < b.SKU
	})
	return res, nil
}

// catalogParallel bounds the concurrent catalog reads.
const catalogParallel = 8

// fetchTiers reads the catalog of every service with usage, concurrently.
// Failed services are recorded in errs (keyed by description) and absent
// from the result.
func fetchTiers(ctx context.Context, cat Catalog, lines []Line, errs map[string]error) map[string]map[string][]Tier {
	names := map[string]string{}
	var ids []string
	for _, l := range lines {
		if l.ServiceID == "" || l.SKUID == "" || l.Usage <= 0 {
			continue
		}
		if _, ok := names[l.ServiceID]; !ok {
			names[l.ServiceID] = l.Service
			ids = append(ids, l.ServiceID)
		}
	}
	out := make(map[string]map[string][]Tier, len(ids))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, catalogParallel)
	for _, id := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func(id string) {
			defer wg.Done()
			defer func() { <-sem }()
			t, err := cat.Tiers(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[names[id]] = err
				return
			}
			out[id] = t
		}(id)
	}
	wg.Wait()
	return out
}

// CachedCatalog remembers each service's tiers for TTL (prices change
// rarely; Compute Engine alone has thousands of SKUs). Errors are not cached.
type CachedCatalog struct {
	C   Catalog
	TTL time.Duration
	Now func() time.Time

	mu      sync.Mutex
	entries map[string]catalogEntry
}

type catalogEntry struct {
	at    time.Time
	tiers map[string][]Tier
}

// Tiers implements Catalog.
func (c *CachedCatalog) Tiers(ctx context.Context, serviceID string) (map[string][]Tier, error) {
	now := c.now()
	c.mu.Lock()
	if e, ok := c.entries[serviceID]; ok && now.Sub(e.at) < c.TTL {
		c.mu.Unlock()
		return e.tiers, nil
	}
	c.mu.Unlock()
	t, err := c.C.Tiers(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]catalogEntry{}
	}
	c.entries[serviceID] = catalogEntry{at: now, tiers: t}
	c.mu.Unlock()
	return t, nil
}

func (c *CachedCatalog) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// CachedUsage remembers each window's usage for TTL, so the Limits tab does
// not start a BigQuery job on every load. Errors are not cached.
type CachedUsage struct {
	U   UsageFetcher
	TTL time.Duration
	Now func() time.Time

	mu      sync.Mutex
	entries map[string]usageEntry
}

type usageEntry struct {
	at    time.Time
	lines []Line
}

// MonthUsage implements UsageFetcher.
func (c *CachedUsage) MonthUsage(ctx context.Context, start, end time.Time) ([]Line, error) {
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	key := fmt.Sprintf("%d|%d", start.Unix(), end.Unix())
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && now.Sub(e.at) < c.TTL {
		c.mu.Unlock()
		return e.lines, nil
	}
	c.mu.Unlock()
	lines, err := c.U.MonthUsage(ctx, start, end)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]usageEntry{}
	}
	c.entries[key] = usageEntry{at: now, lines: lines}
	c.mu.Unlock()
	return lines, nil
}
