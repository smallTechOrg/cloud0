package runhealth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/option"
	runv1 "google.golang.org/api/run/v1"
	runv2 "google.golang.org/api/run/v2"
)

func TestServiceProblem(t *testing.T) {
	ok := &runv2.GoogleCloudRunV2Service{Name: "projects/proj-a/locations/us-central1/services/web",
		TerminalCondition: &runv2.GoogleCloudRunV2Condition{Type: "Ready", State: "CONDITION_SUCCEEDED"}}
	if p := ServiceProblem("proj-a", ok); p != nil {
		t.Fatalf("healthy service flagged: %+v", p)
	}
	failed := &runv2.GoogleCloudRunV2Service{Name: "projects/proj-a/locations/europe-west1/services/api",
		TerminalCondition: &runv2.GoogleCloudRunV2Condition{Type: "Ready", State: "CONDITION_FAILED", Reason: "CONTAINER_MISSING",
			Message: "Image 'example' not found.", LastTransitionTime: "2026-11-30T19:59:25.119690Z"}}
	p := ServiceProblem("proj-a", failed)
	if p == nil || p.Severity != SeverityCritical || p.Kind != KindService || p.Name != "api" || p.Region != "europe-west1" ||
		p.Reason != "CONTAINER_MISSING" || p.Message != "Image 'example' not found." || p.Since == nil || p.Since.Day() != 30 ||
		!strings.Contains(p.ConsoleURL, "/run/detail/europe-west1/api/") {
		t.Fatalf("failed service: %+v", p)
	}
	revFailed := &runv2.GoogleCloudRunV2Service{Name: "projects/proj-a/locations/us-central1/services/web",
		TerminalCondition: &runv2.GoogleCloudRunV2Condition{State: "CONDITION_SUCCEEDED"},
		Conditions:        []*runv2.GoogleCloudRunV2Condition{{Type: "RoutesReady", State: "CONDITION_SUCCEEDED"}, {Type: "ConfigurationsReady", State: "CONDITION_FAILED", RevisionReason: "HEALTH_CHECK_CONTAINER_ERROR", Message: "Revision web-00002 is not ready."}}}
	if p := ServiceProblem("proj-a", revFailed); p == nil || p.Severity != SeverityWarning || p.Reason != "HEALTH_CHECK_CONTAINER_ERROR" {
		t.Fatalf("failed revision: %+v", p)
	}
	reconciling := &runv2.GoogleCloudRunV2Service{Name: "projects/proj-a/locations/us-central1/services/web", Reconciling: true,
		Conditions: []*runv2.GoogleCloudRunV2Condition{{Type: "ConfigurationsReady", State: "CONDITION_FAILED"}}}
	if p := ServiceProblem("proj-a", reconciling); p != nil {
		t.Fatalf("reconciling service flagged: %+v", p)
	}
}

func job(name string, ready string, exec string) *runv1.Job {
	j := &runv1.Job{Metadata: &runv1.ObjectMeta{Name: name, Labels: map[string]string{"cloud.googleapis.com/location": "us-central1"}},
		Status: &runv1.JobStatus{Conditions: []*runv1.GoogleCloudRunV1Condition{{Type: "Ready", Status: ready, Reason: "ContainerMissing", Message: "Image 'example/backend' not found."}}}}
	if exec != "" {
		j.Status.LatestCreatedExecution = &runv1.ExecutionReference{Name: name + "-abcde", CompletionStatus: exec, CompletionTimestamp: "2026-11-09T19:17:54.961228Z"}
	}
	return j
}

