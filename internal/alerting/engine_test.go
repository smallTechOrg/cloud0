package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/store"
)

// ---- fakes -----------------------------------------------------------------

type engFakePolicies struct {
	mu      sync.Mutex
	m       map[string]PolicyView
	n       int
	writes  int
	failErr error
}

func newEngFakePolicies() *engFakePolicies { return &engFakePolicies{m: map[string]PolicyView{}} }

func (f *engFakePolicies) put(name string, raw string, managed bool, enabled bool) {
	var m map[string]any
	_ = json.Unmarshal([]byte(raw), &m)
	m["name"] = name
	m["enabled"] = enabled
	m["mutationRecord"] = map[string]any{"mutateTime": fmt.Sprintf("2026-10-2%dT00:00:00Z", f.n%10)} // output-only, changes on every write
	f.n++
	b, _ := json.Marshal(m)
	var nc struct {
		C []string `json:"notificationChannels"`
	}
	_ = json.Unmarshal(b, &nc)
	v := PolicyView{Name: name, Project: engProjectOf(name), Enabled: enabled, Managed: managed, RawJSON: b}
	for _, c := range nc.C {
		v.Channels = append(v.Channels, ChannelRef{Name: c})
	}
	if managed {
		var l struct {
			UL map[string]string `json:"userLabels"`
		}
		_ = json.Unmarshal(b, &l)
		v.TemplateID, v.Instance = l.UL[LabelTemplate], l.UL[LabelInstance]
	}
	f.m[name] = v
}

func (f *engFakePolicies) List(_ context.Context, project string) ([]PolicyView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []PolicyView
	for _, v := range f.m {
		if v.Project == project {
			out = append(out, v)
		}
	}
	return out, nil
}
func (f *engFakePolicies) Get(_ context.Context, name string) (PolicyView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[name]
	if !ok {
		return PolicyView{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return v, nil
}
func (f *engFakePolicies) Create(_ context.Context, project string, policy json.RawMessage) (PolicyView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return PolicyView{}, f.failErr
	}
	f.writes++
	name := fmt.Sprintf("projects/%s/alertPolicies/%d", project, 900+f.n)
	var l struct {
		UL map[string]string `json:"userLabels"`
		En *bool             `json:"enabled"`
	}
	_ = json.Unmarshal(policy, &l)
	en := l.En == nil || *l.En
	f.put(name, string(policy), l.UL[LabelManagedBy] == LabelManagedByVal, en)
	return f.m[name], nil
}
func (f *engFakePolicies) Update(_ context.Context, name string, policy json.RawMessage) (PolicyView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return PolicyView{}, f.failErr
	}
	f.writes++
	old := f.m[name]
	f.put(name, string(policy), old.Managed, old.Enabled)
	return f.m[name], nil
}
func (f *engFakePolicies) Delete(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return f.failErr
	}
	f.writes++
	delete(f.m, name)
	return nil
}
func (f *engFakePolicies) SetEnabled(_ context.Context, name string, en bool) (PolicyView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	old := f.m[name]
	f.put(name, string(old.RawJSON), old.Managed, en)
	return f.m[name], nil
}

type engFakeChannels struct {
	list    []Channel
	created []ChannelDraft
	deleted []string
}

func (f *engFakeChannels) List(_ context.Context, project string) ([]Channel, error) {
	var out []Channel
	for _, c := range f.list {
		if c.Project == project {
			out = append(out, c)
		}
	}
	return out, nil
}
func (f *engFakeChannels) Descriptors(context.Context, string) ([]ChannelDescriptor, error) {
	return []ChannelDescriptor{
		{Type: "email", Creatable: true, Labels: []LabelSpec{{Key: "email_address", Required: true}}},
		{Type: "webhook_tokenauth", Creatable: true, Labels: []LabelSpec{{Key: "url", Required: true, Sensitive: true}}},
		{Type: "slack", Creatable: false, Hint: "Slack needs console OAuth"},
	}, nil
}
func (f *engFakeChannels) Create(_ context.Context, d ChannelDraft) (Channel, error) {
	f.created = append(f.created, d)
	c := Channel{Name: "projects/" + d.Project + "/notificationChannels/77", Project: d.Project, Type: d.Type, DisplayName: d.DisplayName, Enabled: true, VerificationStatus: "UNVERIFIED"}
	f.list = append(f.list, c)
	return c, nil
}
func (f *engFakeChannels) Delete(_ context.Context, name string) error {
	f.deleted = append(f.deleted, name)
	return nil
}

type engFakeUptime struct{ m map[string]UptimeCheck }

