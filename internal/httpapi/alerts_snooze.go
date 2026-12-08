package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/store"
)

// Snoozes are the deliberate exception to "alert config changes are pull
// requests on the infra repo": a snooze is short-lived operational state, so
// cloud0 writes it straight to Cloud Monitoring with its own service account
// (which needs roles/monitoring.snoozeEditor). Every create and end is
// recorded in change_history (kind "snooze") with the signed-in person as
// actor, and logged.

const (
	snoozeEditorRole     = "roles/monitoring.snoozeEditor"
	maxSnoozeReasonRunes = 500
	maxSnoozeNameRunes   = 100
	// maxSnoozePolicies is Cloud Monitoring's limit on policies per snooze.
	maxSnoozePolicies    = 16
	defaultSnoozeDisplay = "Snoozed from cloud0"
)

var (
	snoozePolicyRE = regexp.MustCompile(`^projects/([^/]+)/alertPolicies/([A-Za-z0-9_-]{1,128})$`)
	snoozeIDRE     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

func (d Deps) registerAlertsSnooze(r *router) {
	r.handle(http.MethodPost, apiPrefix+"/alerts/snoozes", d.handleSnoozeCreate)
	r.handle(http.MethodPost, apiPrefix+"/alerts/snoozes/{project}/{id}/end", d.handleSnoozeEnd)
}

// SnoozeCreateRequest is the body of POST /alerts/snoozes.
type SnoozeCreateRequest struct {
	PolicyNames     []string `json:"policy_names"`
	DurationSeconds int      `json:"duration_seconds"`
	DisplayName     string   `json:"display_name"`
	Reason          string   `json:"reason"`
}

// SnoozeEndRequest is the (optional) body of POST /alerts/snoozes/{project}/{id}/end.
type SnoozeEndRequest struct {
	Reason string `json:"reason"`
}

// SnoozeWriteResponse answers both snooze writes.
type SnoozeWriteResponse struct {
	Snooze          alerting.Snooze `json:"snooze"`
	ChangeHistoryID int64           `json:"change_history_id"` // 0 when the history write failed
	Warnings        []string        `json:"warnings"`
}

// snoozeWriter is the 503 gate of the snooze writes.
func (d Deps) snoozeWriter() *APIError {
	if d.Alerts == nil || d.Alerts.Snoozes == nil {
		return errAlertsUnavailable()
	}
	if !d.Alerts.SnoozeWritable {
		return errSnoozesNotWritable()
	}
	return nil
}

func errSnoozesNotWritable() *APIError {
	return (&APIError{Status: http.StatusServiceUnavailable, Code: "alerts_not_configured",
		Message: "Snooze writes are not enabled on this server."}).
		WithHint("cloud0 creates and ends snoozes with its own service account; build the snooze client with write access (see README → Alerts setup) and grant that account " + snoozeEditorRole + ".")
}

// actorOf names who made a change: the signed-in person's email (or name,
// or subject) when known, otherwise "unknown".
func actorOf(r *http.Request) string {
	p := principalFrom(r.Context())
	if p == nil {
		return "unknown"
	}
	for _, s := range []string{p.Email, p.Name, p.Sub} {
		if s = strings.TrimSpace(s); s != "" {
			return truncate(s, 200)
		}
	}
	return "unknown"
}

// validateSnoozeCreate checks the body and returns the snooze's project and
// its de-duplicated policy names.
func (d Deps) validateSnoozeCreate(req *SnoozeCreateRequest) (string, []string, *APIError) {
	if len(req.PolicyNames) == 0 {
		return "", nil, errInvalidParams("policy_names must name at least one alert policy (projects/<project>/alertPolicies/<id>).")
	}
	if len(req.PolicyNames) > maxSnoozePolicies {
		return "", nil, errInvalidParams("A snooze can name at most 16 policies.")
	}
	project := ""
	var names []string
	for _, n := range req.PolicyNames {
		n = strings.TrimSpace(n)
		m := snoozePolicyRE.FindStringSubmatch(n)
		if m == nil {
			return "", nil, errInvalidParams("policy name " + quoteShort(n) + " must look like projects/<project>/alertPolicies/<id>.")
		}
		if !slices.Contains(d.Config.Projects, m[1]) {
			return "", nil, errInvalidParams("policy " + quoteShort(n) + " is not in a project cloud0 is configured for (" + strings.Join(d.Config.Projects, ", ") + ").")
		}
		if project == "" {
			project = m[1]
		} else if m[1] != project {
			return "", nil, errInvalidParams("All policies of one snooze must be in the same project; create one snooze per project.")
		}
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if req.DurationSeconds < alertingSnoozeMin || req.DurationSeconds > alertingSnoozeMax {
		return "", nil, errInvalidParams("duration_seconds must be between 300 (5 minutes) and 2592000 (30 days).")
	}
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if req.DisplayName == "" {
		req.DisplayName = defaultSnoozeDisplay
	}
	if utf8.RuneCountInString(req.DisplayName) > maxSnoozeNameRunes {
		return "", nil, errInvalidParams("display_name is longer than 100 characters.")
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if utf8.RuneCountInString(req.Reason) > maxSnoozeReasonRunes {
		return "", nil, errInvalidParams("reason is longer than 500 characters.")
	}
	return project, names, nil
}

// Bounds of duration_seconds (spec/api.md; same as monclient's SnoozeMin/MaxSeconds).
const (
	alertingSnoozeMin = 300
	alertingSnoozeMax = 30 * 24 * 3600
)

func (d Deps) handleSnoozeCreate(w http.ResponseWriter, r *http.Request) *APIError {
	var req SnoozeCreateRequest
	if aerr := decodeAlertsBody(w, r, &req); aerr != nil {
		return aerr
	}
	if aerr := d.snoozeWriter(); aerr != nil {
		return aerr
	}
	project, names, aerr := d.validateSnoozeCreate(&req)
	if aerr != nil {
		return aerr
	}
	actor := actorOf(r)
	sn, err := d.Alerts.Snoozes.Create(r.Context(), alerting.SnoozeDraft{
		Project: project, DisplayName: req.DisplayName, PolicyNames: names, DurationSeconds: req.DurationSeconds,
	})
	if err != nil {
		d.logSnooze(r, "alerts.snooze.create_failed", actor, project, names, req.DurationSeconds, req.Reason, "", err)
		return d.snoozeErr(err, project)
	}
	sn.PolicyNames = nz(sn.PolicyNames)
	d.logSnooze(r, "alerts.snooze.created", actor, project, names, req.DurationSeconds, req.Reason, sn.Name, nil)
	after, _ := json.Marshal(map[string]any{
		"snooze": sn, "policy_names": names, "duration_seconds": req.DurationSeconds, "reason": req.Reason,
		"via": "cloud_monitoring_direct",
	})
	target := sn.Name
	if target == "" {
		target = names[0]
	}
	writeJSON(w, http.StatusOK, d.recordSnooze(r, actor, alerting.ActionCreate, target, nil, after, sn))
	return nil
}

func (d Deps) handleSnoozeEnd(w http.ResponseWriter, r *http.Request) *APIError {
	var req SnoozeEndRequest
	if r.ContentLength != 0 {
		if aerr := decodeAlertsBody(w, r, &req); aerr != nil {
			return aerr
		}
	}
	if aerr := d.snoozeWriter(); aerr != nil {
		return aerr
	}
	project, id := r.PathValue("project"), r.PathValue("id")
	if !slices.Contains(d.Config.Projects, project) {
		return ErrNotFound("No snooze " + quote(project+"/"+id) + ": the project is not configured.")
	}
	if !snoozeIDRE.MatchString(id) {
		return errInvalidParams("The snooze id " + quoteShort(id) + " is not valid.")
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if utf8.RuneCountInString(req.Reason) > maxSnoozeReasonRunes {
		return errInvalidParams("reason is longer than 500 characters.")
	}
	name := "projects/" + project + "/snoozes/" + id
	actor := actorOf(r)
	sn, err := d.Alerts.Snoozes.End(r.Context(), name, d.now())
	if err != nil {
		d.logSnooze(r, "alerts.snooze.end_failed", actor, project, nil, 0, req.Reason, name, err)
		return d.snoozeErr(err, project)
	}
	sn.PolicyNames = nz(sn.PolicyNames)
	d.logSnooze(r, "alerts.snooze.ended", actor, project, sn.PolicyNames, 0, req.Reason, name, nil)
	after, _ := json.Marshal(map[string]any{"snooze": sn, "policy_names": sn.PolicyNames, "reason": req.Reason, "via": "cloud_monitoring_direct"})
	writeJSON(w, http.StatusOK, d.recordSnooze(r, actor, alerting.ActionEnd, name, nil, after, sn))
	return nil
}

// recordSnooze appends the change_history row. The snooze is already written
// in Cloud Monitoring, so a failed history write is a warning, not an error.
func (d Deps) recordSnooze(r *http.Request, actor, action, target string, before, after json.RawMessage, sn alerting.Snooze) SnoozeWriteResponse {
	res := SnoozeWriteResponse{Snooze: sn, Warnings: []string{}}
	if d.Store == nil {
		res.Warnings = append(res.Warnings, "Change history is not configured: this change was not logged.")
		return res
	}
	entry, err := store.InsertChange(r.Context(), d.Store.DB, store.NewChange{
		At: d.now(), Actor: actor, Kind: alerting.TargetSnooze, Action: action, Target: target, Before: before, After: after,
	})
	if err != nil {
		if d.Logger != nil {
			d.Logger.ErrorContext(r.Context(), "alerts.snooze.history_failed", slog.String("target", target), slog.String("error", err.Error()))
		}
		res.Warnings = append(res.Warnings, "The snooze was saved in Cloud Monitoring but could not be written to the change history.")
		return res
	}
	res.ChangeHistoryID = entry.ID
	return res
}

// snoozeErr maps a snooze write error; a permission error names the role the
// service account is missing.
func (d Deps) snoozeErr(err error, project string) *APIError {
	if errors.Is(err, alerting.ErrNotConfigured) {
		return errSnoozesNotWritable()
	}
	ae := d.mapAlertsError(err, alerting.TargetSnooze, project, "")
	if ae.Code == "permission_denied" {
		ae.Message = "cloud0's service account may not change snoozes in " + project + ": it needs " + snoozeEditorRole + "."
		ae.WithHint("Grant " + snoozeEditorRole + " to the cloud0 service account on " + project + " (in the infra repo), then retry.")
	}
	return ae
}

// logSnooze writes one structured line per snooze write: identifiers, the
// actor, the duration and the reason (free text, sanitised and capped).
func (d Deps) logSnooze(r *http.Request, msg, actor, project string, policies []string, seconds int, reason, name string, err error) {
	if d.Logger == nil {
		return
	}
	attrs := []any{slog.String("actor", actor), slog.String("project", project), slog.String("snooze", name),
		slog.Any("policies", policies), slog.Int("duration_seconds", seconds), slog.String("reason", redactSecrets(truncate(reason, 200)))}
	if err != nil {
		_, code := alerting.CodeFor(err)
		attrs = append(attrs, slog.String("code", code), slog.String("error", redactSecrets(err.Error())))
		d.Logger.WarnContext(r.Context(), msg, attrs...)
		return
	}
	d.Logger.InfoContext(r.Context(), msg, attrs...)
}
