package alerting

import (
	"context"
	"errors"
	"time"
)

// Writes go through the infrastructure-as-code repository (spec/api.md →
// "Alerts additions" → "Writes go through the infra repo"). cloud0 never
// writes alerting configuration to GCP: Apply turns a preview into ONE pull
// request on the Terraform repository, whose CI plans it (and applies it on
// merge). The types below extend the FROZEN contract for that path.

// ErrReadOnly marks a change cloud0 does not make: objects with no Terraform
// equivalent (snoozes, channels holding secrets) and objects cloud0 does not
// manage (hand-written in the infra repo or made by hand).
var ErrReadOnly = errors.New("alerting: read-only in cloud0")

// Apply statuses (ApplyResult.Status). Writes only ever propose.
const StatusProposed = "proposed"

// Change statuses (ChangeView.Status) of a cloud0 pull request.
const (
	ChangeProposed     = "proposed"      // opened, the infra CI has not started yet
	ChangePlanning     = "planning"      // checks running or the plan comment is not there yet
	ChangePlanFailed   = "plan_failed"   // a check on the head commit failed
	ChangeMergeBlocked = "merge_blocked" // plan done but cloud0 will not auto-merge (Reason says why)
	ChangeMerged       = "merged"        // merged; the apply on the base branch is running
	ChangeApplied      = "applied"       // the apply on the base branch succeeded
	ChangeApplyFailed  = "apply_failed"  // the apply on the base branch failed
	ChangeClosed       = "closed"        // closed without merging
)

// IaCFile is one file of a change set, relative to the repository root.
// Action "delete" removes the file (Content is then empty).
type IaCFile struct {
	Path    string `json:"path"`
	Action  string `json:"action"` // create | update | delete
	Content string `json:"content"`
}

// ChangeProposal is everything one pull request carries.
type ChangeProposal struct {
	Slug  string // short description for the branch name, e.g. "policy-create-vm-cpu-high"
	Title string // "cloud0: …"
	Body  string // markdown
	Files []IaCFile
}

// ProposedChange is the opened pull request.
type ProposedChange struct {
	Number int
	URL    string
	Branch string
}

// IaCRepo is the infra repository seen by the engine.
type IaCRepo interface {
	// ProjectDir is the Terraform root of project (CLOUD0_IAC_DIR).
	ProjectDir(project string) string
	// ReadFile reads path on the base branch; found=false when absent.
	ReadFile(ctx context.Context, path string) (content []byte, found bool, err error)
	// ListDir lists file names in dir on the base branch ([] when absent).
	ListDir(ctx context.Context, dir string) ([]string, error)
	// Propose opens one pull request with exactly one commit touching Files.
	Propose(ctx context.Context, p ChangeProposal) (ProposedChange, error)
	// RepoName is "owner/repo" (for messages).
	RepoName() string
}

// ChangeView is one cloud0 pull request on the infra repo (GET /alerts/changes).
type ChangeView struct {
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	URL         string     `json:"url"`
	Branch      string     `json:"branch"`
	Status      string     `json:"status"` // Change* constant
	Reason      string     `json:"reason"` // why merge_blocked / plan_failed / planning; "" otherwise
	PlanSummary string     `json:"plan_summary"`
	PlanURL     string     `json:"plan_url"`   // the plan comment
	ChecksURL   string     `json:"checks_url"` // the failing / running check
	Resources   []string   `json:"resources"`  // resource addresses in the plan
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	MergedAt    *time.Time `json:"merged_at"`
}

// ChangesResult is the body of GET /alerts/changes.
type ChangesResult struct {
	Configured bool         `json:"configured"`
	Repo       string       `json:"repo"`
	RepoURL    string       `json:"repo_url"`
	Automerge  bool         `json:"automerge"`
	Missing    []string     `json:"missing"` // env vars still to set when !Configured
	Open       []ChangeView `json:"open"`
	Recent     []ChangeView `json:"recent"`
	CheckedAt  *time.Time   `json:"checked_at"`
	Error      string       `json:"error"` // last sync failure ("" when fine)
}

// ChangesProvider tracks cloud0's pull requests and auto-merges safe plans.
type ChangesProvider interface {
	Changes(ctx context.Context) (ChangesResult, error)
	// Kick asks for a sync soon (after a PR was opened).
	Kick()
}