func (f *engFakeUptime) List(_ context.Context, project string) ([]UptimeCheck, error) {
	var out []UptimeCheck
	for _, v := range f.m {
		if v.Project == project {
			out = append(out, v)
		}
	}
	return out, nil
}
func (f *engFakeUptime) Get(_ context.Context, name string) (UptimeCheck, error) {
	v, ok := f.m[name]
	if !ok {
		return v, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return v, nil
}
func (f *engFakeUptime) Create(_ context.Context, d UptimeDraft) (UptimeCheck, error) {
	name := "projects/" + d.Project + "/uptimeCheckConfigs/new1"
	v := UptimeCheck{Name: name, Project: d.Project, DisplayName: d.DisplayName, Host: d.Host, Managed: true}
	f.m[name] = v
	return v, nil
}
func (f *engFakeUptime) Update(_ context.Context, name string, d UptimeDraft) (UptimeCheck, error) {
	v := f.m[name]
	v.DisplayName, v.Host = d.DisplayName, d.Host
	v.RawJSON = engMust(map[string]any{"name": name, "displayName": d.DisplayName})
	f.m[name] = v
	return v, nil
}
func (f *engFakeUptime) Delete(_ context.Context, name string) error { delete(f.m, name); return nil }

type engFakeSnoozes struct {
	m   map[string]Snooze
	now time.Time
}

func (f *engFakeSnoozes) List(_ context.Context, project string) ([]Snooze, error) {
	var out []Snooze
	for _, v := range f.m {
		if v.Project == project {
			out = append(out, v)
		}
	}
	return out, nil
}
func (f *engFakeSnoozes) Create(_ context.Context, d SnoozeDraft) (Snooze, error) {
	s := Snooze{Name: "projects/" + d.Project + "/snoozes/s9", Project: d.Project, DisplayName: d.DisplayName, PolicyNames: d.PolicyNames, StartTime: *d.StartTime, EndTime: d.StartTime.Add(time.Duration(d.DurationSeconds) * time.Second)}
	f.m[s.Name] = s
	return s, nil
}
func (f *engFakeSnoozes) End(_ context.Context, name string, now time.Time) (Snooze, error) {
	s := f.m[name]
	s.EndTime = now
	f.m[name] = s
	return s, nil
}

type engFakeBudgets struct {
	m       map[string]BudgetView
	created []BudgetDraft
	chans   [][]string
}

func (f *engFakeBudgets) List(context.Context) ([]BudgetView, error) { return nil, nil }
func (f *engFakeBudgets) Get(_ context.Context, name string) (BudgetView, error) {
	v, ok := f.m[name]
	if !ok {
		return v, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return v, nil
}
func (f *engFakeBudgets) Create(_ context.Context, d BudgetDraft, ch []string) (BudgetView, error) {
	f.created = append(f.created, d)
	f.chans = append(f.chans, ch)
	v := BudgetView{Name: "billingAccounts/B/budgets/new", DisplayName: d.DisplayName, Managed: true}
	v.RawJSON, _ = f.Body(d, ch)
	f.m[v.Name] = v
	return v, nil
}
func (f *engFakeBudgets) Update(_ context.Context, name string, d BudgetDraft, ch []string) (BudgetView, error) {
	v := f.m[name]
	v.DisplayName = d.DisplayName
	v.RawJSON, _ = f.Body(d, ch)
	f.m[name] = v
	return v, nil
}
func (f *engFakeBudgets) Delete(_ context.Context, name string) error { delete(f.m, name); return nil }

// Body mimics the REST shape of budgets.Client.Body (what the converter reads).
func (f *engFakeBudgets) Body(d BudgetDraft, ch []string) (json.RawMessage, error) {
	rules := []any{}
	for _, t := range d.Thresholds {
		basis := "CURRENT_SPEND"
		if t.Basis == "forecasted_spend" {
			basis = "FORECASTED_SPEND"
		}
		rules = append(rules, map[string]any{"thresholdPercent": t.Percent / 100, "spendBasis": basis})
	}
	filter := map[string]any{"calendarPeriod": "MONTH", "creditTypesTreatment": "INCLUDE_ALL_CREDITS"}
	if len(d.Projects) > 0 {
		ps := []string{}
		for _, p := range d.Projects {
			ps = append(ps, "projects/"+p)
		}
		filter["projects"] = ps
	}
	return engMust(map[string]any{
		"displayName":       d.DisplayName,
		"amount":            map[string]any{"specifiedAmount": map[string]any{"currencyCode": "INR", "units": fmt.Sprint(int64(d.Amount))}},
		"budgetFilter":      filter,
		"thresholdRules":    rules,
		"notificationsRule": map[string]any{"monitoringNotificationChannels": ch, "disableDefaultIamRecipients": false, "schemaVersion": "1.0"},
	}), nil
}

type engFakeRouter struct {
	chans   []string
	warns   []string
	routing map[string][]string
}

func (r *engFakeRouter) Get(context.Context) (map[string][]string, error) { return r.routing, nil }
func (r *engFakeRouter) Put(context.Context, map[string][]string) error   { return nil }
func (r *engFakeRouter) Resolve(_ context.Context, _, _ string, override []string) ([]string, []string, error) {
	if len(override) > 0 {
		return override, nil, nil
	}
	return r.chans, r.warns, nil
}

// engFakeIaC is an in-memory infra repo: files on the base branch and the
// proposals (pull requests) opened.
type engFakeIaC struct {
	mu        sync.Mutex
	files     map[string]string
	proposals []ChangeProposal
	failErr   error
	readErr   error
}

func (f *engFakeIaC) RepoName() string                 { return "acme/infra" }
func (f *engFakeIaC) ProjectDir(project string) string { return "gcp/" + project }
func (f *engFakeIaC) ReadFile(_ context.Context, path string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, false, f.readErr
	}
	c, ok := f.files[path]
	return []byte(c), ok, nil
}
func (f *engFakeIaC) ListDir(_ context.Context, dir string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p := range f.files {
		if strings.HasPrefix(p, dir+"/") {
			out = append(out, strings.TrimPrefix(p, dir+"/"))
		}
	}
	return out, nil
}
func (f *engFakeIaC) Propose(_ context.Context, p ChangeProposal) (ProposedChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return ProposedChange{}, f.failErr
	}
	f.proposals = append(f.proposals, p)
	n := 100 + len(f.proposals)
	return ProposedChange{Number: n, URL: fmt.Sprintf("https://github.com/acme/infra/pull/%d", n), Branch: fmt.Sprintf("cloud0/%s-%d", p.Slug, n)}, nil
}

