package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// PublicCommitRequest packages one authorized input in the owned task checkout.
// Ref names its temporary recovery input, not a second working history.
type PublicCommitRequest struct {
	Directory, Branch, Parent, Ref, Message string
	Input                                   revisions.Record
}

// RetainPublicationInput precedes durable operation intent and local rewriting.
func RetainPublicationInput(ctx context.Context, git Git, req PublicCommitRequest) error {
	if !strings.HasPrefix(req.Ref, "refs/orpheus/") || !gitmeta.ValidObjectID(req.Parent) || strings.TrimSpace(req.Message) == "" {
		return errors.New("publication requires owned intent, baseline and content")
	}
	if err := revisions.VerifyRevision(ctx, git, req.Directory, gitmeta.CheckoutIdentity{Commit: req.Input.Commit, Ref: "refs/heads/" + req.Branch}, req.Input); err != nil {
		return err
	}
	return revisions.Retain(ctx, git, req.Directory, req.Ref+"/input", req.Input.Commit)
}

// PackagePublicCommit performs the initial squash in place using ordinary hooks
// and signing. It never reconstructs an interrupted commit: without a durable
// result, Publication must request explicit restoration or manual repair.
func PackagePublicCommit(ctx context.Context, git Git, req PublicCommitRequest) (revisions.Record, error) {
	saved := req.Input
	saved.RetainedRef = req.Ref + "/input"
	before := gitmeta.CheckoutIdentity{Commit: saved.Commit, Ref: "refs/heads/" + req.Branch}
	if err := revisions.VerifyRevision(ctx, git, req.Directory, before, saved); err != nil {
		return revisions.Record{}, err
	}
	if err := git.CheckNoOperation(ctx, req.Directory); err != nil {
		return revisions.Record{}, err
	}
	if err := git.ResetSoft(ctx, req.Directory, before, req.Parent); err != nil {
		return revisions.Record{}, err
	}
	head, err := git.CommitPublicationIndex(ctx, req.Directory, req.Branch, req.Message)
	if err != nil {
		return revisions.Record{}, fmt.Errorf("publication packaging interrupted; use task run for restore-or-manual-repair recovery: %w", err)
	}
	result, err := revisions.InspectCheckoutAt(ctx, git, req.Directory, req.Branch, head)
	if err != nil {
		return revisions.Record{}, fmt.Errorf("inspect publication checkout: %w", err)
	}
	if err := verifyPublicParent(ctx, git, req, result.Commit); err != nil {
		return revisions.Record{}, err
	}
	if err := revisions.Retain(ctx, git, req.Directory, publicCheckpointNamespace(req)+"/"+result.Commit, result.Commit); err != nil {
		return revisions.Record{}, err
	}
	return result, nil
}

// InspectPublicationCheckout verifies the actual clean task checkout without
// requiring historical private objects or retention refs to remain available.
func InspectPublicationCheckout(ctx context.Context, git revisions.Reader, dir, branch string) (revisions.Record, error) {
	rev, err := revisions.InspectCheckout(ctx, git, dir, branch)
	if err != nil {
		return revisions.Record{}, fmt.Errorf("inspect publication checkout: %w", err)
	}
	return rev, nil
}

func verifyPublicParent(ctx context.Context, git Git, req PublicCommitRequest, commit string) error {
	parents, err := git.CommitParents(ctx, req.Directory, commit)
	if err != nil {
		return err
	}
	if len(parents) != 1 || parents[0] != req.Parent {
		return errors.New("public commit must have the recorded task baseline as its sole parent")
	}
	return nil
}

// PublicBranchPush describes what PushPublicCommit independently observed on origin.
type PublicBranchPush uint8

const (
	// PublicBranchUnverified means PushPublicCommit did not independently verify
	// the expected commit on origin.
	PublicBranchUnverified PublicBranchPush = iota
	// PublicBranchConfirmed means origin already matched the expected commit
	// before any push was attempted.
	PublicBranchConfirmed
	// PublicBranchPushed means this call pushed the branch and independently
	// verified the expected commit on origin.
	PublicBranchPushed
)

