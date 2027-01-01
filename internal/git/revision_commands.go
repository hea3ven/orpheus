package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// ReflogEntry identifies a ref's latest commit and the action Git recorded
// before the subject. Action is empty for messages without that separator.
type ReflogEntry struct {
	Commit string
	Action string
}

func (c Commands) CreateRef(ctx context.Context, dir, ref, commit string) error {
	if output, err := c.runGitContext(ctx, dir, "update-ref", "--create-reflog", ref, commit, ""); err != nil {
		return fmt.Errorf("retain revision %q: %w: %s", ref, err, strings.TrimSpace(output))
	}
	return nil
}

func (c Commands) IndexTree(ctx context.Context, dir string) (string, error) {
	output, err := c.runGitContext(ctx, dir, "write-tree")
	if err != nil {
		return "", fmt.Errorf("inspect staged revision: %w", err)
	}
	return strings.TrimSpace(output), nil
}

// CommitIndex returns the verified checkpoint even when the commit process
// failed after updating the branch. Callers must still report that error.
func (c Commands) CommitIndex(ctx context.Context, dir string, input CheckoutIdentity, message, reflogAction string) (string, error) {
	output, commitErr := c.runCommand(ctx, loggerFromContext(ctx), "capture_revision", gitCommand{
		directory: dir, args: []string{"commit", "--file=-"}, input: message,
		environment: map[string]string{"GIT_REFLOG_ACTION": reflogAction},
	})
	if commitErr != nil {
		commitErr = fmt.Errorf("%w%s", commitErr, gitOutputSuffix(output))
	}

	// Cancellation may race with the ref update.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	head, err := c.CheckoutIdentity(cleanup, dir)
	branch := strings.TrimPrefix(input.Ref, "refs/heads/")
	if err != nil {
		if commitErr == nil {
			logCommit(ctx, dir, "checkpoint", branch, "")
		}
		return "", errors.Join(commitErr, err)
	}
	if head.Ref != input.Ref || head.Commit == input.Commit {
		return "", errors.Join(commitErr, errors.New("revision commit did not establish the expected branch output"))
	}
	err = VerifyCheckpoint(cleanup, c, dir, input, head.Commit, reflogAction)
	if commitErr == nil || err == nil {
		logCommit(ctx, dir, "checkpoint", branch, head.Commit)
	}
	if err != nil {
		return "", errors.Join(commitErr, err)
	}
	return head.Commit, commitErr
}

// VerifyCheckpoint identifies a single ordinary commit by its parent and
// reflog action, both on initial capture and after an interrupted command.
func VerifyCheckpoint(ctx context.Context, commands interface {
	CommitParents(context.Context, string, string) ([]string, error)
	LatestReflogEntry(context.Context, string, string) (ReflogEntry, error)
}, dir string, input CheckoutIdentity, head, action string) error {
	parents, err := commands.CommitParents(ctx, dir, head)
	if err != nil {
		return err
	}
	if !slices.Equal(parents, []string{input.Commit}) {
		return errors.New("unresolved revision capture: HEAD is not one ordinary commit on its recorded input")
	}
	entry, err := commands.LatestReflogEntry(ctx, dir, input.Ref)
	if err != nil {
		return err
	}
	if entry.Commit != head || entry.Action != action {
		return errors.New("unresolved revision capture: branch reflog does not identify this effort; inspect Git history before retry")
	}
	return nil
}

func (c Commands) CommitParents(ctx context.Context, dir, commit string) ([]string, error) {
	output, err := c.runGitContext(ctx, dir, "rev-list", "--parents", "-n", "1", commit, "--")
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(output)
	if len(fields) == 0 || fields[0] != commit {
		return nil, fmt.Errorf("inspect parents of %s: Git did not identify the requested commit", commit)
	}
	return fields[1:], nil
}

func (c Commands) LatestReflogEntry(ctx context.Context, dir, ref string) (ReflogEntry, error) {
	output, err := c.runGitContext(ctx, dir, "reflog", "show", "-1", "--format=%H%n%gs", ref)
	if err != nil {
		return ReflogEntry{}, fmt.Errorf("reconcile revision reflog: %w", err)
	}
	commit, message, _ := strings.Cut(output, "\n")
	entry := ReflogEntry{Commit: commit}
	if action, _, ok := strings.Cut(message, ": "); ok {
		entry.Action = action
	}
	return entry, nil
}

func (c Commands) MergeBase(ctx context.Context, dir, left, right string) (string, error) {
	output, err := c.runGitContext(ctx, dir, "merge-base", left, right)
	if gitExitCode(err) == 1 {
		return "", nil
	}
	return strings.TrimSpace(output), err
}

func (c Commands) CommitSummaries(ctx context.Context, dir, from, to string) ([]string, error) {
	output, err := c.runGitContext(ctx, dir, "log", "--no-notes", "--no-show-signature", "--no-color",
		"--format=%h %s", from+".."+to, "--")
	if err != nil {
		return nil, fmt.Errorf("list commits added to review history: %w", err)
	}
	if output = strings.TrimSpace(output); output == "" {
		return nil, nil
	}
	return strings.Split(output, "\n"), nil
}

func (c Commands) DirectRef(ctx context.Context, dir, ref string) (string, error) {
	output, err := c.runGitContext(ctx, dir, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", "--", ref)
	if err != nil {
		return "", fmt.Errorf("inspect owned revision ref %q: %w: %s", ref, err, strings.TrimSpace(output))
	}
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\x00")
		if len(parts) != 3 {
			return "", fmt.Errorf("malformed owned revision ref %q", ref)
		}
		// for-each-ref also matches descendants. Only this exact owned ref
		// establishes retention; a symbolic link to a moving branch does not.
		if parts[0] != ref {
			continue
		}
		if parts[2] != "" {
			return "", fmt.Errorf("owned revision ref %q must directly retain its commit, not follow a symbolic ref", ref)
		}
		return parts[1], nil
	}
	return "", nil
}

func (c Commands) CommitTree(ctx context.Context, dir, commit string) (string, error) {
	output, err := c.runGitContext(ctx, dir, "rev-parse", "--verify", commit+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("inspect revision tree: %w", err)
	}
	return strings.TrimSpace(output), nil
}

func ValidObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

// requireNoGitOperation protects commit/history rewriting from incorporating an
// unfinished operation into Orpheus output. Observation and retained recovery do
// not need this check. Native Git handles index locking itself.
func (c Commands) CheckNoOperation(ctx context.Context, dir string) error {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
		output, err := c.runGitContext(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", name)
		if err != nil {
			return fmt.Errorf("inspect unfinished Git operation: %w", err)
		}
		_, err = os.Lstat(strings.TrimSpace(output))
		if err == nil {
			return fmt.Errorf("revision requires settled Git state; %s exists", name)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect unfinished Git operation %s: %w", name, err)
		}
	}
	return nil
}
