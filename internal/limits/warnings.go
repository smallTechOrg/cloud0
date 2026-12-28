package limits

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/smallTechOrg/cloud0/internal/alertlog"
)

// WarningEvent tags every warning (its cloud0_event field). Alerts are not
// one log line per warning: see AlertLines.
const WarningEvent = "limit_warning"

// Warning is one allowance at or above the warn threshold (level near or
// over), as logged by the daily check.
type Warning struct {
	Message   string  `json:"message"`
	Event     string  `json:"cloud0_event"`
	LimitID   string  `json:"limit_id"`
	Service   string  `json:"service"`
	Label     string  `json:"label"`
	Unit      string  `json:"unit"`
	Month     string  `json:"month"`
	Level     string  `json:"level"`
	Used      float64 `json:"used"`
	Projected float64 `json:"projected"`
	Allowance float64 `json:"allowance"`
	UsedPct   float64 `json:"used_pct"`
	Pct       float64 `json:"pct"` // projected share of the allowance, as graded
	WarnPct   float64 `json:"warn_pct"`
	Source    string  `json:"source"`
	// BilledCost is the month's gross cost of the SKU (catalog rows only).
	BilledCost *float64 `json:"billed_cost,omitempty"`
	Currency   string   `json:"currency,omitempty"`
	// Alerted is true when this run logged the warning: the first time the
	// allowance reached this level in the month (near, then over).
	Alerted bool `json:"alerted"`
}

// AlertedSettingPrefix keys the level each allowance was last alerted at:
// setting "alerted.limit.<id>" = "<month>:<level>".
const AlertedSettingPrefix = "alerted.limit."

// ShouldAlert reports whether a warning at level in month is new given the
// stored "<month>:<level>" of the last alert: once at near, once at over.
func ShouldAlert(stored, month, level string) bool {
	m, l, ok := strings.Cut(stored, ":")
	if !ok || m != month {
		return true
	}
	return l == LevelNear && level == LevelOver
}

// NewWarning builds the warning (and its message) for an evaluated row.
// billed (may be nil) is the month's gross cost so far, in currency.
func NewWarning(id, service, label, unit, month, source string, s Status, warnPct float64, billed *float64, currency string) Warning {
	w := Warning{Event: WarningEvent, LimitID: id, Service: service, Label: label, Unit: unit, Month: month,
		Level: s.Level, Used: s.Used, Projected: s.Projected, Allowance: s.Allowance, Pct: round1(s.Pct),
		WarnPct: warnPct, Source: source, BilledCost: billed, Currency: currency}
	if s.Allowance > 0 {
		w.UsedPct = round1(s.Used / s.Allowance * 100)
	}
	subject := service + " · " + label
	switch {
	case w.UsedPct >= 100:
		w.Message = fmt.Sprintf("%s: free tier used up in %s — %s of %s %s (%.0f%%); usage beyond it is billed; projected %s by month end",
			subject, month, Quantity(s.Used), Quantity(s.Allowance), unit, w.UsedPct, Quantity(s.Projected))
		if billed != nil {
			w.Message += fmt.Sprintf("; billed so far %s %s", Quantity(*billed), currency)
		}
	case w.UsedPct >= warnPct:
		w.Message = fmt.Sprintf("%s: %.0f%% of the %s %s free tier used in %s (%s); projected %s by month end (%.0f%%)",
			subject, w.UsedPct, Quantity(s.Allowance), unit, month, Quantity(s.Used), Quantity(s.Projected), w.Pct)
	default:
		w.Message = fmt.Sprintf("%s: on course to use %.0f%% of the %s %s free tier in %s (%s used so far, %.0f%%)",
			subject, w.Pct, Quantity(s.Allowance), unit, month, Quantity(s.Used), w.UsedPct)
	}
	return w
}

// Warns reports whether a status level calls for a warning.
func Warns(level string) bool { return level == LevelNear || level == LevelOver }

// Quantity renders v with thousands separators and at most two decimals.
func Quantity(v float64) string {
	s := strconv.FormatFloat(math.Abs(math.Round(v*100)/100), 'f', -1, 64)
	intPart, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	if v < 0 && s != "0" {
		b.WriteByte('-')
	}
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if hasFrac {
		b.WriteString("." + frac)
	}
	return b.String()
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// AlertLines groups the alerted warnings into one alert line per level:
// "used up" (over) first, highest billed cost first, then "at the warn
// threshold" (near), highest projected share first.
func AlertLines(ws []Warning) []alertlog.Line {
	var out []alertlog.Line
	for _, lv := range []struct{ level, kind string }{{LevelOver, alertlog.KindFreeTierOver}, {LevelNear, alertlog.KindFreeTierNear}} {
		var sel []Warning
		for _, w := range ws {
			if w.Alerted && w.Level == lv.level {
				sel = append(sel, w)
			}
		}
		if len(sel) == 0 {
			continue
		}
		billed := func(w Warning) float64 {
			if w.BilledCost == nil {
				return 0
			}
			return *w.BilledCost
		}
		sort.SliceStable(sel, func(i, j int) bool {
			if lv.level == LevelOver && billed(sel[i]) != billed(sel[j]) {
				return billed(sel[i]) > billed(sel[j])
			}
			return sel[i].Pct > sel[j].Pct
		})
		items := make([]alertlog.Item, len(sel))
		for i, w := range sel {
			short := fmt.Sprintf("%s · %s %.0f%% used, %.0f%% projected", w.Service, w.Label, w.UsedPct, w.Pct)
			if lv.level == LevelOver {
				short = fmt.Sprintf("%s · %s %.0f%% used", w.Service, w.Label, w.UsedPct)
				if w.BilledCost != nil {
					short += fmt.Sprintf(" (billed %s %s)", Quantity(*w.BilledCost), w.Currency)
				}
			}
			items[i] = alertlog.Item{Short: short, Long: w.Message}
		}
		title := fmt.Sprintf("Free tier used up in %s", sel[0].Month)
		if lv.level == LevelNear {
			title = fmt.Sprintf("Free tier %.0f%% used in %s", sel[0].WarnPct, sel[0].Month)
		}
		out = append(out, alertlog.New(lv.kind, title, items, sel))
	}
	return out
}