// PushPublicCommit delivers only the durably recorded initial public commit.
// A lease permits creation of an absent ref, never replacement of remote work.
// When remote identity is verified before upstream tracking fails, it returns
// PublicBranchPushed or PublicBranchConfirmed alongside the tracking error.
func PushPublicCommit(ctx context.Context, git Git, req PublicCommitRequest, public revisions.Record) (PublicBranchPush, error) {
	current, err := InspectPublicationCheckout(ctx, git, req.Directory, req.Branch)
	if err != nil {
		return PublicBranchUnverified, err
	}
	if current.Commit != public.Commit || current.Tree != public.Tree {
		return PublicBranchUnverified, errors.New("public checkout differs from the recorded authorized publication")
	}
	if err := verifyPublicParent(ctx, git, req, public.Commit); err != nil {
		return PublicBranchUnverified, err
	}
	remote, err := git.ObservePublicHead(ctx, req.Directory, req.Branch)
	if err != nil {
		return PublicBranchUnverified, err
	}
	if remote == public.Commit {
		return PublicBranchConfirmed, git.TrackPublicBranch(ctx, req.Directory, req.Branch, public.Commit)
	}
	if remote != "" {
		return PublicBranchUnverified, errors.New("unexpected public head; reconcile before publication")
	}
	if err := git.PushNewPublicBranch(ctx, req.Directory, req.Branch, public.Commit); err != nil {
		return PublicBranchUnverified, err
	}
	remote, err = git.ObservePublicHead(ctx, req.Directory, req.Branch)
	if err != nil {
		return PublicBranchUnverified, err
	}
	if remote != public.Commit {
		return PublicBranchUnverified, errors.New("public head changed before upstream setup; reconcile before publication")
	}
	return PublicBranchPushed, git.TrackPublicBranch(ctx, req.Directory, req.Branch, public.Commit)
}

// publicCheckpointNamespace retains live output independently of private history.
func publicCheckpointNamespace(req PublicCommitRequest) string {
	return strings.Replace(req.Ref, "/revisions/", "/publications/", 1) + "/prepared"
}

// PublicationInputRequest selects existing committed output, never stages or
// commits files. Accepted permits only the existing direct-merge recovery checkout.
type PublicationInputRequest struct {
	Directory, Branch, Destination, Ref string
	DeliveryRef, AcceptedDestination    string
	Reviewed                            revisions.Record
	Accepted                            *revisions.Record
}

// PublicationInputObservation keeps native input and comparison separate from
// review approval. A rewritten commit has no implied agent producer.
type PublicationInputObservation struct {
	Recovering   bool
	Revision     revisions.Record
	Relationship string
	Changes      string
}

// ObservePublicationInput retains the clean owned task-branch HEAD and describes
// its relationship and patch to the reviewed commit, without changing the checkout.
func ObservePublicationInput(ctx context.Context, git InputGit, req PublicationInputRequest) (PublicationInputObservation, error) {
	if !strings.HasPrefix(req.Ref, "refs/orpheus/") {
		return PublicationInputObservation{}, fmt.Errorf("publication input requires an owned retention namespace")
	}
	if err := revisions.VerifyRetainedRevision(ctx, git, req.Directory, req.Reviewed); err != nil {
		return PublicationInputObservation{}, err
	}
	head, err := git.CheckoutIdentity(ctx, req.Directory)
	if err != nil {
		return PublicationInputObservation{}, err
	}
	input, err := selectPublicationHead(ctx, git, req, head)
	if err != nil {
		return PublicationInputObservation{}, err
	}
	recovering := false
	if req.Accepted != nil && req.DeliveryRef != "" {
		commit, err := git.DirectRef(ctx, req.Directory, req.DeliveryRef)
		if err != nil {
			return PublicationInputObservation{}, err
		}
		if commit != "" {
			result := revisions.Record{Commit: commit, Tree: req.Accepted.Tree}
			if err := VerifyDirectIntegration(ctx, git, req.Directory, req.AcceptedDestination, *req.Accepted, result); err != nil {
				return PublicationInputObservation{}, err
			}
			recovering = true
		}
	}
	relationship := "reviewed"
	var changes string
	if input.Commit != req.Reviewed.Commit {
		relationship, err = publicationRelationship(ctx, git, req.Directory, req.Reviewed.Commit, input.Commit)
		if err != nil {
			return PublicationInputObservation{}, err
		}
		changes, err = git.PublicationDiff(ctx, req.Directory, req.Reviewed.Commit, input.Commit)
		if err != nil {
			return PublicationInputObservation{}, err
		}
		if changes == "" {
			changes = "No tree differences; commit identity changed."
		}
	}
	return PublicationInputObservation{Recovering: recovering, Revision: input, Relationship: relationship, Changes: changes}, nil
}

