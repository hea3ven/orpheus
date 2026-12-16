package revision

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

type Changes interface {
	HasWorkingTreeChanges(context.Context, string) (bool, error)
}

type Checkout interface {
	Changes
	CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error)
}

type Objects interface {
	DirectRef(context.Context, string, string) (string, error)
	CommitTree(context.Context, string, string) (string, error)
}

type Refs interface {
	DirectRef(context.Context, string, string) (string, error)
	CreateRef(context.Context, string, string, string) error
}

type Reader interface {
	Checkout
	Objects
	WorktreeRoot(context.Context, string) (string, error)
}

// Record names committed output and the owned ref that keeps it reachable.
// Reused records that capture selected its exact unchanged input, not a new commit.
type Record struct {
	Commit      string
	Tree        string
	RetainedRef string
	Reused      bool
}

// ErrCheckoutIdentityMismatch means Git reported a HEAD commit or attachment other than the expected one.
var ErrCheckoutIdentityMismatch = errors.New("checkout identity mismatch")

// CheckCheckout checks supplied commit/branch expectations and ordinary Git
// status. Empty identity fields impose no expectation. Ignored files and Git's
// configured index, mode and content-conversion behavior remain Git's concern.
// This observation never stages, commits, or discards checkout changes.
func CheckCheckout(ctx context.Context, git Checkout, dir string, expected gitmeta.CheckoutIdentity) error {
	if expected.Commit != "" || expected.Ref != "" {
		head, err := git.CheckoutIdentity(ctx, dir)
		if err != nil {
			return err
		}
		if (expected.Commit != "" && head.Commit != expected.Commit) || (expected.Ref != "" && head.Ref != expected.Ref) {
			return fmt.Errorf("%w: checkout requires HEAD %s at %q, got %s at %q", ErrCheckoutIdentityMismatch, expected.Commit, expected.Ref, head.Commit, head.Ref)
		}
	}
	return checkWorkingTreeClean(ctx, git, dir)
}

func checkWorkingTreeClean(ctx context.Context, git Changes, dir string) error {
	dirty, err := git.HasWorkingTreeChanges(ctx, dir)
	if err != nil {
		return err
	}
	if dirty {
		return fmt.Errorf("checkout %q has uncommitted changes; staged, unstaged and non-ignored untracked output must be settled before continuing", dir)
	}
	return nil
}

// VerifyRevision admits a recorded revision using the shared checkout contract.
// Commit/tree existence and retention are checked separately from cleanliness.
func VerifyRevision(ctx context.Context, git Reader, dir string, expected gitmeta.CheckoutIdentity, revision Record) error {
	if !gitmeta.ValidObjectID(expected.Commit) || revision.Commit != expected.Commit {
		return fmt.Errorf("review requires an identified, retained revision")
	}
	if err := VerifyRetainedRevision(ctx, git, dir, revision); err != nil {
		return err
	}
	root, err := git.WorktreeRoot(ctx, dir)
	if err != nil {
		return err
	}
	if root != dir {
		return fmt.Errorf("review requires the recorded worktree root, got %q", root)
	}
	return CheckCheckout(ctx, git, dir, expected)
}

// VerifyRetainedRevision verifies native commit/tree identity and its owned ref
// without requiring HEAD or the checkout to represent that historical revision.
// It does not establish a safe review checkout or authorize any external effect.
func VerifyRetainedRevision(ctx context.Context, git Objects, dir string, revision Record) error {
	if !gitmeta.ValidObjectID(revision.Commit) || !gitmeta.ValidObjectID(revision.Tree) || !strings.HasPrefix(revision.RetainedRef, "refs/orpheus/") {
		return fmt.Errorf("revision requires native commit/tree identity and an owned retention ref")
	}
	retained, err := git.DirectRef(ctx, dir, revision.RetainedRef)
	if err != nil {
		return err
	}
	if retained != revision.Commit {
		return fmt.Errorf("revision retention ref no longer identifies the recorded commit")
	}
	tree, err := git.CommitTree(ctx, dir, revision.Commit)
	if err != nil {
		return err
	}
	if tree != revision.Tree {
		return fmt.Errorf("revision tree differs from the recorded commit tree")
	}
	return nil
}

func Retain(ctx context.Context, git Refs, dir, ref, commit string) error {
	existing, err := git.DirectRef(ctx, dir, ref)
	if err != nil {
		return err
	}
	if existing == commit {
		return nil
	}
	if existing != "" {
		return fmt.Errorf("owned revision ref %q already retains different output", ref)
	}
	return git.CreateRef(ctx, dir, ref, commit)
}

func InspectCheckout(ctx context.Context, git Reader, dir, branch string) (Record, error) {
	head, err := git.CheckoutIdentity(ctx, dir)
	if err != nil {
		return Record{}, err
	}
	return InspectCheckoutAt(ctx, git, dir, branch, head)
}

// InspectCheckoutAt checks an observed head against the owned root, branch
// and clean checkout, including the final identity check after reading the tree.
func InspectCheckoutAt(ctx context.Context, git Reader, dir, branch string, head gitmeta.CheckoutIdentity) (Record, error) {
	root, err := git.WorktreeRoot(ctx, dir)
	if err != nil {
		return Record{}, err
	}
	if root != dir {
		return Record{}, errors.New("requires exact owned worktree root")
	}
	if head.Ref != "refs/heads/"+branch {
		return Record{}, errors.New("requires HEAD on the owned task branch")
	}
	tree, err := git.CommitTree(ctx, dir, head.Commit)
	if err != nil {
		return Record{}, err
	}
	if err := CheckCheckout(ctx, git, dir, head); err != nil {
		return Record{}, err
	}
	return Record{Commit: head.Commit, Tree: tree}, nil
}

func RequireClean(ctx context.Context, commands Changes, repoRoot, usage string) error {
	if err := checkWorkingTreeClean(ctx, commands, repoRoot); err != nil {
		return fmt.Errorf("cannot use checkout for %s: %w", usage, err)
	}
	return nil
}

type History string

const (
	Advanced         History = "advanced"
	Earlier          History = "earlier"
	historyRewritten History = "amended or rewritten history"
	historyUnrelated History = "unrelated history"
)

func CompareHistory(base, recorded, selected string) History {
	switch base {
	case "":
		return historyUnrelated
	case recorded:
		return Advanced
	case selected:
		return Earlier
	default:
		return historyRewritten
	}
}
