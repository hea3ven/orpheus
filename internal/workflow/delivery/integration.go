package delivery

import (
	"context"
	"errors"
	"fmt"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/task"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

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

// PrepareDirectIntegration fast-forwards the destination to the synchronized
// task tip without pushing. Its caller must save the exact result before push.
func PrepareDirectIntegration(ctx context.Context, git DirectGit, req DirectIntegrationRequest) (revisions.Record, error) {
	dir := req.Repository.Path
	if err := gitmeta.CheckBranchRef(ctx, git, dir, "integration destination branch", req.Destination); err != nil {
		return revisions.Record{}, err
	}
	if err := gitmeta.CheckBranchRef(ctx, git, dir, "task branch", req.Branch); err != nil {
		return revisions.Record{}, err
	}
	if req.Destination == req.Branch {
		return revisions.Record{}, fmt.Errorf("integration destination branch %q is the task branch", req.Destination)
	}
	current, err := inspectDirectIntegrationSource(ctx, git, req)
	if err != nil {
		return revisions.Record{}, err
	}
	if current.Commit != req.Source.Commit || current.Tree != req.Source.Tree {
		return revisions.Record{}, errors.New("synchronized public checkout changed before integration")
	}
	if err := revisions.RequireClean(ctx, git, dir, "direct integration"); err != nil {
		return revisions.Record{}, err
	}
	fetched, err := git.FetchDestination(ctx, dir, req.Destination)
	if err != nil {
		return revisions.Record{}, err
	}
	if fetched != req.DestinationCommit {
		return revisions.Record{}, errors.New("destination advanced after sync; retry task run to reconcile")
	}
	if err := VerifyDirectIntegration(ctx, git, dir, req.DestinationCommit, req.Source, current); err != nil {
		return revisions.Record{}, err
	}
	return fastForwardDirectDestination(ctx, git, req, current)
}

func inspectDirectIntegrationSource(ctx context.Context, git DirectGit, req DirectIntegrationRequest) (revisions.Record, error) {
	if req.Directory == req.Repository.Path {
		head, err := git.CheckoutIdentity(ctx, req.Directory)
		if err != nil {
			return revisions.Record{}, err
		}
		// Preparation may already have switched this checkout to the exact result.
		if head.Ref == "refs/heads/"+req.Destination && head.Commit == req.Source.Commit {
			return inspectLocalBranchRevision(ctx, git, req.Directory, req.Branch)
		}
	}
	return InspectPublicationCheckout(ctx, git, req.Directory, req.Branch)
}

func fastForwardDirectDestination(ctx context.Context, git DirectGit, req DirectIntegrationRequest, source revisions.Record) (revisions.Record, error) {
	dir := req.Repository.Path
	if err := checkLocalDirectDestination(ctx, git, req); err != nil {
		return revisions.Record{}, err
	}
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
	if err := VerifyDirectIntegration(ctx, git, dir, req.DestinationCommit, req.Source, result); err != nil {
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
		return DirectPushResult{}, errors.New("destination advanced after synchronization; reconcile before delivery, without overwrite")
	}
	if err := verifyDirectPushCheckouts(ctx, git, req, result); err != nil {
		return DirectPushResult{}, err
	}
	remote, pushErr := git.PushExactCommit(ctx, dir, req.Destination, result.Commit)
	if remote == "" && pushErr != nil {
		return DirectPushResult{}, pushErr
	}
	tree, err := git.CommitTree(ctx, dir, remote)
	if err != nil {
		return DirectPushResult{}, errors.Join(pushErr, err)
	}
	if remote != result.Commit || tree != result.Tree {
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

func verifyDirectPushCheckouts(ctx context.Context, git DirectGit, req DirectIntegrationRequest, result revisions.Record) error {
	head, err := InspectPublicationCheckout(ctx, git, req.Repository.Path, req.Destination)
	if err != nil {
		return err
	}
	if head.Commit != result.Commit || head.Tree != result.Tree {
		return errors.New("destination checkout differs from recorded integration; repair manually before retry")
	}
	source, err := git.Resolve(ctx, req.Repository.Path, "refs/heads/"+req.Branch)
	if err != nil {
		return err
	}
	if source != req.Source.Commit {
		return errors.New("public task branch changed after integration")
	}
	if req.Directory != req.Repository.Path {
		actual, err := InspectPublicationCheckout(ctx, git, req.Directory, req.Branch)
		if err != nil {
			return err
		}
		if actual.Commit != req.Source.Commit || actual.Tree != req.Source.Tree {
			return errors.New("task checkout changed after integration")
		}
	}
	return nil
}

// ResumeDirectTaskCheckout returns a restored repo-root destination checkout to
// its existing public task branch. It never discards files or rewrites that branch.
func ResumeDirectTaskCheckout(ctx context.Context, git DirectGit, dir, branch string) error {
	if err := revisions.RequireClean(ctx, git, dir, "resume direct publication"); err != nil {
		return err
	}
	return git.CheckoutBranch(ctx, dir, branch)
}

// DescribePublicChanges compares retained public checkpoints, not released review objects.
func DescribePublicChanges(ctx context.Context, git DirectGit, dir, from, to string) (string, error) {
	if !gitmeta.ValidObjectID(from) || !gitmeta.ValidObjectID(to) {
		return "", errors.New("public comparison requires exact identities")
	}
	return git.PublicationDiff(ctx, dir, from, to)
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
