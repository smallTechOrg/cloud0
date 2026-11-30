// Package spendcheck compares settled spend against the previous period
// (day-on-day, week-on-week, month-to-date-on-month-to-date) per project and
// per (project, service), and reports increases above a threshold.
//
// periods.go and check.go are pure (no I/O, no clock); bigquery.go reads the
// daily net cost from the billing export.
package spendcheck

import (
	"fmt"
	"time"

	"github.com/smallTechOrg/cloud0/internal/isoweek"
)

// Period names accepted in the request body.
const (
	PeriodDay   = "day"
	PeriodWeek  = "week"
	PeriodMonth = "month"
)

// AllPeriods is the default and canonical order.
var AllPeriods = []string{PeriodDay, PeriodWeek, PeriodMonth}

// ValidPeriod reports whether p is a known period name.
func ValidPeriod(p string) bool {
	return p == PeriodDay || p == PeriodWeek || p == PeriodMonth
}

// Window is a half-open UTC range [Start, End), always day-aligned.
type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// Days is the window length in whole days.
func (w Window) Days() int { return int(w.End.Sub(w.Start) / (24 * time.Hour)) }

// PeriodWindows is one comparison: Current vs Previous. A non-empty
// SkippedReason means the period is not compared this run.
type PeriodWindows struct {
	Period        string `json:"period"`
	Current       Window `json:"current"`
	Previous      Window `json:"previous"`
	SkippedReason string `json:"skipped_reason,omitempty"`
}

// SettledUntil is the end of the last complete, settled UTC day: usage before
// it is compared, usage after it may still change (CLOUD0_SETTLE_HOURS).
func SettledUntil(now time.Time, settle time.Duration) time.Time {
	cutoff := now.UTC().Add(-settle)
	return time.Date(cutoff.Year(), cutoff.Month(), cutoff.Day(), 0, 0, 0, 0, time.UTC)
}

// Windows computes the comparison windows of the requested periods (in the
// given order) for the clock reading now and the settle delay.
//
//   - day:   the last settled day vs the day before.
//   - week:  the last complete ISO week (Mon 00:00 – Mon 00:00) ending at or
//     before the settled cutoff vs the ISO week before.
//   - month: the settled days of the cutoff's month so far vs the same number
//     of days from the start of the previous month (clamped to its length);
//     skipped when no day of the month is settled yet.
func Windows(now time.Time, settle time.Duration, periods []string) []PeriodWindows {
	until := SettledUntil(now, settle)
	cutoff := now.UTC().Add(-settle)
	out := make([]PeriodWindows, 0, len(periods))
	for _, p := range periods {
		switch p {
		case PeriodDay:
			out = append(out, PeriodWindows{
				Period:   p,
				Current:  Window{until.AddDate(0, 0, -1), until},
				Previous: Window{until.AddDate(0, 0, -2), until.AddDate(0, 0, -1)},
			})
		case PeriodWeek:
			w := isoweek.Of(cutoff).Prev()
			pw := w.Prev()
			out = append(out, PeriodWindows{
				Period:   p,
				Current:  Window{w.Start(), w.End()},
				Previous: Window{pw.Start(), pw.End()},
			})
		case PeriodMonth:
			ms := time.Date(cutoff.Year(), cutoff.Month(), 1, 0, 0, 0, 0, time.UTC)
			n := int(until.Sub(ms) / (24 * time.Hour))
			pms := ms.AddDate(0, -1, 0)
			pn := n
			if prevLen := daysIn(pms); pn > prevLen {
				pn = prevLen
			}
			pwin := PeriodWindows{
				Period:   p,
				Current:  Window{ms, until},
				Previous: Window{pms, pms.AddDate(0, 0, pn)},
			}
			if n <= 0 {
				pwin.SkippedReason = fmt.Sprintf("no settled day in %s yet", ms.Format("2006-01"))
			}
			out = append(out, pwin)
		}
	}
	return out
}

func daysIn(monthStart time.Time) int {
	return int(monthStart.AddDate(0, 1, 0).Sub(monthStart) / (24 * time.Hour))
}

// Span is the smallest window covering every non-skipped period (zero when
// all are skipped).
func Span(ws []PeriodWindows) Window {
	var s Window
	for _, w := range ws {
		if w.SkippedReason != "" {
			continue
		}
		for _, x := range []Window{w.Current, w.Previous} {
			if s.Start.IsZero() || x.Start.Before(s.Start) {
				s.Start = x.Start
			}
			if x.End.After(s.End) {
				s.End = x.End
			}
		}
	}
	return s
}
