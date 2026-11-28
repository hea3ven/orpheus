package git

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Revision names committed output and the owned ref that keeps it reachable.
// Reused records that capture selected its exact unchanged input, not a new commit.
type Revision struct {
	Commit      string
	Tree        string
	RetainedRef string
	Reused      bool
}

// RevisionCapture describes an effort whose completion and successful process
// boundary have already been validated by the caller. Ref must be unique to the
// stable workflow/phase address, never a mutable task-wide "latest" ref.
type RevisionCapture struct {
	Directory string
	Input     CheckoutIdentity
	Ref       string
	Message   string
}

// CaptureRevision stages completed output and uses ordinary git commit. Hooks,
// signing and repository configuration are not bypassed. Owned input/result refs
// and the commit's reflog action allow an interrupted caller to reconcile before
// repeating a commit. Errors never authorize review or discard checkout changes.
// The caller must hold exclusive work-directory mutation ownership throughout.
func CaptureRevision(ctx context.Context, opts RevisionCapture) (Revision, error) {
	return localRevisions.CaptureRevision(ctx, opts)
}

// CaptureRevision retains the completed checkout using the supplied native operations.
func (ops RevisionOperations) CaptureRevision(ctx context.Context, opts RevisionCapture) (Revision, error) {
	if err := ops.validateCapture(ctx, opts); err != nil {
		return Revision{}, err
	}
	checkpoint, err := ops.git.DirectRef(ctx, opts.Directory, opts.Ref+"/input")
	if err != nil {
		return Revision{}, err
	}
	if checkpoint != "" && checkpoint != opts.Input.Commit {
		return Revision{}, fmt.Errorf("revision capture input ref differs from this effort's input")
	}
	retained, err := ops.git.DirectRef(ctx, opts.Directory, opts.Ref+"/output")
	if err != nil {
		return Revision{}, err
	}
	if retained != "" {
		if checkpoint == "" {
			return Revision{}, fmt.Errorf("retained revision has no capture input checkpoint")
		}
		return ops.verifyCaptured(ctx, opts, retained)
	}
	head, err := ops.git.CheckoutIdentity(ctx, opts.Directory)
	if err != nil {
		return Revision{}, err
	}
	if head.Ref != opts.Input.Ref {
		return Revision{}, fmt.Errorf("revision capture requires HEAD attached to %q, got %q", opts.Input.Ref, head.Ref)
	}
	if head.Commit != opts.Input.Commit {
		if checkpoint == "" {
			return Revision{}, fmt.Errorf("revision capture requires input commit %s, got %s", opts.Input.Commit, head.Commit)
		}
		return ops.reconcileCommit(ctx, opts, head.Commit)
	}
	if err := ops.createRef(ctx, opts.Directory, opts.Ref+"/input", opts.Input.Commit); err != nil {
		return Revision{}, err
	}
	if err := ops.git.CheckNoOperation(ctx, opts.Directory); err != nil {
		return Revision{}, err
	}
	if err := ops.git.StageAll(ctx, opts.Directory); err != nil {
		return Revision{}, err
	}
	return ops.commit(ctx, opts)
}

func (ops RevisionOperations) validateCapture(ctx context.Context, opts RevisionCapture) error {
	if !strings.HasPrefix(opts.Input.Ref, "refs/heads/") || !validObjectID(opts.Input.Commit) || strings.TrimSpace(opts.Message) == "" {
		return fmt.Errorf("revision capture requires an attached input commit and completion message")
	}
	if !strings.HasPrefix(opts.Ref, "refs/orpheus/") || strings.HasSuffix(opts.Ref, "/") {
		return fmt.Errorf("revision capture requires an owned refs/orpheus ref namespace")
	}
	for _, ref := range []string{opts.Input.Ref, opts.Ref + "/input", opts.Ref + "/output"} {
		if err := ops.git.CheckRefFormat(ctx, opts.Directory, ref); err != nil {
			return err
		}
	}
	root, err := ops.git.WorktreeRoot(ctx, opts.Directory)
	if err != nil {
		return err
	}
	if root != opts.Directory {
		return fmt.Errorf("revision capture requires the exact worktree root %q, got %q", root, opts.Directory)
	}
	return nil
}

