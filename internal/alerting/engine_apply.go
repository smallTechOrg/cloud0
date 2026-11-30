package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/smallTechOrg/cloud0/internal/store"
)

// Apply turns a previously previewed change into ONE pull request on the infra
// repo: single-use token, live state re-read (stale → ErrPreviewStale), delete
// confirmation, the change set computed from the desired body, the pull
// request opened, then one change_history row with status "proposed". Nothing
// is written to GCP: the infra repo's CI plans the PR and applies it on merge.
func (e *engine) Apply(ctx context.Context, req ApplyRequest) (ApplyResult, error) {
	now := e.d.Now()
	p, err := e.tokens.claim(req.PreviewToken, now, req.ConfirmDelete)
	if err != nil {
		return ApplyResult{}, err
	}
	restore := func(err error) {
		if engNotConfigured(err) { // nothing was attempted: let the user retry after configuring
			e.tokens.put(p, now)
		}
	}
	if e.d.IaC == nil {
		restore(ErrNotConfigured)
		return ApplyResult{}, ErrNotConfigured
	}
	cur, err := e.readCurrent(ctx, p)
	if err != nil {
		restore(err)
		if errors.Is(err, ErrNotFound) {
			return ApplyResult{}, fmt.Errorf("%w: the %s no longer exists", ErrPreviewStale, p.kind)
		}
		return ApplyResult{}, err
	}
	if engCurrentHash(cur) != p.currentHash {
		return ApplyResult{}, fmt.Errorf("%w: the live %s changed since the preview", ErrPreviewStale, p.kind)
	}
	files, err := e.iacFiles(ctx, p)
	if err != nil {
		restore(err)
		return ApplyResult{}, err
	}
	pr, err := e.d.IaC.Propose(ctx, e.proposal(p, files, now))
	if err != nil {
		restore(err)
		return ApplyResult{}, err
	}
	res := ApplyResult{OK: true, Kind: p.kind, Action: p.action, Target: p.target, Resource: engNullable(p.desired),
		AppliedAt: now, Warnings: []string{}, Status: StatusProposed, PRURL: pr.URL, PRNumber: pr.Number, Branch: pr.Branch, Files: files}
	if p.action == ActionDelete {
		res.Resource = json.RawMessage("null")
	}
	if e.d.OnProposed != nil {
		e.d.OnProposed()
	}
	if e.d.Store == nil {
		res.Warnings = append(res.Warnings, "Change history is not configured: this change was not logged.")
		return res, nil
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	after := engMust(map[string]any{
		"status": StatusProposed, "pr_url": pr.URL, "pr_number": pr.Number, "branch": pr.Branch,
		"files": paths, "desired": engNullable(p.desired),
	})
	target := p.target
	if target == "" {
		target = pr.URL // a create has no resource name until the infra CI applies it
	}
	entry, err := store.InsertChange(ctx, e.d.Store.DB, store.NewChange{
		At: now, Actor: e.d.Actor, Kind: p.kind, Action: p.action, Target: target,
		Before: p.current, After: after, PreviewHash: p.hash,
	})
	if err != nil {
		// The pull request is open: report success with a loud warning.
		res.Warnings = append(res.Warnings, fmt.Sprintf("The pull request was opened but could not be written to the change history: %v", err))
		return res, nil
	}
	res.ChangeHistoryID = entry.ID
	return res, nil
}
