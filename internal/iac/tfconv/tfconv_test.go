package tfconv_test

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/iac/tfconv"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden.tf.json")
	if *update || os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing golden %s (run with -update): %v", path, err)
	}
	if string(want) != string(got) {
		t.Errorf("%s differs from golden:\n--- got\n%s", path, got)
	}
	var v any
	if err := json.Unmarshal(got, &v); err != nil {
		t.Errorf("%s is not JSON: %v", path, err)
	}
}

func fixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// resource returns resource.<typ>.cloud0_<key> of a generated file.
func resource(t *testing.T, file []byte, typ, key string) map[string]any {
	t.Helper()
	var doc struct {
		Comment  string                               `json:"//"`
		Resource map[string]map[string]map[string]any `json:"resource"`
	}
	if err := json.Unmarshal(file, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Comment == "" {
		t.Error("missing // comment")
	}
	r, ok := doc.Resource[typ][tfconv.ResourceName(key)]
	if !ok {
		t.Fatalf("no %s.%s in %s", typ, tfconv.ResourceName(key), file)
	}
	return r
}

func uptimeCtx(ids ...string) alerting.BuildContext {
	c := alerting.BuildContext{Project: "proj-a", Channels: []string{"projects/proj-a/notificationChannels/111"}}
	for _, id := range ids {
		c.UptimeChecks = append(c.UptimeChecks, alerting.UptimeCheck{Name: "projects/proj-a/uptimeCheckConfigs/" + id, Project: "proj-a"})
	}
	return c
}

func build(t *testing.T, id string, p alerting.TemplateParams, ctx alerting.BuildContext) json.RawMessage {
	t.Helper()
	b := alerting.NewBuilder()
	tpl, ok := b.Template(id)
	if !ok {
		t.Fatalf("template %s missing", id)
	}
	merged, err := b.Merge(tpl, p)
	if err != nil {
		t.Fatal(err)
	}
	built, err := b.Build(tpl, merged, ctx)
	if err != nil {
		t.Fatalf("build %s: %v", id, err)
	}
	return built.Policy
}

func TestAlertPolicy_EveryTemplate(t *testing.T) {
	type tc struct {
		name, id string
		p        alerting.TemplateParams
		ctx      alerting.BuildContext
		o        tfconv.Options
	}
	var cases []tc
	for _, id := range alerting.AllTemplateIDs {
		if id == alerting.TplUptimeDown {
			continue
		}
		cases = append(cases, tc{name: id, id: id, ctx: uptimeCtx()})
	}
	cases = append(cases,
		tc{name: "uptime_down_warning", id: alerting.TplUptimeDown, p: alerting.TemplateParams{Instance: "warning"}, ctx: uptimeCtx("check-1")},
		tc{name: "uptime_down_critical", id: alerting.TplUptimeDown, p: alerting.TemplateParams{Instance: "critical"}, ctx: uptimeCtx("check-1", "check-2")},
		tc{name: "uptime_down_refs", id: alerting.TplUptimeDown,
			p:   alerting.TemplateParams{Instance: "critical", UptimeCheckIDs: []string{"api-health-abc", "legacy-check"}},
			ctx: uptimeCtx("api-health-abc", "legacy-check"),
			o:   tfconv.Options{Project: "proj-a", UptimeRefs: map[string]string{"api-health-abc": "api_health"}}},
	)
	seen := map[string]bool{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rest := build(t, c.id, c.p, c.ctx)
			key := tfconv.Key(c.id, c.p.Instance)
			got, err := tfconv.AlertPolicy(key, rest, c.o)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, "policy_"+c.name, got)
			r := resource(t, got, tfconv.TypePolicy, key)
			labels, _ := r["user_labels"].(map[string]any)
			if labels["managed-by"] != "cloud0" || labels["cloud0-template"] != c.id {
				t.Errorf("user_labels = %v", labels)
			}
			if c.p.Instance != "" && labels["cloud0-instance"] != c.p.Instance {
				t.Errorf("cloud0-instance = %v", labels["cloud0-instance"])
			}
			if _, ok := r["conditions"].([]any); !ok {
				t.Errorf("conditions must be an array: %T", r["conditions"])
			}
			if strings.Contains(string(got), "displayName") || strings.Contains(string(got), "userLabels") {
				t.Error("camelCase key leaked into the Terraform file")
			}
		})
		seen[c.id] = true
	}
	for _, id := range alerting.AllTemplateIDs {
		if !seen[id] {
			t.Errorf("template %s has no golden case", id)
		}
	}
}

