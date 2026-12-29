//go:build workflow

package cli_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowRepairRecoversCaptureAndKeepsSelectedReviewPipeline(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, selected := f.withOperatorReviewCommit()
	implementation := checkout.commits[selected].parent
	script := f.withReviewCommands()
	f.pipelines("quick", map[string][]map[string]any{
		"quick":  {{"kind": "check", "name": "quick-check", "command": "quick-check"}},
		"strict": {{"kind": "check", "name": "strict-check", "command": script.check("strict-check", checkResult{code: 7}, checkResult{})}},
	})
	lostCapture := errors.New("lost repair capture result")
	repair := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair, editWorktree: func(dir string) error {
		require.Equal(t, checkout.dir, dir)
		require.Equal(t, selected, checkout.head)
		checkout.write("repair.txt", "Repair based on the operator's commit\n")
		afterCommit := checkout.afterCommit
		checkout.afterCommit = func(w *memoryWorktree) error {
			w.afterCommit = afterCommit
			return errors.Join(afterCommit(w), lostCapture)
		}
		return nil
	}})

	f.mustExecute("task", "config", "--pipeline", "strict", taskID)
	minimalGit := &minimalCheckoutOnlyGit{checkout: f.options.Dependencies.DispatchGit, err: errors.New("repair repeated checkout setup")}
	f.options.Dependencies.DispatchGit = minimalGit
	_, stderr1, err := f.runError("k\n", "task", "run", taskID)
	require.ErrorIs(t, err, lostCapture)
	assert.Zero(t, minimalGit.pathModeCalls, "same-invocation review send-back must not duplicate checkout checks")
	assert.Zero(t, minimalGit.worktreeRootCalls)
	assert.Zero(t, minimalGit.branchCalls)
	interrupted, _ := f.loadFinalTask(taskID)
	require.Len(t, interrupted.Runs, 2)
	require.Len(t, interrupted.Reviews, 1, "no re-review has been reserved")
	assert.Equal(t, []string{taskID}, f.backend.markCalls, "only initial preparation activates the task")
	require.Len(t, f.agent.launches, 2)
	assert.Equal(t, checkout.branch, f.agent.launches[1].environment["ORPHEUS_BRANCH"])
	assert.Equal(t, checkout.initial, interrupted.BaselineCommit)
	effort := interrupted.Work.ActiveWorkflow().LastPhase().(*work.ImplementationPhase)
	assert.Equal(t, &work.OutputRef{Phase: 2}, effort.Input, "repair takes the revision retained by Review")
	assert.Equal(t, taskstate.RunStatusSucceeded, interrupted.Runs[1].Status)
	assert.Equal(t, "finish_implementation", inspectTaskRunWorkflow(t, f, taskID).Next.Action)
	committed := checkout.head
	assert.Contains(t, stderr1, "  ✓ Retained "+committed[:7]+" in Git\n")
	assert.Contains(t, stderr1, "  ! Could not save retained output\n")
	assert.Contains(t, stderr1, "    Retry with: orpheus task run "+taskID+" (without changing its input)\n")
	assert.NotContains(t, stderr1, "Committed R3", "post-commit capture error must not claim a saved revision")

	stdout, stderr2 := f.run("", "task", "run", taskID)

	assert.Empty(t, stdout)
	assert.Contains(t, stderr2, "◆ PUBLICATION\n")
	assert.Contains(t, stderr2, "◆ IMPLEMENTATION · resumed\n  Attempt: 2\n")
	assert.Contains(t, stderr2, "  ✓ Retained R3 for review ("+committed[:7]+")\n")
	assert.NotContains(t, stderr2, "Committed R3", "adopting an existing retained ref must not claim a fresh commit")
	assert.NotContains(t, stderr2, "Retained output:", "in-visit resumed capture must not also emit pre-existing output context")
	assert.NotContains(t, stderr2, "Agent finished successfully", "resumed capture must not replay prior execution")
	assert.Equal(t, []string{"strict-check", "strict-check"}, script.checkCalls)
	assert.Len(t, f.agent.launches, 2, "capture recovery does not relaunch the repair")
	state, _ := f.loadFinalTask(taskID)
	require.Len(t, state.Runs, 2)
	require.Len(t, state.Reviews, 2)
	assert.Equal(t, taskstate.ReviewStatusBlocked, state.Reviews[0].Status)
	assert.Equal(t, taskstate.ReviewStatusPassed, state.Reviews[1].Status)
	assert.Equal(t, implementation, state.Runs[0].Completion.Commit)
	require.NotNil(t, state.Runs[1].Completion)
	repaired := state.Runs[1].Completion.Commit
	assert.Equal(t, committed, repaired, "capture recovery keeps the repair commit")
	assert.Equal(t, "strict", state.Reviews[1].Pipeline)
	assert.Equal(t, selected, checkout.commits[repaired].parent)
	assert.Equal(t, map[string]string{
		"filters.conf": "alpha\n", "operator-change.txt": "Operator extension\n", "repair.txt": "Repair based on the operator's commit\n",
	}, checkout.filesAt(repaired))
	earlier, _ := f.run("", "task", "show", "review", taskID, "1")
	assert.Contains(t, earlier, "Full-task comparison: "+checkout.initial+" -> "+selected+"\n")
	assert.NotContains(t, earlier, "Repair-delta comparison:")

	later, _ := f.run("", "task", "show", "review", taskID, "2")
	assert.Contains(t, later, "Full-task comparison: "+checkout.initial+" -> "+repaired+"\n")
	assert.Contains(t, later, "Repair-delta comparison: "+selected+" -> "+repaired+"\n")
	prior := readReviewInspectionJSON(t, f.workflowFixture, taskID, "1")
	assert.JSONEq(t, `[{"attempt":2,"status":"succeeded","completion_recorded":true}]`, reviewInspectionJSON(t, prior["follow_up_runs"]))
	assert.Equal(t, repaired, assertPRDelivered(t, state).Input.Code.Commit)
}

