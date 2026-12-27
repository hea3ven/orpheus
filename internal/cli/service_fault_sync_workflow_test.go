//go:build integration

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errInjectedSyncReceiptWrite = errors.New("injected sync observation write failure")

// Every mutating boundary independently reloads its semantic prerequisites.
// No presentation status or command-intent journal can authorize an effect.
type observedSyncConflictGit struct {
	*memorySyncGit
	t                                  *testing.T
	store                              workfixture.Store
	taskID                             string
	begins, commits, pushes, rollbacks int
}

func observeSyncConflictGit(t *testing.T, f *syncWorkflowFixture) *observedSyncConflictGit {
	t.Helper()
	return &observedSyncConflictGit{memorySyncGit: f.syncGit, t: t, store: f.taskStore, taskID: f.taskID}
}

func (g *observedSyncConflictGit) recordedSync() *work.BranchSync {
	g.t.Helper()
	view, err := g.store.Load("alpha", g.taskID)
	require.NoError(g.t, err)
	require.NotNil(g.t, view.ActiveSyncConflict, "external mutation requires a recorded native checkpoint")
	ref := view.ActiveSyncConflict.Address
	require.NotNil(g.t, ref.BranchSync)
	return &view.Work.Workflows[ref.Workflow].Phases[ref.Phase].(*work.ExternalReviewPhase).BranchSyncs[*ref.BranchSync]
}

func (g *observedSyncConflictGit) Merge(ctx context.Context, dir, branch string, before gitmeta.CheckoutIdentity) (string, error) {
	observed := g.recordedSync()
	require.Equal(g.t, g.checkout.head, observed.Checkpoint.LocalHead)
	require.Equal(g.t, g.originHeads[g.checkout.branch], observed.Checkpoint.RemoteHead)
	require.Equal(g.t, g.originHeads[branch], observed.Checkpoint.MergeSource)
	require.Nil(g.t, observed.ConflictResolution)
	require.Nil(g.t, observed.LocalCommit)
	g.begins++
	return g.memorySyncGit.Merge(ctx, dir, branch, before)
}

func (g *observedSyncConflictGit) CommitResolution(ctx context.Context, dir, branch string, files []string) (string, []string, error) {
	observed := g.recordedSync()
	require.NotNil(g.t, observed.ConflictResolution)
	native, ok := observed.ConflictResolution.Execution.Process.(*work.ExitedProcess)
	require.True(g.t, ok, "an aggregate status cannot substitute for a reaped resolver exit")
	require.Equal(g.t, 0, *native.Code)
	require.Nil(g.t, observed.LocalCommit)
	require.Nil(g.t, observed.Push)
	g.commits++
	return g.memorySyncGit.CommitResolution(ctx, dir, branch, files)
}

func (g *observedSyncConflictGit) PushTaskBranch(ctx context.Context, dir, branch string) error {
	observed := g.recordedSync()
	require.NotNil(g.t, observed.LocalCommit)
	require.Equal(g.t, g.checkout.head, observed.LocalCommit.Head)
	require.Nil(g.t, observed.Push, "a local commit is not an observed remote push")
	g.pushes++
	return g.memorySyncGit.PushTaskBranch(ctx, dir, branch)
}

func (g *observedSyncConflictGit) ResetHard(ctx context.Context, dir, commit string) error {
	observed := g.recordedSync()
	require.Equal(g.t, commit, observed.Checkpoint.LocalHead)
	require.Nil(g.t, observed.Push)
	g.rollbacks++
	return g.memorySyncGit.ResetHard(ctx, dir, commit)
}

