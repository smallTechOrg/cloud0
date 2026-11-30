package iac

import (
	"strings"
	"testing"
)

// planComment mirrors what the infra CI posts on a pull request.
func planComment(summary string, lines ...string) string {
	return "### Terraform plan — `gcp/proj-a`\n**" + summary + "**\n\n<details><summary>Changes</summary>\n\n```\n" +
		strings.Join(lines, "\n") + "\n```\n</details>"
}

func TestParsePlan(t *testing.T) {
	c := planComment("Plan: 1 to add, 1 to change, 1 to destroy.",
		"  # google_monitoring_alert_policy.cloud0_vm_cpu_high will be created",
		"  # google_monitoring_uptime_check_config.cloud0_api_health will be updated in-place",
		"  # google_billing_budget.cloud0_account_monthly will be destroyed",
	)
	p := ParsePlan(c)
	if !p.Found || p.Add != 1 || p.Change != 1 || p.Destroy != 1 || p.HasError || p.Summary != "Plan: 1 to add, 1 to change, 1 to destroy." {
		t.Fatalf("plan = %+v", p)
	}
	if got := strings.Join(p.Addresses(), ","); got != "google_monitoring_alert_policy.cloud0_vm_cpu_high,google_monitoring_uptime_check_config.cloud0_api_health,google_billing_budget.cloud0_account_monthly" {
		t.Fatalf("addresses = %s", got)
	}
	if p.Changes[1].Action != "updated in-place" {
		t.Errorf("action = %q", p.Changes[1].Action)
	}
	imp := ParsePlan(planComment("Plan: 1 to import, 0 to add, 1 to change, 0 to destroy.", "  # google_monitoring_alert_policy.cloud0_x will be updated in-place"))
	if imp.Import != 1 || imp.Change != 1 {
		t.Fatalf("import plan = %+v", imp)
	}
	if nc := ParsePlan(planComment("No changes. Your infrastructure matches the configuration.")); !nc.Found || !nc.NoChanges {
		t.Fatalf("no changes = %+v", nc)
	}
	if f := ParsePlan(planComment("plan failed")); f.Found {
		t.Fatalf("failed plan must have no summary: %+v", f)
	}
}

func TestSafeToMerge(t *testing.T) {
	cases := []struct {
		name string
		text string
		ok   bool
		why  string
	}{
		{"cloud0 only", planComment("Plan: 1 to add, 0 to change, 0 to destroy.", "  # google_monitoring_alert_policy.cloud0_vm_cpu_high will be created"), true, ""},
		{"replace and logging metric", planComment("Plan: 2 to add, 0 to change, 1 to destroy.",
			"  # google_monitoring_uptime_check_config.cloud0_api must be replaced",
			"  # google_logging_metric.cloud0_errors will be created"), true, ""},
		{"no changes", planComment("No changes. Your infrastructure matches the configuration."), true, ""},
		{"indexed cloud0", planComment("Plan: 1 to add, 0 to change, 0 to destroy.", `  # google_billing_budget.cloud0_b["x"] will be created`), true, ""},
		{"hand-written policy", planComment("Plan: 0 to add, 1 to change, 0 to destroy.", "  # google_monitoring_alert_policy.run_5xx will be updated in-place"), false, "hand-written"},
		{"other type", planComment("Plan: 0 to add, 0 to change, 1 to destroy.", "  # google_compute_instance.cloud0_vm will be destroyed"), false, "google_compute_instance"},
		{"drift elsewhere", planComment("Plan: 1 to add, 1 to change, 0 to destroy.",
			"  # google_monitoring_alert_policy.cloud0_a will be created",
			"  # google_cloud_run_v2_service.api will be updated in-place"), false, "google_cloud_run_v2_service"},
		{"module", planComment("Plan: 1 to add, 0 to change, 0 to destroy.", "  # module.x.google_monitoring_alert_policy.cloud0_a will be created"), false, "top-level"},
		{"error", planComment("Plan: 1 to add, 0 to change, 0 to destroy.", "  # google_monitoring_alert_policy.cloud0_a will be created", "Error: something"), false, "Error"},
		{"failed", planComment("plan failed"), false, "summary"},
		{"truncated", planComment("Plan: 3 to add, 0 to change, 0 to destroy."), false, "lists no resources"},
	}
	for _, c := range cases {
		ok, why := ParsePlan(c.text).SafeToMerge()
		if ok != c.ok || !strings.Contains(why, c.why) {
			t.Errorf("%s: ok=%v why=%q", c.name, ok, why)
		}
	}
}

func TestSafeToMergeRefusesTruncatedPlan(t *testing.T) {
	p := ParsePlan("**Plan: 0 to add, 1 to change, 0 to destroy.**\n```\n  # google_monitoring_alert_policy.cloud0_x will be updated in-place\n… (truncated)\n```")
	if ok, why := p.SafeToMerge(); ok || !strings.Contains(why, "truncated") {
		t.Fatalf("truncated plan must not be merged: ok=%v why=%q", ok, why)
	}
}
