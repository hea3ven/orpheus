package git

import (
	"context"
	"fmt"
)

type nativePublicationCommands struct{ nativeRevisionCommands }

func (nativePublicationCommands) PublicationDiff(ctx context.Context, dir, from, to string) (string, error) {
	return runGitContext(ctx, dir, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--stat", "--patch", from, to, "--")
}

func (nativePublicationCommands) VerifyDirectPublicationResult(ctx context.Context, dir, destination string, source, result Revision) error {
	return verifyDirectIntegration(ctx, dir, destination, source, result)
}

func (nativePublicationCommands) ResetSoft(ctx context.Context, dir, parent string) error {
	_, err := runGitContext(ctx, dir, "reset", "--soft", parent)
	return err
}

func (nativePublicationCommands) CommitPublicationIndex(ctx context.Context, dir, message string) error {
	output, err := runCommand(ctx, loggerFromContext(ctx), "package_publication", Command{
		Directory: dir, Args: []string{"commit", "--allow-empty", "--file=-"}, Input: message,
	})
	if err != nil {
		return fmt.Errorf("%w%s", err, gitOutputSuffix(output))
	}
	return nil
}

func (nativePublicationCommands) ReadPublicHead(ctx context.Context, dir, branch string) (string, error) {
	return ObservePublicHead(ctx, dir, branch)
}

func (nativePublicationCommands) PushNewPublicBranch(ctx context.Context, dir, branch, commit string) error {
	output, err := runGitContext(ctx, dir, "push", "--no-follow-tags", "--force-with-lease=refs/heads/"+branch+":", "origin", commit+":refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("push initial public commit: %w%s", err, gitOutputSuffix(output))
	}
	return nil
}

func (nativePublicationCommands) TrackPublicBranch(ctx context.Context, dir, branch, commit string) error {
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
