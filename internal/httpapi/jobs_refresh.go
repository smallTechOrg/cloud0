package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/monthcost"
	"github.com/smallTechOrg/cloud0/internal/refresh"
)

// POST /api/jobs/refresh is the scheduled form of the dashboard's Refresh
// buttons. It runs, one after another through the same refresh.Runner (and so
// the same one-refresh-at-a-time lock), a week refresh of the current week and
// of the previous week (still settling early in the week), a month refresh of
// the current month and, while it is within CLOUD0_SETTLE_HOURS of its end, of
// the previous month. A step that finds another refresh running is skipped
// (status "skipped"), never waited on; when every step is skipped the job
// answers 409 refresh_in_progress so Cloud Scheduler retries it. A failed
// source is recorded on its run exactly as for POST /api/v1/refresh and the
// job still answers 200.

type jobRefreshStep struct {
	Mode            string  `json:"mode"`   // week | month
	Period          string  `json:"period"` // 2026-W49 | 2026-12
	Status          string  `json:"status"` // run status (ok | partial | failed) or skipped
	RunID           *int64  `json:"run_id"`
	Error           *string `json:"error"`
	Snapshots       int     `json:"snapshots"`
	MetricSnapshots int     `json:"metric_snapshots"`
	MonthSnapshots  int     `json:"month_snapshots"`
	DurationMs      *int64  `json:"duration_ms"`
}

type jobRefreshResponse struct {
	StartedAt  time.Time        `json:"started_at"`
	FinishedAt time.Time        `json:"finished_at"`
	Refreshed  []jobRefreshStep `json:"refreshed"`
}

// jobRefreshPlan lists the requests of one scheduled refresh at now.
func jobRefreshPlan(now time.Time, firstWeek isoweek.Week, settle time.Duration) []refresh.Request {
	cur := isoweek.Current(now)
	reqs := []refresh.Request{{Mode: refresh.ModeWeek, Week: cur}}
	if prev := cur.Prev(); !firstWeek.Valid() || isoweek.Compare(prev, firstWeek) >= 0 {
		reqs = append(reqs, refresh.Request{Mode: refresh.ModeWeek, Week: prev})
	}
	m := monthcost.Of(now)
	reqs = append(reqs, refresh.Request{Mode: refresh.ModeMonth, Month: m})
	if now.Before(m.Start().Add(settle)) {
		reqs = append(reqs, refresh.Request{Mode: refresh.ModeMonth, Month: monthcost.Of(m.Start().AddDate(0, 0, -1))})
	}
	return reqs
}

func (d Deps) handleJobRefresh(w http.ResponseWriter, r *http.Request) *APIError {
	caller, aerr := d.jobCaller(r)
	if aerr != nil {
		return aerr
	}
	var body struct{}
	if aerr := decodeJobsBody(w, r, &body, `Send no body or {}.`); aerr != nil {
		return aerr
	}
	if d.Refresh == nil {
		return ErrInternal(errors.New("refresh runner not configured"))
	}
	out := jobRefreshResponse{StartedAt: d.now().UTC(), Refreshed: []jobRefreshStep{}}
	skipped := 0
	for _, req := range jobRefreshPlan(d.now(), d.Config.FirstWeek, time.Duration(d.Config.SettleHours)*time.Hour) {
		step := jobRefreshStep{Mode: string(req.Mode), Period: req.Week.String()}
		if req.Mode == refresh.ModeMonth {
			step.Period = req.Month.String()
		}
		res, err := d.Refresh.RunRequest(r.Context(), req)
		switch {
		case errors.Is(err, refresh.ErrBusy):
			skipped++
			step.Status = "skipped"
			msg := "Another refresh was running; this step was skipped."
			step.Error = &msg
		case err != nil:
			// Validation (e.g. a clock before CLOUD0_FIRST_WEEK) or a store failure.
			if d.Logger != nil {
				d.Logger.ErrorContext(r.Context(), "jobs.refresh.step", slog.String("mode", step.Mode),
					slog.String("period", step.Period), slog.String("error", err.Error()))
			}
			step.Status = "failed"
			msg := err.Error()
			step.Error = &msg
		default:
			id := res.Run.ID
			step.RunID, step.Status, step.Error, step.DurationMs = &id, string(res.Run.Status), res.Run.Error, res.Run.DurationMs
			step.Snapshots, step.MetricSnapshots, step.MonthSnapshots = len(res.Snapshots), len(res.MetricSnaps), len(res.MonthSnapshots)
		}
		out.Refreshed = append(out.Refreshed, step)
	}
	out.FinishedAt = d.now().UTC()
	if d.Logger != nil {
		d.Logger.InfoContext(r.Context(), "jobs.refresh", slog.String("caller", caller),
			slog.Int("steps", len(out.Refreshed)), slog.Int("skipped", skipped))
	}
	if skipped == len(out.Refreshed) {
		return (&APIError{Status: http.StatusConflict, Code: "refresh_in_progress", Message: "Another refresh is already running; nothing was refreshed."}).
			WithHint("Cloud Scheduler retries a 409; otherwise wait for the current refresh to finish and run the job again.")
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
