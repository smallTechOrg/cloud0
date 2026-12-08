package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/smallTechOrg/cloud0/internal/iac/tfconv"
)

// Explanations of the kinds preview/apply refuses (409 read_only).
const (
	ReadOnlySnoozes  = "Snoozes do not go through preview/apply: they are short-lived and have no place in the infra repo. cloud0 writes them directly to Cloud Monitoring: use POST /api/v1/alerts/snoozes and POST /api/v1/alerts/snoozes/{project}/{id}/end (the Snooze action on an incident or policy)."
	ReadOnlyChannels = "Notification channels are read-only in cloud0: they can carry secrets (webhook URLs, tokens) that must never enter the infra repo. Create them in Cloud Console → Monitoring → Notification channels, or as google_monitoring_notification_channel in the infra repo with the secret from Secret Manager."
)

// engReadOnlyUnmanaged is the answer for any change to an object cloud0 does
// not manage: it is defined in the infra repo (hand-written) or by hand.
func engReadOnlyUnmanaged(what, name string) error {
	return fmt.Errorf("%w: the %s %q is not managed by cloud0 (no managed-by=cloud0 label): it is defined in the infra repo or was made by hand. Change it there", ErrReadOnly, what, name)
}

// engKeyAndFile returns the infra-repo key and file path of p.
func (e *engine) engKeyAndFile(p *engPending) (dir, key, file, typ string, err error) {
	switch p.kind {
	case TargetPolicy:
		body := p.desired
		if !engPresent(body) {
			body = p.current
		}
		if !engHasManagedLabel(body) {
			return "", "", "", "", engReadOnlyUnmanaged("alert policy", engDisplayName(body))
		}
		tpl := engLabel(body, LabelTemplate)
		if tpl == "" {
			return "", "", "", "", engInvalid("the managed policy has no %s label: cannot name its file in the infra repo", LabelTemplate)
		}
		key = tfconv.Key(tpl, engLabel(body, LabelInstance))
		return e.d.IaC.ProjectDir(p.project), key, tfconv.PolicyFile(key), tfconv.TypePolicy, nil
	case TargetUptimeCheck:
		name := p.liveName
		if name == "" {
			name = p.uptime.DisplayName
		}
		key = tfconv.Key(name)
		return e.d.IaC.ProjectDir(p.project), key, tfconv.UptimeFile(key), tfconv.TypeUptime, nil
	case TargetBudget:
		name := p.liveName
		if name == "" {
			name = p.budget.DisplayName
		}
		proj := e.d.BudgetProject
		if proj == "" {
			proj = p.project
		}
		if proj == "" {
			return "", "", "", "", engInvalid("no project to hold the budget in the infra repo (set CLOUD0_GCP_PROJECTS)")
		}
		key = tfconv.Key(name)
		return e.d.IaC.ProjectDir(proj), key, tfconv.BudgetFile(key), tfconv.TypeBudget, nil
	}
	return "", "", "", "", fmt.Errorf("%w: %s", ErrReadOnly, "this kind of change is not written to the infra repo")
}

// iacFiles computes the change set Apply proposes for p: one file per object,
// created/rewritten from the desired REST body, or deleted. A live object that
// is not in the repo yet gets an import block so Terraform adopts it.
func (e *engine) iacFiles(ctx context.Context, p *engPending) ([]IaCFile, error) {
	dir, key, file, typ, err := e.engKeyAndFile(p)
	if err != nil {
		return nil, err
	}
	if key == "" {
		return nil, engInvalid("cannot derive a file name from an empty name")
	}
	full := path.Join(dir, file)
	existing, found, err := e.d.IaC.ReadFile(ctx, full)
	if err != nil {
		return nil, err
	}
	if p.action == ActionDelete {
		if !found {
			return nil, engInvalid("%s is not in the infra repo yet (%s), so Terraform cannot delete it. Edit it once in cloud0 (the pull request imports it), then delete it after that change is applied", p.target, full)
		}
		return []IaCFile{{Path: full, Action: ActionDelete}}, nil
	}
	opts := tfconv.Options{}
	switch {
	case found:
		opts.ImportID = engExistingImport(existing, tfconv.Address(typ, key))
	case p.action != ActionCreate:
		opts.ImportID = p.target
	}
	var content []byte
	switch p.kind {
	case TargetPolicy:
		opts.Project = p.project
		if opts.UptimeRefs, err = e.uptimeRefs(ctx, p.project, dir, p.desired); err != nil {
			return nil, err
		}
		if found {
			// A draft without its own auto_close keeps the file's (which may
			// have been set by hand); a new file gets tfconv.DefaultAutoClose.
			opts.AutoClose = tfconv.ExistingAutoClose(existing, key)
		}
		content, err = tfconv.AlertPolicy(key, p.desired, opts)
	case TargetUptimeCheck:
		opts.Project = p.project
		content, err = tfconv.UptimeCheck(key, p.desired, opts)
	case TargetBudget:
		if e.d.BillingAccount == "" {
			return nil, engInvalid("budgets need CLOUD0_BILLING_ACCOUNT_ID (the billing account of the budget)")
		}
		opts.BillingAccount = e.d.BillingAccount
		content, err = tfconv.Budget(key, p.desired, opts)
	}
	if err != nil {
		return nil, engInvalid("cannot express this %s in Terraform: %v", p.kind, err)
	}
	action := ActionCreate
	if found {
		action = ActionUpdate
	}
	return []IaCFile{{Path: full, Action: action, Content: string(content)}}, nil
}