func selectPublicationHead(ctx context.Context, git InputGit, req PublicationInputRequest, head gitmeta.CheckoutIdentity) (revisions.Record, error) {
	root, err := git.WorktreeRoot(ctx, req.Directory)
	if err != nil {
		return revisions.Record{}, err
	}
	if root != req.Directory {
		return revisions.Record{}, fmt.Errorf("publication requires exact recorded worktree root %q, got %q", req.Directory, root)
	}
	if err := revisions.CheckCheckout(ctx, git, req.Directory, head); err != nil {
		return revisions.Record{}, err
	}
	if head.Ref != "refs/heads/"+req.Branch {
		// A repo-root integration can have checked out the destination before a
		// disconnected push. Its delivery adapter still verifies the exact result and
		// clean destination before any retry; it may not select different input.
		if req.Accepted != nil && head.Ref == "refs/heads/"+req.Destination {
			branch, err := git.DirectRef(ctx, req.Directory, "refs/heads/"+req.Branch)
			if err == nil && branch == req.Accepted.Commit {
				return *req.Accepted, revisions.VerifyRetainedRevision(ctx, git, req.Directory, *req.Accepted)
			}
		}
		return revisions.Record{}, fmt.Errorf("publication requires HEAD attached to owned task branch %q", req.Branch)
	}
	tree, err := git.CommitTree(ctx, req.Directory, head.Commit)
	if err != nil {
		return revisions.Record{}, err
	}
	input := revisions.Record{Commit: head.Commit, Tree: tree, RetainedRef: req.Ref + "/" + head.Commit}
	if head.Commit == req.Reviewed.Commit {
		input.RetainedRef = req.Reviewed.RetainedRef
	} else if err := revisions.Retain(ctx, git, req.Directory, input.RetainedRef, head.Commit); err != nil {
		return revisions.Record{}, err
	}
	return input, revisions.VerifyRetainedRevision(ctx, git, req.Directory, input)
}

func publicationRelationship(ctx context.Context, git InputGit, dir, reviewed, input string) (string, error) {
	base, err := git.MergeBase(ctx, dir, reviewed, input)
	if err != nil {
		return "", err
	}
	relation := revisions.CompareHistory(base, reviewed, input)
	switch relation {
	case revisions.Advanced:
		return "additional commits after review", nil
	case revisions.Earlier:
		return "earlier commit than reviewed output", nil
	default:
		return string(relation), nil
	}
}

// PublishedRevision observes the actual origin branch. Its tree is read from the
// named native object; unavailable objects fail instead of substituting HEAD.
func PublishedRevision(ctx context.Context, git PublishedGit, dir, branch string) (revisions.Record, error) {
	commit, err := git.ObserveRemoteBranch(ctx, dir, branch)
	if err != nil {
		return revisions.Record{}, err
	}
	tree, err := git.CommitTree(ctx, dir, commit)
	if err != nil {
		return revisions.Record{}, err
	}
	return revisions.Record{Commit: commit, Tree: tree}, nil
}

func VerifyDirectIntegration(ctx context.Context, git IntegrationReader, dir, destination string, source, result revisions.Record) error {
	if !gitmeta.ValidObjectID(source.Commit) || !gitmeta.ValidObjectID(source.Tree) || !gitmeta.ValidObjectID(destination) {
		return errors.New("integration requires exact synchronized commit, tree, and destination checkpoint")
	}
	if result.Commit != source.Commit || result.Tree != source.Tree {
		return errors.New("integration result differs from the synchronized task commit or tree")
	}
	tree, err := git.CommitTree(ctx, dir, source.Commit)
	if err != nil {
		return err
	}
	if tree != source.Tree {
		return errors.New("integration tree differs from the synchronized task tree")
	}
	contains, err := git.Contains(ctx, dir, source.Commit, destination)
	if err != nil {
		return err
	}
	if !contains {
		return errors.New("synchronized task commit does not contain the recorded destination; reconcile synchronization before delivery")
	}
	return nil
}
