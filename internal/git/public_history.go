package git

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// PublicCommitRequest packages one authorized input in the owned task checkout.
// Ref names its temporary recovery input, not a second working history.
type PublicCommitRequest struct {
	Directory, Branch, Parent, Ref, Message string
	Input                                   Revision
}

// PublicationCommands supplies Git observations and effects below publication policy.
// Checkout and object observations are shared with revision capture.
type PublicationCommands interface {
	RevisionCommands
	ResetSoft(context.Context, string, string) error
	CommitPublicationIndex(context.Context, string, string) error
	ReadPublicHead(context.Context, string, string) (string, error)
	PushNewPublicBranch(context.Context, string, string, string) error
	TrackPublicBranch(context.Context, string, string, string) error
	PublicationDiff(context.Context, string, string, string) (string, error)
	VerifyDirectPublicationResult(context.Context, string, string, Revision, Revision) error
}

// PublicationOperations keeps packaging and push checks above native Git effects.
type PublicationOperations struct {
	RevisionOperations
	commands PublicationCommands
}

func NewPublicationOperations(commands PublicationCommands) PublicationOperations {
	return PublicationOperations{RevisionOperations: NewRevisionOperations(commands), commands: commands}
}

var localPublication = NewPublicationOperations(nativePublicationCommands{})

// RetainPublicationInput precedes durable operation intent and local rewriting.
func RetainPublicationInput(ctx context.Context, req PublicCommitRequest) error {
	return localPublication.RetainPublicationInput(ctx, req)
}

func (ops PublicationOperations) RetainPublicationInput(ctx context.Context, req PublicCommitRequest) error {
	if !strings.HasPrefix(req.Ref, "refs/orpheus/") || !validObjectID(req.Parent) || strings.TrimSpace(req.Message) == "" {
		return errors.New("publication requires owned intent, baseline and content")
	}
	if err := ops.VerifyRevision(ctx, req.Directory, CheckoutIdentity{Commit: req.Input.Commit, Ref: "refs/heads/" + req.Branch}, req.Input); err != nil {
		return err
	}
	return ops.createRef(ctx, req.Directory, req.Ref+"/input", req.Input.Commit)
}

// PackagePublicCommit performs the initial squash in place using ordinary hooks
// and signing. It never reconstructs an interrupted commit: without a durable
// result, the controller must request explicit restoration or manual repair.
func PackagePublicCommit(ctx context.Context, req PublicCommitRequest) (Revision, error) {
	return localPublication.PackagePublicCommit(ctx, req)
}

func (ops PublicationOperations) PackagePublicCommit(ctx context.Context, req PublicCommitRequest) (Revision, error) {
	saved := req.Input
	saved.RetainedRef = req.Ref + "/input"
	if err := ops.VerifyRevision(ctx, req.Directory, CheckoutIdentity{Commit: saved.Commit, Ref: "refs/heads/" + req.Branch}, saved); err != nil {
		return Revision{}, err
	}
	if err := ops.commands.CheckNoOperation(ctx, req.Directory); err != nil {
		return Revision{}, err
	}
	if err := ops.commands.ResetSoft(ctx, req.Directory, req.Parent); err != nil {
		return Revision{}, err
	}
	if err := ops.commands.CommitPublicationIndex(ctx, req.Directory, req.Message); err != nil {
		return Revision{}, fmt.Errorf("publication packaging interrupted; use task run for restore-or-manual-repair recovery: %w", err)
	}
	result, err := ops.InspectPublicationCheckout(ctx, req.Directory, req.Branch)
	if err != nil {
		return Revision{}, err
	}
	if err := ops.verifyPublicParent(ctx, req, result.Commit); err != nil {
		return Revision{}, err
	}
	if err := ops.createRef(ctx, req.Directory, publicCheckpointNamespace(req)+"/"+result.Commit, result.Commit); err != nil {
		return Revision{}, err
	}
	return result, nil
}

