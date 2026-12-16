package review

import (
	"context"
	"fmt"
	"strings"

	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// ReviewRevisionRequest identifies the checkout and a retained comparison
// revision. Ref is the namespace of the new review, not a branch ref.
type ReviewRevisionRequest struct {
	Directory, Branch, Ref string
	Comparison             revisions.Record
}

// ReviewRevisionSelection describes the selected tip and any history not in
// the comparison revision. An empty Relationship means the tip is unchanged.
type ReviewRevisionSelection struct {
	Revision     revisions.Record
	Relationship string
	AddedCommits []string
}

// SelectReviewRevision admits the clean checkout, retaining its tip if it differs from the comparison.
func SelectReviewRevision(ctx context.Context, git SelectionGit, req ReviewRevisionRequest) (ReviewRevisionSelection, error) {
	if err := revisions.VerifyRetainedRevision(ctx, git, req.Directory, req.Comparison); err != nil {
		return ReviewRevisionSelection{}, err
	}
	head, err := revisions.InspectCheckout(ctx, git, req.Directory, req.Branch)
	if err != nil {
		return ReviewRevisionSelection{}, fmt.Errorf("select review revision: %w", err)
	}
	if head.Commit == req.Comparison.Commit {
		return ReviewRevisionSelection{Revision: req.Comparison}, nil
	}
	if !strings.HasPrefix(req.Ref, "refs/orpheus/") {
		return ReviewRevisionSelection{}, fmt.Errorf("review selection requires an owned retention namespace")
	}
	base, err := git.MergeBase(ctx, req.Directory, req.Comparison.Commit, head.Commit)
	if err != nil {
		return ReviewRevisionSelection{}, err
	}
	relation := revisions.CompareHistory(base, req.Comparison.Commit, head.Commit)
	added, err := git.CommitSummaries(ctx, req.Directory, req.Comparison.Commit, head.Commit)
	if err != nil {
		return ReviewRevisionSelection{}, err
	}
	head.RetainedRef = req.Ref + "/review-input/" + head.Commit
	if err := revisions.Retain(ctx, git, req.Directory, head.RetainedRef, head.Commit); err != nil {
		return ReviewRevisionSelection{}, err
	}
	selection := ReviewRevisionSelection{Revision: head, Relationship: string(relation), AddedCommits: added}
	switch relation {
	case revisions.Advanced:
		selection.Relationship = "additional commits"
	case revisions.Earlier:
		selection.Relationship = "earlier commit"
	}
	return selection, nil
}
