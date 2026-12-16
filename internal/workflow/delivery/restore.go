package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// PublicationRecovery is a disclosure of the checkout that restoration discards.
// It is a normal HEAD/status/diff observation, not a reconstruction classifier.
type PublicationRecovery struct {
	Head    gitmeta.CheckoutIdentity
	Changes string
}

// InspectPublicationRecovery describes the saved target and current changes.
func InspectPublicationRecovery(ctx context.Context, git RecoveryGit, req PublicCommitRequest) (PublicationRecovery, error) {
	saved := req.Input
	if !gitmeta.ValidObjectID(saved.Commit) {
		return PublicationRecovery{}, errors.New("recovery requires recorded exact commit")
	}
	if saved.Tree != "" {
		saved.RetainedRef = req.Ref + "/input"
		if err := revisions.VerifyRetainedRevision(ctx, git, req.Directory, saved); err != nil {
			return PublicationRecovery{}, err
		}
	} else if _, err := git.RefCommit(ctx, req.Directory, saved.Commit); err != nil {
		return PublicationRecovery{}, err
	}
	root, err := git.WorktreeRoot(ctx, req.Directory)
	if err != nil {
		return PublicationRecovery{}, err
	}
	if root != req.Directory {
		return PublicationRecovery{}, errors.New("recovery requires the owned worktree root")
	}
	head, err := git.CheckoutIdentity(ctx, req.Directory)
	if err != nil {
		return PublicationRecovery{}, err
	}
	status, diff, staged, err := git.CheckoutChanges(ctx, req.Directory, saved.Commit)
	return PublicationRecovery{Head: head, Changes: fmt.Sprintf("Directory %s, target branch %s (current ref %s). Reset HEAD %s to saved input %s. Tracked changes and these untracked paths will be discarded; ignored files are kept.\n%s\nCheckout differences:\n%s\nIndex differences:\n%s", req.Directory, req.Branch, head.Ref, head.Commit, saved.Commit, status, diff, staged)}, err
}

// RestorePublicationInput runs only after explicit confirmation of this disclosure.
func RestorePublicationInput(ctx context.Context, git RecoveryGit, req PublicCommitRequest, expected PublicationRecovery) error {
	if expected.Head.Ref != "refs/heads/"+req.Branch {
		return errors.New("restoration requires the disclosed target branch to be checked out; repair manually and continue from the clean task checkout")
	}
	actual, err := InspectPublicationRecovery(ctx, git, req)
	if err != nil {
		return err
	}
	if actual != expected {
		return errors.New("recovery checkout changed; inspect and confirm restoration again")
	}
	if err := git.ResetHard(ctx, req.Directory, req.Input.Commit); err != nil {
		return err
	}
	return git.CleanFiles(ctx, req.Directory)
}

// ReleasePrivatePublicationRefs removes only exact workflow-owned namespaces.
// It never removes operator refs, prunes objects, or expires shared reflogs.
func ReleasePrivatePublicationRefs(ctx context.Context, git RefCleanup, dir string, namespaces []string) error {
	for _, prefix := range namespaces {
		parts := strings.Split(strings.TrimSuffix(prefix, "/"), "/")
		if len(parts) != 6 || parts[0] != "refs" || parts[1] != "orpheus" || (parts[2] != "revisions" && parts[2] != "publication-inputs") || parts[3] == "" || parts[4] == "" || parts[5] == "" || !strings.HasSuffix(prefix, "/") {
			return errors.New("private history cleanup requires workflow-owned namespaces")
		}
		if err := git.DeleteDirectRefs(ctx, dir, prefix); err != nil {
			return err
		}
	}
	return nil
}