// ---- engHarness ---------------------------------------------------------------

type engHarness struct {
	e      Engine
	pol    *engFakePolicies
	ch     *engFakeChannels
	up     *engFakeUptime
	sn     *engFakeSnoozes
	bu     *engFakeBudgets
	rt     *engFakeRouter
	iac    *engFakeIaC
	st     *store.Store
	now    time.Time
	clk    *time.Time
	kicked int
}

const engChanOK = "projects/proj-a/notificationChannels/111"

func newEngHarness(t *testing.T) *engHarness {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	h := &engHarness{
		pol: newEngFakePolicies(),
		ch:  &engFakeChannels{list: []Channel{{Name: engChanOK, Project: "proj-a", Type: "email", DisplayName: "Alert", Enabled: true, VerificationStatus: "VERIFIED"}}},
		up:  &engFakeUptime{m: map[string]UptimeCheck{}},
		bu:  &engFakeBudgets{m: map[string]BudgetView{}},
		rt:  &engFakeRouter{chans: []string{engChanOK}, routing: map[string][]string{"ERROR": {engChanOK}}},
		iac: &engFakeIaC{files: map[string]string{}},
		st:  st, now: now,
	}
	h.sn = &engFakeSnoozes{m: map[string]Snooze{}}
	h.clk = &h.now
	h.e = NewEngine(EngineDeps{Builder: NewBuilder(), Policies: h.pol, Channels: h.ch, Uptime: h.up, Snoozes: h.sn, Budgets: h.bu, Router: h.rt, Store: st,
		Now: func() time.Time { return *h.clk }, IaC: h.iac, BillingAccount: "AAAAAA-BBBBBB-CCCCCC", BudgetProject: "proj-a",
		OnProposed: func() { h.kicked++ }})
	return h
}

