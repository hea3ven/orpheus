//go:build integration

package cli_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"slices"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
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
	git := &memorySyncGit{checkout: checkout, repo: pr.repo}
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
	checkout              *memoryWorktree
	repo                  *memoryWorktreeRepo
	pushError             error
	behind                bool
	conflicts             []string
	mergeActive, resolved bool
	calls                 []gitmeta.TaskBranchSyncOptions
	commits, rollbacks    int
	remoteError           error
	syncError             error
}

var _ externalreview.RecoveryGit = (*memorySyncGit)(nil)
var _ externalreview.CompletionGit = (*memorySyncGit)(nil)

func (g *memorySyncGit) result(opts gitmeta.TaskBranchSyncOptions, status gitmeta.TaskBranchSyncStatus) gitmeta.TaskBranchSyncResult {
	return gitmeta.TaskBranchSyncResult{Status: status, Branch: opts.Branch, DefaultBranch: opts.DefaultBranch, Head: g.checkout.head, ConflictFiles: slices.Clone(g.conflicts)}
}
func (g *memorySyncGit) validate(opts gitmeta.TaskBranchSyncOptions) error {
	if opts.RepoPath != g.repo.root || opts.DefaultBranch != "main" || opts.Worktree != g.checkout.dir || opts.Branch != g.checkout.branch || g.repo.originHeads[opts.Branch] == "" {
		return fmt.Errorf("unknown sync target: %+v", opts)
	}
	return nil
}
func (g *memorySyncGit) BeginTaskBranchConflictResolution(_ context.Context, opts gitmeta.TaskBranchSyncOptions) (gitmeta.TaskBranchSyncResult, error) {
	if err := g.validate(opts); err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	g.calls = append(g.calls, opts)
	if g.syncError != nil {
		return gitmeta.TaskBranchSyncResult{}, g.syncError
	}
	if g.mergeActive {
		return gitmeta.TaskBranchSyncResult{}, errors.New("merge already active")
	}
	if g.behind && len(g.conflicts) > 0 {
		g.mergeActive = true
		return g.result(opts, gitmeta.TaskBranchSyncConflicted), nil
	}
	if opts.UpdatePolicy == gitmeta.TaskBranchUpdateConflictsOnly && g.behind {
		return g.result(opts, gitmeta.TaskBranchSyncConflictFree), nil
	}
	if g.behind {
		if err := g.commit(); err != nil {
			return gitmeta.TaskBranchSyncResult{}, err
		}
		g.behind = false
		return g.result(opts, gitmeta.TaskBranchSyncUpdated), nil
	}
	return g.result(opts, gitmeta.TaskBranchSyncAlreadyCurrent), nil
}

func (g *memorySyncGit) CompleteTaskBranchConflictResolution(_ context.Context, opts gitmeta.TaskBranchSyncOptions, _ []string) (gitmeta.TaskBranchSyncResult, error) {
	if err := g.validate(opts); err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	return gitmeta.TaskBranchSyncResult{}, errors.New("durable sync must commit and push separately")
}
func (g *memorySyncGit) CommitTaskBranchConflictResolution(_ context.Context, opts gitmeta.TaskBranchSyncOptions, files []string) (gitmeta.TaskBranchSyncResult, error) {
	if err := g.validate(opts); err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	if !g.mergeActive || !g.resolved || !slices.Equal(files, g.conflicts) {
		return gitmeta.TaskBranchSyncResult{}, errors.New("unresolved conflict files")
	}
	if err := g.commit(); err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	g.mergeActive, g.behind = false, false
	return g.result(opts, gitmeta.TaskBranchSyncUpdated), nil
}
func (g *memorySyncGit) PushCommittedTaskBranchConflictResolution(_ context.Context, opts gitmeta.TaskBranchSyncOptions) (gitmeta.TaskBranchSyncResult, error) {
	if err := g.validate(opts); err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	if g.mergeActive || g.behind {
		return gitmeta.TaskBranchSyncResult{}, errors.New("conflict merge is not committed")
	}
	if err := g.push(); err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	return g.result(opts, gitmeta.TaskBranchSyncUpdated), nil
}
func (g *memorySyncGit) InspectTaskBranchConflictCheckpoint(_ context.Context, opts gitmeta.TaskBranchSyncOptions) (gitmeta.TaskBranchConflictCheckpoint, error) {
	if err := g.validate(opts); err != nil {
		return gitmeta.TaskBranchConflictCheckpoint{}, err
	}
	return gitmeta.TaskBranchConflictCheckpoint{LocalHead: g.checkout.head, RemoteHead: g.repo.originHeads[opts.Branch], MergeSource: "default-head"}, nil
}
func (g *memorySyncGit) InspectRemoteTaskBranchHead(_ context.Context, opts gitmeta.TaskBranchSyncOptions) (string, error) {
	if err := g.validate(opts); err != nil {
		return "", err
	}
	if g.remoteError != nil {
		return "", g.remoteError
	}
	return g.repo.originHeads[opts.Branch], nil
}
func (g *memorySyncGit) InspectTaskBranchConflictRollbackEligibility(_ context.Context, opts gitmeta.TaskBranchSyncOptions, checkpoint gitmeta.TaskBranchConflictCheckpoint, localHead string) error {
	if err := g.validate(opts); err != nil {
		return err
	}
	if g.repo.originHeads[opts.Branch] != checkpoint.RemoteHead || (g.checkout.head != checkpoint.LocalHead && g.checkout.head != localHead) {
		return errors.New("branch moved since checkpoint")
	}
	return nil
}
func (g *memorySyncGit) RollbackTaskBranchConflictResolution(_ context.Context, opts gitmeta.TaskBranchSyncOptions, checkpoint gitmeta.TaskBranchConflictCheckpoint) error {
	if err := g.validate(opts); err != nil {
		return err
	}
	g.rollbacks++
	if err := g.checkout.resetTo(opts.Branch, checkpoint.LocalHead); err != nil {
		return err
	}
	g.mergeActive, g.resolved, g.behind = false, false, true
	return nil
}
func (g *memorySyncGit) VerifyTaskBranchConflictRollback(_ context.Context, opts gitmeta.TaskBranchSyncOptions, checkpoint gitmeta.TaskBranchConflictCheckpoint) error {
	if err := g.validate(opts); err != nil {
		return err
	}
	if g.mergeActive || g.checkout.head != checkpoint.LocalHead || g.repo.originHeads[opts.Branch] != checkpoint.RemoteHead {
		return errors.New("rollback not complete")
	}
	return nil
}

func (g *memorySyncGit) commit() error {
	g.checkout.write("default-update.txt", "merged default branch\n")
	g.checkout.stageWorkingFiles()
	err := g.checkout.commitIndex("Merge main", "sync")
	if err == nil {
		g.commits++
	}
	return err
}

func (g *memorySyncGit) push() error {
	if g.pushError != nil {
		return g.pushError
	}
	g.repo.originHeads[g.checkout.branch] = g.checkout.head
	return nil
}

func seedPublishedPollingTask(t *testing.T, f *workflowFixture, repoID, taskID, directory, url string) {
	t.Helper()
	snapshot, err := testutil.DeliveredPRWork(repoID, taskID, directory, "orpheus/"+taskID, url)
	require.NoError(t, err)
	saveReaderHistory(t, f, snapshot)
}
