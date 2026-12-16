package monitoring

import (
	"math"
	"sort"
	"time"

	"cloud.google.com/go/monitoring/apiv3/v2/monitoringpb"
)

// SamplePeriod is the alignment period of the tail-utilisation queries: one
// mean point per minute, the native sampling rate of the CPU and memory
// metrics, so a week yields ~10 080 points per series.
const SamplePeriod = time.Minute

// Tail is the p90 / p95 of one series' samples.
type Tail struct{ P90, P95 float64 }

// pointValues returns a series' point values (double or int64).
func pointValues(ts *monitoringpb.TimeSeries) []float64 {
	out := make([]float64, 0, len(ts.GetPoints()))
	for _, p := range ts.GetPoints() {
		switch x := p.GetValue().GetValue().(type) {
		case *monitoringpb.TypedValue_DoubleValue:
			if !math.IsNaN(x.DoubleValue) {
				out = append(out, x.DoubleValue)
			}
		case *monitoringpb.TypedValue_Int64Value:
			out = append(out, float64(x.Int64Value))
		}
	}
	return out
}

// Percentile returns the q-th percentile (0..1) of vals by linear
// interpolation between closest ranks (the "R-7" / spreadsheet PERCENTILE
// definition). vals is sorted in place. ok is false when vals is empty.
func Percentile(vals []float64, q float64) (float64, bool) {
	n := len(vals)
	if n == 0 {
		return 0, false
	}
	sort.Float64s(vals)
	if n == 1 || q <= 0 {
		return vals[0], true
	}
	if q >= 1 {
		return vals[n-1], true
	}
	h := q * float64(n-1)
	lo := int(math.Floor(h))
	if lo+1 >= n {
		return vals[n-1], true
	}
	return vals[lo] + (h-float64(lo))*(vals[lo+1]-vals[lo]), true
}

// tailOf returns the p90 / p95 of vals scaled by mul (ok=false when empty).
func tailOf(vals []float64, mul float64) (Tail, bool) {
	p90, ok := Percentile(vals, 0.90)
	if !ok {
		return Tail{}, false
	}
	p95, _ := Percentile(vals, 0.95)
	return Tail{P90: p90 * mul, P95: p95 * mul}, true
}
