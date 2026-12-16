package monitoring

import (
	"context"
	"errors"
	"strings"
	"testing"

	"cloud.google.com/go/monitoring/apiv3/v2/monitoringpb"
	"google.golang.org/genproto/googleapis/api/metric"
	"google.golang.org/genproto/googleapis/api/monitoredres"

	"github.com/smallTechOrg/cloud0/internal/gcpsource"
)

func TestPercentile_LinearInterpolation(t *testing.T) {
	vals := func() []float64 { return []float64{10, 1, 9, 2, 8, 3, 7, 4, 6, 5} } // 1..10 shuffled
	cases := []struct {
		q, want float64
	}{{0.5, 5.5}, {0.9, 9.1}, {0.95, 9.55}, {0, 1}, {1, 10}}
	for _, c := range cases {
		got, ok := Percentile(vals(), c.q)
		if !ok || !vmNear(got, c.want) {
			t.Errorf("Percentile(1..10, %v) = %v,%v; want %v", c.q, got, ok, c.want)
		}
	}
	if _, ok := Percentile(nil, 0.9); ok {
		t.Error("empty input must report !ok")
	}
	if got, ok := Percentile([]float64{42}, 0.95); !ok || got != 42 {
		t.Errorf("single value = %v", got)
	}
}

// tailLister answers per-minute (tail) requests from tail, whole-window
// requests from mean; both keyed by filter.
type tailLister struct {
	mean, tail map[string][]*monitoringpb.TimeSeries
	tailErr    error
}

func (f tailLister) ListTimeSeries(_ context.Context, req *monitoringpb.ListTimeSeriesRequest) ([]*monitoringpb.TimeSeries, error) {
	if req.GetAggregation().GetAlignmentPeriod().AsDuration() == SamplePeriod {
		if f.tailErr != nil {
			return nil, f.tailErr
		}
		return f.tail[req.GetFilter()], nil
	}
	return f.mean[req.GetFilter()], nil
}

func seriesOf(metricLabels, resLabels map[string]string, vals ...float64) *monitoringpb.TimeSeries {
	ts := &monitoringpb.TimeSeries{
		Metric:   &metric.Metric{Labels: metricLabels},
		Resource: &monitoredres.MonitoredResource{Labels: resLabels},
	}
	for _, v := range vals {
		ts.Points = append(ts.Points, &monitoringpb.Point{Value: &monitoringpb.TypedValue{Value: &monitoringpb.TypedValue_DoubleValue{DoubleValue: v}}})
	}
	return ts
}

func oneToTen(scale float64) []float64 {
	out := make([]float64, 10)
	for i := range out {
		out[i] = float64(i+1) * scale
	}
	return out
}

func TestFetchVM_TailPercentiles(t *testing.T) {
	f := tailLister{
		mean: map[string][]*monitoringpb.TimeSeries{
			vmCPUFilter: {vmCPU("vm-a", "1", 0.3), vmCPU("vm-b", "2", 0.1)},
			vmMemFilter: {vmMem("1", 50)},
		},
		tail: map[string][]*monitoringpb.TimeSeries{
			// CPU is a 0..1 fraction: samples 0.01..0.10 → p90 9.1 %, p95 9.55 %.
			vmCPUFilter: {seriesOf(map[string]string{"instance_name": "vm-a"}, map[string]string{"instance_id": "1"}, oneToTen(0.01)...)},
			// Memory is already percent: samples 10..100 → p90 91, p95 95.5.
			vmMemFilter: {seriesOf(map[string]string{"state": "used"}, map[string]string{"instance_id": "1"}, oneToTen(10)...)},
		},
	}
	res := FetchVM(context.Background(), f, []string{"p"}, vmTestWindow, vmTestNow)
	rows := vmRowsByName(res.Metrics)
	a := rows["p/vm-a"]
	for k, want := range map[string]float64{gcpsource.MCPUP90: 9.1, gcpsource.MCPUP95: 9.55, gcpsource.MMemoryP90: 91, gcpsource.MMemoryP95: 95.5} {
		if v := vmCellValue(t, a.Cells[k]); !vmNear(v, want) {
			t.Errorf("vm-a %s = %v, want %v", k, v, want)
		}
	}
	if !strings.Contains(a.Cells[gcpsource.MCPUP95].Provenance.Aggregation, `"alignment_period_s":60`) {
		t.Errorf("tail provenance should record the 60 s period: %s", a.Cells[gcpsource.MCPUP95].Provenance.Aggregation)
	}
	b := rows["p/vm-b"]
	if c := b.Cells[gcpsource.MCPUP90]; c.Value != nil || c.Gap != "no data" {
		t.Errorf("vm-b cpu p90 without samples = %+v, want no-data gap", c)
	}
	if c := b.Cells[gcpsource.MMemoryP95]; c.Value != nil || c.Gap != "no agent" {
		t.Errorf("vm-b memory p95 without agent = %+v, want no-agent gap", c)
	}
}

