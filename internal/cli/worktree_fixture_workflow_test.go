//go:build integration

package cli_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// memoryWorktree models regular files in one checkout, its index, and immutable
// commit snapshots. It does not decide when Orpheus may capture or review work.
type memoryWorktree struct {
	dir, branch, initial, head string
	files, index               map[string]string
	commits                    map[string]memoryCommit
	refs                       map[string]string
	reflog                     gitmeta.ReflogEntry
	afterCommit                func(*memoryWorktree) error
	nextIdentityError          error
	restoreError               error
}

type memoryCommit struct {
	files           map[string]string
	parent, message string
}

func newMemoryWorktree(dir, branch, initial string, commits map[string]memoryCommit, refs map[string]string) *memoryWorktree {
	files := commits[initial].files
	return &memoryWorktree{
		dir: dir, branch: branch, initial: initial, head: initial,
		files: maps.Clone(files), index: maps.Clone(files), commits: commits, refs: refs,
	}
}

func (f *taskWorkflowFixture) wireWorktreeReview(git worktreeFixtureGit) {
	d := &f.options.Dependencies
	d.ReviewStatus = git.repo.shortStatus
	d.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, _ *slog.Logger, _ ...slog.Attr) (review.CandidateCheck, error) {
		return review.CaptureCommittedCandidateWithGit(ctx, dir, candidate.Identity, candidate.Revision, git)
	}
	d.ReviewEffects.RestoreCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate) error {
		return review.RestoreCommittedCandidateWithGit(ctx, dir, candidate, git)
	}
}

func (f *taskWorkflowFixture) implementerEditsAndHandsOff(repo *memoryWorktreeRepo, edit func(*memoryWorktree)) {
	f.t.Helper()
	f.configureImplementer("recorder", agent.Profile{Command: "unused-agent", Interactive: true})
	completion := aCompletion()
	f.agent.outcomes = []semanticAgentOutcome{{completion: &completion, editWorktree: editFixtureCheckout(repo, edit)}}
}

func editFixtureCheckout(repo *memoryWorktreeRepo, edit func(*memoryWorktree)) func(string) error {
	return func(dir string) error {
		checkout, err := repo.checkout(dir)
		if err != nil {
			return err
		}
		edit(checkout)
		return nil
	}
}

func (w *memoryWorktree) write(path, content string) {
	if w.files == nil {
		w.files = make(map[string]string)
	}
	w.files[path] = content
}

func (w *memoryWorktree) remove(path string) { delete(w.files, path) }

func (w *memoryWorktree) stageWorkingFiles() { w.index = maps.Clone(w.files) }
func (w *memoryWorktree) filesAt(commit string) map[string]string {
	return maps.Clone(w.commits[commit].files)
}

func (w *memoryWorktree) WorktreeRoot(_ context.Context, dir string) (string, error) {
	if dir != w.dir {
		return "", fmt.Errorf("no fixture worktree at %q", dir)
	}
	return dir, nil
}

func (w *memoryWorktree) CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error) {
	if err := w.nextIdentityError; err != nil {
		w.nextIdentityError = nil
		return gitmeta.CheckoutIdentity{}, err
	}
	_, err := w.WorktreeRoot(ctx, dir)
	return gitmeta.CheckoutIdentity{Commit: w.head, Ref: "refs/heads/" + w.branch}, err
}

func (w *memoryWorktree) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return !maps.Equal(w.files, w.index) || !maps.Equal(w.index, w.commits[w.head].files), nil
}

func (w *memoryWorktree) DirectRef(_ context.Context, _ string, ref string) (string, error) {
	return w.refs[ref], nil
}

func (w *memoryWorktree) CreateRef(_ context.Context, _ string, ref, commit string) error {
	if _, exists := w.refs[ref]; exists {
		return fmt.Errorf("ref %q already exists", ref)
	}
	w.refs[ref] = commit
	return nil
}

func (w *memoryWorktree) CommitTree(_ context.Context, _ string, commit string) (string, error) {
	snapshot, ok := w.commits[commit]
	if !ok {
		return "", fmt.Errorf("unknown commit %q", commit)
	}
	return memoryTreeID(snapshot.files), nil
}

func (*memoryWorktree) CheckRefFormat(context.Context, string, string) error { return nil }
func (*memoryWorktree) CheckNoOperation(context.Context, string) error       { return nil }

func (w *memoryWorktree) StageAll(context.Context, string) error {
	w.stageWorkingFiles()
	return nil
}

func (w *memoryWorktree) IndexTree(context.Context, string) (string, error) {
	return memoryTreeID(w.index), nil
}

func (w *memoryWorktree) CommitIndex(_ context.Context, _, message, action string) error {
	if maps.Equal(w.index, w.commits[w.head].files) {
		return errors.New("nothing staged to commit")
	}
	return w.commitIndex(message, action)
}

func (w *memoryWorktree) commitIndex(message, action string) error {
	commit := memoryObjectID(w.head + memoryTreeID(w.index) + message)
	w.commits[commit] = memoryCommit{files: maps.Clone(w.index), parent: w.head, message: message}
	subject, _, _ := strings.Cut(message, "\n")
	w.head, w.reflog = commit, gitmeta.ReflogEntry{Commit: commit, Message: action + ": " + subject}
	w.refs["refs/heads/"+w.branch] = commit
	return w.afterCommit(w)
}

