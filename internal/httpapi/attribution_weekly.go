package httpapi

import (
	"errors"
	"math"
	"net/http"
	"sort"

	"github.com/smallTechOrg/cloud0/internal/attribution"
	"github.com/smallTechOrg/cloud0/internal/costtable"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
)

// registerAttributionWeekly wires the weekly product / environment tables:
// the Cost table's shape (rows = ISO weeks, deltas, anomaly flags) with one
// column per product (or environment) instead of per service.
func (d Deps) registerAttributionWeekly(r *router) {
	r.handle(http.MethodGet, apiPrefix+"/cost/by-product/weeks", d.handleWeeklyBy(attribution.DimensionProduct))
	r.handle(http.MethodGet, apiPrefix+"/cost/by-environment/weeks", d.handleWeeklyBy(attribution.DimensionEnvironment))
}

// groupOrder puts real products/environments first, then (shared), then the
// unattributed bucket, so the residue is always at the right edge.
func groupOrder(kind string) int {
	switch kind {
	case attribution.KindShared:
		return 1
	case attribution.KindUnattributed:
		return 2
	default:
		return 0
	}
}

func (d Deps) handleWeeklyBy(dim string) Handler {
	return func(w http.ResponseWriter, r *http.Request) *APIError {
		ctx := r.Context()
		q := r.URL.Query()
		now := d.now()
		if d.Attribution == nil || d.Attribution.NewEngine == nil {
			return errAttributionNotConfigured()
		}
		scope, aerr := d.scopeParam(q.Get("scope"))
		if aerr != nil {
			return aerr
		}
		from, to, aerr := d.weekRangeParams(q.Get("from"), q.Get("to"), now)
		if aerr != nil {
			return aerr
		}
		mode, aerr := d.bdAllocateParam(ctx, q.Get("allocate"))
		if aerr != nil {
			return aerr
		}
		eng, aerr := d.bdEngine(ctx)
		if aerr != nil {
			return aerr
		}

		in, err := d.costInput(ctx, from, to, scope, now)
		if err != nil {
			return ErrInternal(err)
		}
		table, err := d.weeklyByTable(in, dim, eng, mode)
		if err != nil {
			if errors.Is(err, attribution.ErrInvalidAllocate) {
				return errInvalidAllocate(string(mode))
			}
			return ErrInternal(err)
		}
		writeJSON(w, http.StatusOK, weeklyBreakdown{Table: table, Dimension: dim, Allocate: mode})
		return nil
	}
}

// weeklyByTable builds the Cost-table-shaped table of in.From..in.To with one
// value column per product (or environment): every week's rows go through the
// attribution engine and the (shared) allocation, then costtable adds the
// deltas and anomaly flags.
func (d Deps) weeklyByTable(in costtable.Input, dim string, eng attribution.Engine, mode attribution.AllocateMode) (costtable.Table, error) {
	type colInfo struct {
		label, kind string
		net         float64 // range total, for ordering
	}
	cols := map[string]*colInfo{}
	sums := map[isoweek.Week]map[string]costtable.Sum{}
	for wk, snap := range in.Latest {
		groups, _, err := attribution.BuildBreakdownKeyed(bdCostRows(in.Rows[snap.ID]), eng, dim, d.Attribution.Allocator, mode, costtable.ColumnKeyFor)
		if err != nil {
			return costtable.Table{}, err
		}
		byKey := make(map[string]costtable.Sum, len(groups))
		for _, g := range groups {
			tot := g.Cells[attribution.ColumnTotal]
			if g.Net == 0 && tot.Gross == 0 {
				continue // an empty bucket (e.g. (shared) fully allocated away)
			}
			byKey[g.Key] = costtable.Sum{Net: g.Net, Gross: tot.Gross, Credits: tot.Credits}
			ci := cols[g.Key]
			if ci == nil {
				ci = &colInfo{label: g.Label, kind: g.Kind}
				cols[g.Key] = ci
			}
			if isoweek.Compare(wk, in.From) >= 0 {
				ci.net += g.Net
			}
		}
		sums[wk] = byKey
	}

	keys := make([]string, 0, len(cols))
	for k := range cols {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := cols[keys[i]], cols[keys[j]]
		if oa, ob := groupOrder(a.kind), groupOrder(b.kind); oa != ob {
			return oa < ob
		}
		if math.Abs(a.net-b.net) > 1e-9 {
			return a.net > b.net
		}
		return keys[i] < keys[j]
	})
	groups := make([]costtable.Column, 0, len(keys))
	for _, k := range keys {
		groups = append(groups, costtable.Column{Key: k, Label: cols[k].label, Group: cols[k].kind})
	}
	return costtable.AssembleGrouped(costtable.GroupedInput{Input: in, Sums: sums, Groups: groups})
}

// weeklyBreakdown is the GET /cost/by-{product,environment}/weeks body: the
// Cost table shape plus what the columns are and how (shared) was treated.
type weeklyBreakdown struct {
	costtable.Table
	Dimension string                   `json:"dimension"`
	Allocate  attribution.AllocateMode `json:"allocate"`
}