func (h *engHarness) history(t *testing.T) []store.ChangeEntry {
	t.Helper()
	l, err := store.ListChanges(context.Background(), h.st.DB, store.ChangeFilter{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// noGCPWrites fails when the engine wrote anything to a GCP client.
func (h *engHarness) noGCPWrites(t *testing.T) {
	t.Helper()
	if h.pol.writes != 0 || len(h.ch.created) != 0 || len(h.ch.deleted) != 0 || len(h.bu.created) != 0 {
		t.Fatalf("GCP was written to: policies=%d channels=%d/%d budgets=%d", h.pol.writes, len(h.ch.created), len(h.ch.deleted), len(h.bu.created))
	}
}

func (h *engHarness) lastProposal(t *testing.T) ChangeProposal {
	t.Helper()
	if len(h.iac.proposals) == 0 {
		t.Fatal("no pull request was proposed")
	}
	return h.iac.proposals[len(h.iac.proposals)-1]
}

func engPolicyCreateReq(params string) PreviewRequest {
	return PreviewRequest{Kind: TargetPolicy, Action: ActionCreate, Project: "proj-a", TemplateID: TplVMCPUHigh, Params: json.RawMessage(params)}
}

func engHasWarn(p Preview, sub string) bool {
	for _, w := range p.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func engSeedManaged(h *engHarness) string {
	name := "projects/proj-a/alertPolicies/10"
	h.pol.put(name, `{"displayName":"cloud0: VM CPU high","severity":"WARNING","combiner":"OR","enabled":true,"userLabels":{"managed-by":"cloud0","cloud0-template":"vm_cpu_high"},"notificationChannels":["`+engChanOK+`"],"conditions":[{"displayName":"c","conditionThreshold":{"filter":"metric.type=\"x\"","comparison":"COMPARISON_GT","thresholdValue":0.8,"duration":"300s"}}]}`, true, true)
	return name
}

func engSeedUnmanaged(h *engHarness) string {
	name := "projects/proj-a/alertPolicies/20"
	h.pol.put(name, `{"displayName":"Zero-Backend CPU Spike","notificationChannels":["`+engChanOK+`"],"conditions":[{"displayName":"c"}]}`, false, true)
	return name
}

const engPolicyFile = "gcp/proj-a/cloud0_policy_vm_cpu_high.tf.json"

// ---- policy ----------------------------------------------------------------

func TestPolicyCreateOpensPullRequestAndHistory(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	pv, err := h.e.Preview(ctx, engPolicyCreateReq(`{"threshold":90,"duration_seconds":120}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pv.PreviewToken, "pv_") || string(pv.Current) != "null" || pv.RequiresConfirm {
		t.Fatalf("preview = %+v", pv)
	}
	if !pv.ExpiresAt.Equal(h.now.Add(10 * time.Minute)) {
		t.Errorf("expires = %v", pv.ExpiresAt)
	}
	if !strings.Contains(string(pv.Desired), `"managed-by":"cloud0"`) || !strings.Contains(string(pv.Desired), engChanOK) {
		t.Errorf("desired lacks labels/channels: %s", pv.Desired)
	}
	if len(pv.Diff.Changes) == 0 || !strings.Contains(pv.Diff.Unified, "+") || !strings.Contains(pv.Gcloud, "gcloud monitoring policies create --project=proj-a") {
		t.Errorf("diff/gcloud missing: %+v %q", pv.Diff.Changes, pv.Gcloud)
	}
	if len(pv.IaCFiles) != 1 || pv.IaCFiles[0].Path != engPolicyFile || pv.IaCFiles[0].Action != ActionCreate ||
		!strings.Contains(pv.IaCFiles[0].Content, `"cloud0_vm_cpu_high"`) || !strings.Contains(pv.IaCFiles[0].Content, `"threshold_value": 0.9`) {
		t.Fatalf("preview files = %+v", pv.IaCFiles)
	}
	if len(h.iac.proposals) != 0 {
		t.Fatal("preview must not open a pull request")
	}
	res, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken})
	if err != nil {
		t.Fatal(err)
	}
	h.noGCPWrites(t)
	if !res.OK || res.Status != StatusProposed || res.PRNumber != 101 || res.PRURL != "https://github.com/acme/infra/pull/101" || res.ChangeHistoryID == 0 || h.kicked != 1 {
		t.Fatalf("result = %+v kicked=%d", res, h.kicked)
	}
	pr := h.lastProposal(t)
	if len(pr.Files) != 1 || pr.Files[0].Path != engPolicyFile || pr.Files[0].Action != ActionCreate {
		t.Fatalf("files = %+v", pr.Files)
	}
	if !strings.HasPrefix(pr.Title, "cloud0: create alert policy") || !strings.Contains(pr.Title, "proj-a") || pr.Slug != "policy-create-vm-cpu-high" {
		t.Errorf("title/slug = %q %q", pr.Title, pr.Slug)
	}
	for _, want := range []string{"Nothing has changed in Google Cloud", "vm_cpu_high", "local-user", engPolicyFile, "```diff", "thresholdValue"} {
		if !strings.Contains(pr.Body, want) {
			t.Errorf("PR body lacks %q:\n%s", want, pr.Body)
		}
	}
	if strings.Contains(pr.Files[0].Content, `"import"`) {
		t.Error("a create must not import anything")
	}
	hist := h.history(t)
	if len(hist) != 1 || hist[0].Kind != TargetPolicy || hist[0].Action != ActionCreate || hist[0].Target != res.PRURL ||
		string(hist[0].Before) != "null" || hist[0].PreviewHash != strings.TrimPrefix(pv.PreviewToken, "pv_") || hist[0].Actor != "local-user" {
		t.Fatalf("history = %+v", hist)
	}
	var after map[string]any
	_ = json.Unmarshal(hist[0].After, &after)
	if after["status"] != "proposed" || after["pr_url"] != res.PRURL || !strings.Contains(string(hist[0].After), "VM CPU") {
		t.Errorf("history after = %s", hist[0].After)
	}
}

func TestNotConfiguredKeepsTokenAndNeverWritesGCP(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	e := NewEngine(EngineDeps{Builder: NewBuilder(), Policies: h.pol, Channels: h.ch, Uptime: h.up, Snoozes: h.sn, Budgets: h.bu, Router: h.rt, Store: h.st, Now: func() time.Time { return h.now }})
	pv, err := e.Preview(ctx, engPolicyCreateReq(`{}`))
	if err != nil || len(pv.IaCFiles) != 0 {
		t.Fatalf("preview without repo = %+v %v", pv.IaCFiles, err)
	}
	if _, err := e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("apply = %v", err)
	}
	if _, err := e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("token must survive a not-configured apply, got %v", err)
	}
	h.noGCPWrites(t)
	if len(h.history(t)) != 0 {
		t.Fatal("no history without a pull request")
	}
}

func TestTokenSingleUseAndUnknown(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	pv, _ := h.e.Preview(ctx, engPolicyCreateReq(`{}`))
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrPreviewStale) {
		t.Fatalf("second apply = %v, want ErrPreviewStale", err)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: "pv_nope"}); !errors.Is(err, ErrPreviewStale) {
		t.Fatalf("unknown token = %v", err)
	}
	if len(h.iac.proposals) != 1 || len(h.history(t)) != 1 {
		t.Fatalf("proposals=%d history=%d", len(h.iac.proposals), len(h.history(t)))
	}
}

func TestTokenExpiry(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	pv, _ := h.e.Preview(ctx, engPolicyCreateReq(`{}`))
	h.now = h.now.Add(10*time.Minute + time.Second)
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrPreviewStale) {
		t.Fatalf("expired apply = %v", err)
	}
	if len(h.iac.proposals) != 0 {
		t.Fatal("expired token must not propose")
	}
}

func TestIdempotentRePreview(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	a, _ := h.e.Preview(ctx, engPolicyCreateReq(`{"threshold":85}`))
	b, _ := h.e.Preview(ctx, engPolicyCreateReq(`{"threshold":85}`))
	c, _ := h.e.Preview(ctx, engPolicyCreateReq(`{"threshold":86}`))
	if a.PreviewToken != b.PreviewToken || a.PreviewToken == c.PreviewToken {
		t.Fatalf("tokens a=%s b=%s c=%s", a.PreviewToken, b.PreviewToken, c.PreviewToken)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: a.PreviewToken}); err != nil {
		t.Fatal(err)
	}
	if len(h.iac.proposals) != 1 {
		t.Fatalf("proposals = %d", len(h.iac.proposals))
	}
}

func TestStaleWhenLiveChanged(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := engSeedManaged(h)
	pv, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionUpdate, Target: name, Params: json.RawMessage(`{"threshold":95}`)})
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.Diff.Changes) == 0 || string(pv.Current) == "null" {
		t.Fatalf("update preview = %+v", pv)
	}
	// someone edits the policy in the console
	h.pol.put(name, `{"displayName":"edited by hand","userLabels":{"managed-by":"cloud0","cloud0-template":"vm_cpu_high"}}`, true, true)
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrPreviewStale) {
		t.Fatalf("apply = %v, want ErrPreviewStale", err)
	}
	if len(h.iac.proposals) != 0 || len(h.history(t)) != 0 {
		t.Fatal("stale apply must not propose or log")
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrPreviewStale) {
		t.Fatalf("reuse = %v", err)
	}
}

