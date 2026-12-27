//go:build integration

package cli_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/stretchr/testify/require"
)

type syncWorkflowFixture struct {
	*taskWorkflowFixture
	taskID   string
	checkout *memoryWorktree
	pr       *memoryHostedPR
	syncGit  *memorySyncGit
}

func newDeliveredSyncFixture(t *testing.T, options ...string) *syncWorkflowFixture {
	t.Helper()
	base := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := base.withDeliveredPR(options...)
	return base.withSyncGit(id, checkout, pr)
}

func (base *taskWorkflowFixture) withSyncGit(id string, checkout *memoryWorktree, pr *memoryHostedPR) *syncWorkflowFixture {
	base.t.Helper()
	git := &memorySyncGit{checkout: checkout, memoryWorktreeRepo: pr.repo}
	base.options.Dependencies.SyncGit = git
	base.withWorktreeCleanup(pr.repo)
	return &syncWorkflowFixture{taskWorkflowFixture: base, taskID: id, checkout: checkout, pr: pr, syncGit: git}
}

func (f *syncWorkflowFixture) remoteHead() string { return f.pr.repo.originHeads[f.checkout.branch] }

func syncTask(id, url string) taskmodel.Task {
	item := anOpenTask(id)
	item.Status = taskmodel.StatusInProgress
	item.Metadata = taskmodel.Metadata{taskmodel.MetadataPRURL: url}
	return item
}

func (f *syncWorkflowFixture) resolvingAgent(cause error) {
	f.t.Helper()
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl-codex", SyncConflictResolver: "sync-codex"}, map[string]agent.Profile{
		"impl-codex": {Harness: "codex", Model: "gpt-5"},
		"sync-codex": {Harness: "codex", Model: "gpt-5"},
	})
	f.syncGit.behind = true
	f.syncGit.conflicts = []string{"conflict.txt"}
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
		exitWithoutCompletion: true, err: cause,
		mutateCandidate: func() {
			state, _ := f.loadFinalTask(f.taskID)
			require.NotNil(f.t, state.ActiveSyncConflict)
			require.Equal(f.t, taskstate.SyncConflictPhaseResolving, state.ActiveSyncConflict.Phase)
			require.NotNil(f.t, state.ActiveSyncConflict.Execution)
			require.NotZero(f.t, state.ActiveSyncConflict.Execution.ChildPID)
			if cause == nil {
				f.syncGit.resolved = true
			}
		},
	})
}

// This fake models branch heads and conflict effects. It does not parse commands
// or reproduce Git's merge algorithm; those belong to internal/git contracts.
type memorySyncGit struct {
	checkout *memoryWorktree
	*memoryWorktreeRepo
	pushError             error
	behind                bool
	conflicts             []string
	mergeActive, resolved bool
	mergeSource           string
	calls                 []branchsync.TaskBranchSyncOptions
	commits, rollbacks    int
	remoteError           error
	syncError             error
	commitError           error
}

func (g *memorySyncGit) Contains(_ context.Context, dir, tip, ancestor string) (bool, error) {
	branch := strings.TrimPrefix(ancestor, "refs/remotes/origin/")
	if dir != g.checkout.dir || tip != "HEAD" || g.originHeads[branch] == "" {
		return false, fmt.Errorf("unknown sync target: %s %s %s", dir, tip, ancestor)
	}
	g.calls = append(g.calls, branchsync.TaskBranchSyncOptions{RepoPath: g.root, Worktree: dir, Branch: g.checkout.branch, DefaultBranch: branch, UpdatePolicy: branchsync.TaskBranchUpdateAlways})

	if g.mergeActive {
		return false, errors.New("merge already active")
	}
	return !g.behind, nil
}

func (g *memorySyncGit) CheckMerge(context.Context, string, string) error {
	g.calls[len(g.calls)-1].UpdatePolicy = branchsync.TaskBranchUpdateConflictsOnly
	if g.syncError != nil {
		return g.syncError
	}
	if len(g.conflicts) > 0 {
		return gitmeta.ErrMergeConflict
	}
	return nil
}

