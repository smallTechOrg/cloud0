package httpapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/smallTechOrg/cloud0/internal/attribution"
	"github.com/smallTechOrg/cloud0/internal/costtable"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/store"
)

// Finer MCP reads (spec/mcp.md → Dimensions): one week split by a dimension,
// one item across weeks, and a week's top movers. Every dimension becomes a
// Cost-table-shaped table (costtable.Assemble / AssembleGrouped), so totals,
// deltas, anomaly flags, statuses and staleness are the dashboard's own.
// Snapshot rows are the only input: nothing here reaches BigQuery.

const (
	dimService     = "service"
	dimProject     = "project"
	dimSKU         = "sku"
	dimResource    = "resource"
	dimCloudRun    = "cloud_run_service"
	dimProduct     = attribution.DimensionProduct
	dimEnvironment = attribution.DimensionEnvironment
	dimLabel       = "label"

	mcpNoLabel     = "(no label)"
	mcpGroupPrefix = "g:" // keeps a group named "total" apart from costtable.KeyTotal
	mcpMaxNames    = 40   // names listed in an "unknown name" error
)

var mcpDims = []string{dimService, dimProject, dimSKU, dimResource, dimCloudRun, dimProduct, dimEnvironment, dimLabel}

// mcpDim is the validated dimension of a call: what to group by and the
// row filters that go with it.
type mcpDim struct {
	by, service, sku, labelKey string
}