func TestStaleWhenLiveDeleted(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := engSeedManaged(h)
	pv, _ := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionDisable, Target: name})
	delete(h.pol.m, name)
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrPreviewStale) {
		t.Fatalf("apply = %v", err)
	}
}

func TestPolicyUpdateNotInRepoImportsIt(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := engSeedManaged(h)
	pv, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionUpdate, Target: name, Params: json.RawMessage(`{"threshold":95,"duration_seconds":600}`)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken})
	if err != nil || res.Target != name || res.Status != StatusProposed {
		t.Fatalf("apply = %+v %v", res, err)
	}
	h.noGCPWrites(t)
	f := h.lastProposal(t).Files[0]
	if f.Path != engPolicyFile || f.Action != ActionCreate || !strings.Contains(f.Content, `"id": "`+name+`"`) || !strings.Contains(f.Content, `"to": "google_monitoring_alert_policy.cloud0_vm_cpu_high"`) {
		t.Fatalf("file = %+v", f)
	}
	h2 := h.history(t)
	if h2[0].Action != ActionUpdate || string(h2[0].Before) == "null" || h2[0].Target != name {
		t.Fatalf("history = %+v", h2[0])
	}
}

func TestPolicyUpdateInRepoKeepsImportAndRewrites(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := engSeedManaged(h)
	h.iac.files[engPolicyFile] = `{"import":[{"to":"google_monitoring_alert_policy.cloud0_vm_cpu_high","id":"` + name + `"}],"resource":{}}`
	pv, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionDisable, Target: name})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); err != nil {
		t.Fatal(err)
	}
	f := h.lastProposal(t).Files[0]
	if f.Action != ActionUpdate || !strings.Contains(f.Content, `"enabled": false`) || !strings.Contains(f.Content, `"id": "`+name+`"`) {
		t.Fatalf("file = %+v", f)
	}
	if !h.pol.m[name].Enabled {
		t.Fatal("disable must not reach GCP")
	}
	if pr := h.lastProposal(t); !strings.Contains(pr.Body, "Disable the policy built from") {
		t.Errorf("body = %s", pr.Body)
	}
}

func TestUnmanagedIsReadOnly(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := engSeedUnmanaged(h)
	desired := `{"displayName":"Zero-Backend CPU Spike","enabled":true,"notificationChannels":["` + engChanOK + `"],"conditions":[{"displayName":"c2"}]}`
	for _, req := range []PreviewRequest{
		{Kind: TargetPolicy, Action: ActionUpdate, Target: name, Params: json.RawMessage(`{}`)},
		{Kind: TargetPolicy, Action: ActionUpdate, Target: name, Desired: json.RawMessage(desired)},
		{Kind: TargetPolicy, Action: ActionDisable, Target: name},
		{Kind: TargetPolicy, Action: ActionDelete, Target: name},
	} {
		_, err := h.e.Preview(ctx, req)
		if !errors.Is(err, ErrReadOnly) || !strings.Contains(err.Error(), "infra repo") {
			t.Errorf("%s %s = %v, want ErrReadOnly", req.Action, req.Kind, err)
		}
	}
	// both params and desired, and raw create, stay invalid
	if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionUpdate, Target: name, Params: json.RawMessage(`{"threshold":1}`), Desired: json.RawMessage(desired)}); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("both = %v", err)
	}
	if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionCreate, Project: "proj-a", Desired: json.RawMessage(desired)}); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("raw create = %v", err)
	}
}

func TestRawDesiredMustKeepLabels(t *testing.T) {
	h := newEngHarness(t)
	name := engSeedManaged(h)
	_, err := h.e.Preview(context.Background(), PreviewRequest{Kind: TargetPolicy, Action: ActionUpdate, Target: name,
		Desired: json.RawMessage(`{"displayName":"x","notificationChannels":["` + engChanOK + `"]}`)})
	if !errors.Is(err, ErrInvalidParams) || !strings.Contains(err.Error(), "labels") {
		t.Fatalf("err = %v", err)
	}
	pv, err := h.e.Preview(context.Background(), PreviewRequest{Kind: TargetPolicy, Action: ActionUpdate, Target: name,
		Desired: json.RawMessage(`{"displayName":"x","userLabels":{"managed-by":"cloud0","cloud0-template":"vm_cpu_high"},"notificationChannels":["` + engChanOK + `"]}`)})
	if err != nil || len(pv.IaCFiles) != 1 {
		t.Fatalf("raw managed edit = %+v %v", pv.IaCFiles, err)
	}
}

func TestEnableDisablePolicy(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := engSeedManaged(h)
	pv, _ := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionDisable, Target: name})
	if len(pv.Diff.Changes) != 1 || pv.Diff.Changes[0].Path != "enabled" {
		t.Fatalf("diff = %+v", pv.Diff.Changes)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if !strings.Contains(h.lastProposal(t).Files[0].Content, `"enabled": false`) {
		t.Fatal("disable must set enabled=false in the file")
	}
	pv, _ = h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionEnable, Target: name})
	if !engHasWarn(pv, "already") {
		t.Errorf("live is still enabled until the PR is applied: %v", pv.Warnings)
	}
	h.noGCPWrites(t)
}

