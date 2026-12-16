package preparation

import (
	"context"
	"fmt"
	"strings"

	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// PrepareBaseline retains the actual prepared starting commit, or verifies the
// already recorded workflow baseline without replacing it with a later HEAD.
// It never creates a commit or preserves uncommitted work as revision evidence.
// PrepareBaseline retains or verifies the starting commit of a prepared checkout.
func PrepareBaseline(ctx context.Context, git BaselineGit, dir, branch, ref string, recorded *revisions.Record) (revisions.Record, error) {
	if !strings.HasPrefix(ref, "refs/orpheus/") {
		return revisions.Record{}, fmt.Errorf("baseline requires an owned retention ref")
	}
	if err := git.CheckRefFormat(ctx, dir, ref); err != nil {
		return revisions.Record{}, err
	}
	root, err := git.WorktreeRoot(ctx, dir)
	if err != nil {
		return revisions.Record{}, err
	}
	if root != dir {
		return revisions.Record{}, fmt.Errorf("baseline requires the exact prepared checkout root")
	}
	head, err := git.CheckoutIdentity(ctx, dir)
	if err != nil {
		return revisions.Record{}, err
	}
	if head.Ref != "refs/heads/"+branch {
		return revisions.Record{}, fmt.Errorf("baseline checkout is attached to %q, expected task branch %q", head.Ref, branch)
	}
	if recorded != nil {
		if recorded.RetainedRef != ref {
			return revisions.Record{}, fmt.Errorf("baseline retention does not match its workflow owner")
		}
		if err := revisions.VerifyRetainedRevision(ctx, git, dir, *recorded); err != nil {
			return revisions.Record{}, err
		}
		return *recorded, nil
	}
	tree, err := git.CommitTree(ctx, dir, head.Commit)
	if err != nil {
		return revisions.Record{}, err
	}
	if err := revisions.Retain(ctx, git, dir, ref, head.Commit); err != nil {
		return revisions.Record{}, err
	}
	result := revisions.Record{Commit: head.Commit, Tree: tree, RetainedRef: ref}
	if err := revisions.VerifyRetainedRevision(ctx, git, dir, result); err != nil {
		return revisions.Record{}, err
	}
	return result, nil
}
