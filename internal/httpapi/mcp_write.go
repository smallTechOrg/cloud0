package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/refresh"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/zer0"
)

// MCP write tools (Linear SMA-107). They carry no readOnlyHint, so Zer0
// shows the person a Confirm/Cancel card and calls them only after Confirm.
// Each reuses what the web UI calls (saveAnnotation, runRefresh, the alerts
// engine), needs the role the web UI needs for the same change (auth.go:
// editor, admin for refresh and infra pull requests), and writes one audit
// log line (auditMCPWrite: sub, tool, ids; never tokens or note text).

const (
	// mcpRefreshCooldown: refresh_week runs BigQuery, so it is refused while
	// any refresh (manual, scheduled or MCP) started less than this ago.
	mcpRefreshCooldown = 15 * time.Minute
	mcpPageAlerts      = "alerts"
)

var (
	propAsker = strProp("Slack user id of the person asking (filled in by Zer0; recorded in cloud0's audit log).")
	// A Cloud Monitoring alert policy resource name.
	policyNameRe = regexp.MustCompile(`^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/alertPolicies/[A-Za-z0-9_-]{1,64}$`)
)

const mcpWriteNote = " This changes cloud0: Zer0 asks the person to confirm first."

var mcpToolSetWeekNote = mcpTool{
	name: "set_week_note",
	description: "Use to add or edit the human note on one week of the GCP cost dashboard (for example why spend spiked). `note` replaces the week's note, or with append=true is added below the existing one; an empty note with append=false deletes it. Returns the note before and after. Needs the cloud0 editor role." +
		mcpWriteNote + mcpLink,
	schema: required(objSchema(map[string]any{
		"week":           strProp("ISO week, e.g. 2026-W43 (required)."),
		"note":           strProp(fmt.Sprintf("The note text, at most %d characters (required). Empty deletes the note unless append is true.", store.MaxAnnotationLen)),
		"append":         map[string]any{"type": "boolean", "description": "Add the text below the existing note instead of replacing it (default false)."},
		"asker_slack_id": propAsker,
	}), "week", "note"),
	page:    mcpPageCost,
	minRole: zer0.RoleEditor,
	write:   true,
	audit:   []string{"week", "action"},
	run:     mcpSetWeekNote,
}

var mcpToolReviewAnomaly = mcpTool{
	name: "review_anomaly",
	description: "Use to acknowledge or dismiss an anomaly flag (a week, or one service in it, whose week-over-week change crossed the thresholds; see get_anomalies), or to reopen it (state=open). Omit `service` for the week's total flag. The flag must exist in that week and scope. get_anomalies then shows the review (state, reason, who, when). Needs the cloud0 editor role." +
		mcpWriteNote + mcpLink,
	schema: required(objSchema(map[string]any{
		"week":           strProp("ISO week of the flag, e.g. 2026-W43 (required)."),
		"service":        strProp("The flagged service, as named by get_anomalies (case does not matter). Omit for the week's total."),
		"scope":          propScope,
		"state":          map[string]any{"type": "string", "enum": []string{store.ReviewAcknowledged, store.ReviewDismissed, "open"}, "description": "acknowledged (seen, being handled), dismissed (expected, not a problem) or open (clear the review). Required."},
		"reason":         strProp(fmt.Sprintf("Optional short reason, at most %d characters.", store.MaxReviewReasonLen)),
		"asker_slack_id": propAsker,
	}), "week", "state"),
	page:    mcpPageCost,
	minRole: zer0.RoleEditor,
	write:   true,
	audit:   []string{"week", "scope", "service", "state"},
	run:     mcpReviewAnomaly,
}

