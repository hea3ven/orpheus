package git

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

func (c Commands) Resolve(ctx context.Context, dir string, ref string) (string, error) {
	output, err := c.runGitContext(ctx, dir, "rev-parse", ref)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w%s", ref, err, gitOutputSuffix(output))
	}
	commit := strings.TrimSpace(output)
	if commit == "" {
		return "", fmt.Errorf("resolve %s: Git returned an empty commit", ref)
	}
	return commit, nil
}

func branchFetchRefspec(branch string) string {
	return "+refs/heads/" + branch + ":refs/remotes/origin/" + branch
}

// ObserveRemoteBranch returns the actual origin branch commit, not a local guess.
func (c Commands) ObserveRemoteBranch(ctx context.Context, repoPath string, branch string) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return "", errors.New("integration destination branch is required")
	}
	if err := c.validateBranchRef(ctx, repoPath, "integration destination branch", branch); err != nil {
		return "", err
	}
	output, err := c.runGitContext(ctx, repoPath, "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/"+branch)
	if err != nil {
		if gitExitCode(err) == 2 {
			return "", fmt.Errorf("integration destination branch %q does not exist on origin; select an existing remote branch", branch)
		}
		return "", fmt.Errorf("verify integration destination branch %q on origin: %w%s", branch, err, gitOutputSuffix(output))
	}
	if strings.TrimSpace(output) == "" {
		return "", fmt.Errorf("integration destination branch %q does not exist on origin; select an existing remote branch", branch)
	}
	fields := strings.Fields(output)
	if len(fields) != 2 || !ValidObjectID(fields[0]) || fields[1] != "refs/heads/"+branch {
		return "", fmt.Errorf("origin returned an ambiguous integration destination")
	}
	return fields[0], nil
}

func (c Commands) FetchDestination(ctx context.Context, dir, destinationBranch string) (string, error) {
	if output, err := c.runGitContext(ctx, dir, "fetch", "origin", branchFetchRefspec(destinationBranch)); err != nil {
		return "", fmt.Errorf("fetch integration destination origin/%s: %w%s", destinationBranch, err, gitOutputSuffix(output))
	}
	return c.Resolve(ctx, dir, "refs/remotes/origin/"+destinationBranch)
}

func (c Commands) FastForward(ctx context.Context, dir, branch, commit string) error {
	output, err := c.runGitContext(ctx, dir, "merge", "--ff-only", commit)
	if err == nil {
		logMutation(ctx, dir, "fast_forward", "branch fast-forwarded", slog.String("branch", branch), commitAttr(commit))
	}
	return worktreeCommandError(output, err)
}
