// Package summary computes GET /api/v1/summary: independent health checks
// (broken Cloud Run resources, open incidents, spend increases, budgets,
// unattributed cost, alert coverage, stuck infra-repo changes, stale data,
// errors, rightsizing), each with a status, a one-line explanation, its key
// number and a link to the tab holding the details.
//
// Run executes the checks concurrently, each under its own timeout; a check
// whose source fails, times out or panics becomes "unknown" with the error,
// never failing the whole summary. The evaluation functions (checks.go) are
// pure so they are unit-tested without any source.
package summary

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Status of one check.
type Status string

const (
	StatusCritical Status = "critical"
	StatusWarning  Status = "warning"
	StatusUnknown  Status = "unknown"
	StatusOK       Status = "ok"
)

// Units of Check.Value.
const (
	UnitCount    = "count"
	UnitCurrency = "currency"
	UnitPercent  = "percent"
	UnitHours    = "hours"
)

// Item is one detail line of a check (a broken job, an incident, a breach…).
type Item struct {
	Label  string `json:"label"`
	Detail string `json:"detail"`
	Link   string `json:"link,omitempty"`
}

// Check is one line of the summary.
type Check struct {
	ID     string   `json:"id"`
	Status Status   `json:"status"`
	Title  string   `json:"title"`
	Detail string   `json:"detail"`
	Value  *float64 `json:"value"`
	Unit   string   `json:"unit,omitempty"`
	Items  []Item   `json:"items"`
	// Link is an in-app tab ("#incidents") or an external URL.
	Link  string `json:"link"`
	Error string `json:"error,omitempty"`
}

// Counts is the number of checks per status.
type Counts struct {
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
	Unknown  int `json:"unknown"`
	OK       int `json:"ok"`
}

// Response is the body of GET /api/v1/summary.
type Response struct {
	GeneratedAt time.Time `json:"generated_at"`
	Currency    string    `json:"currency"`
	Checks      []Check   `json:"checks"`
	Counts      Counts    `json:"counts"`
}

// Checker computes one check. Run returns the evaluated check; an error makes
// it unknown (ID, Title and Link come from the Checker then).
type Checker struct {
	ID    string
	Title string
	Link  string
	Run   func(ctx context.Context) (Check, error)
}

// DefaultTimeout bounds each check.
const DefaultTimeout = 20 * time.Second

func rank(s Status) int {
	switch s {
	case StatusCritical:
		return 0
	case StatusWarning:
		return 1
	case StatusUnknown:
		return 2
	}
	return 3
}

// Unknown is the check reported when a source fails.
func Unknown(c Checker, err error) Check {
	return Check{ID: c.ID, Status: StatusUnknown, Title: c.Title, Detail: "Could not be checked: " + err.Error(),
		Items: []Item{}, Link: c.Link, Error: err.Error()}
}

func runOne(ctx context.Context, c Checker, timeout time.Duration) (out Check) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan Check, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- Unknown(c, fmt.Errorf("internal error: %v", p))
			}
		}()
		chk, err := c.Run(ctx)
		if err != nil {
			done <- Unknown(c, err)
			return
		}
		done <- chk
	}()
	select {
	case out = <-done:
	case <-ctx.Done():
		out = Unknown(c, fmt.Errorf("timed out after %s", timeout))
	}
	if out.ID == "" {
		out.ID = c.ID
	}
	if out.Title == "" {
		out.Title = c.Title
	}
	if out.Link == "" {
		out.Link = c.Link
	}
	if out.Items == nil {
		out.Items = []Item{}
	}
	if out.Status == "" {
		out.Status = StatusUnknown
	}
	return out
}

// Run executes every checker concurrently (each bounded by timeout; 0 means
// DefaultTimeout) and returns the checks ordered critical, warning, unknown,
// ok, keeping the checkers' order within a status.
func Run(ctx context.Context, now time.Time, currency string, timeout time.Duration, checkers []Checker) Response {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	checks := make([]Check, len(checkers))
	var wg sync.WaitGroup
	for i, c := range checkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			checks[i] = runOne(ctx, c, timeout)
		}()
	}
	wg.Wait()
	sort.SliceStable(checks, func(i, j int) bool { return rank(checks[i].Status) < rank(checks[j].Status) })
	resp := Response{GeneratedAt: now.UTC().Truncate(time.Second), Currency: currency, Checks: checks}
	for _, c := range checks {
		switch c.Status {
		case StatusCritical:
			resp.Counts.Critical++
		case StatusWarning:
			resp.Counts.Warning++
		case StatusUnknown:
			resp.Counts.Unknown++
		default:
			resp.Counts.OK++
		}
	}
	return resp
}
