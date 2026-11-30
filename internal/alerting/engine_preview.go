package alerting

import (
	"context"
	"fmt"
	"strings"
)

// ---- uptime checks ----------------------------------------------------------

func engUptimeBody(d UptimeDraft, managed bool) map[string]any {
	scheme := d.UseSSL
	body := map[string]any{
		"displayName": d.DisplayName,
		"monitoredResource": map[string]any{
			"type":   "uptime_url",
			"labels": map[string]any{"host": d.Host, "project_id": d.Project},
		},
		"httpCheck": map[string]any{
			"requestMethod": "GET",
			"useSsl":        scheme,
			"validateSsl":   scheme,
			"path":          d.Path,
			"port":          d.Port,
		},
		"period":  fmt.Sprintf("%ds", d.PeriodSeconds),
		"timeout": fmt.Sprintf("%ds", d.TimeoutSeconds),
	}
	if d.ContentMatch != "" {
		body["contentMatchers"] = []any{map[string]any{"content": d.ContentMatch, "matcher": "CONTAINS_STRING"}}
	}
	if managed {
		body["userLabels"] = map[string]any{LabelManagedBy: LabelManagedByVal}
	}
	return body
}

func engNormalizeUptime(d UptimeDraft, project string) (UptimeDraft, error) {
	if d.Project == "" {
		d.Project = project
	}
	if d.Project == "" {
		return d, engInvalid("uptime check needs a project")
	}
	if strings.TrimSpace(d.DisplayName) == "" {
		return d, engInvalid("display_name is required")
	}
	if d.Host == "" || strings.ContainsAny(d.Host, "/: ") {
		return d, engInvalid("host must be a bare hostname (no scheme, port or path)")
	}
	if d.Path == "" {
		d.Path = "/"
	}
	if !strings.HasPrefix(d.Path, "/") {
		return d, engInvalid("path must start with /")
	}
	if d.Port == 0 {
		d.Port = 80
		if d.UseSSL {
			d.Port = 443
		}
	}
	if d.Port < 1 || d.Port > 65535 {
		return d, engInvalid("port %d out of range", d.Port)
	}
	if d.PeriodSeconds == 0 {
		d.PeriodSeconds = 60
	}
	switch d.PeriodSeconds {
	case 60, 300, 600, 900:
	default:
		return d, engInvalid("period_seconds must be 60, 300, 600 or 900")
	}
	if d.TimeoutSeconds == 0 {
		d.TimeoutSeconds = 10
	}
	if d.TimeoutSeconds < 1 || d.TimeoutSeconds > 60 {
		return d, engInvalid("timeout_seconds must be 1-60")
	}
	return d, nil
}

func (e *engine) previewUptime(ctx context.Context, req PreviewRequest) (*engPending, error) {
	p := &engPending{kind: TargetUptimeCheck, action: req.Action, target: req.Target, extraIgnore: engUptimeServerKeys}
	if engPresent(req.Desired) {
		return nil, engInvalid("uptime checks are edited with params (UptimeDraft), not desired")
	}
	switch req.Action {
	case ActionCreate, ActionUpdate:
		var d UptimeDraft
		if !engPresent(req.Params) {
			return nil, engInvalid("params (UptimeDraft) are required")
		}
		if err := engStrict(req.Params, &d); err != nil {
			return nil, err
		}
		managed := true
		project := req.Project
		if req.Action == ActionUpdate {
			if req.Target == "" {
				return nil, engInvalid("uptime update needs a target")
			}
			live, err := e.d.Uptime.Get(ctx, req.Target)
			if err != nil {
				return nil, err
			}
			p.current = live.RawJSON
			if !engPresent(p.current) {
				p.current = engMust(live)
			}
			if !live.Managed {
				return nil, engReadOnlyUnmanaged("uptime check", live.DisplayName)
			}
			if strings.TrimSpace(d.DisplayName) != live.DisplayName {
				return nil, engInvalid("a managed uptime check cannot be renamed (its display name names its file in the infra repo); create a new check instead")
			}
			p.liveName = live.DisplayName
			project = engProjectOf(req.Target)
		} else if req.Target != "" {
			return nil, engInvalid("uptime create takes no target")
		}
		d, err := engNormalizeUptime(d, project)
		if err != nil {
			return nil, err
		}
		p.project, p.uptime = d.Project, d
		p.desired = engMust(engUptimeBody(d, managed))
		if d.PeriodSeconds > 60 {
			p.warnings = append(p.warnings, fmt.Sprintf("Check period is %d s: an outage can go unnoticed for that long.", d.PeriodSeconds))
		}
	case ActionDelete:
		if req.Target == "" {
			return nil, engInvalid("uptime delete needs a target")
		}
		live, err := e.d.Uptime.Get(ctx, req.Target)
		if err != nil {
			return nil, err
		}
		p.project = engProjectOf(req.Target)
		p.current = live.RawJSON
		if !engPresent(p.current) {
			p.current = engMust(live)
		}
		if !live.Managed {
			return nil, engReadOnlyUnmanaged("uptime check", live.DisplayName)
		}
		p.liveName = live.DisplayName
		p.warnings = append(p.warnings, "Policies that alert on this check's uptime will stop firing once it is deleted.")
	default:
		return nil, engInvalid("action %q is not valid for an uptime check", req.Action)
	}
	return p, nil
}