func TestDeleteNeedsConfirmAndRepoFile(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := engSeedManaged(h)
	// not in the repo yet: Terraform cannot delete what it does not manage
	if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionDelete, Target: name}); !errors.Is(err, ErrInvalidParams) || !strings.Contains(err.Error(), "not in the infra repo yet") {
		t.Fatalf("delete of an unimported policy = %v", err)
	}
	h.iac.files[engPolicyFile] = `{"resource":{}}`
	pv, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionDelete, Target: name})
	if err != nil || !pv.RequiresConfirm || string(pv.Desired) != "null" || len(pv.IaCFiles) != 1 || pv.IaCFiles[0].Action != ActionDelete {
		t.Fatalf("preview = %+v %v", pv, err)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("no confirm = %v", err)
	}
	res, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken, ConfirmDelete: true})
	if err != nil || string(res.Resource) != "null" {
		t.Fatalf("confirmed = %+v %v", res, err)
	}
	if _, ok := h.pol.m[name]; !ok {
		t.Fatal("delete must not reach GCP")
	}
	f := h.lastProposal(t).Files
	if len(f) != 1 || f[0].Action != ActionDelete || f[0].Path != engPolicyFile || f[0].Content != "" {
		t.Fatalf("files = %+v", f)
	}
	hist := h.history(t)
	if hist[0].Action != ActionDelete || string(hist[0].Before) == "null" || !strings.Contains(string(hist[0].After), `"desired":null`) {
		t.Fatalf("history = %+v", hist[0])
	}
}

func TestChannelWarnings(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	h.ch.list[0].VerificationStatus = "VERIFICATION_STATUS_UNSPECIFIED"
	pv, _ := h.e.Preview(ctx, engPolicyCreateReq(`{}`))
	if engHasWarn(pv, "not verified") {
		t.Errorf("UNSPECIFIED (normal for email) must not warn: %v", pv.Warnings)
	}
	h.ch.list[0].VerificationStatus = VerificationUnverified
	pv, _ = h.e.Preview(ctx, engPolicyCreateReq(`{}`))
	if !engHasWarn(pv, "not verified") {
		t.Errorf("want unverified warning: %v", pv.Warnings)
	}
	h.rt.chans = nil
	pv, _ = h.e.Preview(ctx, engPolicyCreateReq(`{"severity":"ERROR"}`))
	if !engHasWarn(pv, "No notification channel resolved for severity ERROR in proj-a: the policy would notify nobody.") {
		t.Errorf("want nobody warning: %v", pv.Warnings)
	}
	h.rt.chans = []string{engChanOK}
	pv, _ = h.e.Preview(ctx, engPolicyCreateReq(`{"channel_override":["projects/proj-a/notificationChannels/999"]}`))
	if !engHasWarn(pv, "999") || !engHasWarn(pv, "not found") {
		t.Errorf("want missing-channel warning: %v", pv.Warnings)
	}
	h.rt.warns = []string{"router says hi"}
	pv, _ = h.e.Preview(ctx, engPolicyCreateReq(`{}`))
	if !engHasWarn(pv, "router says hi") {
		t.Errorf("router warnings must surface: %v", pv.Warnings)
	}
	req := engPolicyCreateReq(`{}`)
	req.TemplateID = TplVMMemoryHigh
	pv, _ = h.e.Preview(ctx, req)
	if !engHasWarn(pv, "Ops Agent") {
		t.Errorf("want Ops Agent warning: %v", pv.Warnings)
	}
}

func TestInvalidInputs(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	bad := []PreviewRequest{
		{Kind: "nope", Action: ActionCreate},
		engPolicyCreateReq(`{"threshold":500}`),
		engPolicyCreateReq(`{"bogus":1}`),
		{Kind: TargetPolicy, Action: ActionCreate, Project: "proj-a", TemplateID: "nope"},
		{Kind: TargetPolicy, Action: ActionEnd},
		{Kind: TargetPolicy, Action: ActionDelete},
	}
	for i, r := range bad {
		if _, err := h.e.Preview(ctx, r); !errors.Is(err, ErrInvalidParams) {
			t.Errorf("case %d: err = %v", i, err)
		}
	}
	if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionDelete, Target: "projects/proj-a/alertPolicies/404"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing target = %v", err)
	}
}

func TestRepoFailuresNoHistoryAndRetry(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	h.iac.failErr = fmt.Errorf("%w: GitHub says no", ErrPermissionDenied)
	pv, _ := h.e.Preview(ctx, engPolicyCreateReq(`{}`))
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("apply = %v", err)
	}
	if len(h.history(t)) != 0 || h.kicked != 0 {
		t.Fatal("history written / tracker kicked on failure")
	}
	// a repo that cannot be read at preview time only warns
	h.iac.failErr = nil
	h.iac.readErr = fmt.Errorf("%w: GitHub down", ErrUpstream)
	pv, err := h.e.Preview(ctx, engPolicyCreateReq(`{"threshold":70}`))
	if err != nil || !engHasWarn(pv, "Could not read the infra repo") || len(pv.IaCFiles) != 0 {
		t.Fatalf("preview = %+v %v", pv, err)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); !errors.Is(err, ErrUpstream) {
		t.Fatalf("apply with unreadable repo = %v", err)
	}
}

