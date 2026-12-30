package delivery

import (
	"context"
	"errors"
	"fmt"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/task"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// ErrDestinationAdvanced reports that the remote destination moved past the
// checkpoint synchronized into the task branch.
var ErrDestinationAdvanced = errors.New("destination advanced after synchronization; reconcile before delivery, without overwrite")

// DirectIntegrationRequest binds local integration and push to a synchronized
// public head and one fixed destination checkpoint. It never pushes the source.
type DirectIntegrationRequest struct {
	Repository                                        task.Repository
	Directory, Branch, Destination, DestinationCommit string
	Source                                            revisions.Record
}

// DirectIntegrationCheckpoints observes the live local branches independently of
// the recorded integration. Source changes never substitute a new delivery input.
type DirectIntegrationCheckpoints struct {
	Source      revisions.Record
	Destination revisions.Record
}

// PreflightDirectIntegration performs all non-mutating integration checks
// before local destination fast-forward intent is persisted. When advanced is
// true, the remote destination moved since the last sync and no local checkout
// was modified so the caller can automatically loop back for a fresh sync.
func PreflightDirectIntegration(ctx context.Context, git DirectGit, req DirectIntegrationRequest) (source revisions.Record, advanced bool, err error) {
	dir := req.Repository.Path
	if err := gitmeta.CheckBranchRef(ctx, git, dir, "integration destination branch", req.Destination); err != nil {
		return revisions.Record{}, false, err
	}
	if err := gitmeta.CheckBranchRef(ctx, git, dir, "task branch", req.Branch); err != nil {
		return revisions.Record{}, false, err
	}
	current, err := InspectPublicationCheckout(ctx, git, req.Directory, req.Branch)
	if err != nil {
		return revisions.Record{}, false, err
	}
	if current.Commit != req.Source.Commit || current.Tree != req.Source.Tree {
		return revisions.Record{}, false, errors.New("task checkout differs from the recorded synchronized commit")
	}
	if err := revisions.RequireClean(ctx, git, dir, "direct integration"); err != nil {
		return revisions.Record{}, false, err
	}
	fetched, err := git.FetchDestination(ctx, dir, req.Destination)
	if err != nil {
		return revisions.Record{}, false, err
	}
	if fetched != req.DestinationCommit {
		return revisions.Record{}, true, nil
	}
	if err := VerifyDirectIntegration(ctx, git, dir, req.DestinationCommit, req.Source); err != nil {
		return revisions.Record{}, false, err
	}
	if err := checkLocalDirectDestination(ctx, git, req); err != nil {
		return revisions.Record{}, false, err
	}
	return current, false, nil
}

// FastForwardDirectDestination fast-forwards the local destination branch to
// the verified synchronized task tip without pushing.
func FastForwardDirectDestination(ctx context.Context, git DirectGit, req DirectIntegrationRequest, source revisions.Record) (revisions.Record, error) {
	dir := req.Repository.Path
	if err := git.CheckoutTrackingBranch(ctx, dir, req.Destination); err != nil {
		return revisions.Record{}, err
	}
	head, err := git.HeadCommit(ctx, dir)
	if err != nil {
		return revisions.Record{}, err
	}
	if head != source.Commit {
		if err := git.FastForward(ctx, dir, req.Destination, source.Commit); err != nil {
			return revisions.Record{}, fmt.Errorf("fast-forward integration destination %q: %w", req.Destination, err)
		}
	}
	result, err := InspectPublicationCheckout(ctx, git, dir, req.Destination)
	if err != nil {
		return revisions.Record{}, err
	}
	if result != source {
		return revisions.Record{}, errors.New("fast-forward did not produce the exact synchronized commit and tree; destination was not pushed")
	}
	return result, nil
}

// PrepareDirectIntegration fast-forwards the destination to the synchronized
// task tip without pushing. Its caller must save the exact result before push.
func PrepareDirectIntegration(ctx context.Context, git DirectGit, req DirectIntegrationRequest) (revisions.Record, error) {
	current, advanced, err := PreflightDirectIntegration(ctx, git, req)
	if err != nil {
		return revisions.Record{}, err
	}
	if advanced {
		return revisions.Record{}, errors.New("destination advanced after sync; retry task run to reconcile")
	}
	return FastForwardDirectDestination(ctx, git, req, current)
}

func checkLocalDirectDestination(ctx context.Context, git DirectGit, req DirectIntegrationRequest) error {
	dir := req.Repository.Path
	exists, err := git.LocalBranchExists(ctx, dir, req.Destination)
	if err != nil || !exists {
		return err
	}
	local, err := git.Resolve(ctx, dir, "refs/heads/"+req.Destination)
	if err != nil || local == req.Source.Commit {
		return err
	}
	// An ancestor of the task tip can still contain work not in the checkpoint.
	safe, err := git.Contains(ctx, dir, req.DestinationCommit, local)
	if err != nil {
		return err
	}
	if !safe {
		return errors.New("local destination has unrecorded work; restore its disclosed checkpoint or repair manually")
	}
	return nil
}

// DirectDestinationPush describes how PushDirectIntegration verified the remote destination.
type DirectDestinationPush uint8

const (
	// DirectDestinationUnverified means PushDirectIntegration did not verify
	// the recorded integration on the remote destination.
	DirectDestinationUnverified DirectDestinationPush = iota
	// DirectDestinationConfirmed means the remote destination already matched
	// or reconciled an ambiguous push to the exact recorded integration.
	DirectDestinationConfirmed
	// DirectDestinationPushed means this call pushed the destination branch and
	// independently verified the recorded commit and tree on the remote.
	DirectDestinationPushed
)

// DirectPushResult reports the verified remote destination record and whether
// this call performed a fresh verified push or confirmed an existing/reconciled match.
type DirectPushResult struct {
	Revision revisions.Record
	Status   DirectDestinationPush
}

// PushDirectIntegration reconciles ambiguous responses against the exact recorded
// result. Remote advancement never authorizes a different integration.
func PushDirectIntegration(ctx context.Context, git DirectGit, req DirectIntegrationRequest, result revisions.Record) (DirectPushResult, error) {
	dir := req.Repository.Path
	if err := VerifyDirectIntegration(ctx, git, dir, req.DestinationCommit, req.Source); err != nil {
		return DirectPushResult{}, err
	}
	remote, err := git.ObserveRemoteBranch(ctx, dir, req.Destination)
	if err != nil {
		return DirectPushResult{}, err
	}
	if remote == result.Commit {
		return DirectPushResult{
			Revision: revisions.Record{Commit: remote, Tree: result.Tree},
			Status:   DirectDestinationConfirmed,
		}, nil // The exact native tree was verified above.
	}
	if remote != req.DestinationCommit {
		return DirectPushResult{}, ErrDestinationAdvanced
	}
	remote, pushErr := git.PushExactCommit(ctx, dir, req.Destination, result.Commit)
	if remote == "" && pushErr != nil {
		return DirectPushResult{}, pushErr
	}
	if remote != result.Commit {
		if remote != req.DestinationCommit {
			return DirectPushResult{}, errors.Join(pushErr, ErrDestinationAdvanced)
		}
		return DirectPushResult{}, errors.Join(pushErr, errors.New("destination delivery does not match recorded integration; reconcile before retry"))
	}
	tree, err := git.CommitTree(ctx, dir, remote)
	if err != nil {
		return DirectPushResult{}, errors.Join(pushErr, err)
	}
	if tree != result.Tree {
		return DirectPushResult{}, errors.Join(pushErr, errors.New("destination delivery does not match recorded integration; reconcile before retry"))
	}
	status := DirectDestinationPushed
	if pushErr != nil {
		status = DirectDestinationConfirmed
	}
	return DirectPushResult{
		Revision: revisions.Record{Commit: remote, Tree: tree},
		Status:   status,
	}, nil
}

// ResumeDirectTaskCheckout returns a restored repo-root destination checkout to
// its existing public task branch. It never discards files or rewrites that branch.
func ResumeDirectTaskCheckout(ctx context.Context, git DirectGit, dir, branch string) error {
	if err := revisions.RequireClean(ctx, git, dir, "resume direct publication"); err != nil {
		return err
	}
	return git.CheckoutBranch(ctx, dir, branch)
}

// InspectDirectIntegrationCheckpoints reads both affected clean checkouts without
// switching branches. In repo-root mode either the task or destination can be
// checked out while the operator reconciles an undelivered integration.
func InspectDirectIntegrationCheckpoints(ctx context.Context, git DirectGit, req DirectIntegrationRequest) (DirectIntegrationCheckpoints, error) {
	head, err := git.CheckoutIdentity(ctx, req.Repository.Path)
	if err != nil {
		return DirectIntegrationCheckpoints{}, err
	}
	rootBranch := req.Destination
	if req.Directory == req.Repository.Path && head.Ref == "refs/heads/"+req.Branch {
		rootBranch = req.Branch
	}
	if _, err := InspectPublicationCheckout(ctx, git, req.Repository.Path, rootBranch); err != nil {
		return DirectIntegrationCheckpoints{}, err
	}
	source, err := inspectLocalBranchRevision(ctx, git, req.Repository.Path, req.Branch)
	if err != nil {
		return DirectIntegrationCheckpoints{}, err
	}
	destination, err := inspectLocalBranchRevision(ctx, git, req.Repository.Path, req.Destination)
	if err != nil {
		return DirectIntegrationCheckpoints{}, err
	}
	if req.Directory != req.Repository.Path {
		current, err := InspectPublicationCheckout(ctx, git, req.Directory, req.Branch)
		if err != nil {
			return DirectIntegrationCheckpoints{}, err
		}
		if current.Commit != source.Commit || current.Tree != source.Tree {
			return DirectIntegrationCheckpoints{}, errors.New("task branch changed while inspecting integration checkpoints")
		}
	}
	return DirectIntegrationCheckpoints{Source: source, Destination: destination}, nil
}

func inspectLocalBranchRevision(ctx context.Context, git DirectGit, dir, branch string) (revisions.Record, error) {
	if err := gitmeta.CheckBranchRef(ctx, git, dir, "integration checkpoint branch", branch); err != nil {
		return revisions.Record{}, err
	}
	commit, err := git.Resolve(ctx, dir, "refs/heads/"+branch)
	if err != nil {
		return revisions.Record{}, err
	}
	tree, err := git.CommitTree(ctx, dir, commit)
	if err != nil {
		return revisions.Record{}, err
	}
	return revisions.Record{Commit: commit, Tree: tree}, nil
}
