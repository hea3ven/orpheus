package git

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

func (Commands) PublicationDiff(ctx context.Context, dir, from, to string) (string, error) {
	return runGitContext(ctx, dir, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--stat", "--patch", from, to, "--")
}

func (Commands) ResetSoft(ctx context.Context, dir string, before CheckoutIdentity, parent string) error {
	_, err := runGitContext(ctx, dir, "reset", "--soft", parent)
	if err == nil && before.Commit != parent {
		logMutation(ctx, dir, "reset", "checkout reset", slog.String("mode", "soft"), slog.String("branch", strings.TrimPrefix(before.Ref, "refs/heads/")), commitAttr(parent))
	}
	return err
}

func (c Commands) CommitPublicationIndex(ctx context.Context, dir, branch, message string) (CheckoutIdentity, error) {
	output, err := runCommand(ctx, loggerFromContext(ctx), "package_publication", Command{
		Directory: dir, Args: []string{"commit", "--allow-empty", "--file=-"}, Input: message,
	})
	if err != nil {
		return CheckoutIdentity{}, fmt.Errorf("%w%s", err, gitOutputSuffix(output))
	}
	head, err := c.CheckoutIdentity(ctx, dir)
	logCommit(ctx, dir, "publication", branch, head.Commit)
	return head, err
}

func (Commands) PushNewPublicBranch(ctx context.Context, dir, branch, commit string) error {
	output, err := runGitContext(ctx, dir, "push", "--no-follow-tags", "--force-with-lease=refs/heads/"+branch+":", "origin", commit+":refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("push initial public commit: %w%s", err, gitOutputSuffix(output))
	}
	logPush(ctx, dir, branch, commit)
	return nil
}

func (Commands) TrackPublicBranch(ctx context.Context, dir, branch, commit string) error {
	// A disconnected push may have reached origin before its local tracking ref
	// was written. Rebuild that cache from the independently verified remote head.
	if _, err := runGitContext(ctx, dir, "update-ref", "--no-deref", "refs/remotes/origin/"+branch, commit); err != nil {
		return fmt.Errorf("record verified publication tracking ref: %w", err)
	}
	output, err := runGitContext(ctx, dir, "branch", "--set-upstream-to=origin/"+branch, "--", branch)
	if err != nil {
		return fmt.Errorf("configure publication upstream: %w%s", err, gitOutputSuffix(output))
	}
	return nil
}

// ObservePublicHead distinguishes confirmed absence from transport failure.
func (Commands) ObservePublicHead(ctx context.Context, dir, branch string) (string, error) {
	if err := validateBranchRef(ctx, dir, "public branch", branch); err != nil {
		return "", err
	}
	output, err := runGitContext(ctx, dir, "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/"+branch)
	if gitExitCode(err) == 2 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	fields := strings.Fields(output)
	if len(fields) != 2 || !ValidObjectID(fields[0]) || fields[1] != "refs/heads/"+branch {
		return "", errors.New("ambiguous public branch observation")
	}
	return fields[0], nil
}

func (Commands) DeleteDirectRefs(ctx context.Context, dir, prefix string) error {
	output, err := runGitContext(ctx, dir, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", "--", prefix)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\x00")
		if len(parts) != 3 || !strings.HasPrefix(parts[0], prefix) || parts[2] != "" {
			return errors.New("private history ref changed ownership; inspect before cleanup")
		}
		if _, err := runGitContext(ctx, dir, "update-ref", "-d", parts[0], parts[1]); err != nil {
			return err
		}
	}

	return nil
}

func (Commands) CheckoutChanges(ctx context.Context, dir, commit string) (string, string, string, error) {
	status, err := runGitContext(ctx, dir, "status", "--short", "--untracked-files=all")
	if err != nil {
		return "", "", "", err
	}
	diff, err := runGitContext(ctx, dir, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--stat", "--patch", commit, "--")
	if err != nil {
		return "", "", "", err
	}
	staged, err := runGitContext(ctx, dir, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--no-color", "--stat", "--patch", commit, "--")

	return status, diff, staged, err
}
