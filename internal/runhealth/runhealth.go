// Package runhealth finds Cloud Run services and jobs that cannot run: a
// service whose terminal (Ready) condition failed or whose latest revision
// failed, and a job whose Ready condition is false (e.g. its container image
// was deleted) or whose latest execution failed.
//
// Reads only, with the server's credentials (roles/run.viewer is enough).
// Services come from the Cloud Run Admin API v2 (services.list on
// locations/-). Jobs come from the v1 namespaces.jobs.list on the global
// endpoint, because v2 jobs.list rejects the "-" location wildcard and the v1
// list returns every region's jobs in one call, with the same Ready condition
// and the latest execution's completion status.
package runhealth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	runv1 "google.golang.org/api/run/v1"
	runv2 "google.golang.org/api/run/v2"
)

// Resource kinds and problem severities.
const (
	KindService = "service"
	KindJob     = "job"

	SeverityCritical = "critical" // cannot run at all
	SeverityWarning  = "warning"  // runs, but the latest revision/execution failed
)

// RoleViewer is the role that grants run.services.list and run.jobs.list.
const RoleViewer = "roles/run.viewer"

// Problem is one broken service or job.
type Problem struct {
	Project    string     `json:"project"`
	Region     string     `json:"region"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name"`
	Severity   string     `json:"severity"`
	Reason     string     `json:"reason"`
	Message    string     `json:"message"`
	Since      *time.Time `json:"since"`
	ConsoleURL string     `json:"console_url"`
}

// ProjectFailure is a project whose listing failed.
type ProjectFailure struct {
	Project string `json:"project"`
	Error   string `json:"error"`
}

// Report is the result of one scan of every configured project.
type Report struct {
	CheckedAt      time.Time        `json:"checked_at"`
	Services       int              `json:"services"`
	Jobs           int              `json:"jobs"`
	Problems       []Problem        `json:"problems"`
	ProjectsFailed []ProjectFailure `json:"projects_failed"`
}

// Source produces a Report.
type Source interface {
	Report(ctx context.Context) (Report, error)
}

// ---- classification (pure) ----------------------------------------------------

func parseTime(s string) *time.Time {
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	t = t.UTC()
	return &t
}

func lastSegment(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// regionOf extracts the location of "projects/p/locations/<region>/services/x".
func regionOf(name string) string {
	parts := strings.Split(name, "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "locations" {
			return parts[i+1]
		}
	}
	return ""
}

// ServiceURL is the console page of a service's revisions.
func ServiceURL(project, region, name string) string {
	return "https://console.cloud.google.com/run/detail/" + url.PathEscape(region) + "/" + url.PathEscape(name) + "/revisions?project=" + url.QueryEscape(project)
}

// JobURL is the console page of a job's executions.
func JobURL(project, region, name string) string {
	return "https://console.cloud.google.com/run/jobs/details/" + url.PathEscape(region) + "/" + url.PathEscape(name) + "/executions?project=" + url.QueryEscape(project)
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// ServiceProblem classifies a v2 service; nil when it is healthy (or still
// reconciling, which is not a failure yet).
func ServiceProblem(project string, s *runv2.GoogleCloudRunV2Service) *Problem {
	if s == nil {
		return nil
	}
	region := regionOf(s.Name)
	name := lastSegment(s.Name)
	p := &Problem{Project: project, Region: region, Kind: KindService, Name: name, ConsoleURL: ServiceURL(project, region, name)}
	if tc := s.TerminalCondition; tc != nil && tc.State == "CONDITION_FAILED" {
		p.Severity = SeverityCritical
		p.Reason = firstNonEmpty(tc.Reason, tc.RevisionReason, tc.ExecutionReason, tc.Type)
		p.Message = firstNonEmpty(tc.Message, "The service is not ready.")
		p.Since = parseTime(tc.LastTransitionTime)
		return p
	}
	if s.Reconciling {
		return nil
	}
	for _, c := range s.Conditions {
		if c == nil || c.State != "CONDITION_FAILED" || c.Severity == "INFO" {
			continue
		}
		p.Severity = SeverityWarning
		p.Reason = firstNonEmpty(c.Reason, c.RevisionReason, c.Type)
		p.Message = firstNonEmpty(c.Message, c.Type+" failed.")
		p.Since = parseTime(c.LastTransitionTime)
		return p
	}
	return nil
}

// JobProblem classifies a v1 job; nil when it can run and its latest
// execution did not fail.
func JobProblem(project string, j *runv1.Job) *Problem {
	if j == nil || j.Metadata == nil {
		return nil
	}
	region := j.Metadata.Labels["cloud.googleapis.com/location"]
	name := j.Metadata.Name
	p := &Problem{Project: project, Region: region, Kind: KindJob, Name: name, ConsoleURL: JobURL(project, region, name)}
	if j.Status == nil {
		return nil
	}
	for _, c := range j.Status.Conditions {
		if c == nil || c.Type != "Ready" || c.Status != "False" {
			continue
		}
		p.Severity = SeverityCritical
		p.Reason = firstNonEmpty(c.Reason, "NotReady")
		p.Message = firstNonEmpty(c.Message, "The job is not ready and cannot be executed.")
		p.Since = parseTime(c.LastTransitionTime)
		return p
	}
	if e := j.Status.LatestCreatedExecution; e != nil && e.CompletionStatus == "EXECUTION_FAILED" {
		p.Severity = SeverityWarning
		p.Reason = "EXECUTION_FAILED"
		p.Message = "The latest execution (" + e.Name + ") failed."
		p.Since = parseTime(firstNonEmpty(e.CompletionTimestamp, e.CreationTimestamp))
		return p
	}
	return nil
}

// SortProblems orders critical first, then project, kind, name.
func SortProblems(ps []Problem) {
	rank := func(s string) int {
		if s == SeverityCritical {
			return 0
		}
		return 1
	}
	sort.SliceStable(ps, func(i, j int) bool {
		a, b := ps[i], ps[j]
		if rank(a.Severity) != rank(b.Severity) {
			return rank(a.Severity) < rank(b.Severity)
		}
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Name < b.Name
	})
}

// ---- GCP client ---------------------------------------------------------------

// Client lists services and jobs of the configured projects.
type Client struct {
	projects []string
	v2       *runv2.Service
	v1       *runv1.APIService
	now      func() time.Time
}

// New builds the client; opts nil means Application Default Credentials.
func New(ctx context.Context, projects []string, opts ...option.ClientOption) (*Client, error) {
	v2, err := runv2.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("runhealth: run v2 client: %w", err)
	}
	v1, err := runv1.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("runhealth: run v1 client: %w", err)
	}
	return &Client{projects: append([]string(nil), projects...), v2: v2, v1: v1, now: time.Now}, nil
}