func TestJobProblem(t *testing.T) {
	if p := JobProblem("proj-a", job("sync", "True", "EXECUTION_SUCCEEDED")); p != nil {
		t.Fatalf("healthy job flagged: %+v", p)
	}
	p := JobProblem("proj-a", job("cli", "False", "EXECUTION_SUCCEEDED"))
	if p == nil || p.Severity != SeverityCritical || p.Kind != KindJob || p.Region != "us-central1" || p.Reason != "ContainerMissing" ||
		!strings.Contains(p.Message, "not found") || !strings.Contains(p.ConsoleURL, "/run/jobs/details/us-central1/cli/") {
		t.Fatalf("not-ready job: %+v", p)
	}
	p = JobProblem("proj-a", job("dbinit", "True", "EXECUTION_FAILED"))
	if p == nil || p.Severity != SeverityWarning || p.Reason != "EXECUTION_FAILED" || !strings.Contains(p.Message, "dbinit-abcde") || p.Since == nil {
		t.Fatalf("failed execution: %+v", p)
	}
	if p := JobProblem("proj-a", &runv1.Job{}); p != nil {
		t.Fatalf("empty job: %+v", p)
	}
}

func TestClient_ReportListsServicesAndJobsAcrossProjects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v2/projects/proj-a/locations/-/services":
			_, _ = w.Write([]byte(`{"services":[{"name":"projects/proj-a/locations/us-central1/services/web","terminalCondition":{"state":"CONDITION_SUCCEEDED"}},
{"name":"projects/proj-a/locations/us-central1/services/api","terminalCondition":{"state":"CONDITION_FAILED","reason":"CONTAINER_MISSING","message":"gone"}}]}`))
		case r.URL.Path == "/apis/run.googleapis.com/v1/namespaces/proj-a/jobs" && r.URL.Query().Get("continue") == "":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"sync","labels":{"cloud.googleapis.com/location":"us-central1"}},"status":{"conditions":[{"type":"Ready","status":"True"}]}}],"metadata":{"continue":"next"}}`))
		case r.URL.Path == "/apis/run.googleapis.com/v1/namespaces/proj-a/jobs":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"cli","labels":{"cloud.googleapis.com/location":"us-central1"}},"status":{"conditions":[{"type":"Ready","status":"False","reason":"ContainerMissing","message":"Image not found."}]}}]}`))
		case strings.Contains(r.URL.Path, "proj-b"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"Permission 'run.services.list' denied","status":"PERMISSION_DENIED"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	c, err := New(ctx, []string{"proj-a", "proj-b"}, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := c.Report(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Services != 2 || rep.Jobs != 2 || len(rep.Problems) != 2 || len(rep.ProjectsFailed) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if rep.Problems[0].Kind != KindJob || rep.Problems[0].Name != "cli" || rep.Problems[1].Name != "api" {
		t.Errorf("problems not sorted by project, kind, name: %+v", rep.Problems)
	}
	if f := rep.ProjectsFailed[0]; f.Project != "proj-b" || !strings.Contains(f.Error, RoleViewer) {
		t.Errorf("failure = %+v", f)
	}

	only, err := New(ctx, []string{"proj-b"}, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := only.Report(ctx); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("all projects failing must return the error, got %v", err)
	}
}

type countingSource struct {
	n   int
	err error
}

func (c *countingSource) Report(context.Context) (Report, error) {
	c.n++
	return Report{Services: c.n}, c.err
}

func TestCached_ServesWithinTTLAndDoesNotCacheErrors(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	src := &countingSource{err: errors.New("boom")}
	c := NewCached(src, 5*time.Minute)
	c.Now = func() time.Time { return now }
	if _, err := c.Report(context.Background()); err == nil {
		t.Fatal("want error")
	}
	src.err = nil
	r1, _ := c.Report(context.Background())
	r2, _ := c.Report(context.Background())
	if src.n != 2 || r1.Services != 2 || r2.Services != 2 {
		t.Fatalf("calls %d, r1 %+v r2 %+v", src.n, r1, r2)
	}
	now = now.Add(6 * time.Minute)
	if r3, _ := c.Report(context.Background()); r3.Services != 3 {
		t.Fatalf("after TTL: %+v", r3)
	}
}