func (w *memoryWorktree) CommitParents(_ context.Context, _ string, commit string) ([]string, error) {
	return []string{w.commits[commit].parent}, nil
}

func (w *memoryWorktree) LatestReflogEntry(context.Context, string, string) (gitmeta.ReflogEntry, error) {
	return w.reflog, nil
}

func (w *memoryWorktree) shortStatus(ctx context.Context, dir string) (string, error) {
	dirty, err := w.HasWorkingTreeChanges(ctx, dir)
	if dirty {
		return "worktree has changes\n", err
	}
	return "", err
}

func memoryTreeID(files map[string]string) string {
	var entries []byte
	for _, path := range slices.Sorted(maps.Keys(files)) {
		entries = binary.AppendUvarint(entries, uint64(len(path)))
		entries = append(entries, path...)
		contents := files[path]
		entries = binary.AppendUvarint(entries, uint64(len(contents)))
		entries = append(entries, contents...)
	}
	return memoryObjectID(string(entries))
}

func memoryObjectID(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

// worktreeFixtureGit resolves the checkout by directory and runs the real revision operations.
type worktreeFixtureGit struct{ repo *memoryWorktreeRepo }

func (g worktreeFixtureGit) revisionsAt(dir string) (gitmeta.RevisionOperations, error) {
	checkout, err := g.repo.checkout(dir)
	if err != nil {
		return gitmeta.RevisionOperations{}, err
	}
	return gitmeta.NewRevisionOperations(checkout), nil
}

func (g worktreeFixtureGit) HasPreparedTaskCheckout(ctx context.Context, probe gitmeta.PreparedCheckoutProbe) (bool, error) {
	return gitmeta.HasPreparedTaskCheckoutWithCommands(ctx, probe, g.repo)
}

func (g worktreeFixtureGit) SetupTaskWorktree(ctx context.Context, opts gitmeta.TaskWorktreeOptions) (gitmeta.TaskWorktreeSetupResult, error) {
	return gitmeta.SetupTaskWorktreeWithCommands(ctx, opts, g.repo)
}

func (g worktreeFixtureGit) SetupRepoRootTaskBranch(ctx context.Context, opts gitmeta.TaskWorktreeOptions) (gitmeta.TaskWorktreeSetupResult, error) {
	return gitmeta.SetupRepoRootTaskBranchWithCommands(ctx, opts, g.repo)
}

func (g worktreeFixtureGit) PrepareBaseline(ctx context.Context, dir, branch, ref string, recorded *gitmeta.Revision) (gitmeta.Revision, error) {
	git, err := g.revisionsAt(dir)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	return git.PrepareBaseline(ctx, dir, branch, ref, recorded)
}

func (g worktreeFixtureGit) CaptureRevision(ctx context.Context, opts gitmeta.RevisionCapture) (gitmeta.Revision, error) {
	git, err := g.revisionsAt(opts.Directory)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	return git.CaptureRevision(ctx, opts)
}

func (g worktreeFixtureGit) VerifyRetainedRevision(ctx context.Context, dir string, revision gitmeta.Revision) error {
	git, err := g.revisionsAt(dir)
	if err != nil {
		return err
	}
	return git.VerifyRetainedRevision(ctx, dir, revision)
}

func (g worktreeFixtureGit) VerifyRevision(ctx context.Context, dir string, identity gitmeta.CheckoutIdentity, revision gitmeta.Revision) error {
	git, err := g.revisionsAt(dir)
	if err != nil {
		return err
	}
	return git.VerifyRevision(ctx, dir, identity, revision)
}

func (g worktreeFixtureGit) CheckCheckout(ctx context.Context, dir string, identity gitmeta.CheckoutIdentity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	git, err := g.revisionsAt(dir)
	if err != nil {
		return err
	}
	return git.CheckCheckout(ctx, dir, identity)
}

func (g worktreeFixtureGit) SelectReviewRevision(ctx context.Context, req gitmeta.ReviewRevisionRequest) (gitmeta.ReviewRevisionSelection, error) {
	git, err := g.revisionsAt(req.Directory)
	if err != nil {
		return gitmeta.ReviewRevisionSelection{}, err
	}
	return git.SelectReviewRevision(ctx, req)
}

func (g worktreeFixtureGit) CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error) {
	checkout, err := g.repo.checkout(dir)
	if err != nil {
		return gitmeta.CheckoutIdentity{}, err
	}
	return checkout.CheckoutIdentity(ctx, dir)
}

func (g worktreeFixtureGit) CurrentBranch(_ context.Context, dir string) (string, error) {
	checkout, err := g.repo.checkout(dir)
	if err != nil {
		return "", err
	}
	return checkout.branch, nil
}

func (g worktreeFixtureGit) ObserveDestination(ctx context.Context, dir, branch string) (work.Destination, error) {
	return g.repo.observeDestination(ctx, dir, branch)
}

func (g worktreeFixtureGit) DiffStat(_ context.Context, dir, from, to string) (string, error) {
	checkout, err := g.repo.checkout(dir)
	if err != nil {
		return "", err
	}
	base, tip := checkout.filesAt(from), checkout.filesAt(to)
	paths := make(map[string]string, len(base)+len(tip))
	maps.Copy(paths, base)
	maps.Copy(paths, tip)
	var changed []string
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		before, existed := base[path]
		after, exists := tip[path]
		if before != after || existed != exists {
			changed = append(changed, path)
		}
	}
	return strings.Join(changed, "\n"), nil
}