// mapErr turns a REST error into a readable one naming the fix.
func mapErr(err error, what, project string) error {
	var ge *googleapi.Error
	if errors.As(err, &ge) {
		lower := strings.ToLower(ge.Message)
		switch {
		case ge.Code == http.StatusForbidden && (strings.Contains(lower, "has not been used") || strings.Contains(lower, "is disabled")):
			return fmt.Errorf("%s on %s: the Cloud Run Admin API (run.googleapis.com) is not enabled: %s", what, project, ge.Message)
		case ge.Code == http.StatusForbidden || ge.Code == http.StatusUnauthorized:
			return fmt.Errorf("%s on %s: permission denied; grant %s to the service account: %s", what, project, RoleViewer, ge.Message)
		}
		return fmt.Errorf("%s on %s: HTTP %d: %s", what, project, ge.Code, ge.Message)
	}
	return fmt.Errorf("%s on %s: %w", what, project, err)
}

func (c *Client) project(ctx context.Context, project string) (services, jobs int, problems []Problem, err error) {
	err = c.v2.Projects.Locations.Services.List("projects/"+project+"/locations/-").PageSize(500).Pages(ctx, func(r *runv2.GoogleCloudRunV2ListServicesResponse) error {
		for _, s := range r.Services {
			services++
			if p := ServiceProblem(project, s); p != nil {
				problems = append(problems, *p)
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, nil, mapErr(err, "run.services.list", project)
	}
	token := ""
	for page := 0; page < 50; page++ {
		call := c.v1.Namespaces.Jobs.List("namespaces/" + project).Limit(500).Context(ctx)
		if token != "" {
			call = call.Continue(token)
		}
		r, err := call.Do()
		if err != nil {
			return 0, 0, nil, mapErr(err, "run.jobs.list", project)
		}
		for _, j := range r.Items {
			jobs++
			if p := JobProblem(project, j); p != nil {
				problems = append(problems, *p)
			}
		}
		if r.Metadata == nil || r.Metadata.Continue == "" {
			break
		}
		token = r.Metadata.Continue
	}
	return services, jobs, problems, nil
}

// Report scans every project concurrently. A failing project is listed in
// ProjectsFailed; the error is returned only when every project failed.
func (c *Client) Report(ctx context.Context) (Report, error) {
	type res struct {
		services, jobs int
		problems       []Problem
		err            error
	}
	out := make([]res, len(c.projects))
	var wg sync.WaitGroup
	for i, p := range c.projects {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, j, ps, err := c.project(ctx, p)
			out[i] = res{s, j, ps, err}
		}()
	}
	wg.Wait()
	rep := Report{CheckedAt: c.now().UTC().Truncate(time.Second), Problems: []Problem{}, ProjectsFailed: []ProjectFailure{}}
	var firstErr error
	for i, r := range out {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			rep.ProjectsFailed = append(rep.ProjectsFailed, ProjectFailure{Project: c.projects[i], Error: r.err.Error()})
			continue
		}
		rep.Services += r.services
		rep.Jobs += r.jobs
		rep.Problems = append(rep.Problems, r.problems...)
	}
	if firstErr != nil && len(rep.ProjectsFailed) == len(c.projects) {
		return Report{}, firstErr
	}
	SortProblems(rep.Problems)
	return rep, nil
}

// ---- cache --------------------------------------------------------------------

// Cached serves a Source's last successful Report for TTL. Errors are not
// cached; concurrent callers wait for one fetch.
type Cached struct {
	Inner Source
	TTL   time.Duration
	Now   func() time.Time

	mu  sync.Mutex
	at  time.Time
	rep *Report
}

// NewCached wraps src with a TTL cache.
func NewCached(src Source, ttl time.Duration) *Cached {
	return &Cached{Inner: src, TTL: ttl, Now: time.Now}
}

// Report implements Source.
func (c *Cached) Report(ctx context.Context) (Report, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	if c.rep != nil && now.Sub(c.at) < c.TTL {
		return *c.rep, nil
	}
	rep, err := c.Inner.Report(ctx)
	if err != nil {
		return Report{}, err
	}
	c.rep, c.at = &rep, now
	return rep, nil
}
