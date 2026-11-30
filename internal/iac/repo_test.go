package iac

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/iac/github"
)

func TestBranchName(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 15, 5, 0, time.UTC)
	if got := BranchName("policy-create-vm_cpu_high", now); got != "cloud0/policy-create-vm-cpu-high-20261130-101505" {
		t.Fatalf("branch = %s", got)
	}
	if got := BranchName("", now); got != "cloud0/change-20261130-101505" {
		t.Fatalf("empty slug = %s", got)
	}
	if got := BranchName(strings.Repeat("ab ", 50), now); len(got) > len("cloud0/")+60+16 || strings.Contains(got, " ") {
		t.Fatalf("long slug = %s", got)
	}
}

func TestProposeOneCommitOnePR(t *testing.T) {
	gh := newFakeGH()
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	r := NewRepo(gh, "main", "/gcp/{project}/", func() time.Time { return now })
	if r.ProjectDir("proj-a") != "gcp/proj-a" || r.RepoName() != "acme/infra" {
		t.Fatalf("dir = %s", r.ProjectDir("proj-a"))
	}
	pc, err := r.Propose(context.Background(), alerting.ChangeProposal{Slug: "policy-create-x", Title: "cloud0: create alert policy", Body: "body",
		Files: []alerting.IaCFile{
			{Path: "gcp/proj-a/cloud0_policy_x.tf.json", Action: alerting.ActionCreate, Content: "{}\n"},
			{Path: "gcp/proj-a/cloud0_policy_y.tf.json", Action: alerting.ActionDelete},
		}})
	if err != nil {
		t.Fatal(err)
	}
	if len(gh.commits) != 1 {
		t.Fatalf("commits = %d", len(gh.commits))
	}
	c := gh.commits[0]
	if c.base != "main" || c.branch != "cloud0/policy-create-x-20261130-100000" || len(c.changes) != 2 || c.changes[1].Delete != true || string(c.changes[0].Content) != "{}\n" {
		t.Fatalf("commit = %+v", c)
	}
	if pc.Number != 1 || pc.Branch != c.branch || pc.URL != "https://github.com/acme/infra/pull/1" {
		t.Fatalf("proposed = %+v", pc)
	}
	if pr := gh.prs[1]; pr.BaseRef != "main" || pr.Title != "cloud0: create alert policy" {
		t.Fatalf("pr = %+v", pr)
	}
}

func TestProposeFailuresMapAndCleanUp(t *testing.T) {
	gh := newFakeGH()
	gh.prErr = &github.APIError{Status: 403, Message: "Resource not accessible by integration", Path: "POST /repos/acme/infra/pulls"}
	r := NewRepo(gh, "main", "gcp/{project}", nil)
	_, err := r.Propose(context.Background(), alerting.ChangeProposal{Slug: "x", Title: "t", Files: []alerting.IaCFile{{Path: "a", Action: "create", Content: "{}"}}})
	if !errors.Is(err, alerting.ErrPermissionDenied) || !strings.Contains(err.Error(), "GitHub App") {
		t.Fatalf("err = %v", err)
	}
	if len(gh.deleted) != 1 || !strings.HasPrefix(gh.deleted[0], "cloud0/x-") {
		t.Fatalf("branch must be cleaned up: %v", gh.deleted)
	}
	gh.prErr = &github.APIError{Status: 502, Message: "bad gateway"}
	if _, err := r.Propose(context.Background(), alerting.ChangeProposal{Files: []alerting.IaCFile{{Path: "a", Action: "create"}}}); !errors.Is(err, alerting.ErrUpstream) {
		t.Fatalf("502 = %v", err)
	}
	if _, err := r.Propose(context.Background(), alerting.ChangeProposal{}); !errors.Is(err, alerting.ErrInvalidParams) {
		t.Fatalf("empty = %v", err)
	}
}

func TestRepoReadAndList(t *testing.T) {
	gh := newFakeGH()
	gh.files["gcp/p/cloud0_policy_a.tf.json"] = []byte("{}")
	gh.files["gcp/p/alerts.tf"] = []byte("x")
	r := NewRepo(gh, "main", "gcp/{project}", nil)
	b, ok, err := r.ReadFile(context.Background(), "gcp/p/cloud0_policy_a.tf.json")
	if err != nil || !ok || string(b) != "{}" {
		t.Fatalf("read = %q %v %v", b, ok, err)
	}
	if _, ok, _ := r.ReadFile(context.Background(), "gcp/p/none"); ok {
		t.Fatal("missing file found")
	}
	names, err := r.ListDir(context.Background(), "gcp/p")
	if err != nil || len(names) != 2 {
		t.Fatalf("list = %v %v", names, err)
	}
}
