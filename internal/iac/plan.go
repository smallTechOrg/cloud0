// Package iac connects cloud0's alerting write path to the Terraform infra
// repository: it opens one pull request per change (Repo), reads the plan the
// infra CI posts on it, and auto-merges cloud0's own pull requests when the
// plan is safe (Tracker). It never writes to GCP.
package iac

import (
	"regexp"
	"strconv"
	"strings"
)

// AutoMergeTypes are the resource types a cloud0 pull request may touch and
// still be merged without a human.
var AutoMergeTypes = []string{
	"google_monitoring_alert_policy",
	"google_monitoring_uptime_check_config",
	"google_billing_budget",
	"google_logging_metric",
}

// PlanChange is one resource line of a plan ("  # addr will be created").
type PlanChange struct {
	Address string
	Action  string // created | updated in-place | destroyed | replaced | imported | …
}

// Plan is what cloud0 understands of a plan comment.
type Plan struct {
	Found     bool // a summary line ("Plan: …" or "No changes.") was present
	Summary   string
	NoChanges bool
	Add       int
	Change    int
	Destroy   int
	Import    int
	Changes   []PlanChange
	HasError  bool
	// Truncated: the CI cut the resource list short (the comment says so), so
	// unlisted resources may change too.
	Truncated bool
}

var (
	planLineRe    = regexp.MustCompile(`^\s*#\s+(.+?)\s+(will be|must be)\s+(.+?)\s*$`)
	planSummaryRe = regexp.MustCompile(`Plan:\s*(?:(\d+)\s+to import,\s*)?(\d+)\s+to add,\s*(\d+)\s+to change,\s*(\d+)\s+to destroy`)
	noChangesRe   = regexp.MustCompile(`No changes\.`)
)

// ParsePlan reads a plan comment (or raw `tofu plan` output).
func ParsePlan(text string) Plan {
	var p Plan
	p.HasError = strings.Contains(text, "Error")
	p.Truncated = strings.Contains(text, "(truncated)")
	if m := planSummaryRe.FindStringSubmatch(text); m != nil {
		p.Found = true
		p.Summary = strings.TrimSpace(m[0]) + "."
		p.Import = atoi(m[1])
		p.Add, p.Change, p.Destroy = atoi(m[2]), atoi(m[3]), atoi(m[4])
	} else if noChangesRe.MatchString(text) {
		p.Found, p.NoChanges, p.Summary = true, true, "No changes."
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		m := planLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		action := strings.TrimSuffix(strings.TrimSpace(m[3]), ".")
		if strings.HasPrefix(action, "read during apply") {
			continue // data sources
		}
		key := m[1] + "|" + action
		if seen[key] {
			continue
		}
		seen[key] = true
		p.Changes = append(p.Changes, PlanChange{Address: m[1], Action: action})
	}
	return p
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// Addresses lists the resource addresses of the plan, in order.
func (p Plan) Addresses() []string {
	out := make([]string, 0, len(p.Changes))
	for _, c := range p.Changes {
		out = append(out, c.Address)
	}
	return out
}

// SafeToMerge reports whether cloud0 may merge a pull request with this plan:
// a plan summary exists, nothing mentions "Error", and every changed resource
// is a cloud0_* resource of an AutoMergeTypes type (so hand-written resources
// are never touched). The reason explains a refusal.
func (p Plan) SafeToMerge() (bool, string) {
	if p.HasError {
		return false, "the plan output mentions an Error"
	}
	if !p.Found {
		return false, "the plan comment has no \"Plan:\" or \"No changes.\" summary"
	}
	if p.Truncated {
		return false, "the plan comment's resource list was truncated, so not every change could be checked"
	}
	if p.Add+p.Change+p.Destroy+p.Import > 0 && len(p.Changes) == 0 {
		return false, "the plan summary counts changes but lists no resources (truncated comment?)"
	}
	for _, c := range p.Changes {
		if ok, why := cloud0Address(c.Address); !ok {
			return false, c.Address + " " + why
		}
	}
	return true, ""
}

// cloud0Address accepts "<type>.cloud0_<name>" (optionally indexed) with an
// allowed type, and nothing inside a module.
func cloud0Address(addr string) (bool, string) {
	if strings.HasPrefix(addr, "module.") || strings.HasPrefix(addr, "data.") {
		return false, "is not a top-level managed resource"
	}
	typ, rest, ok := strings.Cut(addr, ".")
	if !ok {
		return false, "is not a resource address"
	}
	allowed := false
	for _, t := range AutoMergeTypes {
		if typ == t {
			allowed = true
		}
	}
	if !allowed {
		return false, "is a " + typ + ", which cloud0 never merges on its own"
	}
	name := rest
	if i := strings.IndexAny(name, "[."); i >= 0 {
		name = name[:i]
	}
	if !strings.HasPrefix(name, "cloud0_") {
		return false, "is not a cloud0_* resource (hand-written in the infra repo)"
	}
	return true, ""
}