var mcpToolRefreshWeek = mcpTool{
	name: "refresh_week",
	description: fmt.Sprintf("Use when someone asks to refresh or re-fetch one week's GCP cost data now: runs the BigQuery billing query for that ISO week and stores a new snapshot (the read tools then answer from it). Costs BigQuery money, so it is limited: refused while any refresh started less than %d minutes ago, or while one is running. Needs the cloud0 admin role.", int(mcpRefreshCooldown/time.Minute)) +
		mcpWriteNote + mcpLink,
	schema: objSchema(map[string]any{
		"week":           strProp("ISO week, e.g. 2026-W43. Default: the current week."),
		"asker_slack_id": propAsker,
	}),
	page:    mcpPageCost,
	minRole: zer0.RoleAdmin,
	write:   true,
	audit:   []string{"week", "run_id"},
	run:     mcpRefreshWeek,
}

var mcpToolProposeAlertChange = mcpTool{
	name: "propose_alert_change",
	description: "Use to turn a cloud0-managed Cloud Monitoring alert policy on or off. Nothing changes in GCP directly: cloud0 opens a pull request on the Terraform infra repo (as in the web UI's Alerts tab) and returns its link; the change applies when the pull request is merged and applied. Only policies cloud0 manages (label managed-by=cloud0) can be changed. Needs the cloud0 admin role." +
		mcpWriteNote + " The result includes `url`, a link to the cloud0 Alerts page, and `pr_url`.",
	schema: required(objSchema(map[string]any{
		"policy":         strProp("Full alert policy name, e.g. projects/my-project/alertPolicies/123 (required)."),
		"change":         map[string]any{"type": "string", "enum": []string{alerting.ActionEnable, alerting.ActionDisable}, "description": "enable or disable (required)."},
		"asker_slack_id": propAsker,
	}), "policy", "change"),
	page:    mcpPageAlerts,
	minRole: zer0.RoleAdmin,
	write:   true,
	audit:   []string{"policy", "change", "pr_number"},
	run:     mcpProposeAlertChange,
}

// auditMCPWrite logs one line per write call: who (sub, tenant), the tool,
// the Slack asker, the ids named by tool.audit (from the result, else the
// arguments) and the outcome. Never tokens, note text or reasons.
func (d Deps) auditMCPWrite(ctx context.Context, tool *mcpTool, args, out map[string]any, err error) {
	attrs := []any{"tool", tool.name}
	if id := mcpWho(ctx); id != nil {
		attrs = append(attrs, "sub", id.Subject, "tenant", id.Tenant, "role", id.Role())
	}
	if s, ok := args["asker_slack_id"].(string); ok && s != "" {
		attrs = append(attrs, "asker_slack_id", s)
	}
	for _, k := range tool.audit {
		v, ok := out[k]
		if !ok {
			v, ok = args[k]
		}
		if ok && v != nil {
			attrs = append(attrs, k, v)
		}
	}
	var ue mcpUserError
	switch {
	case err == nil:
		attrs = append(attrs, "outcome", "ok")
	case errors.As(err, &ue):
		attrs = append(attrs, "outcome", "refused", "reason", ue.Error())
	default:
		attrs = append(attrs, "outcome", "error")
	}
	d.Logger.Info("mcp write", attrs...)
}

func argBool(args map[string]any, key string) (bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, mcpUserError(key + " must be true or false")
	}
	return b, nil
}

// argRawString is argString without trimming (note text is stored verbatim);
// required reports a missing key.
func argRawString(args map[string]any, key string) (string, bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", true, mcpUserError(key + " must be a string")
	}
	return s, true, nil
}

