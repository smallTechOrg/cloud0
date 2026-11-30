package alerting

import (
	"context"
	"strings"
	"testing"
)

type fakeCov struct {
	vms    []VMInfo
	dbs    []DBInfo
	runs   []ServiceInfo
	pols   []PolicyView
	agents map[string]bool
}

func (f fakeCov) VMs(context.Context) ([]VMInfo, error)           { return f.vms, nil }
func (f fakeCov) CloudSQL(context.Context) ([]DBInfo, error)      { return f.dbs, nil }
func (f fakeCov) CloudRun(context.Context) ([]ServiceInfo, error) { return f.runs, nil }
func (f fakeCov) Policies(context.Context) ([]PolicyView, error)  { return f.pols, nil }
func (f fakeCov) HasOpsAgent(_ context.Context, vm VMInfo) (bool, error) {
	return f.agents[vm.Name], nil
}

func covPolicy(name, filter, typ string) PolicyView {
	return PolicyView{Name: "projects/proj-a/alertPolicies/" + name, Project: "proj-a", Enabled: true,
		Conditions: []ConditionSummary{{Type: typ, Filter: filter}}}
}

func covRow(t *testing.T, rows []CoverageRow, typ, res string) CoverageRow {
	t.Helper()
	n := 0
	var out CoverageRow
	for _, r := range rows {
		if r.ResourceType == typ && r.Resource == res {
			out = r
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%s %s appears %d times", typ, res, n)
	}
	return out
}

func covSig(r CoverageRow, name string) CoverageSignal {
	for _, s := range r.Signals {
		if s.Signal == name {
			return s
		}
	}
	return CoverageSignal{Signal: "MISSING"}
}

func TestCoverageVMGapHints(t *testing.T) {
	src := fakeCov{
		vms: []VMInfo{{Project: "proj-a", Name: "vm-a", ID: "111"}, {Project: "proj-a", Name: "vm-b", ID: "222"}, {Project: "proj-a", Name: "vm-c", ID: "333"}},
		pols: []PolicyView{
			covPolicy("1", `metric.type="compute.googleapis.com/instance/cpu/utilization" resource.type="gce_instance"`, "threshold"),
			covPolicy("2", `metric.type="agent.googleapis.com/memory/percent_used" resource.type="gce_instance"`, "threshold"),
		},
		agents: map[string]bool{"vm-b": true, "vm-c": true},
	}
	rows, err := NewCoverageProvider(src).Coverage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a := covRow(t, rows, "vm", "vm-a")
	if !covSig(a, "cpu").Covered || covSig(a, "memory").Covered || covSig(a, "disk").Covered ||
		a.Hint != "VM vm-a has CPU alert but no memory/disk alert coverage: install the Ops Agent." {
		t.Fatalf("vm-a: %+v", a)
	}
	if !strings.Contains(covSig(a, "memory").Reason, "Ops Agent") {
		t.Fatalf("reason: %+v", covSig(a, "memory"))
	}
	b := covRow(t, rows, "vm", "vm-b")
	if !covSig(b, "memory").Covered || covSig(b, "disk").Covered || !strings.Contains(b.Hint, "disk") ||
		covSig(b, "memory").Policies[0] != "projects/proj-a/alertPolicies/2" {
		t.Fatalf("vm-b: %+v", b)
	}
}

func TestCoverageSingleVMPolicyAndDisabled(t *testing.T) {
	src := fakeCov{
		vms: []VMInfo{{Project: "proj-a", Name: "vm-a", ID: "111"}, {Project: "proj-a", Name: "vm-b", ID: "222"}},
		pols: []PolicyView{
			covPolicy("1", `metric.type="compute.googleapis.com/instance/cpu/utilization" metric.labels.instance_name="vm-a"`, "threshold"),
		},
	}
	off := covPolicy("2", `metric.type="compute.googleapis.com/instance/cpu/utilization"`, "threshold")
	off.Enabled = false
	src.pols = append(src.pols, off)
	rows, _ := NewCoverageProvider(src).Coverage(context.Background())
	if !covSig(covRow(t, rows, "vm", "vm-a"), "cpu").Covered {
		t.Fatal("vm-a should be covered by its own policy")
	}
	b := covRow(t, rows, "vm", "vm-b")
	if covSig(b, "cpu").Covered || !strings.Contains(b.Hint, "no CPU alert") {
		t.Fatalf("vm-b must not be covered by a vm-a-only or disabled policy: %+v", b)
	}
}

func TestCoverageCloudRunAndSQL(t *testing.T) {
	src := fakeCov{
		runs: []ServiceInfo{{Project: "proj-a", Name: "svc-a"}, {Project: "proj-a", Name: "svc-b"}},
		dbs:  []DBInfo{{Project: "proj-a", Name: "db-a", Tier: "db-f1-micro"}, {Project: "proj-a", Name: "db-b", Tier: "db-custom-1-3840"}},
		pols: []PolicyView{
			covPolicy("1", `metric.type="run.googleapis.com/request_count" resource.type="cloud_run_revision" metric.labels.response_code_class="5xx" resource.labels.service_name="svc-a"`, "threshold"),
			covPolicy("2", `metric.type="cloudsql.googleapis.com/database/cpu/utilization" resource.type="cloudsql_database"`, "threshold"),
			covPolicy("3", `metric.type="cloudsql.googleapis.com/database/up" resource.labels.database_id="proj-a:db-b"`, "threshold"),
		},
	}
	rows, err := NewCoverageProvider(src).Coverage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !covSig(covRow(t, rows, "cloud_run", "svc-a"), "errors").Covered {
		t.Fatal("svc-a should be covered")
	}
	b := covRow(t, rows, "cloud_run", "svc-b")
	if covSig(b, "errors").Covered || !strings.Contains(b.Hint, "svc-b") {
		t.Fatalf("svc-b: %+v", b)
	}
	a := covRow(t, rows, "cloudsql", "db-a")
	if covSig(a, "down").Covered || !strings.Contains(a.Hint, "no database-down alert") ||
		!covSig(a, "cpu").Covered || !strings.Contains(covSig(a, "memory").Reason, "Shared-core") {
		t.Fatalf("db-a: %+v", a)
	}
	d := covRow(t, rows, "cloudsql", "db-b")
	if !covSig(d, "down").Covered || strings.Contains(d.Hint, "down") {
		t.Fatalf("db-b: %+v", d)
	}
}

func TestCoverageLogMatchCoversCloudRun(t *testing.T) {
	src := fakeCov{
		runs: []ServiceInfo{{Project: "proj-a", Name: "svc-a"}},
		pols: []PolicyView{covPolicy("1", `resource.type="cloud_run_revision" AND severity>=ERROR`, "log_match")},
	}
	rows, _ := NewCoverageProvider(src).Coverage(context.Background())
	if !covSig(covRow(t, rows, "cloud_run", "svc-a"), "errors").Covered {
		t.Fatal("log-match should cover")
	}
}

func TestCoverageEmpty(t *testing.T) {
	rows, err := NewCoverageProvider(fakeCov{}).Coverage(context.Background())
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("%v %#v", err, rows)
	}
}