// Every policy file cloud0 writes gets alert_strategy.auto_close (30 min)
// unless the draft sets its own, and a rewrite keeps the file's value.
func TestPolicyFilesCarryAutoClose(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := engSeedManaged(h)
	propose := func(t *testing.T) IaCFile {
		t.Helper()
		pv, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionDisable, Target: name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); err != nil {
			t.Fatal(err)
		}
		return h.lastProposal(t).Files[0]
	}
	// New file: the default.
	if f := propose(t); !strings.Contains(f.Content, `"auto_close": "1800s"`) {
		t.Fatalf("new file lacks the default auto_close:\n%s", f.Content)
	}
	// Rewrite of a file that has one (here set by hand, as a list block): kept.
	h.iac.files[engPolicyFile] = `{"import":[{"to":"google_monitoring_alert_policy.cloud0_vm_cpu_high","id":"` + name + `"}],` +
		`"resource":{"google_monitoring_alert_policy":{"cloud0_vm_cpu_high":{"alert_strategy":[{"auto_close":"3600s"}]}}}}`
	if f := propose(t); f.Action != ActionUpdate || !strings.Contains(f.Content, `"auto_close": "3600s"`) {
		t.Fatalf("rewrite dropped the file's auto_close:\n%s", f.Content)
	}
}

func TestSnoozesAndChannelsAreReadOnly(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	pol := engSeedManaged(h)
	for _, req := range []PreviewRequest{
		{Kind: TargetSnooze, Action: ActionCreate, Params: json.RawMessage(fmt.Sprintf(`{"project":"proj-a","display_name":"deploy","policy_names":[%q],"duration_seconds":3600}`, pol))},
		{Kind: TargetSnooze, Action: ActionEnd, Target: "projects/proj-a/snoozes/s1"},
		{Kind: TargetChannel, Action: ActionCreate, Params: json.RawMessage(`{"project":"proj-a","type":"webhook_tokenauth","display_name":"hook","sensitive_labels":{"url":"https://hooks.example.com/SECRET"}}`)},
		{Kind: TargetChannel, Action: ActionDelete, Target: engChanOK},
	} {
		_, err := h.e.Preview(ctx, req)
		if !errors.Is(err, ErrReadOnly) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s %s = %v, want ErrReadOnly", req.Kind, req.Action, err)
		}
	}
	h.noGCPWrites(t)
}

// ---- uptime checks and budgets ---------------------------------------------