func TestIntegrationWorkflowContinuationResumesSavedRepairAndRetriesIncompleteTargetedRepair(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "neon"}, map[string]agent.Profile{
		"neon": {Harness: "pi", Model: "openai/gpt-5.4"},
	})
	script := f.withReviewCommands()
	f.pipelines("strict", map[string][]map[string]any{
		"strict": {{"kind": "check", "name": "strict-check", "command": script.check("strict-check", checkResult{code: 7}, checkResult{})}},
	})

	var implSession taskstate.AgentSession
	var implStartedAt time.Time
	f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		resumed := opts.Launch != nil && opts.Launch.Mode == taskstate.AgentLaunchResumed
		logPath := opts.SessionPath
		reason := "matched_pi_session"
		if resumed {
			logPath = opts.Launch.SourceSession.LogPath
			reason = "matched_resumed_pi_session"
		}
		session := taskstate.AgentSession{ID: "pi-impl-1", LogPath: logPath}
		if !resumed {
			implSession = session
			implStartedAt = opts.StartedAt
		}
		return taskstate.RecordRunUsageOptions{
			Session:      &session,
			Model:        opts.Model,
			Usage:        &taskstate.AgentUsage{InputTokens: 900, OutputTokens: 100, TotalTokens: 1000},
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: reason, CandidateCount: 1},
		}
	}
	f.options.Dependencies.InspectResumeSession = func(harness string, recorded *taskstate.AgentSession, dir string, _ map[string]string) (agent.ResumeSessionSnapshot, error) {
		require.Equal(t, "pi", harness)
		require.Equal(t, &implSession, recorded)
		return agent.ResumeSessionSnapshot{Session: implSession, StartedAt: implStartedAt}, nil
	}

	initialDone := aCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
		completion: &initialDone,
		editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) {
			w.write("filters.conf", "alpha\n")
		}),
	})
	checkout := f.captureImplementationBeforeReview(taskID, repo)
	checkout.write("operator-change.txt", "Operator extension\n")
	selected := f.commitOperatorChanges(checkout, "Operator extension")

	// Save the targeted-repair send-back decision without launching the repair yet.
	f.mustExecute("task", "config", taskID, "--pipeline", "strict")
	interrupted := errors.New("interrupt before reserving repair")
	f.rejectWorkWrite(taskID, interrupted, func(w *work.Workflow) bool {
		attempt, ok := w.LastPhase().(*work.ImplementationPhase)
		return ok && len(attempt.TargetFindings) > 0
	})
	_, _, err := f.runError("k\n", "task", "run", taskID)
	require.ErrorIs(t, err, interrupted)
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

	savedSendBack, _ := f.loadFinalTask(taskID)
	require.Len(t, savedSendBack.Runs, 1)
	require.Len(t, savedSendBack.Reviews, 1)
	assert.Equal(t, taskstate.ReviewStatusBlocked, savedSendBack.Reviews[0].Status)

	// A wrong branch blocks resuming the saved send-back without mutating the
	// checkout or reserving a repair.
	minimalGit := &minimalCheckoutOnlyGit{checkout: f.options.Dependencies.DispatchGit, err: errors.New("repair continuation repeated preparation")}
	f.options.Dependencies.DispatchGit = minimalGit
	listCallsBefore := f.backend.listCalls
	originalBranch := checkout.branch
	checkout.branch = "operator/other"
	checkout.refs["refs/heads/operator/other"] = checkout.head
	checkoutBeforeRefusal := snapshotFixtureCheckout(checkout)
	_, stderrWrongBranch, err := f.runError("", "task", "run", taskID)
	require.ErrorContains(t, err, checkout.dir)
	assert.ErrorContains(t, err, originalBranch)
	assert.ErrorContains(t, err, `is on branch "operator/other"`)
	assert.ErrorContains(t, err, "repair the checkout before retrying")
	assert.Equal(t, []string{"◆ REVIEW · resumed"}, extractPhaseHeadings(stderrWrongBranch))
	assert.Equal(t, checkoutBeforeRefusal, snapshotFixtureCheckout(checkout), "wrong-branch refusal must not switch branches or modify checkout state")
	assert.Equal(t, 1, minimalGit.pathModeCalls)
	assert.Equal(t, 1, minimalGit.worktreeRootCalls)
	assert.Equal(t, 1, minimalGit.branchCalls)
	unchanged, _ := f.loadFinalTask(taskID)
	assert.Equal(t, savedSendBack, unchanged)
	assert.Len(t, f.agent.launches, 1)

	// Once restored to the task branch, resuming the saved send-back transitions directly
	// to Implementation with only minimal checkout verification.
	checkout.branch = originalBranch
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true}) // Attempt 2 exits without completion.

	_, stderrAttempt2 := f.run("", "task", "run", taskID)
	assert.Equal(t, 2, minimalGit.pathModeCalls)
	assert.Equal(t, 2, minimalGit.worktreeRootCalls)
	assert.Equal(t, 2, minimalGit.branchCalls)
	assert.Equal(t, listCallsBefore, f.backend.listCalls)
	assert.Equal(t, []string{"◆ REVIEW · resumed", "◆ IMPLEMENTATION"}, extractPhaseHeadings(stderrAttempt2))
	assert.Contains(t, stderrAttempt2, strings.Join([]string{
		"◆ IMPLEMENTATION",
		"  Attempt: 2",
		"  Implementer: neon",
		"  Follow-up: R2 · finding 1",
		"  Session: reused from attempt 1 (pi-impl-1)",
	}, "\n")+"\n")

	afterAttempt2, _ := f.loadFinalTask(taskID)
	require.Len(t, afterAttempt2.Runs, 2)
	attempt2Phase := afterAttempt2.Work.ActiveWorkflow().LastPhase().(*work.ImplementationPhase)
	assert.Equal(t, &work.OutputRef{Phase: 2}, attempt2Phase.Input, "resumed repair keeps Review's selected input revision")
	require.Len(t, attempt2Phase.TargetFindings, 1)

	// Pipeline requirements remain enforced when retrying an incomplete targeted repair.
	f.pipelines("other", map[string][]map[string]any{"other": {{"kind": "manual", "name": "local"}}})
	_, _, err = f.runError("", "task", "run", taskID)
	require.ErrorContains(t, err, `review pipeline "strict"`)
	retainedAfterPipelineErr, _ := f.loadFinalTask(taskID)
	assert.Equal(t, afterAttempt2, retainedAfterPipelineErr, "invalid follow-up pipeline must not mutate workflow state")
	assert.Len(t, f.agent.launches, 2, "invalid follow-up pipeline must fail before relaunching")
	f.pipelines("strict", map[string][]map[string]any{
		"strict": {{"kind": "check", "name": "strict-check", "command": "strict-check"}},
	})

	// Retrying the incomplete targeted repair transitions directly from resumed Implementation
	// to a new Implementation attempt with preserved targets, selected input, and session reuse.
	checkout.write("wip.txt", "keep partial repair\n")
	repairDone := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
		completion: &repairDone,
		editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) {
			assert.Equal(t, listCallsBefore, f.backend.listCalls)
			assert.Equal(t, "keep partial repair\n", w.files["wip.txt"])
			w.write("repair.txt", "repaired\n")
		}),
	})

	_, stderrAttempt3 := f.run("", "task", "run", taskID)
	assert.Equal(t, 3, minimalGit.pathModeCalls)
	assert.Equal(t, 3, minimalGit.worktreeRootCalls)
	assert.Equal(t, 3, minimalGit.branchCalls)
	assert.Equal(t, []string{taskID}, f.backend.markCalls, "only initial preparation activates the task")
	assert.Equal(t, []string{"◆ IMPLEMENTATION · resumed", "◆ IMPLEMENTATION", "◆ REVIEW", "◆ PUBLICATION", "◆ EXTERNAL REVIEW"}, extractPhaseHeadings(stderrAttempt3))
	assert.Contains(t, stderrAttempt3, strings.Join([]string{
		"◆ IMPLEMENTATION · resumed",
		"  Attempt: 2",
		"  Status: previous attempt exited without completion",
		"",
		"◆ IMPLEMENTATION",
		"  Attempt: 3",
		"  Implementer: neon",
		"  Follow-up: R2 · finding 1",
		"  Session: reused from attempt 1 (pi-impl-1)",
	}, "\n")+"\n")

	final, _ := f.loadFinalTask(taskID)
	require.Len(t, final.Runs, 3)
	require.Len(t, final.Reviews, 2)
	assert.Equal(t, taskstate.ReviewStatusPassed, final.Reviews[1].Status)
	assert.Equal(t, checkout.initial, final.BaselineCommit)
	repaired := final.Runs[2].Completion.Commit
	assert.Equal(t, selected, checkout.commits[repaired].parent, "retried targeted repair keeps Review's selected input revision")
	assert.Equal(t, []int{0}, final.Runs[2].ReviewFollowUp.FindingIndexes)
	assert.Equal(t, 1, final.Runs[2].ReviewFollowUp.ReviewAttempt)
}
