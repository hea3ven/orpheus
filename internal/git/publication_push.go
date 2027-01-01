package git

import (
	"context"
	"errors"
	"fmt"
)

// PushExactCommit returns the remote tip even when a failed push can be
// reconciled. The caller still verifies the exact authorized commit and tree.
func (c Commands) PushExactCommit(ctx context.Context, dir, branch, commit string) (string, error) {
	if err := c.validateBranchRef(ctx, dir, "publication branch", branch); err != nil {
		return "", err
	}
	if !ValidObjectID(commit) {
		return "", fmt.Errorf("publication push requires an exact commit")
	}
	output, pushErr := c.runGitContext(ctx, dir, "push", "--no-follow-tags", "origin", commit+":refs/heads/"+branch)
	if pushErr != nil {
		pushErr = fmt.Errorf("push authorized commit to origin/%s: %w%s", branch, pushErr, gitOutputSuffix(output))
	}
	remote, err := c.ObserveRemoteBranch(ctx, dir, branch)
	if pushErr == nil || remote == commit {
		logPush(ctx, dir, branch, commit)
	}
	return remote, errors.Join(pushErr, err)
}