func TestFetchVM_TailFailureOnlyGapsTailCells(t *testing.T) {
	f := tailLister{
		mean:    map[string][]*monitoringpb.TimeSeries{vmCPUFilter: {vmCPU("vm-a", "1", 0.3)}, vmMemFilter: {vmMem("1", 50)}},
		tailErr: errors.New("boom"),
	}
	res := FetchVM(context.Background(), f, []string{"p"}, vmTestWindow, vmTestNow)
	if res.Status != gcpsource.StatusOK || len(res.Metrics) != 1 {
		t.Fatalf("status %q rows %d", res.Status, len(res.Metrics))
	}
	a := res.Metrics[0]
	if v := vmCellValue(t, a.Cells[gcpsource.MCPU]); !vmNear(v, 30) {
		t.Errorf("mean cpu = %v", v)
	}
	for _, k := range []string{gcpsource.MCPUP90, gcpsource.MCPUP95, gcpsource.MMemoryP90, gcpsource.MMemoryP95} {
		if c := a.Cells[k]; c.Value != nil || c.Gap != "source failed" {
			t.Errorf("%s = %+v, want source-failed gap", k, c)
		}
	}
}

func TestFetchCloudSQL_TailPercentiles(t *testing.T) {
	db := "p:db1"
	cpuFilter := cloudSQLQuery("p", sqlCPUUtil, vmTestWindow).Filter
	memFilter := cloudSQLQuery("p", sqlMemUsage, vmTestWindow).Filter
	quotaFilter := cloudSQLQuery("p", sqlMemQuota, vmTestWindow).Filter
	f := tailLister{
		mean: map[string][]*monitoringpb.TimeSeries{
			cpuFilter:   {sqlSeries(db, 0.2)},
			memFilter:   {sqlSeries(db, 300)},
			quotaFilter: {sqlSeries(db, 1000)},
		},
		tail: map[string][]*monitoringpb.TimeSeries{
			cpuFilter: {sqlSeries(db, oneToTen(0.01)...)}, // → 9.1 / 9.55 %
			memFilter: {sqlSeries(db, oneToTen(50)...)},   // 50..500 of quota 1000 → 45.5 / 47.75 %
		},
	}
	res := FetchCloudSQL(context.Background(), f, []string{"p"}, vmTestWindow, vmTestNow)
	if len(res.Metrics) != 1 {
		t.Fatalf("rows = %d (%s)", len(res.Metrics), res.Message)
	}
	c := res.Metrics[0].Cells
	for k, want := range map[string]float64{gcpsource.MCPU: 20, gcpsource.MCPUP90: 9.1, gcpsource.MCPUP95: 9.55, gcpsource.MMemory: 30, gcpsource.MMemoryP90: 45.5, gcpsource.MMemoryP95: 47.75} {
		if v := vmCellValue(t, c[k]); !vmNear(v, want) {
			t.Errorf("%s = %v, want %v", k, v, want)
		}
	}
	if q := c[gcpsource.MMemoryP90].Provenance.Query; !strings.Contains(q, "total_usage") || !strings.Contains(q, "memory/quota") {
		t.Errorf("memory tail provenance = %q", q)
	}
}