func TestUptimeLifecycle(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	params := `{"project":"proj-a","display_name":"api health","host":"api.example.com","path":"/health","use_ssl":true,"period_seconds":60,"timeout_seconds":10}`
	pv, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetUptimeCheck, Action: ActionCreate, Params: json.RawMessage(params)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pv.Desired), `"period":"60s"`) || !strings.Contains(string(pv.Desired), `"managed-by":"cloud0"`) || !strings.Contains(pv.Gcloud, "gcloud monitoring uptime create") {
		t.Fatalf("preview = %s / %s", pv.Desired, pv.Gcloud)
	}
	res, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken})
	if err != nil || res.Target != "" || res.Status != StatusProposed {
		t.Fatalf("create = %+v %v", res, err)
	}
	f := h.lastProposal(t).Files[0]
	if f.Path != "gcp/proj-a/cloud0_uptime_api_health.tf.json" || !strings.Contains(f.Content, "google_monitoring_uptime_check_config") || !strings.Contains(f.Content, `"host": "api.example.com"`) {
		t.Fatalf("file = %+v", f)
	}
	if len(h.up.m) != 0 {
		t.Fatal("create must not reach GCP")
	}
	// the check exists once the infra CI applied the PR
	name := "projects/proj-a/uptimeCheckConfigs/api-health-1"
	h.up.m[name] = UptimeCheck{Name: name, Project: "proj-a", DisplayName: "api health", Host: "api.example.com", Managed: true}
	if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetUptimeCheck, Action: ActionUpdate, Target: name, Params: json.RawMessage(`{"display_name":"renamed","host":"api.example.com"}`)}); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("rename = %v", err)
	}
	pv, err = h.e.Preview(ctx, PreviewRequest{Kind: TargetUptimeCheck, Action: ActionUpdate, Target: name, Params: json.RawMessage(`{"display_name":"api health","host":"api2.example.com"}`)})
	if err != nil || len(pv.IaCFiles) != 1 || !strings.Contains(pv.IaCFiles[0].Content, `"id": "`+name+`"`) {
		t.Fatalf("update preview = %+v %v", pv.IaCFiles, err)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); err != nil {
		t.Fatalf("update: %v", err)
	}
	h.iac.files["gcp/proj-a/cloud0_uptime_api_health.tf.json"] = "{}"
	pv, _ = h.e.Preview(ctx, PreviewRequest{Kind: TargetUptimeCheck, Action: ActionDelete, Target: name})
	if !pv.RequiresConfirm {
		t.Fatal("delete needs confirm")
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken, ConfirmDelete: true}); err != nil || h.lastProposal(t).Files[0].Action != ActionDelete {
		t.Fatalf("delete: %v", err)
	}
	if len(h.history(t)) != 3 || len(h.up.m) != 1 {
		t.Fatalf("history = %d, checks = %d", len(h.history(t)), len(h.up.m))
	}
	unmanaged := "projects/proj-a/uptimeCheckConfigs/hand"
	h.up.m[unmanaged] = UptimeCheck{Name: unmanaged, Project: "proj-a", DisplayName: "hand made"}
	if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetUptimeCheck, Action: ActionDelete, Target: unmanaged}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("unmanaged delete = %v", err)
	}
	for _, bad := range []string{
		`{"project":"proj-a","display_name":"x","host":"https://api.example.com"}`,
		`{"project":"proj-a","display_name":"x","host":"a.example.com","period_seconds":120}`,
		`{"project":"proj-a","display_name":"x","host":"a.example.com","timeout_seconds":99}`,
		`{"project":"proj-a","host":"a.example.com"}`,
	} {
		if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetUptimeCheck, Action: ActionCreate, Params: json.RawMessage(bad)}); !errors.Is(err, ErrInvalidParams) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestUptimePolicyReferencesRepoCheck(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	name := "projects/proj-a/uptimeCheckConfigs/api-health-1"
	h.up.m[name] = UptimeCheck{Name: name, Project: "proj-a", DisplayName: "api health", Host: "api.example.com", Managed: true}
	h.iac.files["gcp/proj-a/cloud0_uptime_api_health.tf.json"] = "{}"
	pv, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetPolicy, Action: ActionCreate, Project: "proj-a", TemplateID: TplUptimeDown,
		Params: json.RawMessage(`{"instance":"warning","uptime_check_ids":["api-health-1"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.IaCFiles) != 1 || pv.IaCFiles[0].Path != "gcp/proj-a/cloud0_policy_uptime_down_warning.tf.json" ||
		!strings.Contains(pv.IaCFiles[0].Content, "${google_monitoring_uptime_check_config.cloud0_api_health.uptime_check_id}") {
		t.Fatalf("files = %+v", pv.IaCFiles)
	}
}

func TestBudgetLifecycle(t *testing.T) {
	h := newEngHarness(t)
	ctx := context.Background()
	h.bu.m["billingAccounts/B/budgets/old"] = BudgetView{Name: "billingAccounts/B/budgets/old", DisplayName: "Existing", RawJSON: json.RawMessage(`{"displayName":"Existing","amount":5000}`)}
	pv, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetBudget, Action: ActionCreate, Project: "proj-a", Params: json.RawMessage(`{"display_name":"cloud0-account-monthly","amount":6480,"projects":["proj-a"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pv.Desired), engChanOK) || strings.Count(string(pv.Desired), "thresholdPercent") != 4 || !strings.Contains(pv.Gcloud, "gcloud billing budgets create") || !strings.Contains(pv.Gcloud, "forecasted-spend") {
		t.Fatalf("preview = %s / %s", pv.Desired, pv.Gcloud)
	}
	if _, err := h.e.Apply(ctx, ApplyRequest{PreviewToken: pv.PreviewToken}); err != nil {
		t.Fatalf("create: %v", err)
	}
	f := h.lastProposal(t).Files[0]
	if f.Path != "gcp/proj-a/cloud0_budget_cloud0_account_monthly.tf.json" || !strings.Contains(f.Content, `"billing_account": "AAAAAA-BBBBBB-CCCCCC"`) || !strings.Contains(f.Content, `"units": "6480"`) {
		t.Fatalf("file = %+v", f)
	}
	h.noGCPWrites(t)
	for _, bad := range []string{`{"display_name":"mine","amount":10}`, `{"display_name":"cloud0-x","amount":0}`} {
		if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetBudget, Action: ActionCreate, Params: json.RawMessage(bad)}); !errors.Is(err, ErrInvalidParams) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// unmanaged budgets (e.g. the infra repo's own) are read-only
	if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetBudget, Action: ActionUpdate, Target: "billingAccounts/B/budgets/old", Params: json.RawMessage(`{"display_name":"Existing","amount":7000}`)}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("unmanaged update = %v", err)
	}
	managed := "billingAccounts/B/budgets/new"
	h.bu.m[managed] = BudgetView{Name: managed, DisplayName: "cloud0-account-monthly", Managed: true, RawJSON: json.RawMessage(`{"displayName":"cloud0-account-monthly"}`)}
	if _, err := h.e.Preview(ctx, PreviewRequest{Kind: TargetBudget, Action: ActionUpdate, Target: managed, Params: json.RawMessage(`{"display_name":"cloud0-renamed","amount":7000}`)}); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("rename = %v", err)
	}
	pv, err = h.e.Preview(ctx, PreviewRequest{Kind: TargetBudget, Action: ActionUpdate, Target: managed, Params: json.RawMessage(`{"display_name":"cloud0-account-monthly","amount":7000}`)})
	if err != nil || len(pv.IaCFiles) != 1 || !strings.Contains(pv.IaCFiles[0].Content, `"id": "`+managed+`"`) {
		t.Fatalf("update = %+v %v", pv.IaCFiles, err)
	}
	h.rt.chans = nil
	pv, _ = h.e.Preview(ctx, PreviewRequest{Kind: TargetBudget, Action: ActionCreate, Params: json.RawMessage(`{"display_name":"cloud0-y","amount":1}`)})
	if !engHasWarn(pv, "No monitoring notification channels") {
		t.Errorf("warnings = %v", pv.Warnings)
	}
}

func TestNoStoreStillProposes(t *testing.T) {
	h := newEngHarness(t)
	e := NewEngine(EngineDeps{Builder: NewBuilder(), Policies: h.pol, Channels: h.ch, Uptime: h.up, Snoozes: h.sn, Budgets: h.bu, Router: h.rt, IaC: h.iac, Now: func() time.Time { return h.now }})
	pv, _ := e.Preview(context.Background(), engPolicyCreateReq(`{}`))
	res, err := e.Apply(context.Background(), ApplyRequest{PreviewToken: pv.PreviewToken})
	if err != nil || len(res.Warnings) == 0 || res.ChangeHistoryID != 0 || res.PRURL == "" {
		t.Fatalf("res = %+v %v", res, err)
	}
}