func TestIntegrationWorkflowTaskSyncConflictStopsExternalMutationsWhenObservationPersistenceFails(t *testing.T) {
	cases := []struct {
		name                                         string
		begins, launches, commits, pushes, rollbacks int
		guarded                                      bool
	}{
		{name: "checkpoint"},
		{name: "resolver admission", begins: 1, rollbacks: 1},
		{name: "process outcome", begins: 1, launches: 1, guarded: true},
		{name: "resolver usage", begins: 1, launches: 1, rollbacks: 1},
		{name: "local result", begins: 1, launches: 1, commits: 1, guarded: true},
		{name: "remote observation", begins: 1, launches: 1, commits: 1, pushes: 1, guarded: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveredSyncFixture(t)
			observed := observeSyncConflictGit(t, f)
			f.options.Dependencies.SyncGit = observed
			f.syncGit.behind = true
			f.syncGit.conflicts = []string{"conflict.txt"}
			if tc.launches > 0 {
				f.resolvingAgent(nil)
			} else {
				configureSyncConflictResolverProfile(t, f)
			}
			if tc.name == "resolver usage" {
				f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					return taskstate.RecordRunUsageOptions{Usage: &taskstate.AgentUsage{TotalTokens: 333}, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "fixture native usage"}}
				}
			}
			var probed []int
			if tc.name == "process outcome" {
				f.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
					probed = append(probed, pid)
					return agentexec.ProcessLive, nil
				}
			}
			consumed := injectSyncObservationWriteFailure(t, f.paths, f.taskID, tc.name)
			before := f.remoteHead()

			stdout, stderr, err := f.runError("", "task", "run", f.taskID)

			require.ErrorIs(t, err, errInjectedSyncReceiptWrite)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "EXTERNAL REVIEW")
			require.True(t, *consumed, "the intended actual observation must reach the atomic boundary")
			assert.Equal(t, tc.begins, observed.begins)
			assert.Len(t, f.agent.launches, 1+tc.launches)
			assert.Equal(t, tc.commits, observed.commits)
			assert.Equal(t, tc.pushes, observed.pushes)
			assert.Equal(t, tc.rollbacks, observed.rollbacks)
			view, item := f.loadFinalTask(f.taskID)
			assert.Equal(t, tc.guarded, view.ActiveSyncConflict != nil, "uncertain effects must remain guarded, not erased")
			assert.Equal(t, f.taskID, item.ID)
			require.Len(t, view.Work.Workflows[0].Phases, 5, "branch maintenance cannot invent task review, implementation output or consent")
			syncs := view.Work.Workflows[0].Phases[4].(*work.ExternalReviewPhase).BranchSyncs
			if tc.name == "checkpoint" {
				assert.Empty(t, syncs)
				return
			}
			require.Len(t, syncs, 1)
			owned := syncs[0]
			if tc.pushes == 0 {
				assert.Equal(t, before, f.remoteHead())
			} else {
				assert.Equal(t, f.checkout.head, f.remoteHead())
				assert.Nil(t, owned.Push, "failed receipt persistence cannot claim remote delivery")
			}
			if tc.rollbacks > 0 {
				require.NotNil(t, owned.Rollback)
				assert.Equal(t, before, owned.Checkpoint.LocalHead)
				assert.Equal(t, before, f.checkout.head)
			}
			if tc.name == "process outcome" {
				assert.Contains(t, stderr, "  ! Conflict resolver is still live (")
				assert.Contains(t, stderr, "    Next: wait for it to finish, then retry with orpheus task run "+f.taskID+"\n")
				require.ErrorContains(t, err, "sync conflict resolver is still live")
				require.NotNil(t, view.ActiveSyncConflict.Execution)
				assert.Contains(t, probed, view.ActiveSyncConflict.Execution.SupervisorPID, "immediate recovery uses the configured probe")
				for _, args := range [][]string{{"task", "run", f.taskID}, {"task", "sync"}} {
					probed = nil
					_, stderr, err := f.runError("", args...)
					if args[1] == "sync" {
						require.ErrorContains(t, err, "failed for 1 item")
						assert.Contains(t, stderr, "sync conflict resolver is still live")
					} else {
						require.ErrorContains(t, err, "sync conflict resolver is still live")
					}
					assert.Contains(t, probed, view.ActiveSyncConflict.Execution.SupervisorPID, "retry uses the configured probe")
					after, _ := f.loadFinalTask(f.taskID)
					assert.Equal(t, view, after)
					assert.Zero(t, observed.rollbacks)
					assert.True(t, f.syncGit.mergeActive)
				}
			}
			if tc.name == "local result" {
				assert.Contains(t, stderr, strings.Join([]string{
					"  ! Resolved conflicts locally at " + f.checkout.head[:7] + " · local result not saved",
					"    Next: inspect checkout, then retry with orpheus task run " + f.taskID,
				}, "\n")+"\n")
				assert.NotContains(t, stderr, "  ✓ Resolved conflicts locally at ")
				shown, _ := f.mustExecute("task", "show", f.taskID)
				assert.Contains(t, shown, "Status: needs_attention")
				assert.Contains(t, shown, "unresolved sync conflict recovery; inspect the checkout before retrying task run or task sync")
				shownJSON, _ := f.mustExecute("task", "show", f.taskID, "--json")
				var detail struct {
					Status string
					Detail struct{ Kind string }
				}
				require.NoError(t, json.Unmarshal([]byte(shownJSON), &detail))
				assert.Equal(t, "needs_attention", detail.Status)
				assert.Equal(t, "sync_conflict_recovery", detail.Detail.Kind)
			}
			if tc.name == "remote observation" {
				assert.Contains(t, stderr, "  ✓ Resolved conflicts locally at "+f.checkout.head[:7]+"\n")
				assert.Contains(t, stderr, strings.Join([]string{
					"  ! Pushed " + f.checkout.branch + " (" + f.checkout.head[:7] + ") · remote confirmation not saved",
					"    Retry with: orpheus task run " + f.taskID,
				}, "\n")+"\n")
				assert.NotContains(t, stderr, "  ✓ Pushed "+f.checkout.branch)
			}
			if tc.name == "resolver usage" {
				require.NotNil(t, owned.ConflictResolution)
				exit := owned.ConflictResolution.Execution.Process.(*work.ExitedProcess)
				assert.Equal(t, 0, *exit.Code, "usage failure cannot overwrite or suppress the real native exit")
				assert.Nil(t, owned.ConflictResolution.Execution.Usage)
			}
		})
	}
}