func TestAlertPolicy_SpecialFields(t *testing.T) {
	logm, err := tfconv.AlertPolicy("x", build(t, alerting.TplRunErrorLogged, alerting.TemplateParams{}, uptimeCtx()), tfconv.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := resource(t, logm, tfconv.TypePolicy, "x")
	as := r["alert_strategy"].(map[string]any)
	if as["notification_rate_limit"].(map[string]any)["period"] != "3600s" {
		t.Errorf("alert_strategy = %v", as)
	}
	cond := r["conditions"].([]any)[0].(map[string]any)
	if _, ok := cond["condition_matched_log"].(map[string]any); !ok {
		t.Errorf("condition_matched_log missing: %v", cond)
	}
	if r["documentation"].(map[string]any)["mime_type"] != "text/markdown" {
		t.Error("documentation.mime_type")
	}

	mem, err := tfconv.AlertPolicy("y", build(t, alerting.TplSQLMemoryHigh, alerting.TemplateParams{}, uptimeCtx()), tfconv.Options{})
	if err != nil {
		t.Fatal(err)
	}
	th := resource(t, mem, tfconv.TypePolicy, "y")["conditions"].([]any)[0].(map[string]any)["condition_threshold"].(map[string]any)
	if th["denominator_filter"] == nil || th["denominator_aggregations"] == nil {
		t.Errorf("denominator fields missing: %v", th)
	}
	if _, ok := th["aggregations"].([]any); !ok {
		t.Error("aggregations must be an array")
	}
	if _, ok := th["trigger"].(map[string]any); !ok {
		t.Error("trigger must be an object")
	}
}

func TestAlertPolicy_UptimeRefs(t *testing.T) {
	rest := build(t, alerting.TplUptimeDown, alerting.TemplateParams{Instance: "warning", UptimeCheckIDs: []string{"api-health-abc", "api-health-abcdef"}},
		uptimeCtx("api-health-abc", "api-health-abcdef"))
	got, err := tfconv.AlertPolicy("u", rest, tfconv.Options{UptimeRefs: map[string]string{"api-health-abc": "api_health"}})
	if err != nil {
		t.Fatal(err)
	}
	f := resource(t, got, tfconv.TypePolicy, "u")["conditions"].([]any)[0].(map[string]any)["condition_threshold"].(map[string]any)["filter"].(string)
	if !strings.Contains(f, `"${google_monitoring_uptime_check_config.cloud0_api_health.uptime_check_id}"`) {
		t.Errorf("reference missing: %s", f)
	}
	if !strings.Contains(f, `"api-health-abcdef"`) {
		t.Errorf("a longer id sharing the prefix must stay literal: %s", f)
	}
}

func TestAlertPolicy_LiveBodyDropsOutputOnlyAndEscapes(t *testing.T) {
	got, err := tfconv.AlertPolicy("vm_cpu_high", fixture(t, "policy_live.rest.json"), tfconv.Options{
		Project: "proj-a", ImportID: "projects/proj-a/alertPolicies/333",
	})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "policy_live", got)
	s := string(got)
	for _, bad := range []string{"creation_record", "mutation_record", "alertPolicies/333/conditions", `"name"`} {
		if strings.Contains(s, bad) {
			t.Errorf("output-only %q leaked", bad)
		}
	}
	r := resource(t, got, tfconv.TypePolicy, "vm_cpu_high")
	if r["enabled"] != false || r["project"] != "proj-a" {
		t.Errorf("enabled/project = %v/%v", r["enabled"], r["project"])
	}
	if !strings.Contains(s, `$${duration}`) || !strings.Contains(s, `%%{value}`) || !strings.Contains(s, `$${link}`) {
		t.Errorf("template sequences not escaped:\n%s", s)
	}
	var doc struct {
		Import []map[string]string `json:"import"`
	}
	_ = json.Unmarshal(got, &doc)
	if len(doc.Import) != 1 || doc.Import[0]["to"] != "google_monitoring_alert_policy.cloud0_vm_cpu_high" || doc.Import[0]["id"] != "projects/proj-a/alertPolicies/333" {
		t.Errorf("import = %v", doc.Import)
	}
}

func TestUptimeCheck(t *testing.T) {
	for _, name := range []string{"uptime_managed", "uptime_live"} {
		t.Run(name, func(t *testing.T) {
			got, err := tfconv.UptimeCheck("api_health", fixture(t, name+".rest.json"), tfconv.Options{Project: "proj-a"})
			if err != nil {
				t.Fatal(err)
			}
			golden(t, name, got)
			r := resource(t, got, tfconv.TypeUptime, "api_health")
			mr := r["monitored_resource"].(map[string]any)
			if mr["labels"].(map[string]any)["project_id"] != "proj-a" {
				t.Errorf("monitored_resource = %v", mr)
			}
			if r["user_labels"].(map[string]any)["managed-by"] != "cloud0" {
				t.Error("user_labels")
			}
			if _, ok := r["uptime_check_id"]; ok {
				t.Error("uptime_check_id is output-only")
			}
		})
	}
	got, _ := tfconv.UptimeCheck("api_health", fixture(t, "uptime_live.rest.json"), tfconv.Options{})
	hc := resource(t, got, tfconv.TypeUptime, "api_health")["http_check"].(map[string]any)
	if hc["headers"].(map[string]any)["X-Probe"] != "cloud0" {
		t.Errorf("header keys must keep their case: %v", hc["headers"])
	}
}