func (ops RevisionOperations) commit(ctx context.Context, opts RevisionCapture) (Revision, error) {
	tree, err := ops.git.CommitTree(ctx, opts.Directory, opts.Input.Commit)
	if err != nil {
		return Revision{}, err
	}
	staged, err := ops.git.IndexTree(ctx, opts.Directory)
	if err != nil {
		return Revision{}, err
	}
	if staged == tree {
		return ops.retain(ctx, opts, opts.Input.Commit)
	}
	commitErr := ops.git.CommitIndex(ctx, opts.Directory, opts.Message, revisionReflogAction(opts))
	// Even a canceled command can have committed. Reconcile through an independent
	// bounded context, but always report the original command failure to its caller.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	head, inspectErr := ops.git.CheckoutIdentity(cleanup, opts.Directory)
	if inspectErr != nil {
		return Revision{}, errors.Join(commitErr, inspectErr)
	}
	if head.Ref != opts.Input.Ref || head.Commit == opts.Input.Commit {
		return Revision{}, errors.Join(commitErr, errors.New("revision commit did not establish the expected branch output"))
	}
	result, reconcileErr := ops.reconcileCommit(cleanup, opts, head.Commit)
	if commitErr != nil {
		return Revision{}, errors.Join(fmt.Errorf("revision commit failed; inspect retained Git output before retry: %w", commitErr), reconcileErr)
	}
	return result, reconcileErr
}

func revisionReflogAction(opts RevisionCapture) string { return "orpheus revision " + opts.Ref }

func (ops RevisionOperations) reconcileCommit(ctx context.Context, opts RevisionCapture, head string) (Revision, error) {
	parents, err := ops.git.CommitParents(ctx, opts.Directory, head)
	if err != nil {
		return Revision{}, err
	}
	if !slices.Equal(parents, []string{opts.Input.Commit}) {
		return Revision{}, fmt.Errorf("unresolved revision capture: HEAD is not one ordinary commit on its recorded input")
	}
	entry, err := ops.git.LatestReflogEntry(ctx, opts.Directory, opts.Input.Ref)
	if err != nil {
		return Revision{}, err
	}
	// Git appends the subject to GIT_REFLOG_ACTION. Checking the full prefix
	// distinguishes this stable effort from an unrelated commit or branch move.
	if entry.Commit != head || !strings.HasPrefix(entry.Message, revisionReflogAction(opts)+": ") {
		return Revision{}, fmt.Errorf("unresolved revision capture: branch reflog does not identify this effort; inspect Git history before retry")
	}
	return ops.retain(ctx, opts, head)
}

func (ops RevisionOperations) retain(ctx context.Context, opts RevisionCapture, head string) (Revision, error) {
	// Retention and recording are independent of subsequent checkout admission.
	if err := ops.createRef(ctx, opts.Directory, opts.Ref+"/output", head); err != nil {
		return Revision{}, err
	}
	return ops.verifyCaptured(ctx, opts, head)
}

func (ops RevisionOperations) verifyCaptured(ctx context.Context, opts RevisionCapture, head string) (Revision, error) {
	tree, err := ops.git.CommitTree(ctx, opts.Directory, head)
	if err != nil {
		return Revision{}, err
	}
	result := Revision{Commit: head, Tree: tree, RetainedRef: opts.Ref + "/output", Reused: head == opts.Input.Commit}
	if err := ops.VerifyRetainedRevision(ctx, opts.Directory, result); err != nil {
		return Revision{}, err
	}
	return result, nil
}

func createRevisionRef(ctx context.Context, dir, ref, commit string) error {
	return localRevisions.createRef(ctx, dir, ref, commit)
}

func (ops RevisionOperations) createRef(ctx context.Context, dir, ref, commit string) error {
	existing, err := ops.git.DirectRef(ctx, dir, ref)
	if err != nil {
		return err
	}
	if existing == commit {
		return nil
	}
	if existing != "" {
		return fmt.Errorf("owned revision ref %q already retains different output", ref)
	}
	return ops.git.CreateRef(ctx, dir, ref, commit)
}

func optionalRevisionRef(ctx context.Context, dir, ref string) (string, error) {
	output, err := runGitContext(ctx, dir, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", "--", ref)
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

func revisionTree(ctx context.Context, dir, commit string) (string, error) {
	output, err := runGitContext(ctx, dir, "rev-parse", "--verify", commit+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("inspect revision tree: %w", err)
	}
	return strings.TrimSpace(output), nil
}

func validObjectID(value string) bool {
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