// InspectPublicationCheckout verifies the actual clean task checkout without
// requiring historical private objects or retention refs to remain available.
func InspectPublicationCheckout(ctx context.Context, dir, branch string) (Revision, error) {
	return localPublication.InspectPublicationCheckout(ctx, dir, branch)
}

func (ops PublicationOperations) InspectPublicationCheckout(ctx context.Context, dir, branch string) (Revision, error) {
	rev, err := ops.inspectTaskCheckout(ctx, dir, branch)
	if err != nil {
		return Revision{}, fmt.Errorf("inspect publication checkout: %w", err)
	}
	return rev, nil
}

func (ops RevisionOperations) inspectTaskCheckout(ctx context.Context, dir, branch string) (Revision, error) {
	root, err := ops.git.WorktreeRoot(ctx, dir)
	if err != nil {
		return Revision{}, err
	}
	if root != dir {
		return Revision{}, errors.New("requires exact owned worktree root")
	}
	head, err := ops.git.CheckoutIdentity(ctx, dir)
	if err != nil {
		return Revision{}, err
	}
	if head.Ref != "refs/heads/"+branch {
		return Revision{}, errors.New("requires HEAD on the owned task branch")
	}
	tree, err := ops.git.CommitTree(ctx, dir, head.Commit)
	if err != nil {
		return Revision{}, err
	}
	if err := ops.CheckCheckout(ctx, dir, head); err != nil {
		return Revision{}, err
	}
	return Revision{Commit: head.Commit, Tree: tree}, nil
}

func (ops PublicationOperations) verifyPublicParent(ctx context.Context, req PublicCommitRequest, commit string) error {
	parents, err := ops.commands.CommitParents(ctx, req.Directory, commit)
	if err != nil {
		return err
	}
	if len(parents) != 1 || parents[0] != req.Parent {
		return errors.New("public commit must have the recorded task baseline as its sole parent")
	}
	return nil
}

// ObservePublicHead distinguishes confirmed absence from transport failure.
func ObservePublicHead(ctx context.Context, dir, branch string) (string, error) {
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
	if len(fields) != 2 || !validObjectID(fields[0]) || fields[1] != "refs/heads/"+branch {
		return "", errors.New("ambiguous public branch observation")
	}
	return fields[0], nil
}

// PushPublicCommit delivers only the durably recorded initial public commit.
// A lease permits creation of an absent ref, never replacement of remote work.
func PushPublicCommit(ctx context.Context, req PublicCommitRequest, public Revision) error {
	return localPublication.PushPublicCommit(ctx, req, public)
}

func (ops PublicationOperations) PushPublicCommit(ctx context.Context, req PublicCommitRequest, public Revision) error {
	current, err := ops.InspectPublicationCheckout(ctx, req.Directory, req.Branch)
	if err != nil {
		return err
	}
	if current.Commit != public.Commit || current.Tree != public.Tree || public.Tree != req.Input.Tree {
		return errors.New("public checkout differs from the recorded authorized publication")
	}
	if err := ops.verifyPublicParent(ctx, req, public.Commit); err != nil {
		return err
	}
	remote, err := ops.commands.ReadPublicHead(ctx, req.Directory, req.Branch)
	if err != nil {
		return err
	}
	if remote == public.Commit {
		return ops.commands.TrackPublicBranch(ctx, req.Directory, req.Branch, public.Commit)
	}
	if remote != "" {
		return errors.New("unexpected public head; reconcile before publication")
	}
	if err := ops.commands.PushNewPublicBranch(ctx, req.Directory, req.Branch, public.Commit); err != nil {
		return err
	}
	remote, err = ops.commands.ReadPublicHead(ctx, req.Directory, req.Branch)
	if err != nil {
		return err
	}
	if remote != public.Commit {
		return errors.New("public head changed before upstream setup; reconcile before publication")
	}
	return ops.commands.TrackPublicBranch(ctx, req.Directory, req.Branch, public.Commit)
}

// publicCheckpointNamespace retains live output independently of private history.
func publicCheckpointNamespace(req PublicCommitRequest) string {
	return strings.Replace(req.Ref, "/revisions/", "/publications/", 1) + "/prepared"
}
