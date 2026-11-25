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
	afterCommit                func()
}

type memoryCommit struct {
	files           map[string]string
	parent, message string
}

func (f *taskWorkflowFixture) withMemoryWorktree(taskID string, files map[string]string) *memoryWorktree {
	f.t.Helper()
	branch, dir := f.expectedTarget(taskID)
	initial := memoryObjectID("initial commit")
	checkout := &memoryWorktree{
		dir: dir, branch: branch, initial: initial, head: initial,
		files: maps.Clone(files), index: maps.Clone(files),
		commits: map[string]memoryCommit{initial: {files: maps.Clone(files)}}, refs: make(map[string]string),
	}
	git := worktreeFixtureGit{checkout: checkout, RevisionOperations: gitmeta.NewRevisionOperations(checkout)}
	d := &f.options.Dependencies
	d.DispatchGit, d.OutputGit, d.AgentGit, d.ReviewCandidateGit = git, git, git, git
	d.ReviewPipeline = review.RunPipeline
	d.ReviewStatus = checkout.shortStatus
	d.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, _ *slog.Logger, _ ...slog.Attr) (review.CandidateCheck, error) {
		if err := git.VerifyRevision(ctx, dir, candidate.Identity, candidate.Revision); err != nil {
			return nil, err
		}
		return func() error { return git.CheckCheckout(ctx, dir, candidate.Identity) }, nil
	}
	return checkout
}

func (f *taskWorkflowFixture) implementerEditsAndHandsOff(checkout *memoryWorktree, edit func()) {
	f.t.Helper()
	f.configureImplementer("recorder", agent.Profile{Command: "unused-agent", Interactive: true})
	completion := aCompletion()
	f.agent.outcomes = []semanticAgentOutcome{{completion: &completion, editWorktree: func(dir string) error {
		if dir != checkout.dir {
			return fmt.Errorf("implementer launched in %q, expected %q", dir, checkout.dir)
		}
		edit()
		return nil
	}}}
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
	commit := memoryObjectID(w.head + memoryTreeID(w.index) + message)
	w.commits[commit] = memoryCommit{files: maps.Clone(w.index), parent: w.head, message: message}
	subject, _, _ := strings.Cut(message, "\n")
	w.head, w.reflog = commit, gitmeta.ReflogEntry{Commit: commit, Message: action + ": " + subject}
	if w.afterCommit != nil {
		w.afterCommit()
	}
	return nil
}

func (w *memoryWorktree) CommitParents(_ context.Context, _ string, commit string) ([]string, error) {
	return []string{w.commits[commit].parent}, nil
}

func (w *memoryWorktree) LatestReflogEntry(context.Context, string, string) (gitmeta.ReflogEntry, error) {
	return w.reflog, nil
}

func (*memoryWorktree) MergeBase(context.Context, string, string, string) (string, error) {
	return "", errors.New("the fixture does not model comparison with another review tip")
}

func (*memoryWorktree) CommitSummaries(context.Context, string, string, string) ([]string, error) {
	return nil, errors.New("the fixture does not model review history summaries")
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

// worktreeFixtureGit supplies only the surrounding checkout and presentation
// boundaries. Baseline, capture, and review admission use RevisionOperations.
type worktreeFixtureGit struct {
	checkout *memoryWorktree
	gitmeta.RevisionOperations
}

func (g worktreeFixtureGit) SetupTaskWorktree(_ context.Context, _ gitmeta.TaskWorktreeOptions) (gitmeta.TaskWorktreeSetupResult, error) {
	return gitmeta.TaskWorktreeSetupResult{Branch: g.checkout.branch, WorktreePath: g.checkout.dir, Lifecycle: gitmeta.TaskWorktreeLifecycleCreated}, nil
}

func (worktreeFixtureGit) SetupRepoRootTaskBranch(context.Context, gitmeta.TaskWorktreeOptions) (gitmeta.TaskWorktreeSetupResult, error) {
	return gitmeta.TaskWorktreeSetupResult{}, errors.New("expected a dedicated worktree")
}

func (g worktreeFixtureGit) CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error) {
	return g.checkout.CheckoutIdentity(ctx, dir)
}

func (g worktreeFixtureGit) CurrentBranch(ctx context.Context, dir string) (string, error) {
	_, err := g.checkout.WorktreeRoot(ctx, dir)
	return g.checkout.branch, err
}

func (g worktreeFixtureGit) ObserveDestination(_ context.Context, _ string, branch string) (work.Destination, error) {
	return work.Destination{Remote: "origin", Branch: branch, Commit: g.checkout.initial}, nil
}

func (g worktreeFixtureGit) DiffStat(_ context.Context, _ string, from, to string) (string, error) {
	base, tip := g.checkout.filesAt(from), g.checkout.filesAt(to)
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