// engExistingImport keeps the import id of a file cloud0 wrote earlier.
func engExistingImport(content []byte, address string) string {
	var f struct {
		Import []struct {
			To string `json:"to"`
			ID string `json:"id"`
		} `json:"import"`
	}
	if json.Unmarshal(content, &f) != nil {
		return ""
	}
	for _, im := range f.Import {
		if im.To == address {
			return im.ID
		}
	}
	return ""
}

// uptimeRefs maps the ids of cloud0-managed uptime checks that already have a
// file in the infra repo to their key, so a policy filter references them by
// Terraform interpolation instead of a literal id.
func (e *engine) uptimeRefs(ctx context.Context, project, dir string, body json.RawMessage) (map[string]string, error) {
	if !strings.Contains(string(body), "check_id") || e.d.Uptime == nil {
		return nil, nil
	}
	checks, err := e.d.Uptime.List(ctx, project)
	if err != nil {
		return nil, nil // the literal id still works; interpolation is a nicety
	}
	names, err := e.d.IaC.ListDir(ctx, dir)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	refs := map[string]string{}
	for _, c := range checks {
		if !c.Managed {
			continue
		}
		key := tfconv.Key(c.DisplayName)
		if key != "" && have[tfconv.UptimeFile(key)] {
			refs[path.Base(c.Name)] = key
		}
	}
	return refs, nil
}

func engDisplayName(body json.RawMessage) string {
	var v struct {
		DisplayName string `json:"displayName"`
	}
	_ = json.Unmarshal(body, &v)
	return v.DisplayName
}

var engKindLabel = map[string]string{
	TargetPolicy: "alert policy", TargetUptimeCheck: "uptime check", TargetBudget: "budget",
}

// proposal renders the pull request of p: title, branch slug and a body that
// says what changes, why, who asked for it in cloud0, and the preview diff.
func (e *engine) proposal(p *engPending, files []IaCFile, now time.Time) ChangeProposal {
	name := engDisplayName(p.desired)
	if name == "" {
		name = engDisplayName(p.current)
	}
	if name == "" {
		name = p.target
	}
	label := engKindLabel[p.kind]
	where := ""
	if p.project != "" && p.kind != TargetBudget {
		where = " in " + p.project
	}
	title := fmt.Sprintf("cloud0: %s %s %q%s", p.action, label, name, where)
	slugKey := ""
	if len(files) > 0 {
		if _, k, ok := tfconv.KindOfFile(path.Base(files[0].Path)); ok {
			slugKey = k
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "cloud0 proposes this change. **Nothing has changed in Google Cloud yet**: this repository's CI plans the pull request and applies it once it is merged.\n\n")
	fmt.Fprintf(&b, "- **Change:** %s %s `%s`%s\n", p.action, label, name, where)
	if p.target != "" {
		fmt.Fprintf(&b, "- **Live resource:** `%s`\n", p.target)
	}
	fmt.Fprintf(&b, "- **Why:** %s\n", e.reason(p))
	fmt.Fprintf(&b, "- **Requested in cloud0 by:** %s (Alerts → preview → apply, %s)\n", e.d.Actor, now.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- **Preview token hash:** `%s`\n\n", engShort(p.hash))
	b.WriteString("**Files**\n\n")
	sorted := append([]IaCFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	for _, f := range sorted {
		fmt.Fprintf(&b, "- `%s` (%s)\n", f.Path, f.Action)
	}
	if len(p.warnings) > 0 {
		b.WriteString("\n**Warnings shown in the preview**\n\n")
		for _, w := range p.warnings {
			fmt.Fprintf(&b, "- %s\n", w)
		}
	}
	diff := engUnified(p.current, p.desired, p.extraIgnore)
	if len(diff) > 30000 {
		diff = diff[:30000] + "\n… (truncated)"
	}
	b.WriteString("\n<details><summary>Preview diff (live → desired, Cloud Monitoring/Billing REST shape)</summary>\n\n```diff\n")
	b.WriteString(strings.ReplaceAll(diff, "```", "'''"))
	b.WriteString("\n```\n</details>\n\n")
	b.WriteString("cloud0 merges its own pull requests only when the checks pass and the plan touches nothing but `cloud0_*` alerting resources (`google_monitoring_alert_policy`, `google_monitoring_uptime_check_config`, `google_billing_budget`, `google_logging_metric`) without errors; otherwise it leaves the pull request open for a human.\n")
	return ChangeProposal{
		Slug:  strings.Trim(strings.ReplaceAll(fmt.Sprintf("%s-%s-%s", strings.ReplaceAll(p.kind, "_", "-"), p.action, slugKey), "_", "-"), "-"),
		Title: title,
		Body:  b.String(),
		Files: files,
	}
}

// reason explains why the change exists, as far as cloud0 knows.
func (e *engine) reason(p *engPending) string {
	switch p.kind {
	case TargetPolicy:
		body := p.desired
		if !engPresent(body) {
			body = p.current
		}
		id := engLabel(body, LabelTemplate)
		if t, ok := e.d.Builder.Template(id); ok {
			r := fmt.Sprintf("cloud0 template `%s` (%s): %s", id, t.Title, t.Description)
			if inst := engLabel(body, LabelInstance); inst != "" {
				r += " Instance: " + inst + "."
			}
			if p.action == ActionEnable || p.action == ActionDisable {
				r = fmt.Sprintf("%s the policy built from %s", strings.ToUpper(p.action[:1])+p.action[1:], r)
			}
			return r
		}
		return "a cloud0-managed alert policy"
	case TargetUptimeCheck:
		if p.uptime.Host == "" {
			return "a cloud0-managed uptime check"
		}
		return fmt.Sprintf("uptime check of %s%s", p.uptime.Host, p.uptime.Path)
	case TargetBudget:
		return "a cloud0-managed budget on the billing account"
	}
	return p.kind
}

func engShort(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