func TestIntegrationWorkflowTaskSyncConflictRecoversObservedPushWithoutRepeatingRepair(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	f.resolvingAgent(nil)
	observed := observeSyncConflictGit(t, f)
	f.options.Dependencies.SyncGit = observed
	consumed := injectSyncObservationWriteFailure(t, f.paths, f.taskID, "remote observation")

	_, _, err := f.runError("", "task", "run", f.taskID)

	require.ErrorIs(t, err, errInjectedSyncReceiptWrite)
	require.True(t, *consumed)
	pending, _ := f.loadFinalTask(f.taskID)
	require.NotNil(t, pending.ActiveSyncConflict)
	require.NotNil(t, pending.ActiveSyncConflict.Execution)
	assert.Equal(t, taskstate.RunStatusSucceeded, pending.ActiveSyncConflict.Execution.Status)
	head := f.checkout.head
	assert.Equal(t, head, pending.ActiveSyncConflict.LocalHead)
	assert.Equal(t, head, f.remoteHead())
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

	stdout, stderr := f.run("", "task", "run", f.taskID)

	assert.Contains(t, stderr, strings.Join([]string{
		"◆ EXTERNAL REVIEW · resumed",
		"  PR: " + fixturePRURL,
		"  Branch: " + f.checkout.branch + " → main",
		"",
		"  ✓ Confirmed PR branch " + f.checkout.branch + " at " + head[:7],
		"  PR still open",
	}, "\n")+"\n")
	assert.Contains(t, stderr, "  ✓ Branch up to date\n")
	assert.NotContains(t, stderr, "  ✓ Pushed "+f.checkout.branch)
	assert.Contains(t, stdout, "is still open for review")
	assert.Len(t, f.agent.launches, 2)
	assert.Equal(t, 1, observed.commits)
	assert.Equal(t, 1, observed.pushes)
	assert.Zero(t, observed.rollbacks)
	settled, _ := f.loadFinalTask(f.taskID)
	assert.Nil(t, settled.ActiveSyncConflict)
	first := settled.Work.Workflows[0].Phases[4].(*work.ExternalReviewPhase).BranchSyncs[0]
	require.NotNil(t, first.Push)
	assert.Equal(t, head, first.LocalCommit.Head)
	assert.Equal(t, 0, *first.ConflictResolution.Execution.Process.(*work.ExitedProcess).Code)
	assert.Equal(t, head, f.checkout.head)
}

func configureSyncConflictResolverProfile(t *testing.T, f *syncWorkflowFixture) {
	t.Helper()
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl-codex", SyncConflictResolver: "sync-codex"}, map[string]agent.Profile{"impl-codex": {Harness: "codex", Model: "gpt-5"}, "sync-codex": {Harness: "codex", Model: "gpt-5"}})
}

func injectSyncObservationWriteFailure(t *testing.T, paths state.Paths, taskID, observation string) *bool {
	t.Helper()
	consumed := false
	require.NoError(t, state.SetMemoryDataWriteError(paths, func(path string, data []byte) error {
		if consumed || filepath.ToSlash(path) != "repos/alpha/tasks/"+taskID+".yaml" {
			return nil
		}
		proposed, err := workstate.Decode(data)
		if err != nil {
			return err
		}
		w := proposed.ActiveWorkflow()
		if w == nil {
			return nil
		}
		external, ok := w.LastPhase().(*work.ExternalReviewPhase)
		if !ok || len(external.BranchSyncs) == 0 {
			return nil
		}
		owned := external.BranchSyncs[len(external.BranchSyncs)-1]
		match := false
		switch observation {
		case "checkpoint":
			match = owned.ConflictResolution == nil && owned.LocalCommit == nil && owned.Rollback == nil
		case "resolver admission":
			if owned.ConflictResolution != nil {
				_, running := owned.ConflictResolution.Execution.Process.(*work.RunningProcess)
				match = running && owned.ConflictResolution.Execution.ChildPID == 0
			}
		case "process outcome":
			if owned.ConflictResolution != nil {
				_, match = owned.ConflictResolution.Execution.Process.(*work.ExitedProcess)
			}
		case "resolver usage":
			match = owned.ConflictResolution != nil && owned.ConflictResolution.Execution.Usage != nil
		case "local result":
			match = owned.LocalCommit != nil && owned.Push == nil
		case "remote observation":
			match = owned.Push != nil
		}
		if match {
			consumed = true
			return errInjectedSyncReceiptWrite
		}
		return nil
	}))
	t.Cleanup(func() { require.NoError(t, state.SetMemoryDataWriteError(paths, nil)) })
	return &consumed
}
