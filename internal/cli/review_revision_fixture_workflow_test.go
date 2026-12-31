//go:build workflow

package cli_test

import (
	"context"
	"fmt"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/require"
)

// Single-parent history is enough for the operator's extra commits in these reviews.
func (w *memoryWorktree) history(tip string) ([]string, error) {
	var history []string
	for id := tip; id != ""; {
		commit, ok := w.commits[id]
		if !ok {
			return nil, fmt.Errorf("unknown fixture commit %q", id)
		}
		history = append(history, id)
		id = commit.parent
	}
	return history, nil
}

func (w *memoryWorktree) MergeBase(_ context.Context, _ string, left, right string) (string, error) {
	leftHistory, err := w.history(left)
	if err != nil {
		return "", err
	}
	rightHistory, err := w.history(right)
	if err != nil {
		return "", err
	}
	reachable := make(map[string]bool, len(leftHistory))
	for _, id := range leftHistory {
		reachable[id] = true
	}
	for _, id := range rightHistory {
		if reachable[id] {
			return id, nil
		}
	}
	return "", nil
}

func (w *memoryWorktree) CommitSummaries(ctx context.Context, dir, from, to string) ([]string, error) {
	base, err := w.MergeBase(ctx, dir, from, to)
	if err != nil {
		return nil, err
	}
	history, err := w.history(to)
	if err != nil {
		return nil, err
	}
	var summaries []string
	for _, id := range history {
		if id == base {
			break
		}
		subject, _, _ := strings.Cut(w.commits[id].message, "\n")
		summaries = append(summaries, id[:7]+" "+subject)
	}
	return summaries, nil
}

func (g *memoryWorktreeRepo) RestoreCheckoutIdentity(_ context.Context, dir string, identity gitmeta.CheckoutIdentity) error {
	checkout, err := g.checkout(dir)
	if err != nil {
		return err
	}
	checkout.restoreCalls++
	branch, ok := strings.CutPrefix(identity.Ref, "refs/heads/")
	if !ok || checkout.refs[identity.Ref] == "" {
		return fmt.Errorf("unknown fixture branch %q", identity.Ref)
	}
	if checkout.restoreError != nil {
		return checkout.restoreError
	}
	return checkout.resetTo(branch, identity.Commit)
}

// resetTo models the result of restoring the fixture's ordinary files. Native
// handling of ignored files, obstructions and ref safety has adapter contracts.
func (w *memoryWorktree) resetTo(branch, commit string) error {
	if _, ok := w.commits[commit]; !ok {
		return fmt.Errorf("unknown fixture commit %q", commit)
	}
	w.branch, w.head = branch, commit
	w.refs["refs/heads/"+branch] = commit
	w.files, w.index = w.filesAt(commit), w.filesAt(commit)
	return nil
}

func (f *taskWorkflowFixture) withOperatorReviewCommit() (string, *memoryWorktree, string) {
	f.t.Helper()
	taskID, checkout := f.withCapturedImplementation()
	checkout.write("operator-change.txt", "Operator extension\n")
	return taskID, checkout, f.commitOperatorChanges(checkout, "Update operator behavior")
}

func (f *taskWorkflowFixture) commitOperatorChanges(checkout *memoryWorktree, subject string) string {
	f.t.Helper()
	checkout.stageWorkingFiles()
	require.NoError(f.t, checkout.commitIndex(subject, "operator commit"))
	return checkout.head
}

type afterStatusCheckGit struct {
	review.ReviewCandidateGit
	afterCleanCheck func()
}

func (g afterStatusCheckGit) HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error) {
	dirty, err := g.ReviewCandidateGit.HasWorkingTreeChanges(ctx, dir)
	if err == nil && !dirty && g.afterCleanCheck != nil {
		g.afterCleanCheck()
	}
	return dirty, err
}
