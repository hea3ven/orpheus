//go:build workflow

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
	nextStatusError            error
	restoreError               error
	operationErr               error
	commitHookErr              error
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

func (f *taskWorkflowFixture) wireWorktreeReview(git *memoryWorktreeRepo) {
	d := &f.options.Dependencies

	d.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, _ *slog.Logger, _ ...slog.Attr) (review.CandidateCheck, error) {
		return review.CaptureCommittedCandidate(ctx, git, dir, candidate)
	}
	d.ReviewEffects.RestoreCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate) error {
		return review.RestoreCommittedCandidate(ctx, git, dir, candidate)
	}
}

func (f *taskWorkflowFixture) implementerEditsAndHandsOff(repo *memoryWorktreeRepo, edit func(*memoryWorktree)) {
	f.t.Helper()
	f.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})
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
	if err := w.nextStatusError; err != nil {
		w.nextStatusError = nil
		return false, err
	}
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
func (w *memoryWorktree) CheckNoOperation(context.Context, string) error     { return w.operationErr }

func (w *memoryWorktree) StageAll(context.Context, string) error {
	w.stageWorkingFiles()
	return nil
}

func (w *memoryWorktree) IndexTree(context.Context, string) (string, error) {
	return memoryTreeID(w.index), nil
}

func (w *memoryWorktree) CommitIndex(ctx context.Context, dir string, _ gitmeta.CheckoutIdentity, message, action string) (string, error) {
	if w.commitHookErr != nil {
		return "", w.commitHookErr
	}
	if maps.Equal(w.index, w.commits[w.head].files) {
		return "", errors.New("nothing staged to commit")
	}
	commitErr := w.commitIndex(message, action)
	head, err := w.CheckoutIdentity(ctx, dir)
	return head.Commit, errors.Join(commitErr, err)
}

func (w *memoryWorktree) commitIndex(message, action string) error {
	commit := memoryObjectID(w.head + memoryTreeID(w.index) + message)
	w.commits[commit] = memoryCommit{files: maps.Clone(w.index), parent: w.head, message: message}
	w.head, w.reflog = commit, gitmeta.ReflogEntry{Commit: commit, Action: action}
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
		var changes []string
		for name := range w.files {
			if _, tracked := w.index[name]; !tracked {
				changes = append(changes, "?? "+name)
			} else if _, exists := w.commits[w.head].files[name]; !exists {
				changes = append(changes, "A  "+name)
			}
		}
		if len(changes) == 0 {
			return "worktree has changes\n", err
		}
		slices.Sort(changes)
		return strings.Join(changes, "\n") + "\n", err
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

func (r *memoryWorktreeRepo) CreateRef(ctx context.Context, dir, ref, commit string) error {
	w, err := r.checkout(dir)
	if err != nil {
		return err
	}
	return w.CreateRef(ctx, dir, ref, commit)
}

func (r *memoryWorktreeRepo) IndexTree(ctx context.Context, dir string) (string, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return "", err
	}
	return w.IndexTree(ctx, dir)
}

func (r *memoryWorktreeRepo) CommitIndex(ctx context.Context, dir string, input gitmeta.CheckoutIdentity, message, reflogAction string) (string, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return "", err
	}
	return w.CommitIndex(ctx, dir, input, message, reflogAction)
}

func (r *memoryWorktreeRepo) CommitParents(ctx context.Context, dir, commit string) ([]string, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return nil, err
	}
	return w.CommitParents(ctx, dir, commit)
}

func (r *memoryWorktreeRepo) LatestReflogEntry(ctx context.Context, dir, ref string) (gitmeta.ReflogEntry, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return gitmeta.ReflogEntry{}, err
	}
	return w.LatestReflogEntry(ctx, dir, ref)
}

func (r *memoryWorktreeRepo) MergeBase(ctx context.Context, dir, left, right string) (string, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return "", err
	}
	return w.MergeBase(ctx, dir, left, right)
}

func (r *memoryWorktreeRepo) CommitSummaries(ctx context.Context, dir, from, to string) ([]string, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return nil, err
	}
	return w.CommitSummaries(ctx, dir, from, to)
}

func (r *memoryWorktreeRepo) DirectRef(ctx context.Context, dir, ref string) (string, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return "", err
	}
	return w.DirectRef(ctx, dir, ref)
}

func (r *memoryWorktreeRepo) CheckNoOperation(ctx context.Context, dir string) error {
	w, err := r.checkout(dir)
	if err != nil {
		return err
	}
	return w.CheckNoOperation(ctx, dir)
}

func (r *memoryWorktreeRepo) CommitTree(ctx context.Context, dir, commit string) (string, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return "", err
	}
	return w.CommitTree(ctx, dir, commit)
}

func (r *memoryWorktreeRepo) StageAll(ctx context.Context, dir string) error {
	w, err := r.checkout(dir)
	if err != nil {
		return err
	}
	return w.StageAll(ctx, dir)
}

func (r *memoryWorktreeRepo) CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error) {
	w, err := r.checkout(dir)
	if err != nil {
		return gitmeta.CheckoutIdentity{}, err
	}
	return w.CheckoutIdentity(ctx, dir)
}

func (g *memoryWorktreeRepo) CommitSubject(_ context.Context, dir, commit string) (string, error) {
	w, err := g.checkout(dir)
	if err != nil {
		return "", err
	}
	item, ok := w.commits[commit]
	if !ok {
		return "", fmt.Errorf("unknown commit %q", commit)
	}
	subject, _, _ := strings.Cut(item.message, "\n")
	return subject, nil
}
func (g *memoryWorktreeRepo) DiffFiles(_ context.Context, dir, from, to string) ([]gitmeta.DiffFile, error) {
	checkout, err := g.checkout(dir)
	if err != nil {
		return nil, err
	}
	base, tip := checkout.filesAt(from), checkout.filesAt(to)
	paths := make(map[string]string, len(base)+len(tip))
	maps.Copy(paths, base)
	maps.Copy(paths, tip)
	var changed []gitmeta.DiffFile
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		before, existed := base[path]
		after, exists := tip[path]
		if before != after || existed != exists {
			changed = append(changed, gitmeta.DiffFile{Path: path})
		}
	}
	return changed, nil
}