// ---- budgets ---------------------------------------------------------------

func engDefaultThresholds() []BudgetThreshold {
	return []BudgetThreshold{
		{Percent: 50, Basis: "current_spend"}, {Percent: 80, Basis: "current_spend"},
		{Percent: 100, Basis: "current_spend"}, {Percent: 100, Basis: "forecasted_spend"},
	}
}

func (e *engine) previewBudget(ctx context.Context, req PreviewRequest) (*engPending, error) {
	p := &engPending{kind: TargetBudget, action: req.Action, target: req.Target, project: req.Project}
	if engPresent(req.Desired) {
		return nil, engInvalid("budgets are edited with params (BudgetDraft), not desired")
	}
	switch req.Action {
	case ActionCreate, ActionUpdate:
		if !engPresent(req.Params) {
			return nil, engInvalid("params (BudgetDraft) are required")
		}
		var d BudgetDraft
		if err := engStrict(req.Params, &d); err != nil {
			return nil, err
		}
		if strings.TrimSpace(d.DisplayName) == "" {
			return nil, engInvalid("display_name is required")
		}
		if d.Amount <= 0 {
			return nil, engInvalid("amount must be greater than 0")
		}
		for _, t := range d.Thresholds {
			if t.Percent <= 0 || t.Percent > 1000 || (t.Basis != "current_spend" && t.Basis != "forecasted_spend") {
				return nil, engInvalid("threshold %v/%q is invalid (percent > 0, basis current_spend|forecasted_spend)", t.Percent, t.Basis)
			}
		}
		if len(d.Thresholds) == 0 {
			d.Thresholds = engDefaultThresholds()
		}
		if d.Severity == "" {
			d.Severity = SevError
		}
		managedName := strings.HasPrefix(d.DisplayName, BudgetNamePrefix)
		if req.Action == ActionCreate {
			if req.Target != "" {
				return nil, engInvalid("budget create takes no target")
			}
			if !managedName {
				return nil, engInvalid("display_name must start with %q for a cloud0-managed budget", BudgetNamePrefix)
			}
		} else {
			if req.Target == "" {
				return nil, engInvalid("budget update needs a target")
			}
			live, err := e.d.Budgets.Get(ctx, req.Target)
			if err != nil {
				return nil, err
			}
			p.current = live.RawJSON
			if !engPresent(p.current) {
				p.current = engMust(live)
			}
			if !live.Managed {
				return nil, engReadOnlyUnmanaged("budget", live.DisplayName)
			}
			if !managedName || d.DisplayName != live.DisplayName {
				return nil, engInvalid("a managed budget cannot be renamed (its display name names its file in the infra repo); create a new budget instead")
			}
			p.liveName = live.DisplayName
		}
		proj := req.Project
		if proj == "" && len(d.Projects) > 0 {
			proj = d.Projects[0]
		}
		p.project = proj
		chans, warns, err := e.d.Router.Resolve(ctx, proj, d.Severity, d.ChannelOverride)
		if err != nil {
			return nil, err
		}
		p.warnings = append(p.warnings, warns...)
		if len(chans) == 0 {
			p.warnings = append(p.warnings, "No monitoring notification channels: budget alerts go to billing admins by email only.")
		}
		p.warnings = append(p.warnings, e.channelWarnings(ctx, chans)...)
		body, err := e.d.Budgets.Body(d, chans)
		if err != nil {
			return nil, err
		}
		p.budget, p.budgetChans, p.desired = d, chans, body
	case ActionDelete:
		if req.Target == "" {
			return nil, engInvalid("budget delete needs a target")
		}
		live, err := e.d.Budgets.Get(ctx, req.Target)
		if err != nil {
			return nil, err
		}
		p.current = live.RawJSON
		if !engPresent(p.current) {
			p.current = engMust(live)
		}
		if !live.Managed {
			return nil, engReadOnlyUnmanaged("budget", live.DisplayName)
		}
		p.liveName = live.DisplayName
	default:
		return nil, engInvalid("action %q is not valid for a budget", req.Action)
	}
	return p, nil
}