func TestBudget(t *testing.T) {
	for _, name := range []string{"budget_account", "budget_service"} {
		t.Run(name, func(t *testing.T) {
			got, err := tfconv.Budget("acct", fixture(t, name+".rest.json"), tfconv.Options{BillingAccount: "billingAccounts/AAAAAA-BBBBBB-CCCCCC"})
			if err != nil {
				t.Fatal(err)
			}
			golden(t, name, got)
			r := resource(t, got, tfconv.TypeBudget, "acct")
			if r["billing_account"] != "AAAAAA-BBBBBB-CCCCCC" {
				t.Errorf("billing_account = %v", r["billing_account"])
			}
			if _, ok := r["all_updates_rule"].(map[string]any); !ok {
				t.Error("notificationsRule must become all_updates_rule")
			}
			sa := r["amount"].(map[string]any)["specified_amount"].(map[string]any)
			if _, ok := sa["units"].(string); !ok {
				t.Errorf("units must stay a string: %T", sa["units"])
			}
			if _, ok := r["threshold_rules"].([]any); !ok {
				t.Error("threshold_rules must be an array")
			}
		})
	}
	if _, err := tfconv.Budget("acct", fixture(t, "budget_account.rest.json"), tfconv.Options{}); err == nil {
		t.Error("budget without billing account must fail")
	}
	got, err := tfconv.Budget("lp", json.RawMessage(`{"name":"billingAccounts/A/budgets/1","etag":"x","displayName":"cloud0-lp","amount":{"lastPeriodAmount":{}},
		"budgetFilter":{"labels":{"env":["prod"]},"calendarPeriod":"MONTH"}}`), tfconv.Options{BillingAccount: "A"})
	if err != nil {
		t.Fatal(err)
	}
	r := resource(t, got, tfconv.TypeBudget, "lp")
	if r["amount"].(map[string]any)["last_period_amount"] != true {
		t.Errorf("last_period_amount = %v", r["amount"])
	}
	if r["budget_filter"].(map[string]any)["labels"].(map[string]any)["env"] != "prod" {
		t.Errorf("labels = %v", r["budget_filter"])
	}
	if strings.Contains(string(got), "etag") {
		t.Error("etag leaked")
	}
}

func TestUnknownFieldIsAnError(t *testing.T) {
	_, err := tfconv.AlertPolicy("x", json.RawMessage(`{"displayName":"a","conditions":[{"displayName":"c","conditionThreshold":{"filter":"f","bogusField":1}}]}`), tfconv.Options{})
	if err == nil || !strings.Contains(err.Error(), "conditions[0].conditionThreshold.bogusField") {
		t.Errorf("err = %v", err)
	}
	if _, err := tfconv.UptimeCheck("x", json.RawMessage(`{"mystery":true}`), tfconv.Options{}); err == nil {
		t.Error("unknown uptime field must fail")
	}
	if _, err := tfconv.AlertPolicy("x", json.RawMessage(`[1]`), tfconv.Options{}); err == nil {
		t.Error("non-object must fail")
	}
	if _, err := tfconv.AlertPolicy("Bad Key", json.RawMessage(`{}`), tfconv.Options{}); err == nil {
		t.Error("invalid key must fail")
	}
}