// The live fleet-wide Cloud Run 5xx policy is a PromQL condition.
const promRun5xxAll = `(sum by (service_name) (increase(run_googleapis_com:request_count{monitored_resource="cloud_run_revision", response_code_class="5xx"}[30m])) >= 20) and (sum by (service_name) (increase(run_googleapis_com:request_count{monitored_resource="cloud_run_revision", response_code_class="5xx"}[30m])) / sum by (service_name) (increase(run_googleapis_com:request_count{monitored_resource="cloud_run_revision"}[30m])) >= 0.1)`

func TestCoveragePromQLCloudRun(t *testing.T) {
	runs := []ServiceInfo{{Project: "proj-a", Name: "svc-a"}, {Project: "proj-a", Name: "svc-b"}}
	covered := func(t *testing.T, q string) map[string]bool {
		t.Helper()
		rows, err := NewCoverageProvider(fakeCov{runs: runs, pols: []PolicyView{covPolicy("1", q, "other")}}).Coverage(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return map[string]bool{"svc-a": covSig(covRow(t, rows, "cloud_run", "svc-a"), "errors").Covered, "svc-b": covSig(covRow(t, rows, "cloud_run", "svc-b"), "errors").Covered}
	}
	cases := []struct {
		name, q    string
		svcA, svcB bool
	}{
		{"fleet-wide count and ratio", promRun5xxAll, true, true},
		{"per service", `sum(rate(run_googleapis_com:request_count{monitored_resource="cloud_run_revision",service_name="svc-a",response_code_class="5xx"}[5m])) > 1`, true, false},
		{"per service regex", `sum(rate(run_googleapis_com:request_count{service_name=~"svc-(a|c)",response_code_class="5xx"}[5m])) > 1`, true, false},
		{"per service exclusion", `sum(rate(run_googleapis_com:request_count{service_name!="svc-a",response_code_class="5xx"}[5m])) > 1`, false, true},
		{"ratio narrowed on one side", `sum(rate(run_googleapis_com:request_count{response_code_class="5xx"}[5m])) / sum(rate(run_googleapis_com:request_count{service_name="svc-b"}[5m])) > 0.1`, false, true},
		{"utf-8 selector", `sum(rate({"run.googleapis.com/request_count", "monitored_resource"="cloud_run_revision", response_code_class="5xx"}[5m])) > 1`, true, true},
		{"no 5xx matcher", `sum(rate(run_googleapis_com:request_count{monitored_resource="cloud_run_revision"}[5m])) > 1000`, false, false},
		{"other resource type", `sum(rate(run_googleapis_com:request_count{monitored_resource="cloud_run_job",response_code_class="5xx"}[5m])) > 1`, false, false},
		{"other metric", `sum(rate(run_googleapis_com:request_latencies_count{response_code_class="5xx"}[5m])) > 1`, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := covered(t, c.q)
			if got["svc-a"] != c.svcA || got["svc-b"] != c.svcB {
				t.Fatalf("covered = %v, want svc-a=%v svc-b=%v", got, c.svcA, c.svcB)
			}
		})
	}
}