func mcpSetWeekNote(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	week, err := d.mcpWeek(args, false)
	if err != nil {
		return nil, err
	}
	note, present, err := argRawString(args, "note")
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, mcpUserError(`note is required (send "" with append=false to delete the note)`)
	}
	appendNote, err := argBool(args, "append")
	if err != nil {
		return nil, err
	}
	prev := ""
	if a, err := store.GetAnnotation(ctx, d.Store.DB, week); err == nil {
		prev = a.Body
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	body := note
	if appendNote {
		if strings.TrimSpace(note) == "" {
			return nil, mcpUserError("note is empty: there is nothing to append")
		}
		if strings.TrimSpace(prev) != "" {
			body = strings.TrimRight(prev, "\n") + "\n\n" + note
		}
	}
	a, aerr := d.saveAnnotation(ctx, week, body)
	if aerr != nil {
		return nil, mcpAPIErr(aerr)
	}
	action := "updated"
	switch {
	case strings.TrimSpace(body) == "" && prev == "":
		action = "unchanged"
	case strings.TrimSpace(body) == "":
		action = "deleted"
	case prev == "":
		action = "created"
	case prev == body:
		action = "unchanged"
	}
	out := map[string]any{"week": week.String(), "action": action, "note": a.Body, "updated_at": a.UpdatedAt}
	pv, tr := truncRunes(prev, mcpMaxNoteChars)
	out["previous_note"], out["previous_note_truncated"] = pv, tr
	return out, nil
}

func mcpReviewAnomaly(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	week, err := d.mcpWeek(args, false)
	if err != nil {
		return nil, err
	}
	scope, err := d.mcpScope(args)
	if err != nil {
		return nil, err
	}
	service, err := argString(args, "service")
	if err != nil {
		return nil, err
	}
	state, err := argString(args, "state")
	if err != nil {
		return nil, err
	}
	if state != store.ReviewAcknowledged && state != store.ReviewDismissed && state != "open" {
		return nil, mcpUserError("state must be acknowledged, dismissed or open")
	}
	reason, err := argString(args, "reason")
	if err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(reason) > store.MaxReviewReasonLen {
		return nil, mcpUserError(fmt.Sprintf("reason is longer than %d characters", store.MaxReviewReasonLen))
	}
	t, err := d.mcpTable(ctx, week, week, scope)
	if err != nil {
		return nil, err
	}
	row := t.Rows[0]
	item := ""
	if service == "" {
		if !row.Flagged {
			return nil, mcpUserError(fmt.Sprintf("%s (scope %s) is not flagged as an anomaly; get_anomalies lists the flags", week, scope))
		}
	} else {
		flagged, _ := services(t, row, true, mcpMaxServices)
		names := make([]string, 0, len(flagged))
		for _, s := range flagged {
			name := s["service"].(string)
			names = append(names, name)
			if strings.EqualFold(name, service) {
				item = name
			}
		}
		if item == "" {
			msg := fmt.Sprintf("%s is not flagged in %s (scope %s)", service, week, scope)
			if len(names) > 0 {
				msg += "; flagged services: " + strings.Join(names, ", ")
			}
			return nil, mcpUserError(msg)
		}
	}
	who := mcpWho(ctx)
	if who == nil { // mcpCall always sets it; guard for direct callers
		return nil, mcpUserError(mcpNoIdentity)
	}
	out := map[string]any{"week": week.String(), "scope": scope, "service": nil, "state": state}
	if item != "" {
		out["service"] = item
	}
	if state == "open" {
		if err := store.DeleteAnomalyReview(ctx, d.Store.DB, week, scope, item); err != nil {
			return nil, err
		}
		out["review"] = nil
		return out, nil
	}
	rv, err := store.SetAnomalyReview(ctx, d.Store.DB, week, store.AnomalyReview{Scope: scope, Item: item, State: state,
		Reason: reason, BySub: who.Subject, ByEmail: who.Email}, d.now())
	if err != nil {
		return nil, err
	}
	out["review"] = reviewView(rv)
	return out, nil
}

func reviewView(r store.AnomalyReview) map[string]any {
	m := map[string]any{"state": r.State, "by": r.ByEmail, "updated_at": r.UpdatedAt}
	if r.ByEmail == "" {
		m["by"] = r.BySub
	}
	if r.Reason != "" {
		m["reason"] = r.Reason
	}
	return m
}

