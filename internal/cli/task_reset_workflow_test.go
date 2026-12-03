//go:build integration

package cli_test

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskResetSchedulesThenPreparationRetriesOneTargetAndConsumesAuthorization(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		t.Run(fmt.Sprintf("repo_root_%t", repoRoot), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "original\n") })
			var options []string
			if repoRoot {
				options = []string{"--repo-root"}
			}
			checkout := f.captureImplementationBeforeReview(taskID, repo, options...)
			f.run("", "task", "run", taskID)
			git := &resetFixtureGit{worktreeFixtureGit: worktreeFixtureGit{repo: repo}}
			f.options.Dependencies.DispatchGit = git
			before, _ := f.loadFinalTask(taskID)
			require.NotEmpty(t, before.Reviews)
			old := before.Work.Workflows[0]
			oldRef := before.Runs[0].Address
			dir := old.Context().Directory
			head := checkout.head
			checkout.write("reviewed.txt", "staged before reset\n")
			checkout.stageWorkingFiles()

			f.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "invalid"
			for _, answer := range []string{"n\n", "", "y"} {
				stdout, _, err := f.executeWithInput(answer, "task", "reset", taskID)
				require.NoError(t, err)
				assert.Contains(t, stdout, "not scheduled")
				unchanged, _ := f.loadFinalTask(taskID)
				assert.Equal(t, before.Work, unchanged.Work)
			}
			f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
			_, _, err := f.executeWithInput("y\n", "task", "reset", taskID)
			require.ErrorContains(t, err, "interactive terminal")
			f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
			_, _, err = f.executeWithInput("y\n", "task", "reset", taskID)
			require.ErrorContains(t, err, `invalid ORPHEUS_EXPERIMENT_AGENT_CONTEXT="invalid"`)
			unchanged, _ := f.loadFinalTask(taskID)
			assert.Equal(t, before.Work, unchanged.Work)
			f.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "progressive"
			stdout, warning, err := f.executeWithInput("y\n", "task", "reset", taskID)
			require.NoError(t, err)
			assert.Contains(t, stdout, "Restart scheduled")
			for _, fact := range []string{taskID, dir, old.Context().TaskBranch, "A  reviewed.txt", "including any edits made before that run", "Ignored files may be overwritten or", "removed when needed to restore the baseline", "Other ignored files and recorded", "No backup", "latest remote default branch", "Nothing in the checkout will change now"} {
				assert.Contains(t, warning, fact)
			}
			scheduled, _ := f.loadFinalTask(taskID)
			require.Len(t, scheduled.Work.Workflows, 2)
			assert.Equal(t, old, scheduled.Work.Workflows[0])
			assert.Equal(t, map[string]string{"agent_context": "control"}, scheduled.Work.Workflows[0].Experiments)
			assert.Equal(t, map[string]string{"agent_context": "progressive"}, scheduled.Work.Workflows[1].Experiments)
			f.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "control"
			fresh := scheduled.Work.ActiveWorkflow()
			require.NotNil(t, fresh.ResetRequestedAt)
			assert.Empty(t, fresh.Phases)
			assert.Nil(t, fresh.Publication)
			assert.Empty(t, fresh.ReviewContracts)
			assert.Equal(t, head, checkout.head)
			assert.NotEqual(t, checkout.files, checkout.filesAt(checkout.head))
			assert.Empty(t, git.resolutions)
			assert.Empty(t, git.applies)
			assert.Len(t, f.agent.launches, 1)
			_, err = f.taskStore.CompleteImplementation(oldRef, taskstate.CompleteRunOptions{CommitSubject: "stale child", CommitBody: "must not attach"})
			require.Error(t, err)
			inspect, _, err := f.execute("task", "show", "workflow", taskID)
			require.NoError(t, err)
			assert.Contains(t, inspect, "Restart pending")
			assert.Contains(t, inspect, "Experiment: agent_context=progressive")
			assert.Regexp(t, `WORKFLOW\s+2`, inspect)
			workflowJSON := readWorkflowInspection(t, f.workflowFixture, taskID)
			assert.Equal(t, true, workflowJSON["reset_pending"])
			assert.Equal(t, map[string]any{"agent_context": "progressive"}, workflowJSON["experiments"])
			assert.Equal(t, float64(2), workflowJSON["workflow"])
			assert.Equal(t, float64(2), workflowJSON["workflow_count"])
			assert.Equal(t, "preparation", workflowJSON["phase"])
			for _, key := range []string{"work", "phase_number", "phase_attempt", "step", "revision", "pending", "publication_content"} {
				assert.Contains(t, workflowJSON, key)
				assert.Nil(t, workflowJSON[key], "a pending restart does not take %s from the previous workflow", key)
			}

			fetchFailure := errors.New("fetch unavailable")
			git.fetchError = fetchFailure
			_, _, err = f.execute("task", "run", taskID)
			require.ErrorIs(t, err, fetchFailure)
			failed, _ := f.loadFinalTask(taskID)
			assert.NotNil(t, failed.Work.ActiveWorkflow().ResetRequestedAt)
			assert.Equal(t, map[string]string{"agent_context": "progressive"}, failed.Work.ActiveWorkflow().Experiments)
			assert.Empty(t, failed.Work.ActiveWorkflow().Phases)
			assert.Equal(t, head, checkout.head)
			assert.NotEqual(t, checkout.files, checkout.filesAt(checkout.head))
			assert.Empty(t, git.applies)

			// Preparation, not the reset request, selects this later default-branch tip.
			git.fetchError = nil
			advanced := repo.advanceOriginMain("new default branch")
			partial := errors.New("cleanup interrupted")
			git.applyError = partial
			git.beforeApply = func(req gitmeta.WorkflowResetRequest) {
				recorded, _ := f.loadFinalTask(taskID)
				p := recorded.Work.ActiveWorkflow().Phases[0].(*work.PreparationPhase)
				require.NotNil(t, p.ResetTarget)
				assert.Equal(t, req.Target.Commit, p.ResetTarget.Baseline.Commit)
				assert.Nil(t, p.EstablishedAt)
				assert.NotNil(t, recorded.Work.ActiveWorkflow().ResetRequestedAt)
			}
			_, _, err = f.execute("task", "run", taskID)
			require.ErrorIs(t, err, partial)
			partialState, _ := f.loadFinalTask(taskID)
			assert.Nil(t, partialState.Work.ActiveWorkflow().Context())
			assert.Equal(t, advanced, checkout.head)
			assert.NotEqual(t, checkout.files, checkout.filesAt(checkout.head))
			assert.Len(t, f.agent.launches, 1)

			repo.advanceOriginMain("even newer default branch")
			git.applyError = nil
			f.withAgentExitingWithoutCompletion(1)
			f.agent.outcomes[0].captureContext = true
			_, stderr, err := f.execute("task", "run", taskID)
			require.NoError(t, err, stderr)
			established, _ := f.loadFinalTask(taskID)
			assert.Nil(t, established.Work.ActiveWorkflow().ResetRequestedAt)
			assert.Equal(t, advanced, established.BaselineCommit)
			assert.Equal(t, old, established.Work.Workflows[0])
			assert.Len(t, git.resolutions, 2, "failed fetch and successful selection, no fetch on partial retry")
			assert.Len(t, git.applies, 2)
			assert.Equal(t, checkout.filesAt(checkout.head), checkout.files)
			assert.Nil(t, established.Work.ActiveWorkflow().Publication)
			assert.Empty(t, established.Work.ActiveWorkflow().ReviewContracts)
			assert.Empty(t, established.Work.Workflows[1].Phases[1].(*work.ImplementationPhase).TargetFindings)
			assert.Equal(t, dir, f.agent.launches[1].dir)
			require.Len(t, f.agent.contexts, 2)
			assert.Contains(t, f.agent.contexts[1], "- **Workflow:** 2")
			assert.Contains(t, f.agent.contexts[1], "- **Implementation attempt:** 1")

			// A normal continuation preserves later edits and does not select a new tip.
			checkout.write("continue.txt", "operator edit after reset\n")
			f.withAgentExitingWithoutCompletion(1)
			_, stderr, err = f.execute("task", "run", taskID)
			require.NoError(t, err, stderr)
			continued, _ := f.loadFinalTask(taskID)
			assert.Equal(t, advanced, continued.BaselineCommit)
			assert.NotEqual(t, checkout.files, checkout.filesAt(checkout.head))
			assert.Len(t, git.resolutions, 2)
			assert.Len(t, git.applies, 2)
		})
	}
}

func TestIntegrationWorkflowTaskResetRefusesLiveOrUnverifiableExecutionAndReconcilesAbsentChild(t *testing.T) {
	for _, liveness := range []agentexec.ProcessLiveness{agentexec.ProcessLive, agentexec.ProcessUnknown, agentexec.ProcessAbsent} {
		t.Run(string(liveness), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			checkout := f.seedUnresolvedImplementation(taskID, repo, false, nil)
			before := checkout.head
			f.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) { return liveness, nil }
			stdout, _, err := f.executeWithInput("y\n", "task", "reset", taskID)
			final, _ := f.loadFinalTask(taskID)
			if liveness == agentexec.ProcessAbsent {
				require.NoError(t, err)
				assert.Contains(t, stdout, "Restart scheduled")
				assert.Len(t, final.Work.Workflows, 2)
				assert.Equal(t, taskstate.RunStatusInterrupted, final.Runs[0].Status)
			} else {
				require.ErrorContains(t, err, "cannot reset workflow")
				assert.Len(t, final.Work.Workflows, 1)
				assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status)
			}
			assert.Equal(t, before, checkout.head, "even a successful reset request must not move HEAD")
		})
	}
}