func TestKey(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"vm_cpu_high", ""}, "vm_cpu_high"},
		{[]string{"uptime_down", "warning"}, "uptime_down_warning"},
		{[]string{"cloud0-account-monthly"}, "cloud0_account_monthly"},
		{[]string{"  Hello, World!  "}, "hello_world"},
		{[]string{"123abc"}, "x123abc"},
		{[]string{"__a__", "--b--"}, "a_b"},
		{[]string{"", ""}, "x"},
		{[]string{"Ünïcode ✓ name"}, "n_code_name"},
	}
	for _, c := range cases {
		if got := tfconv.Key(c.in...); got != c.want {
			t.Errorf("Key(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	long := tfconv.Key(strings.Repeat("abcdefghij", 10))
	if len(long) != 60 || long != tfconv.Key(strings.Repeat("abcdefghij", 10)) {
		t.Errorf("long key = %q (%d)", long, len(long))
	}
	if long == tfconv.Key(strings.Repeat("abcdefghij", 10)+"z") {
		t.Error("different long inputs must differ")
	}
}

func TestFilesAndKindOfFile(t *testing.T) {
	cases := []struct{ file, kind, typ string }{
		{tfconv.PolicyFile("uptime_down_warning"), "policy", tfconv.TypePolicy},
		{tfconv.UptimeFile("api_health"), "uptime", tfconv.TypeUptime},
		{tfconv.BudgetFile("cloud0_account_monthly"), "budget", tfconv.TypeBudget},
	}
	for _, c := range cases {
		kind, key, ok := tfconv.KindOfFile(c.file)
		if !ok || kind != c.kind || tfconv.TypeOfKind(kind) != c.typ {
			t.Errorf("KindOfFile(%q) = %q %q %v", c.file, kind, key, ok)
		}
		var back string
		switch kind {
		case "policy":
			back = tfconv.PolicyFile(key)
		case "uptime":
			back = tfconv.UptimeFile(key)
		case "budget":
			back = tfconv.BudgetFile(key)
		}
		if back != c.file {
			t.Errorf("round trip %q → %q", c.file, back)
		}
	}
	if tfconv.PolicyFile("vm_cpu_high") != "cloud0_policy_vm_cpu_high.tf.json" {
		t.Error(tfconv.PolicyFile("vm_cpu_high"))
	}
	for _, bad := range []string{"alerts.tf", "cloud0_policy_.tf.json", "cloud0_other_x.tf.json", "cloud0_policy_Bad.tf.json", "cloud0_policy_x.tf"} {
		if _, _, ok := tfconv.KindOfFile(bad); ok {
			t.Errorf("KindOfFile(%q) should fail", bad)
		}
	}
	if tfconv.Address(tfconv.TypeUptime, "a") != "google_monitoring_uptime_check_config.cloud0_a" {
		t.Error(tfconv.Address(tfconv.TypeUptime, "a"))
	}
}

func TestAlertPolicyAutoClose(t *testing.T) {
	attrs := func(t *testing.T, rest string, o tfconv.Options) map[string]any {
		t.Helper()
		got, err := tfconv.AlertPolicy("k", json.RawMessage(rest), o)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Resource map[string]map[string]map[string]any `json:"resource"`
		}
		if err := json.Unmarshal(got, &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Resource[tfconv.TypePolicy][tfconv.ResourceName("k")]
	}
	autoClose := func(a map[string]any) any {
		as, _ := a["alert_strategy"].(map[string]any)
		return as["auto_close"]
	}
	// No alertStrategy: the default.
	if got := autoClose(attrs(t, `{"displayName":"x","combiner":"OR"}`, tfconv.Options{})); got != tfconv.DefaultAutoClose {
		t.Errorf("default = %v", got)
	}
	// An alertStrategy without autoClose keeps its other fields and gets the default.
	a := attrs(t, `{"displayName":"x","alertStrategy":{"notificationRateLimit":{"period":"300s"}}}`, tfconv.Options{})
	if autoClose(a) != tfconv.DefaultAutoClose || a["alert_strategy"].(map[string]any)["notification_rate_limit"] == nil {
		t.Errorf("merged = %v", a["alert_strategy"])
	}
	// The draft's own value wins over the default and the existing file's.
	if got := autoClose(attrs(t, `{"displayName":"x","alertStrategy":{"autoClose":"604800s"}}`, tfconv.Options{AutoClose: "3600s"})); got != "604800s" {
		t.Errorf("draft's own = %v", got)
	}
	// A rewrite without the draft's own keeps the existing file's.
	if got := autoClose(attrs(t, `{"displayName":"x"}`, tfconv.Options{AutoClose: "3600s"})); got != "3600s" {
		t.Errorf("kept = %v", got)
	}
}

func TestExistingAutoClose(t *testing.T) {
	obj := `{"resource":{"google_monitoring_alert_policy":{"cloud0_k":{"alert_strategy":{"auto_close":"1800s"}}}}}`
	list := `{"resource":{"google_monitoring_alert_policy":{"cloud0_k":{"alert_strategy":[{"auto_close":"7200s"}]}}}}`
	for in, want := range map[string]string{obj: "1800s", list: "7200s", `{"resource":{}}`: "", `not json`: "",
		`{"resource":{"google_monitoring_alert_policy":{"cloud0_other":{"alert_strategy":{"auto_close":"1s"}}}}}`: ""} {
		if got := tfconv.ExistingAutoClose([]byte(in), "k"); got != want {
			t.Errorf("tfconv.ExistingAutoClose(%s) = %q, want %q", in, got, want)
		}
	}
}