func TestCoveragePromQLVMAndSQL(t *testing.T) {
	src := fakeCov{
		vms: []VMInfo{{Project: "proj-a", Name: "vm-a", ID: "111"}, {Project: "proj-a", Name: "vm-b", ID: "222"}},
		dbs: []DBInfo{{Project: "proj-a", Name: "db-a"}, {Project: "proj-a", Name: "db-b"}},
		pols: []PolicyView{
			covPolicy("1", `avg by (instance_id) (compute_googleapis_com:instance_cpu_utilization{monitored_resource="gce_instance",instance_id="111"}) > 0.8`, "other"),
			covPolicy("2", `agent_googleapis_com:memory_percent_used{state="used"} > 90`, "other"),
			covPolicy("3", `cloudsql_googleapis_com:database_up{database_id="proj-a:db-b"} < 1`, "other"),
			covPolicy("4", `cloudsql_googleapis_com:database_cpu_utilization > 0.9`, "other"),
		},
		agents: map[string]bool{"vm-a": true, "vm-b": true},
	}
	rows, err := NewCoverageProvider(src).Coverage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a, b := covRow(t, rows, "vm", "vm-a"), covRow(t, rows, "vm", "vm-b")
	if !covSig(a, "cpu").Covered || covSig(b, "cpu").Covered {
		t.Fatalf("cpu: vm-a %+v vm-b %+v", covSig(a, "cpu"), covSig(b, "cpu"))
	}
	if !covSig(a, "memory").Covered || !covSig(b, "memory").Covered || covSig(a, "disk").Covered {
		t.Fatalf("memory/disk: %+v %+v", a, b)
	}
	da, db := covRow(t, rows, "cloudsql", "db-a"), covRow(t, rows, "cloudsql", "db-b")
	if covSig(da, "down").Covered || !covSig(db, "down").Covered || !covSig(da, "cpu").Covered || !covSig(db, "cpu").Covered {
		t.Fatalf("sql: %+v %+v", da, db)
	}
}

func TestPromMetricName(t *testing.T) {
	for in, want := range map[string]string{
		"run.googleapis.com/request_count":                "run_googleapis_com:request_count",
		"compute.googleapis.com/instance/cpu/utilization": "compute_googleapis_com:instance_cpu_utilization",
		"cloudsql.googleapis.com/database/up":             "cloudsql_googleapis_com:database_up",
		"agent.googleapis.com/memory/":                    "agent_googleapis_com:memory_",
	} {
		if got := promMetricName(in); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
}
