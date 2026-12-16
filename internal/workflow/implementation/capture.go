package implementation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// RevisionCapture describes an effort whose completion and successful process
// boundary have already been validated by the caller. Ref must be unique to the
// stable workflow/phase address, never a mutable task-wide "latest" ref.
type RevisionCapture struct {
	Directory string
	Input     gitmeta.CheckoutIdentity
	Ref       string
	Message   string
}

// CaptureRevision stages completed output and uses ordinary git commit. Hooks,
// signing and repository configuration are not bypassed. Owned input/result refs
// and the commit's reflog action allow an interrupted caller to reconcile before
// repeating a commit. Errors never authorize review or discard checkout changes.
// The caller must hold exclusive work-directory mutation ownership throughout.
func CaptureRevision(ctx context.Context, git OutputGit, opts RevisionCapture) (revisions.Record, error) {
	if err := validateCapture(ctx, git, opts); err != nil {
		return revisions.Record{}, err
	}
	checkpoint, err := git.DirectRef(ctx, opts.Directory, opts.Ref+"/input")
	if err != nil {
		return revisions.Record{}, err
	}
	if checkpoint != "" && checkpoint != opts.Input.Commit {
		return revisions.Record{}, fmt.Errorf("revision capture input ref differs from this effort's input")
	}
	retained, err := git.DirectRef(ctx, opts.Directory, opts.Ref+"/output")
	if err != nil {
		return revisions.Record{}, err
	}
	if retained != "" {
		if checkpoint == "" {
			return revisions.Record{}, fmt.Errorf("retained revision has no capture input checkpoint")
		}
		return verifyCaptured(ctx, git, opts, retained)
	}
	head, err := git.CheckoutIdentity(ctx, opts.Directory)
	if err != nil {
		return revisions.Record{}, err
	}
	if head.Ref != opts.Input.Ref {
		return revisions.Record{}, fmt.Errorf("revision capture requires HEAD attached to %q, got %q", opts.Input.Ref, head.Ref)
	}
	if head.Commit != opts.Input.Commit {
		if checkpoint == "" {
			return revisions.Record{}, fmt.Errorf("revision capture requires input commit %s, got %s", opts.Input.Commit, head.Commit)
		}
		return reconcileCommit(ctx, git, opts, head.Commit)
	}
	if err := revisions.Retain(ctx, git, opts.Directory, opts.Ref+"/input", opts.Input.Commit); err != nil {
		return revisions.Record{}, err
	}
	if err := git.CheckNoOperation(ctx, opts.Directory); err != nil {
		return revisions.Record{}, err
	}
	if err := git.StageAll(ctx, opts.Directory); err != nil {
		return revisions.Record{}, err
	}
	return commit(ctx, git, opts)
}

func validateCapture(ctx context.Context, git OutputGit, opts RevisionCapture) error {
	if !strings.HasPrefix(opts.Input.Ref, "refs/heads/") || !gitmeta.ValidObjectID(opts.Input.Commit) || strings.TrimSpace(opts.Message) == "" {
		return fmt.Errorf("revision capture requires an attached input commit and completion message")
	}
	if !strings.HasPrefix(opts.Ref, "refs/orpheus/") || strings.HasSuffix(opts.Ref, "/") {
		return fmt.Errorf("revision capture requires an owned refs/orpheus ref namespace")
	}
	for _, ref := range []string{opts.Input.Ref, opts.Ref + "/input", opts.Ref + "/output"} {
		if err := git.CheckRefFormat(ctx, opts.Directory, ref); err != nil {
			return err
		}
	}
	root, err := git.WorktreeRoot(ctx, opts.Directory)
	if err != nil {
		return err
	}
	if root != opts.Directory {
		return fmt.Errorf("revision capture requires the exact worktree root %q, got %q", root, opts.Directory)
	}
	return nil
}

func commit(ctx context.Context, git OutputGit, opts RevisionCapture) (revisions.Record, error) {
	tree, err := git.CommitTree(ctx, opts.Directory, opts.Input.Commit)
	if err != nil {
		return revisions.Record{}, err
	}
	staged, err := git.IndexTree(ctx, opts.Directory)
	if err != nil {
		return revisions.Record{}, err
	}
	if staged == tree {
		return retain(ctx, git, opts, opts.Input.Commit)
	}
	commitErr := git.CommitIndex(ctx, opts.Directory, opts.Message, revisionReflogAction(opts))
	// Even a canceled command can have committed. Reconcile through an independent
	// bounded context, but always report the original command failure to its caller.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	head, inspectErr := git.CheckoutIdentity(cleanup, opts.Directory)
	if inspectErr != nil {
		return revisions.Record{}, errors.Join(commitErr, inspectErr)
	}
	if head.Ref != opts.Input.Ref || head.Commit == opts.Input.Commit {
		return revisions.Record{}, errors.Join(commitErr, errors.New("revision commit did not establish the expected branch output"))
	}
	result, reconcileErr := reconcileCommit(cleanup, git, opts, head.Commit)
	if commitErr != nil {
		return revisions.Record{}, errors.Join(fmt.Errorf("revision commit failed; inspect retained Git output before retry: %w", commitErr), reconcileErr)
	}
	return result, reconcileErr
}

func revisionReflogAction(opts RevisionCapture) string { return "orpheus revision " + opts.Ref }

func reconcileCommit(ctx context.Context, git OutputGit, opts RevisionCapture, head string) (revisions.Record, error) {
	parents, err := git.CommitParents(ctx, opts.Directory, head)
	if err != nil {
		return revisions.Record{}, err
	}
	if !slices.Equal(parents, []string{opts.Input.Commit}) {
		return revisions.Record{}, fmt.Errorf("unresolved revision capture: HEAD is not one ordinary commit on its recorded input")
	}
	entry, err := git.LatestReflogEntry(ctx, opts.Directory, opts.Input.Ref)
	if err != nil {
		return revisions.Record{}, err
	}
	if entry.Commit != head || entry.Action != revisionReflogAction(opts) {
		return revisions.Record{}, fmt.Errorf("unresolved revision capture: branch reflog does not identify this effort; inspect Git history before retry")
	}
	return retain(ctx, git, opts, head)
}

func retain(ctx context.Context, git OutputGit, opts RevisionCapture, head string) (revisions.Record, error) {
	// Retention and recording are independent of subsequent checkout admission.
	if err := revisions.Retain(ctx, git, opts.Directory, opts.Ref+"/output", head); err != nil {
		return revisions.Record{}, err
	}
	return verifyCaptured(ctx, git, opts, head)
}

func verifyCaptured(ctx context.Context, git OutputGit, opts RevisionCapture, head string) (revisions.Record, error) {
	tree, err := git.CommitTree(ctx, opts.Directory, head)
	if err != nil {
		return revisions.Record{}, err
	}
	result := revisions.Record{Commit: head, Tree: tree, RetainedRef: opts.Ref + "/output", Reused: head == opts.Input.Commit}
	if err := revisions.VerifyRetainedRevision(ctx, git, opts.Directory, result); err != nil {
		return revisions.Record{}, err
	}
	return result, nil
}
