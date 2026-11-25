package git

import (
	"context"
	"fmt"
	"strings"
)

// RevisionCommands is the native Git boundary used to capture and verify retained
// revisions. Commands report Git facts; RevisionOperations decides what to retain
// and when to recover rather than commit again.
type RevisionCommands interface {
	CheckRefFormat(ctx context.Context, dir, ref string) error
	WorktreeRoot(ctx context.Context, dir string) (string, error)
	CheckoutIdentity(ctx context.Context, dir string) (CheckoutIdentity, error)
	HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error)
	DirectRef(ctx context.Context, dir, ref string) (string, error)
	CreateRef(ctx context.Context, dir, ref, commit string) error
	CommitTree(ctx context.Context, dir, commit string) (string, error)
	CheckNoOperation(ctx context.Context, dir string) error
	StageAll(ctx context.Context, dir string) error
	IndexTree(ctx context.Context, dir string) (string, error)
	CommitIndex(ctx context.Context, dir, message, reflogAction string) error
	CommitParents(ctx context.Context, dir, commit string) ([]string, error)
	LatestReflogEntry(ctx context.Context, dir, ref string) (ReflogEntry, error)
	MergeBase(ctx context.Context, dir, left, right string) (string, error)
	CommitSummaries(ctx context.Context, dir, from, to string) ([]string, error)
}

// ReflogEntry is the observed commit and message of a ref's latest reflog entry.
type ReflogEntry struct {
	Commit  string
	Message string
}

// RevisionOperations composes native Git operations for retention and checkout
// verification. It does not choose the revision a workflow is allowed to capture.
type RevisionOperations struct{ git RevisionCommands }

// NewRevisionOperations composes the supplied native Git operations.
func NewRevisionOperations(commands RevisionCommands) RevisionOperations {
	return RevisionOperations{git: commands}
}

var localRevisions = NewRevisionOperations(nativeRevisionCommands{})

type nativeRevisionCommands struct{}

func (nativeRevisionCommands) CheckRefFormat(ctx context.Context, dir, ref string) error {
	if output, err := runGitContext(ctx, dir, "check-ref-format", ref); err != nil {
		return fmt.Errorf("invalid revision ref %q: %w: %s", ref, err, strings.TrimSpace(output))
	}
	return nil
}

func (nativeRevisionCommands) WorktreeRoot(ctx context.Context, dir string) (string, error) {
	return worktreeRoot(ctx, dir)
}

func (nativeRevisionCommands) CheckoutIdentity(ctx context.Context, dir string) (CheckoutIdentity, error) {
	return (CandidateOperations{}).CheckoutIdentity(ctx, dir)
}

func (nativeRevisionCommands) HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error) {
	return HasWorkingTreeChanges(ctx, dir)
}

func (nativeRevisionCommands) DirectRef(ctx context.Context, dir, ref string) (string, error) {
	return optionalRevisionRef(ctx, dir, ref)
}

func (nativeRevisionCommands) CreateRef(ctx context.Context, dir, ref, commit string) error {
	if output, err := runGitContext(ctx, dir, "update-ref", "--create-reflog", ref, commit, ""); err != nil {
		return fmt.Errorf("retain revision %q: %w: %s", ref, err, strings.TrimSpace(output))
	}
	return nil
}

func (nativeRevisionCommands) CommitTree(ctx context.Context, dir, commit string) (string, error) {
	return revisionTree(ctx, dir, commit)
}

func (nativeRevisionCommands) CheckNoOperation(ctx context.Context, dir string) error {
	return requireNoGitOperation(ctx, dir)
}

func (nativeRevisionCommands) StageAll(ctx context.Context, dir string) error {
	return StageAll(ctx, dir)
}

func (nativeRevisionCommands) IndexTree(ctx context.Context, dir string) (string, error) {
	output, err := runGitContext(ctx, dir, "write-tree")
	if err != nil {
		return "", fmt.Errorf("inspect staged revision: %w", err)
	}
	return strings.TrimSpace(output), nil
}

func (nativeRevisionCommands) CommitIndex(ctx context.Context, dir, message, reflogAction string) error {
	output, err := runCommand(ctx, loggerFromContext(ctx), "capture_revision", Command{
		Directory: dir, Args: []string{"commit", "--file=-"}, Input: message,
		Environment: map[string]string{"GIT_REFLOG_ACTION": reflogAction},
	})
	if err != nil {
		return fmt.Errorf("%w%s", err, gitOutputSuffix(output))
	}
	return nil
}

func (nativeRevisionCommands) CommitParents(ctx context.Context, dir, commit string) ([]string, error) {
	output, err := runGitContext(ctx, dir, "rev-list", "--parents", "-n", "1", commit, "--")
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(output)
	if len(fields) == 0 || fields[0] != commit {
		return nil, fmt.Errorf("inspect parents of %s: Git did not identify the requested commit", commit)
	}
	return fields[1:], nil
}

func (nativeRevisionCommands) LatestReflogEntry(ctx context.Context, dir, ref string) (ReflogEntry, error) {
	output, err := runGitContext(ctx, dir, "reflog", "show", "-1", "--format=%H%n%gs", ref)
	if err != nil {
		return ReflogEntry{}, fmt.Errorf("reconcile revision reflog: %w", err)
	}
	commit, message, _ := strings.Cut(output, "\n")
	return ReflogEntry{Commit: commit, Message: strings.TrimSuffix(message, "\n")}, nil
}

func (nativeRevisionCommands) MergeBase(ctx context.Context, dir, left, right string) (string, error) {
	output, err := runGitContext(ctx, dir, "merge-base", left, right)
	if gitExitCode(err) == 1 {
		return "", nil
	}
	return strings.TrimSpace(output), err
}

func (nativeRevisionCommands) CommitSummaries(ctx context.Context, dir, from, to string) ([]string, error) {
	output, err := runGitContext(ctx, dir, "log", "--no-notes", "--no-show-signature", "--no-color",
		"--format=%h %s", from+".."+to, "--")
	if err != nil {
		return nil, fmt.Errorf("list commits added to review history: %w", err)
	}
	if output = strings.TrimSpace(output); output == "" {
		return nil, nil
	}
	return strings.Split(output, "\n"), nil
}
