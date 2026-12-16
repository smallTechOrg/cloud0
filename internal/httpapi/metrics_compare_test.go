package httpapi

import (
	"testing"

	"github.com/smallTechOrg/cloud0/internal/store"
)

func cmpCell(v *float64) metricCell {
	c := metricCell{CellJSON: store.CellJSON{Value: v, Unit: "count"}}
	if v == nil {
		g := "no data"
		c.Gap = &g
	}
	return c
}

func fp(v float64) *float64 { return &v }

func TestAttachPrevValues_MatchesByGroupRowTotalAndColumn(t *testing.T) {
	cur := []metricGroupJSON{{Group: "cloudrun", Rows: []metricRowJSON{
		{Project: "p", Resource: "svc", Cells: map[string]metricCell{"requests": cmpCell(fp(120)), "cpu": cmpCell(fp(5)), "new": cmpCell(fp(1))}},
		{Project: "p", Resource: "gone-last-week", Cells: map[string]metricCell{"requests": cmpCell(fp(7))}},
		{IsTotal: true, Cells: map[string]metricCell{"requests": cmpCell(fp(127))}},
	}}}
	prev := []metricGroupJSON{
		{Group: "cloudrun", Rows: []metricRowJSON{
			{Project: "p", Resource: "svc", Cells: map[string]metricCell{"requests": cmpCell(fp(100)), "cpu": cmpCell(nil)}},
			{IsTotal: true, Cells: map[string]metricCell{"requests": cmpCell(fp(100))}},
		}},
		// Same project/resource/column in another group must not leak across.
		{Group: "gcs", Rows: []metricRowJSON{{Project: "p", Resource: "gone-last-week", Cells: map[string]metricCell{"requests": cmpCell(fp(99))}}}},
	}
	attachPrevValues(cur, prev)
	rows := cur[0].Rows
	check := func(name string, c metricCell, want *float64) {
		t.Helper()
		switch {
		case want == nil && c.PrevValue != nil:
			t.Errorf("%s prev = %v, want null", name, *c.PrevValue)
		case want != nil && (c.PrevValue == nil || *c.PrevValue != *want):
			t.Errorf("%s prev = %v, want %v", name, c.PrevValue, *want)
		}
	}
	check("svc requests", rows[0].Cells["requests"], fp(100))
	check("svc cpu (gap last week)", rows[0].Cells["cpu"], nil)
	check("svc new column", rows[0].Cells["new"], nil)
	check("other group same key", rows[1].Cells["requests"], nil)
	check("total", rows[2].Cells["requests"], fp(100))
}
