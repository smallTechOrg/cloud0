package spendcheck

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/smallTechOrg/cloud0/internal/isoweek"
)

// EventName is the cloud0_event value of every breach log line, so a
// log-based alert can match jsonPayload.cloud0_event="spend_increase".
const EventName = "spend_increase"

// DailyCost is the net cost (cost + credits) of one UTC day for one
// (project, service).
type DailyCost struct {
	Date    time.Time // UTC midnight
	Project string
	Service string
	Net     float64
}

// Options are the inputs of a check.
type Options struct {
	ThresholdPct float64
	MinAmount    float64
	Currency     string
}

// Finding is one breach: current spend rose more than ThresholdPct over the
// previous period and is at least MinAmount.
type Finding struct {
	Message     string  `json:"message"`
	Event       string  `json:"cloud0_event"`
	Period      string  `json:"period"`
	Project     string  `json:"project"`
	Service     string  `json:"service"` // "" = project total
	Current     float64 `json:"current"`
	Previous    float64 `json:"previous"`
	IncreasePct float64 `json:"increase_pct"` // 0 when New
	// New marks spend that started this period: the previous period had none
	// (e.g. a service that just left its free tier).
	New          bool    `json:"new,omitempty"`
	ThresholdPct float64 `json:"threshold_pct"`
	Currency     string  `json:"currency"`
	WindowStart  string  `json:"window_start"`
	WindowEnd    string  `json:"window_end"`
}

type key struct{ project, service string }

// sum adds costs whose day falls in w, per (project, service) and per
// (project, "") total.
func sum(costs []DailyCost, w Window) map[key]float64 {
	out := map[key]float64{}
	for _, c := range costs {
		d := c.Date.UTC()
		if d.Before(w.Start) || !d.Before(w.End) {
			continue
		}
		out[key{c.Project, c.Service}] += c.Net
		out[key{c.Project, ""}] += c.Net
	}
	return out
}

// Breach reports whether current exceeds previous by more than thresholdPct
// and is at least minAmount. previous <= 0 is never a breach here (no basis
// for a percentage); NewSpend covers spend that starts from nothing.
func Breach(current, previous, thresholdPct, minAmount float64) bool {
	if previous <= 0 || current < minAmount {
		return false
	}
	limit := previous * (1 + thresholdPct/100)
	return current-limit > 1e-9*math.Max(1, previous)
}

// NewSpend reports spend that started this period: previous is nil (within
// half a cent) and current reaches minAmount. With minAmount 0 there is no
// sense of significant, so new spend is never reported.
func NewSpend(current, previous, minAmount float64) bool {
	return minAmount > 0 && math.Abs(previous) < 0.005 && current >= minAmount
}

// Evaluate compares every (project, service) and project total of each
// non-skipped period and returns the breaches, sorted by increase desc, and
// the number of comparisons made (pairs with previous spend > 0).
func Evaluate(costs []DailyCost, windows []PeriodWindows, o Options) ([]Finding, int) {
	findings := []Finding{}
	checked := 0
	for _, pw := range windows {
		if pw.SkippedReason != "" {
			continue
		}
		cur, prev := sum(costs, pw.Current), sum(costs, pw.Previous)
		keys := map[key]bool{}
		for k := range cur {
			keys[k] = true
		}
		for k := range prev {
			keys[k] = true
		}
		for k := range keys {
			c, p := cur[k], prev[k]
			isNew := NewSpend(c, p, o.MinAmount)
			if p <= 0 && !isNew {
				continue
			}
			checked++
			if !isNew && !Breach(c, p, o.ThresholdPct, o.MinAmount) {
				continue
			}
			f := Finding{
				Event: EventName, Period: pw.Period, Project: k.project, Service: k.service,
				Current: round2(c), Previous: round2(p), New: isNew,
				ThresholdPct: o.ThresholdPct, Currency: o.Currency,
				WindowStart: pw.Current.Start.UTC().Format(time.RFC3339), WindowEnd: pw.Current.End.UTC().Format(time.RFC3339),
			}
			if !isNew {
				f.IncreasePct = round1((c - p) / p * 100)
			}
			f.Message = message(f, pw)
			findings = append(findings, f)
		}
	}
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.New != b.New {
			return a.New
		}
		if a.IncreasePct != b.IncreasePct {
			return a.IncreasePct > b.IncreasePct
		}
		if a.Period != b.Period {
			return a.Period < b.Period
		}
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		return a.Service < b.Service
	})
	return findings, checked
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }

var periodPhrase = map[string]string{
	PeriodDay:   "day-on-day",
	PeriodWeek:  "week-on-week",
	PeriodMonth: "month-to-date vs the same days of last month",
}

func message(f Finding, pw PeriodWindows) string {
	subject := "Total spend in " + f.Project
	if f.Service != "" {
		subject = "Spend on " + f.Service + " in " + f.Project
	}
	if f.New {
		return fmt.Sprintf("%s started %s: %s %s vs none (%s vs %s)",
			subject, periodPhrase[f.Period], FormatMoney(f.Current), f.Currency,
			windowLabel(pw.Period, pw.Current), windowLabel(pw.Period, pw.Previous))
	}
	return fmt.Sprintf("%s rose %.1f%% %s: %s %s vs %s %s (%s vs %s)",
		subject, f.IncreasePct, periodPhrase[f.Period],
		FormatMoney(f.Current), f.Currency, FormatMoney(f.Previous), f.Currency,
		windowLabel(pw.Period, pw.Current), windowLabel(pw.Period, pw.Previous))
}

func windowLabel(period string, w Window) string {
	switch period {
	case PeriodDay:
		return w.Start.Format("2006-01-02")
	case PeriodWeek:
		return isoweek.Of(w.Start).String()
	}
	if w.Days() <= 0 {
		return w.Start.Format("2006-01")
	}
	return w.Start.Format("2006-01-02") + ".." + w.End.AddDate(0, 0, -1).Format("2006-01-02")
}

// FormatMoney renders v with two decimals and thousands separators (1,234.50).
func FormatMoney(v float64) string {
	s := fmt.Sprintf("%.2f", math.Abs(v))
	intPart, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String() + "." + frac
	if v < 0 && out != "0.00" {
		out = "-" + out
	}
	return out
}

// logLine is the structured stdout entry Cloud Logging parses: severity and
// message become the entry's severity and summary, the rest jsonPayload.
type logLine struct {
	Severity string `json:"severity"`
	Finding
}

// WriteLogLines writes exactly one JSON line per finding, severity WARNING.
func WriteLogLines(w io.Writer, findings []Finding) error {
	for _, f := range findings {
		b, err := json.Marshal(logLine{Severity: "WARNING", Finding: f})
		if err != nil {
			return err
		}
		if _, err := w.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	return nil
}