func mcpRefreshWeek(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	ws, err := argString(args, "week")
	if err != nil {
		return nil, err
	}
	if ws == "" {
		ws = isoweek.Current(d.now()).String()
	}
	week, aerr := parseWeek(ws)
	if aerr != nil {
		return nil, apiToUser(aerr)
	}
	limit := fmt.Sprintf("refresh_week runs at most once every %d minutes (any refresh counts).", int(mcpRefreshCooldown/time.Minute))
	runs, err := store.ListRuns(ctx, d.Store.DB, 1)
	if err != nil {
		return nil, err
	}
	now := d.now()
	if len(runs) > 0 {
		if next := runs[0].StartedAt.Add(mcpRefreshCooldown); now.Before(next) {
			return nil, mcpUserError(fmt.Sprintf("Not refreshed: the last refresh (run %d, %s) started at %s. %s Try again after %s.",
				runs[0].ID, runs[0].Trigger, runs[0].StartedAt.UTC().Format(time.RFC3339), limit, next.UTC().Format(time.RFC3339)))
		}
	}
	res, aerr := d.runRefresh(ctx, refresh.Request{Mode: refresh.ModeWeek, Week: week})
	if aerr != nil {
		return nil, mcpAPIErr(aerr)
	}
	run := res.Run.WithoutSQL()
	var billed int64
	for _, s := range run.Sources {
		if s.BytesBilled != nil {
			billed += *s.BytesBilled
		}
	}
	return map[string]any{
		"week": week.String(), "run_id": run.ID, "status": run.Status, "started_at": run.StartedAt, "finished_at": run.FinishedAt,
		"duration_ms": run.DurationMs, "error": run.Error, "bytes_billed": billed, "snapshots": res.Snapshots,
		"rate_limit": limit, "next_refresh_allowed_at": run.StartedAt.Add(mcpRefreshCooldown),
	}, nil
}

func mcpProposeAlertChange(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	policy, err := argString(args, "policy")
	if err != nil {
		return nil, err
	}
	if !policyNameRe.MatchString(policy) {
		return nil, mcpUserError("policy must be a full alert policy name, e.g. projects/my-project/alertPolicies/123")
	}
	change, err := argString(args, "change")
	if err != nil {
		return nil, err
	}
	if change != alerting.ActionEnable && change != alerting.ActionDisable {
		return nil, mcpUserError("change must be enable or disable")
	}
	eng, aerr := d.alertsEngine()
	if aerr != nil {
		return nil, apiToUser(aerr)
	}
	if !d.Alerts.Writable {
		return nil, apiToUser(d.errWritesNotConfigured())
	}
	pv, err := eng.Preview(ctx, alerting.PreviewRequest{Kind: alerting.TargetPolicy, Action: change, Target: policy})
	if err != nil {
		return nil, mcpAPIErr(d.mapAlertsError(err, alerting.TargetPolicy, projectOf(policy), policy))
	}
	var cur struct {
		Enabled     *bool  `json:"enabled"`
		DisplayName string `json:"displayName"`
	}
	_ = json.Unmarshal(pv.Current, &cur)
	if cur.Enabled != nil && *cur.Enabled == (change == alerting.ActionEnable) {
		return nil, mcpUserError(fmt.Sprintf("The policy is already %sd; no pull request was opened.", change))
	}
	res, err := eng.Apply(ctx, alerting.ApplyRequest{PreviewToken: pv.PreviewToken})
	if err != nil {
		return nil, mcpAPIErr(d.mapAlertsError(err, alerting.TargetPolicy, projectOf(policy), policy))
	}
	files := make([]string, 0, len(res.Files))
	for _, f := range res.Files {
		files = append(files, f.Path)
	}
	warnings := res.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return map[string]any{
		"policy": policy, "display_name": cur.DisplayName, "change": change, "status": res.Status,
		"pr_url": res.PRURL, "pr_number": res.PRNumber, "branch": res.Branch, "files": files, "warnings": warnings,
		"message": "Proposed as a pull request on the infra repo; nothing changes in GCP until it is merged and applied.",
	}, nil
}