func (m mcpDim) view() map[string]any {
	out := map[string]any{}
	for k, v := range map[string]string{"service": m.service, "sku": m.sku, "label_key": m.labelKey} {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// rowLevel reports whether the dimension groups raw snapshot rows (and so
// accepts the service / sku filters).
func (m mcpDim) rowLevel() bool {
	return m.by != dimService && m.by != dimProduct && m.by != dimEnvironment
}

func mcpDimArgs(args map[string]any) (mcpDim, error) {
	var m mcpDim
	var err error
	if m.by, err = argString(args, "by"); err != nil {
		return m, err
	}
	if m.by == "" {
		m.by = dimService
	}
	valid := false
	for _, d := range mcpDims {
		valid = valid || d == m.by
	}
	if !valid {
		return m, mcpUserError("by must be one of: " + strings.Join(mcpDims, ", "))
	}
	if m.service, err = argString(args, "service"); err != nil {
		return m, err
	}
	if m.sku, err = argString(args, "sku"); err != nil {
		return m, err
	}
	if m.labelKey, err = argString(args, "label_key"); err != nil {
		return m, err
	}
	if !m.rowLevel() && (m.service != "" || m.sku != "") {
		return m, mcpUserError("the service and sku filters work with by = project, sku, resource, cloud_run_service or label, not with by=" + m.by)
	}
	if m.by == dimLabel && m.labelKey == "" {
		return m, mcpUserError("by=label needs label_key, the GCP label to group by (for example app, product or env)")
	}
	if m.by != dimLabel && m.labelKey != "" {
		return m, mcpUserError("label_key is only used with by=label")
	}
	if len(m.labelKey) > 63 {
		return m, mcpUserError("label_key is too long (GCP label keys have at most 63 characters)")
	}
	return m, nil
}

// mcpGroup is one value column of a view: its cell key in the table rows and
// the fields that name it in results (name, plus service / project / kind).
type mcpGroup struct {
	key    string
	fields map[string]any
	alias  []string // other names it answers to: a service column's raw service.description values
}

func (g mcpGroup) name() string { s, _ := g.fields["name"].(string); return s }

// matches reports whether a caller-supplied name means this group (case-insensitive).
func (g mcpGroup) matches(name string) bool {
	if strings.EqualFold(g.name(), name) || g.key == name {
		return true
	}
	for _, a := range g.alias {
		if strings.EqualFold(strings.TrimSpace(a), name) {
			return true
		}
	}
	return false
}

// mcpView is a Cost-table-shaped table over one dimension.
type mcpView struct {
	dim    mcpDim
	in     costtable.Input
	table  costtable.Table
	groups []mcpGroup
}

func serviceGroups(t costtable.Table) []mcpGroup {
	var out []mcpGroup
	for _, c := range t.Columns {
		if c.Kind != costtable.KindService {
			continue
		}
		label := c.Label
		if label == "" {
			label = strings.TrimPrefix(c.Key, costtable.ExtraKeyPrefix)
		}
		f := map[string]any{"name": label}
		if c.Group != "" {
			f["kind"] = c.Group // product | environment | shared | unattributed
		}
		out = append(out, mcpGroup{key: c.Key, fields: f, alias: c.Services})
	}
	return out
}

func namesOf(groups []mcpGroup) string {
	seen := map[string]bool{}
	var names []string
	for _, g := range groups {
		if n := g.name(); !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	sort.Strings(names)
	more := ""
	if len(names) > mcpMaxNames {
		more = fmt.Sprintf(" and %d more", len(names)-mcpMaxNames)
		names = names[:mcpMaxNames]
	}
	if len(names) == 0 {
		return "(none: no cost is stored for these weeks)"
	}
	return strings.Join(names, ", ") + more
}

// mcpViewFor builds the view of from..to for a dimension from stored snapshots.
func (d Deps) mcpViewFor(ctx context.Context, dim mcpDim, from, to isoweek.Week, scope string) (mcpView, error) {
	in, err := d.costInput(ctx, from, to, scope, d.now())
	if err != nil {
		return mcpView{}, err
	}
	v := mcpView{dim: dim, in: in}
	switch dim.by {
	case dimService:
		if v.table, err = costtable.Assemble(in); err != nil {
			return v, err
		}
		v.groups = serviceGroups(v.table)
		return v, nil
	case dimProduct, dimEnvironment:
		eng, aerr := d.bdEngine(ctx)
		if aerr != nil {
			return v, mcpAPIErr(aerr)
		}
		mode, aerr := d.bdAllocateParam(ctx, "")
		if aerr != nil {
			return v, mcpAPIErr(aerr)
		}
		if v.table, err = d.weeklyByTable(in, dim.by, eng, mode); err != nil {
			if errors.Is(err, attribution.ErrInvalidAllocate) {
				return v, mcpAPIErr(errInvalidAllocate(string(mode)))
			}
			return v, err
		}
		v.groups = serviceGroups(v.table)
		return v, nil
	}

	// Row-level dimensions: filter, key and sum the snapshot rows per week.
	keep := func(store.SnapshotRow) bool { return true }
	var svcGroups []mcpGroup // the services that exist, for the "unknown service" error
	if dim.service != "" {
		svcTable, err := costtable.Assemble(in)
		if err != nil {
			return v, err
		}
		svcGroups = serviceGroups(svcTable)
		colKey := ""
		for _, g := range svcGroups {
			if g.matches(dim.service) {
				colKey = g.key
				break
			}
		}
		keep = func(r store.SnapshotRow) bool {
			if colKey != "" {
				return costtable.ColumnKeyFor(r.Service) == colKey
			}
			return strings.EqualFold(strings.TrimSpace(r.Service), dim.service)
		}
	}
	keyOf, describe := rowKeyer(dim)
	sums := map[isoweek.Week]map[string]costtable.Sum{}
	fields := map[string]map[string]any{}
	svcSeen, skuSeen := dim.service == "", dim.sku == ""
	for wk, snap := range in.Latest {
		byKey := map[string]costtable.Sum{}
		for _, r := range in.Rows[snap.ID] {
			if !keep(r) {
				continue
			}
			svcSeen = true
			if dim.sku != "" {
				if !strings.EqualFold(strings.TrimSpace(r.SKU), dim.sku) {
					continue
				}
				skuSeen = true
			}
			k, ok := keyOf(r)
			if !ok {
				continue
			}
			k = mcpGroupPrefix + k
			s := byKey[k]
			s.Net, s.Gross, s.Credits = s.Net+r.Net, s.Gross+r.Gross, s.Credits+r.Credits
			byKey[k] = s
			if fields[k] == nil {
				fields[k] = describe(r)
			}
		}
		sums[wk] = byKey
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	cols := make([]costtable.Column, 0, len(keys))
	for _, k := range keys {
		cols = append(cols, costtable.Column{Key: k})
		v.groups = append(v.groups, mcpGroup{key: k, fields: fields[k]})
	}
	if v.table, err = costtable.AssembleGrouped(costtable.GroupedInput{Input: in, Sums: sums, Groups: cols}); err != nil {
		return v, err
	}
	if !svcSeen {
		return v, mcpUserError("No cost for a service named " + quote(dim.service) + " in these weeks. Known services: " + namesOf(svcGroups))
	}
	if !skuSeen {
		return v, mcpUserError("No cost for a SKU named " + quote(dim.sku) + " in these weeks; list SKUs with get_cost_breakdown by=sku.")
	}
	return v, nil
}

// rowKeyer returns, for a row-level dimension, the grouping key of a row
// (ok=false drops the row) and the fields that describe its group.
func rowKeyer(dim mcpDim) (keyOf func(store.SnapshotRow) (string, bool), describe func(store.SnapshotRow) map[string]any) {
	resource := func(r store.SnapshotRow) string {
		if r.ResourceName == nil || *r.ResourceName == "" {
			return store.UnattributedKey
		}
		return *r.ResourceName
	}
	switch dim.by {
	case dimProject:
		return func(r store.SnapshotRow) (string, bool) { return r.ProjectID, true },
			func(r store.SnapshotRow) map[string]any { return map[string]any{"name": r.ProjectID} }
	case dimSKU:
		return func(r store.SnapshotRow) (string, bool) { return r.Service + "\x00" + r.SKU, true },
			func(r store.SnapshotRow) map[string]any { return map[string]any{"name": r.SKU, "service": r.Service} }
	case dimResource:
		return func(r store.SnapshotRow) (string, bool) { return r.ProjectID + "\x00" + resource(r), true },
			func(r store.SnapshotRow) map[string]any {
				return map[string]any{"name": resource(r), "project": r.ProjectID}
			}
	case dimCloudRun:
		name := func(r store.SnapshotRow) (string, bool) {
			if r.ResourceName == nil {
				return "", false
			}
			return attribution.CloudRunResource(r.Service, *r.ResourceName)
		}
		return func(r store.SnapshotRow) (string, bool) {
				n, ok := name(r)
				return r.ProjectID + "\x00" + n, ok
			}, func(r store.SnapshotRow) map[string]any {
				n, _ := name(r)
				return map[string]any{"name": n, "project": r.ProjectID}
			}
	default: // dimLabel
		value := func(r store.SnapshotRow) string {
			if v := bdLabels(r.LabelsJSON)[dim.labelKey]; v != "" {
				return v
			}
			return mcpNoLabel
		}
		return func(r store.SnapshotRow) (string, bool) { return value(r), true },
			func(r store.SnapshotRow) map[string]any { return map[string]any{"name": value(r)} }
	}
}

// items lists a row's non-empty groups, largest net first (then by name).
func (v mcpView) items(r costtable.Row) []map[string]any {
	out := []map[string]any{}
	for _, g := range v.groups {
		c, ok := r.Cells[g.key]
		if !ok || (c.Net == 0 && c.Gross == 0 && c.Credits == 0 && (c.DeltaAbs == nil || *c.DeltaAbs == 0)) {
			continue
		}
		it := cellView(c)
		for k, f := range g.fields {
			it[k] = f
		}
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i]["net"].(float64), out[j]["net"].(float64)
		if a != b {
			return a > b
		}
		return out[i]["name"].(string) < out[j]["name"].(string)
	})
	return out
}

// mcpWeekResult is the common top of a single-week result: the week header,
// the snapshot provenance and what was counted.
func (d Deps) mcpWeekResult(ctx context.Context, v mcpView, row costtable.Row, scope string) (map[string]any, error) {
	out := weekHeader(row)
	var err error
	if out["snapshot"], err = d.mcpProvenance(ctx, row.Snapshot); err != nil {
		return nil, err
	}
	out["scope"], out["currency"], out["by"] = scope, d.Config.Currency, v.dim.by
	out["thresholds"] = v.table.Thresholds
	if f := v.dim.view(); len(f) > 0 {
		out["filter"] = f
	}
	if row.Snapshot == nil {
		out["message"] = "No snapshot is stored for this week; cloud0 has not fetched it yet."
	} else if v.dim.by == dimLabel {
		captured := false
		for _, r := range v.in.Rows[row.Snapshot.ID] {
			captured = captured || r.LabelsJSON != nil
		}
		out["labels_captured"] = captured
		if !captured {
			out["message"] = "This snapshot has no labels stored (it predates label capture, or nothing is labelled), so all cost is under " + mcpNoLabel + "."
		}
	}
	return out, nil
}

// mcpWeekView resolves the arguments shared by the single-week tools.
func (d Deps) mcpWeekView(ctx context.Context, args map[string]any) (mcpView, costtable.Row, string, error) {
	week, err := d.mcpWeek(args, true)
	if err != nil {
		return mcpView{}, costtable.Row{}, "", err
	}
	scope, err := d.mcpScope(args)
	if err != nil {
		return mcpView{}, costtable.Row{}, "", err
	}
	dim, err := mcpDimArgs(args)
	if err != nil {
		return mcpView{}, costtable.Row{}, "", err
	}
	v, err := d.mcpViewFor(ctx, dim, week, week, scope)
	if err != nil {
		return v, costtable.Row{}, "", err
	}
	return v, v.table.Rows[0], scope, nil
}

func mcpCostBreakdown(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	top, err := argListLimit(args, mcpDefaultItems, mcpMaxItems)
	if err != nil {
		return nil, err
	}
	v, row, scope, err := d.mcpWeekView(ctx, args)
	if err != nil {
		return nil, err
	}
	out, err := d.mcpWeekResult(ctx, v, row, scope)
	if err != nil {
		return nil, err
	}
	items := v.items(row)
	if total, ok := row.Cells[costtable.KeyTotal]; ok {
		out["credits"] = creditsDetail(total, items, "name")
	}
	// `total` is the money total of what was counted (week header); the count of all items is `item_count`.
	out["item_count"] = len(items)
	out["truncated"] = len(items) > top
	out["items_truncated"] = out["truncated"] // older name, kept for callers that read it
	if len(items) > top {
		var net, gross, credits float64
		for _, it := range items[top:] {
			net += it["net"].(float64)
			gross += it["gross"].(float64)
			credits += it["credits"].(float64)
		}
		out["other"] = map[string]any{"count": len(items) - top, "net": net, "gross": gross, "credits": credits}
		items = items[:top]
	}
	out["items"] = items
	return out, nil
}

func mcpTopMovers(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	top, err := argListLimit(args, mcpDefaultMovers, mcpMaxMovers)
	if err != nil {
		return nil, err
	}
	minChange := 0.0
	if raw, ok := args["min_change"]; ok && raw != nil {
		f, ok := raw.(float64)
		if !ok || f < 0 {
			return nil, mcpUserError("min_change must be a number that is 0 or more")
		}
		minChange = f
	}
	v, row, scope, err := d.mcpWeekView(ctx, args)
	if err != nil {
		return nil, err
	}
	out, err := d.mcpWeekResult(ctx, v, row, scope)
	if err != nil {
		return nil, err
	}
	prevWeek := isoweek.MustParse(row.Week).Prev()
	prev := map[string]any{"week": prevWeek.String(), "available": false, "snapshot": nil}
	if s, ok := v.in.Latest[prevWeek]; ok {
		prev["available"] = true
		prev["snapshot"] = map[string]any{"id": s.ID, "fetched_at": s.FetchedAt.UTC(), "status_at_fetch": s.StatusAtFetch, "run_id": s.RunID, "row_count": s.RowCount}
	}
	out["previous_week"] = prev
	if total, ok := row.Cells[costtable.KeyTotal]; ok {
		out["credits"] = creditsDetail(total, nil, "name")
	}

	movers := []map[string]any{}
	for _, it := range v.items(row) {
		da, _ := it["delta_abs"].(*float64)
		if da == nil || *da == 0 || math.Abs(*da) < minChange {
			continue
		}
		net := it["net"].(float64)
		it["previous_net"] = net - *da
		if net-*da == 0 {
			it["new"] = true
		}
		if net == 0 {
			it["gone"] = true
		}
		movers = append(movers, it)
	}
	abs := func(m map[string]any, k string) float64 { return math.Abs(*(m[k].(*float64))) }
	byAbs := append([]map[string]any{}, movers...)
	sort.SliceStable(byAbs, func(i, j int) bool { return abs(byAbs[i], "delta_abs") > abs(byAbs[j], "delta_abs") })
	byPct := []map[string]any{}
	for _, m := range movers {
		if p, _ := m["delta_pct"].(*float64); p != nil {
			byPct = append(byPct, m)
		}
	}
	sort.SliceStable(byPct, func(i, j int) bool { return abs(byPct[i], "delta_pct") > abs(byPct[j], "delta_pct") })
	out["mover_count"] = len(movers)
	out["top_by_abs"], out["top_by_pct"] = head(byAbs, top), head(byPct, top)
	out["truncated"] = len(byAbs) > top || len(byPct) > top
	if row.Snapshot != nil && prev["available"] == false {
		out["message"] = "No snapshot is stored for the previous week (" + prevWeek.String() + "), so there is nothing to compare with."
	}
	return out, nil
}

func head[T any](s []T, n int) []T {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func mcpCostTrend(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	name, err := argString(args, "name")
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, mcpUserError("name is required: the service (or, with `by`, the product, project, SKU, ...) to follow")
	}
	dim, err := mcpDimArgs(args)
	if err != nil {
		return nil, err
	}
	from, to, err := d.mcpRange(args)
	if err != nil {
		return nil, err
	}
	scope, err := d.mcpScope(args)
	if err != nil {
		return nil, err
	}
	v, err := d.mcpViewFor(ctx, dim, from, to, scope)
	if err != nil {
		return nil, err
	}
	var hits []mcpGroup
	for _, g := range v.groups {
		if g.matches(name) {
			hits = append(hits, g)
		}
	}
	switch {
	case len(hits) == 0:
		return nil, mcpUserError(fmt.Sprintf("No %s named %s has cost in %s..%s. Known names: %s", dim.by, quote(name), from, to, namesOf(v.groups)))
	case len(hits) > 1:
		var where []string
		for _, g := range hits {
			for _, k := range []string{"project", "service"} {
				if s, _ := g.fields[k].(string); s != "" {
					where = append(where, k+" "+s)
				}
			}
		}
		return nil, mcpUserError(fmt.Sprintf("%s matches %d %ss (%s); narrow it with scope (a project id) or the service filter.",
			quote(name), len(hits), dim.by, strings.Join(head(where, 10), ", ")))
	}
	g := hits[0]

	points := make([]map[string]any, 0, len(v.table.Rows))
	var total costtable.Sum
	var first, last, lo, hi *costtable.Row
	net := func(r *costtable.Row) float64 { return r.Cells[g.key].Net }
	for i := len(v.table.Rows) - 1; i >= 0; i-- { // newest first
		r := &v.table.Rows[i]
		p := map[string]any{"week": r.Week, "week_start": r.WeekStart, "week_end": r.WeekEnd, "week_status": r.WeekStatus,
			"available": r.Snapshot != nil, "snapshot": snapshotView(r.Snapshot)}
		if c, ok := r.Cells[g.key]; ok && r.Snapshot != nil {
			for k, x := range cellView(c) {
				p[k] = x
			}
			total.Net, total.Gross, total.Credits = total.Net+c.Net, total.Gross+c.Gross, total.Credits+c.Credits
			if last == nil {
				last = r
			}
			first = r
			if lo == nil || c.Net < net(lo) {
				lo = r
			}
			if hi == nil || c.Net > net(hi) {
				hi = r
			}
		}
		points = append(points, p)
	}
	weeks := 0
	for _, p := range points {
		if p["available"] == true {
			weeks++
		}
	}
	summary := map[string]any{"weeks_with_data": weeks, "total": map[string]any{"net": total.Net, "gross": total.Gross, "credits": total.Credits}}
	if weeks > 0 {
		summary["average_net"] = total.Net / float64(weeks)
		summary["min"] = map[string]any{"week": lo.Week, "net": net(lo)}
		summary["max"] = map[string]any{"week": hi.Week, "net": net(hi)}
		change := map[string]any{"from_week": first.Week, "to_week": last.Week, "abs": net(last) - net(first), "pct": nil}
		if net(first) != 0 {
			change["pct"] = (net(last) - net(first)) / math.Abs(net(first)) * 100
		}
		summary["change"] = change
	}
	out := map[string]any{"scope": scope, "currency": d.Config.Currency, "by": dim.by, "item": g.fields,
		"from": v.table.From, "to": v.table.To, "thresholds": v.table.Thresholds, "points": points, "summary": summary}
	if f := dim.view(); len(f) > 0 {
		out["filter"] = f
	}
	return out, nil
}