func (g *memorySyncGit) Merge(_ context.Context, _, branch string, _ gitmeta.CheckoutIdentity) (string, error) {
	if len(g.conflicts) > 0 {
		g.mergeActive = true
		g.mergeSource = g.originHeads[branch]
		return "", gitmeta.ErrMergeConflict
	}
	g.behind = false
	err := g.commit(branch)
	return g.checkout.head, err
}

func (g *memorySyncGit) UnmergedFiles(context.Context, string) ([]string, error) {
	return slices.Clone(g.conflicts), nil
}

func (g *memorySyncGit) CommitResolution(_ context.Context, dir, _ string, files []string) (string, []string, error) {
	if dir != g.checkout.dir || !g.mergeActive || !slices.Equal(files, g.conflicts) {
		return "", nil, errors.New("unexpected merge or conflict paths")
	}
	if !g.resolved {
		return "", slices.Clone(g.conflicts), nil
	}
	if g.commitError != nil {
		return "", nil, g.commitError
	}
	g.mergeActive, g.behind = false, false
	err := g.commit(g.calls[len(g.calls)-1].DefaultBranch)
	return g.checkout.head, nil, err
}

func (g *memorySyncGit) PushTaskBranch(_ context.Context, dir, branch string) error {
	if dir != g.checkout.dir || branch != g.checkout.branch || g.mergeActive || g.behind {
		return errors.New("conflict merge is not committed")
	}
	return g.push()
}

func (g *memorySyncGit) ResolveRef(ctx context.Context, dir, ref string) (string, error) {
	if ref == "MERGE_HEAD" {
		if !g.mergeActive {
			return "", errors.New("no merge")
		}
		return g.mergeSource, nil
	}
	return g.RefCommit(ctx, dir, ref)
}

func (g *memorySyncGit) FastForwardFromOrigin(ctx context.Context, dir, branch string) error {
	remote := g.refs["refs/remotes/origin/"+branch]
	if remote == g.checkout.head {
		return nil
	}
	base, err := g.memoryWorktreeRepo.MergeBase(ctx, dir, g.checkout.head, remote)
	if err != nil {
		return err
	}
	switch base {
	case remote:
		return nil
	case g.checkout.head:
		return g.checkout.resetTo(branch, remote)
	default:
		return errors.New("divergent task branch")
	}
}

func (g *memorySyncGit) RemoteHead(ctx context.Context, dir, branch string) (string, error) {
	if g.remoteError != nil {
		return "", g.remoteError
	}
	return g.ObserveRemoteBranch(ctx, dir, branch)
}

func (g *memorySyncGit) MergeActive(context.Context, string) bool { return g.mergeActive }
func (g *memorySyncGit) AbortMerge(context.Context, string) error {
	if !g.mergeActive {
		return errors.New("no active merge")
	}
	g.mergeActive = false
	return nil
}

func (g *memorySyncGit) ResetHard(ctx context.Context, dir, commit string) error {
	g.rollbacks++
	g.resolved, g.behind = false, true
	return g.memoryWorktreeRepo.ResetHard(ctx, dir, commit)
}

func (g *memorySyncGit) commit(destination string) error {
	g.checkout.write("default-update.txt", "merged default branch\n")
	g.checkout.stageWorkingFiles()
	err := g.checkout.commitIndex("Merge "+destination, "sync")
	if err == nil {
		g.commits++
	}
	return err
}

func (g *memorySyncGit) push() error {
	if g.pushError != nil {
		return g.pushError
	}
	g.originHeads[g.checkout.branch] = g.checkout.head
	return nil
}

func seedPublishedPollingTask(t *testing.T, f *workflowFixture, repoID, taskID, directory, url string) {
	t.Helper()
	snapshot, err := testutil.DeliveredPRWork(repoID, taskID, directory, "orpheus/"+taskID, url)
	require.NoError(t, err)
	saveReaderHistory(t, f, snapshot)
}
