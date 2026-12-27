//go:build integration

package cli_test

import (
	"errors"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunAutonomousReviewFollowUpRepairsCheckAndRetainsReviewedOutput(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
	fixture.checkFixtureFile(repo, "filters.conf", "pass\n")
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "status", "command": "candidate-check"}}})
	fixture.budget(4)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "fail\n") })
	fixture.configureImplementer("repairer", agent.Profile{Command: "unused-implementer"})
	original, repair := aCompletion(), aRepairCompletion()
	original.CommitSubject = "feat: original feature intent"
	repair.CommitSubject = "fix: repair discovered issue"
	fixture.agent.outcomes[0].completion = &original
	fixture.queueRepair(repo, repair, func(w *memoryWorktree) { w.write("filters.conf", "pass\n") })
	fixture.mustExecute("task", "start", "--repo-root", taskID)
	stdout, stderr := fixture.run("k\n", "task", "run", taskID)

	is.Contains(stdout, "Recorded completion for "+taskID)
	is.Contains(stderr, "    ✗ Kept as blocker\n")
	is.Contains(stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: repairer\n  Follow-up: R1 · finding 1\n")
	is.Contains(stderr, "  ✓ Created PR "+fixturePRURL+"\n")
	is.NotContains(stderr, "repair-assessment")
	is.Equal("pass\n", repo.worktrees[taskWorkflowRepoRoot].files["filters.conf"])
	checkout := repo.worktrees[taskWorkflowRepoRoot]
	must.NotNil(checkout)
	state, finalTask := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	is.Equal(fixturePRURL, finalTask.OrpheusMetadata().PRURL)
	must.Len(state.Reviews, 2)
	is.False(state.Runs[0].Execution.Interactive)
	is.False(state.Runs[1].Execution.Interactive)
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal([]int{0}, state.Runs[1].ReviewFollowUp.FindingIndexes)
	is.Equal(2, state.Reviews[0].Findings[0].TargetedByRunAttempt)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.False(latest.AutonomousBudgetExhausted)
	assertPRDelivered(t, state)
	w := &state.Work.Workflows[0]
	must.Len(w.Phases, 7)
	is.Equal([]work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "status"}}, w.ReviewContracts[0].Slots)
	is.Equal([]work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "status"}}, w.ReviewContracts[1].Slots)
	priorReview := w.Phases[2].(*work.ReviewPhase)
	freshReview := w.Phases[4].(*work.ReviewPhase)
	is.Equal(0, priorReview.Contract)
	is.Equal(1, freshReview.Contract)
	is.Equal(0, priorReview.Steps[0].(*work.CheckStep).Slot)
	is.Equal(0, freshReview.Steps[0].(*work.CheckStep).Slot)
	first := w.Phases[1].(*work.ImplementationPhase)
	repairPhase := w.Phases[3].(*work.ImplementationPhase)
	is.Equal("feat: original feature intent", first.Completion.CommitSubject)
	is.Equal("fix: repair discovered issue", repairPhase.Completion.CommitSubject)
	is.Equal(&work.OutputRef{Phase: 1}, repairPhase.Input)
	is.Equal([]work.FindingRef{{Phase: 2, Step: 0, Finding: 0}}, repairPhase.TargetFindings)
	reviewed := w.Phases[5].(*work.PublicationPhase).Input.Code.Commit
	is.Equal(state.Runs[0].Completion.Commit, checkout.commits[reviewed].parent)
	is.Equal(reviewed, state.Runs[1].Completion.Commit)
	scope := w.Phases[4].(*work.ReviewPhase).Scope
	is.Equal(work.OutputRef{Phase: 3}, scope.Output)
	is.Equal(&work.OutputRef{Phase: 1}, scope.DeltaFrom)
	is.Contains(scope.Requirements, "An open task")
	is.Equal(checkout.initial, w.Context().Baseline.Commit)
	is.Len(checkout.commits, 4)
	is.Equal(checkout.head, repo.originHeads[checkout.branch])
	must.NotNil(w.FeatureCompletion())
	is.Equal("feat: original feature intent", w.FeatureCompletion().CommitSubject)
}

func TestIntegrationWorkflowTaskRunManualSendBackAndApprovalPublishTheRepair(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
	script := fixture.withReviewCommands()
	scopeCheck := script.check("scope-check", checkResult{}, checkResult{})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "scope-check", "command": scopeCheck}, {"kind": "manual", "name": "approval"}}})
	fixture.budget(4)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("original.txt", "original\n") })
	fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("repair.txt", "manual blocker repaired\n") })
	fixture.mustExecute("task", "start", "--repo-root", taskID)
	stdout, stderr, err := fixture.runError("b\na\n", "task", "run", taskID)

	must.NoError(err)
	is.Contains(stdout, "Recorded completion for "+taskID)
	is.Contains(stderr, "  ◇ 2/2 · approval · manual\n    ↩ Sent back for changes\n")
	is.Contains(stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n")
	checkout := repo.worktrees[taskWorkflowRepoRoot]
	must.NotNil(checkout)
	is.NotContains(stderr, "GIT STATUS --SHORT")

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	must.Len(state.Reviews, 2)
	r1Short := state.Runs[0].Completion.Commit[:7]
	r2Short := state.Runs[1].Completion.Commit[:7]
	banner := taskID + "  An open task"
	is.Equal(1, strings.Count(stderr, banner), "admitted task banner appears once per invocation")
	is.Less(strings.Index(stderr, banner), strings.Index(stderr, "◆ PREPARATION"), "task banner precedes first phase")
	is.Equal([]string{
		"◆ PREPARATION",
		"◆ IMPLEMENTATION",
		"◆ REVIEW",
		"◆ IMPLEMENTATION",
		"◆ REVIEW",
		"◆ PUBLICATION",
		"◆ EXTERNAL REVIEW",
	}, extractPhaseHeadings(stderr))
	is.Contains(stderr, "  ✓ Committed R1 for review ("+r1Short+")\n")
	is.Contains(stderr, "  ✓ Committed R2 for review ("+r2Short+")\n")
	is.Contains(stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: recorder\n  Follow-up: R1\n")
	is.Contains(stderr, "◆ REVIEW\n  Pipeline: standard\n  Full task: base → R1 ("+r1Short+")\n\n  ◇ 1/2 · scope-check · check\n")
	is.Contains(stderr, "◆ REVIEW\n  Attempt: 2\n  Pipeline: standard\n  Full task: base → R2 ("+r2Short+")\n  Repair delta: R1 → R2\n\n  ◇ 1/2 · scope-check · check\n")
	is.Equal([]string{
		"  ◇ 1/2 · scope-check · check",
		"  ◇ 2/2 · approval · manual",
		"  ◇ 1/2 · scope-check · check",
		"  ◇ 2/2 · approval · manual",
	}, extractStepHeadings(stderr))
	pubPhase := state.Work.ActiveWorkflow().Phases[5].(*work.PublicationPhase)
	is.Contains(stderr, strings.Join([]string{
		"◆ PUBLICATION",
		"  Flow: Pull request (ready for review)",
		"  Destination: origin/main",
		"  Input: R2 (" + r2Short + ")",
	}, "\n")+"\n")
	is.Equal(1, strings.Count(stderr, "  ✓ Squashed changes into public commit "+pubPhase.Operation.Public.Commit[:7]+"\n"))
	is.NotContains(stderr, "  Reviewed: ")
	is.NotContains(stderr, "  Public commit: ")
	is.NotContains(stderr, "Destination changed since review")
	is.NotContains(stderr, "Packaging changed tree")
	is.NotContains(stderr, "passed review")
	is.NotContains(stderr, "requires changes")
	is.True(strings.HasSuffix(stderr, "◆ EXTERNAL REVIEW\n  Awaiting external review\n"), "transcript must end at the last meaningful outcome without a completion footer; got:\n%s", stderr)
	is.Contains(stderr, strings.Join([]string{
		"  ✓ Squashed changes into public commit " + pubPhase.Operation.Public.Commit[:7],
		"  ✓ Pushed " + checkout.branch,
		"  ✓ Created PR " + fixturePRURL,
		"  ✓ Linked PR to task",
	}, "\n")+"\n", "consecutive outcomes must stay compact without blank lines")
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal(1, state.Runs[1].ReviewFollowUp.ReviewAttempt)
	is.Empty(state.Runs[1].ReviewFollowUp.FindingIndexes)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	assertPRDelivered(t, state)
	w := &state.Work.Workflows[0]
	prior := w.Phases[2].(*work.ReviewPhase)
	current := w.Phases[4].(*work.ReviewPhase)
	is.Equal("main", prior.Scope.Destination.Branch, "review retains the workflow destination")
	is.IsType(&work.RequestedChanges{}, prior.Steps[1].(*work.ManualReviewStep).Decision)
	is.Equal(&work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial}, current.Scope.Destination, "approval cannot rewrite automated review scope")
	is.IsType(&work.ApprovedReview{}, current.Steps[1].(*work.ManualReviewStep).Decision)
	is.IsType(&work.PullRequestTarget{}, w.Phases[5].(*work.PublicationPhase).Target)
	is.Equal([]string{"scope-check", "scope-check"}, script.checkCalls)
	is.Equal(checkout.head, repo.originHeads[checkout.branch])

	view := inspectTaskRunWorkflow(t, fixture, taskID)
	priorReview := view.Publication.Review
	item := fixture.backend.tasks[taskID]
	item.Title = "Updated task title"
	item.Description = "Updated task description"
	item.AcceptanceCriteria = "Updated acceptance criteria"
	fixture.backend.tasks[taskID] = item
	registered := fixture.loadFinalRegistry()
	registered.Repos[0].DefaultBranch = "release/final"
	must.NoError(fixture.registryStore.Save(registered))
	final, _ := fixture.loadFinalTask(taskID)
	is.Equal(state.Reviews, final.Reviews, "requirement edits preserve review evidence without rerunning checks")
	is.Equal(state.Runs, final.Runs, "requirement edits do not launch another agent")
	is.Equal(state.Work, final.Work, "requirement edits alone do not append phases or change delivery")
	is.Equal([]string{"scope-check", "scope-check"}, script.checkCalls)
	view = inspectTaskRunWorkflow(t, fixture, taskID)
	is.Nil(view.Pending)
	is.Equal("pull-request", view.Publication.Flow)
	is.Equal(priorReview, view.Publication.Review)
	is.Equal("reviewed_output", view.Publication.Input.Provenance)
	is.Equal(state.Runs[1].Completion.Commit, view.Revision.Code.Commit, "requirement edits preserve the reviewed output")
	is.Equal("main", view.Publication.Destination.Branch)
	is.Equal(checkout.initial, view.Publication.Destination.Commit)
	assertPRDelivered(t, final)

}

func TestIntegrationWorkflowTaskRunManualChangesResetAutonomousRepairStreak(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "original\n") })
	fixture.captureImplementationBeforeReview(taskID, repo)
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}}})
	fixture.budget(1)
	fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "first fix\n") })
	fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "second fix\n") })

	stdout, stderr := fixture.run(strings.Join([]string{
		"b", "b", "a", "",
	}, "\n"), "task", "run", taskID)

	assert.Contains(t, stdout, "Recorded completion for "+taskID)
	assert.Contains(t, stderr, "◆ PUBLICATION\n")
	snapshot, _ := fixture.loadFinalTask(taskID)
	require.Len(t, snapshot.Runs, 3)
	require.Len(t, snapshot.Reviews, 3)
	for i, occurrence := range snapshot.Reviews[:2] {
		phase := snapshot.Work.ActiveWorkflow().Phases[occurrence.Address.Phase].(*work.ReviewPhase)
		require.Len(t, phase.Steps, 1, "no extra assessment after recorded requested changes")
		assert.IsType(t, &work.RequestedChanges{}, phase.Steps[0].(*work.ManualReviewStep).Decision)
		assert.Equal(t, i+1, snapshot.Runs[i+1].ReviewFollowUp.ReviewAttempt)
	}
	assertPRDelivered(t, snapshot)
}

func TestIntegrationWorkflowTaskRunAutonomousRepairsRequirePersistedManualAssessment(t *testing.T) {
	for _, pass := range []bool{false, true} {
		name := "second repair still blocked"
		if pass {
			name = "second repair passes"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
			fixture.checkFixtureFile(repo, "filters.conf", "pass\n")
			fixture.pipelines("default", map[string][]map[string]any{"default": {{"kind": "check", "name": "unit", "command": "candidate-check"}}})
			fixture.budget(2)
			fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "fail\n") })
			fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "first fix still failing\n") })
			fixture.repairExitsWithoutCompletion()

			fixture.mustExecute("task", "start", "--repo-root", "--pipeline", "default", taskID)
			fixture.run("k\nk\n", "task", "run", taskID)
			interrupted, _ := fixture.loadFinalTask(taskID)
			require.Len(t, interrupted.Runs, 3, "initial implementation plus two permitted repair launches")
			require.Len(t, interrupted.Reviews, 2, "incomplete repair cannot enter review")
			assert.Nil(t, interrupted.Runs[2].Completion)
			fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) {
				result := "second fix still failing\n"
				if pass {
					result = "pass\n"
				}
				w.write("filters.conf", result)
			})

			stdout, stderr := fixture.run("k\n", "task", "run", taskID)
			snapshot, item := fixture.loadFinalTask(taskID)
			require.Len(t, snapshot.Runs, 4, "retry finishes the second repair, not a third loop")
			require.Len(t, snapshot.Reviews, 3)
			latest := snapshot.Reviews[2]
			if pass {
				assert.Contains(t, stdout, "Recorded completion for "+taskID)
				assert.Contains(t, stderr, "◆ PUBLICATION\n")
				assert.Len(t, latest.Steps, 1)
				assertPRDelivered(t, snapshot)
				return
			}

			limitIdx := strings.Index(stderr, "\n  ! Autonomous repair limit reached\n")
			stepIdx := strings.Index(stderr, "\n  ◇ 2/2 · repair-assessment · manual\n")
			require.NotEqual(t, -1, limitIdx, "check repair cap must announce the autonomous repair limit")
			require.NotEqual(t, -1, stepIdx)
			assert.Less(t, limitIdx, stepIdx)
			assert.Equal(t, taskstate.ReviewStatusWaitingForManual, latest.Status)
			require.Len(t, latest.Findings, 1)
			assert.Zero(t, latest.Findings[0].TargetedByRunAttempt)
			assertTaskNotPublished(t, snapshot, item)
			w := snapshot.Work.ActiveWorkflow()
			phase := w.LastPhase().(*work.ReviewPhase)
			assert.Equal(t, snapshot.Runs[3].Address.Phase, phase.Scope.Output.Phase)
			assert.Equal(t, []work.ReviewSlot{
				{Kind: work.ReviewCheck, ConfigKey: "unit"},
				{Kind: work.ReviewManual, ConfigKey: "repair-assessment", RepairAssessment: true},
			}, w.ReviewContracts[phase.Contract].Slots)
			require.Len(t, phase.Steps, 2)
			assert.Nil(t, phase.Steps[1].(*work.ManualReviewStep).Decision)
			pending := inspectTaskRunWorkflow(t, fixture, taskID).Pending
			require.NotNil(t, pending)
			assert.Equal(t, "manual_review", pending.Kind)
			assert.ElementsMatch(t, []string{"pause", "abort", "request_changes"}, pending.Responses)

			fixture.pipelines("other", map[string][]map[string]any{"other": {{"kind": "check", "name": "unrelated", "command": "must-not-run"}}})
			_, stderr = fixture.run("a\nq\n", "task", "run", taskID)
			assert.Contains(t, stderr, "◆ REVIEW · resumed\n  Attempt: 3\n")
			resumedLimitIdx := strings.Index(stderr, "\n  ! Autonomous repair limit reached\n")
			resumedStepIdx := strings.Index(stderr, "\n  ◇ 2/2 · repair-assessment · manual\n")
			require.NotEqual(t, -1, resumedLimitIdx)
			require.NotEqual(t, -1, resumedStepIdx)
			assert.Less(t, resumedLimitIdx, resumedStepIdx)
			assert.Contains(t, stderr, "    ⏸ Review paused\n      Resume with: orpheus task run "+taskID+"\n")
			assert.Equal(t, 1, strings.Count(stderr, "Review paused"))
			assert.NotContains(t, stderr, "✓ Approved")
			assert.NotContains(t, stderr, "Submitted manual review")
			paused, _ := fixture.loadFinalTask(taskID)
			assert.Equal(t, snapshot.Work, paused.Work, "invalid approval and pausing leave the exact scope and assessment unchanged")
			assert.Len(t, fixture.agent.launches, 4)

			fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "pass\n") })
			_, repairAssessStderr, err := fixture.runError("b\n", "task", "run", taskID)
			require.ErrorContains(t, err, `review pipeline "default" does not match a configured review pipeline`)
			assert.Contains(t, repairAssessStderr, "    ↩ Sent back for changes\n")
			assert.NotContains(t, repairAssessStderr, "Sent back for changes (")
			assert.NotContains(t, repairAssessStderr, "Submitted manual review")
			retained, _ := fixture.loadFinalTask(taskID)
			require.Len(t, fixture.agent.launches, 4, "missing pipeline must stop dispatch")
			assert.Equal(t, snapshot.Runs, retained.Runs)
			assert.Equal(t, "second fix still failing\n", repo.worktrees[taskWorkflowRepoRoot].files["filters.conf"])
			answered := retained.Work.ActiveWorkflow().Phases[latest.Address.Phase].(*work.ReviewPhase)
			assert.Equal(t, phase.Scope, answered.Scope)
			decision := answered.Steps[1].(*work.ManualReviewStep).Decision
			require.IsType(t, &work.RequestedChanges{}, decision)
			assert.Equal(t, []work.FindingRef{{Phase: latest.Address.Phase, Step: 0, Finding: 0}}, decision.(*work.RequestedChanges).Targets)

			fixture.pipelines("default", map[string][]map[string]any{"default": {{"kind": "check", "name": "unit", "command": "candidate-check"}}})
			fixture.budget(2)
			stdout, stderr = fixture.run("", "task", "run", taskID)
			require.Contains(t, stderr, "◆ PUBLICATION\n", stderr)
			repaired, _ := fixture.loadFinalTask(taskID)
			require.Len(t, repaired.Runs, 5)
			assertPRDelivered(t, repaired)
		})
	}
}

func TestIntegrationWorkflowTaskReviewResumedAutonomousFollowUpPreservesSelectedImplementer(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
	fixture.checkFixtureFile(repo, "filters.conf", "pass\n")
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}, {"kind": "check", "name": "status", "command": "candidate-check"}}})
	fixture.budget(4)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "fail\n") })
	fixture.configureImplementer("selected", agent.Profile{Command: "unused-implementer"})
	original, repair := aCompletion(), aRepairCompletion()
	fixture.agent.outcomes[0].completion = &original
	fixture.queueRepair(repo, repair, func(w *memoryWorktree) { w.write("filters.conf", "pass\n") })
	fixture.mustExecute("task", "start", "--repo-root", "--agent", "selected", taskID)
	runStdout, runStderr := fixture.run("", "task", "run", taskID)
	is.Contains(runStdout, "Recorded completion for "+taskID)
	is.Contains(runStderr, "  ◇ 1/2 · approval · manual\n    ⏸ Review paused\n")
	is.Equal("fail\n", repo.worktrees[taskWorkflowRepoRoot].files["filters.conf"])

	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "other"}, map[string]agent.Profile{"selected": {Command: "unused-implementer"}, "other": {Command: "unused-other"}})

	reviewStdout, reviewStderr := fixture.run("a\nk\na\n", "task", "run", taskID)
	is.Contains(reviewStdout, "Recorded completion for "+taskID)
	is.Contains(reviewStderr, "◆ REVIEW · resumed\n")
	is.Contains(reviewStderr, "  ◇ 1/2 · approval · manual\n    ✓ Approved\n")
	is.Contains(reviewStderr, "    ✗ Kept as blocker\n")
	is.Contains(reviewStderr, "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: selected\n  Follow-up: R1 · finding 1\n")
	is.Contains(reviewStderr, "◆ PUBLICATION\n")
	is.NotContains(reviewStderr, "repair-assessment")
	is.Equal("pass\n", repo.worktrees[taskWorkflowRepoRoot].files["filters.conf"])

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	is.Equal("selected", state.Runs[0].Execution.Agent)
	is.Equal("selected", state.Runs[1].Execution.Agent)
	must.NotNil(state.Runs[1].Execution.Launch)
	is.Equal(taskstate.AgentLaunchFresh, state.Runs[1].Execution.Launch.Mode)
	is.Contains(state.Runs[1].Execution.Launch.FallbackReason, "raw command")
	history, _ := fixture.mustExecute("task", "show", taskID, "--history", "--json")
	is.Contains(history, "Run attempt 2 started (fresh); resume fallback:")
	is.Contains(history, "raw command")
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal([]int{0}, state.Runs[1].ReviewFollowUp.FindingIndexes)
	must.Len(state.Reviews, 2)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	assertPRDelivered(t, state)
}

func assertPRDelivered(t *testing.T, state taskstate.TaskState) *work.PublicationPhase {
	t.Helper()
	w := state.Work.ActiveWorkflow()
	external, ok := w.LastPhase().(*work.ExternalReviewPhase)
	require.True(t, ok, "passed review continues to external PR review")
	plan := w.Phases[external.Publication.Phase].(*work.PublicationPhase)
	require.NotNil(t, plan.Consent)
	require.IsType(t, &work.PullRequestDelivery{}, plan.Delivery)
	assert.Equal(t, fixturePRURL, plan.Delivery.(*work.PullRequestDelivery).PullRequest.URL)
	return plan
}

func TestIntegrationWorkflowTaskReviewManualContextShowsOriginalAndLatestFollowUpCompletion(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "original\n") })
	checkout := fixture.captureImplementationBeforeReview(taskID, repo)
	// Keep authored messages distinct so review cannot show a stale repair.
	fixture.budget(3)
	first, latest := aRepairCompletion(), aRepairCompletion()
	first.CommitSubject, first.CommitBody = "First fix", "Addressed the first review blocker."
	latest.CommitSubject, latest.CommitBody = "Latest fix", "Addressed the most recent review blocker."
	fixture.queueRepair(repo, first, func(w *memoryWorktree) { w.write("first.txt", "first\n") })
	fixture.queueRepair(repo, latest, func(w *memoryWorktree) { w.write("latest.txt", "latest\n") })
	var seenRevisions []int
	fixture.options.Dependencies.Terminal.AssessReview = func(input io.Reader, p review.ManualStepPrompt) (review.ManualResult, error) {
		seenRevisions = append(seenRevisions, len(p.Revisions))
		if len(p.Revisions) == 3 {
			is.Equal("feat: add search filters", p.Revisions[0].Subject)
			is.Equal("Filter search results by repository.", p.Revisions[0].Completion.CommitBody)
			is.Equal("Apply the repository filter before paginating results.", p.Revisions[0].Completion.TechnicalExplanation)
			is.Equal("First fix", p.Revisions[1].Subject)
			is.Equal("Latest fix", p.Revisions[2].Subject)
			is.Equal("Addressed the most recent review blocker.", p.Revisions[2].Completion.CommitBody)
			is.Equal("Validate the repository before querying.", p.Revisions[2].Completion.TechnicalExplanation)
			full, _, since := p.Comparisons(3)
			is.Equal(checkout.initial, full.From)
			is.Equal(checkout.head, full.To)
			is.Equal(p.Revisions[1].Commit, since.From)
			files, err := p.Files(full)
			require.NoError(t, err)
			require.Len(t, files, 3)
			is.Equal("latest.txt", files[2].Path)
		}
		return scriptedAssessment(input, p)
	}
	_, stderr := fixture.run("b\nb\na\n", "task", "run", taskID)
	require.Equal(t, []int{1, 2, 3}, seenRevisions, "manual review must observe all three accumulated revisions")
	is.NotContains(stderr, "TECHNICAL EXPLANATION")
	is.Contains(stderr, "R3 (")
	is.Contains(stderr, "◆ PUBLICATION\n")

	saved, _ := fixture.loadFinalTask(taskID)
	message := checkout.commits[saved.Runs[0].Completion.Commit].message
	is.Equal("feat: add search filters\n\nFilter search results by repository.", message)
}

func TestIntegrationWorkflowTaskReviewQuitPausesAndResumeRepairsBeforePublication(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "original\n") })
	checkout := fixture.captureImplementationBeforeReview(taskID, repo)
	script := fixture.withReviewCommands()
	first := script.check("scope", checkResult{}, checkResult{})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "scope", "command": first}, {"kind": "manual", "name": "approval"}}})
	fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "fixed\n") })
	stdout, stderr := fixture.run("q\n", "task", "run", taskID)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "  ◇ 2/2 · approval · manual\n    ⏸ Review paused\n")
	paused, item := fixture.loadFinalTask(taskID)
	require.Len(t, paused.Reviews, 1)
	require.Equal(t, taskstate.ReviewStatusWaitingForManual, paused.Reviews[0].Status)
	require.Len(t, paused.Reviews[0].Steps, 2)
	require.Empty(t, paused.Reviews[0].Findings, "pause does not submit the draft blocker")
	owner := paused.Reviews[0].Steps[1].Address
	manual := paused.Work.Workflows[0].Phases[owner.Phase].(*work.ReviewPhase).Steps[*owner.Step].(*work.ManualReviewStep)
	assert.Nil(t, manual.Decision)
	assert.Len(t, fixture.agent.launches, 1)
	assert.Equal(t, []string{"scope"}, script.checkCalls)
	assertTaskNotPublished(t, paused, item)

	stdout, stderr = fixture.run("b\na\n", "task", "run", taskID)
	assert.Contains(t, stdout, "Recorded completion for "+taskID)
	assert.Contains(t, stderr, "◆ REVIEW · resumed\n")
	assert.Contains(t, stderr, "  ◇ 2/2 · approval · manual\n    ↩ Sent back for changes\n")
	assert.Contains(t, stderr, "◆ PUBLICATION\n")
	assert.NotContains(t, stderr, "Existing blocking findings")
	final, item := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 2)
	require.Len(t, final.Reviews, 2)
	assert.Equal(t, paused.Reviews[0].StartedAt, final.Reviews[0].StartedAt)
	assert.True(t, owner.Equal(final.Reviews[0].Steps[1].Address))
	assert.IsType(t, &work.RequestedChanges{}, final.Work.Workflows[0].Phases[owner.Phase].(*work.ReviewPhase).Steps[*owner.Step].(*work.ManualReviewStep).Decision)
	assert.Empty(t, final.Runs[1].ReviewFollowUp.FindingIndexes)
	assert.Equal(t, []string{"scope", "scope"}, script.checkCalls, "resumption skips completed scope check; repair starts a fresh pipeline")
	assert.Len(t, fixture.agent.launches, 2)
	assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	assertPRDelivered(t, final)
	assert.Equal(t, checkout.head, repo.originHeads[checkout.branch])
}

func TestIntegrationWorkflowTaskReviewRepairAntigravityResumesAndFallsBack(t *testing.T) {
	t.Run("resumes compatible Antigravity conversation with --conversation", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		fixture := newCommandWorkflow(t).withTaskRunner()
		taskID := fixture.withAntigravityTaskReadyForRepair("agy-impl")
		sessions := fixture.resumeAntigravitySession(taskID, "agy-conv-1")

		runStdout, _ := fixture.run("", "task", "run", taskID)
		is.Contains(runStdout, "Recorded completion for "+taskID)

		reviewStdout, reviewStderr := fixture.run("b\na\n", "task", "run", taskID)
		is.Contains(reviewStdout, "Recorded completion for "+taskID)
		is.Contains(reviewStderr, "◆ PUBLICATION\n")
		is.Contains(reviewStderr, "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: agy-impl\n  Follow-up: R1\n  Session: reused from attempt 1 (agy-conv-1)\n")
		is.NotContains(reviewStderr, "◆ IMPLEMENTATION · resumed", "session reuse must not be presented as workflow resumption")

		is.Equal(1, sessions.inspectCalls)
		must.Len(sessions.captures, 2)
		must.NotNil(sessions.captures[1].Launch)
		is.Equal(taskstate.AgentLaunchResumed, sessions.captures[1].Launch.Mode)
		is.Equal(&sessions.session, sessions.captures[1].Launch.SourceSession)
		must.Len(fixture.agent.launches, 2)
		repairLaunch := fixture.agent.launches[1]
		is.Equal("agy", repairLaunch.command.Command)
		must.GreaterOrEqual(len(repairLaunch.command.Args), 2)
		is.Equal([]string{"--conversation", "agy-conv-1"}, repairLaunch.command.Args[:2])

		state, _ := fixture.loadFinalTask(taskID)
		must.Len(state.Runs, 2)
		repairRun := state.Runs[1]
		is.Equal("antigravity", repairRun.Execution.Harness)
		must.NotNil(repairRun.Execution.Launch)
		is.Equal(taskstate.AgentLaunchResumed, repairRun.Execution.Launch.Mode)
		is.Equal(1, repairRun.Execution.Launch.SourceRunAttempt)
		is.Equal(&state.Runs[0].Address, repairRun.Execution.Launch.SourceExecution)
		must.NotNil(repairRun.Execution.Launch.SourceSession)
		is.Equal(sessions.session, *repairRun.Execution.Launch.SourceSession)
		must.NotNil(repairRun.Execution.Session)
		is.Equal(sessions.session, *repairRun.Execution.Session)
		is.Equal("gemini-4-neon-high", repairRun.Execution.ObservedModel)
		must.NotNil(repairRun.Execution.Usage)
		is.Equal(22_800, repairRun.Execution.Usage.TotalTokens)
		must.NotNil(repairRun.Execution.UsageCost)
		is.Equal(int64(49_500), repairRun.Execution.UsageCost.AmountMicroUSD)
		is.Equal(taskstate.UsageCaptureCaptured, repairRun.Execution.UsageCapture.Status)
		is.Equal("matched_resumed_antigravity_session", repairRun.Execution.UsageCapture.Reason)

		stats, _ := fixture.mustExecute("task", "stats", taskID)
		is.Contains(stats, "LAUNCH_MODE")
		is.Regexp(`resumed\s+run 1 / session agy-conv-1`, stats)
	})

	t.Run("falls back to fresh launch with reason when Antigravity conversation log is missing", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		fixture := newCommandWorkflow(t).withTaskRunner()
		taskID := fixture.withAntigravityTaskReadyForRepair("agy-impl")
		sessions := fixture.failAntigravityResumeSession(taskID, "agy-conv-missing", errors.New("session log is unavailable"))

		runStdout, _ := fixture.run("", "task", "run", taskID)
		is.Contains(runStdout, "Recorded completion for "+taskID)

		reviewStdout, reviewStderr := fixture.run("b\na\n", "task", "run", taskID)
		is.Contains(reviewStdout, "Recorded completion for "+taskID)
		is.Contains(reviewStderr, "◆ PUBLICATION\n")
		freshBlock := "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: agy-impl\n  Follow-up: R1\n"
		is.Contains(reviewStderr, freshBlock)
		is.NotContains(reviewStderr, freshBlock+"  Session:", "fresh fallback must not claim session reuse")
		is.NotContains(reviewStderr, "Captured agent usage", "unknown usage capture must omit confirmation")

		is.Equal(1, sessions.inspectCalls)
		must.Len(sessions.captures, 2)
		must.NotNil(sessions.captures[1].Launch)
		is.Equal(taskstate.AgentLaunchFresh, sessions.captures[1].Launch.Mode)
		must.Len(fixture.agent.launches, 2)
		is.NotContains(fixture.agent.launches[1].command.Args, "--conversation")
		state, _ := fixture.loadFinalTask(taskID)
		must.Len(state.Runs, 2)
		repairRun := state.Runs[1]
		must.NotNil(repairRun.Execution.Launch)
		is.Equal(taskstate.AgentLaunchFresh, repairRun.Execution.Launch.Mode)
		is.Contains(repairRun.Execution.Launch.FallbackReason, "session log is unavailable")
		is.Equal(taskstate.UsageCaptureUnknown, repairRun.Execution.UsageCapture.Status)
		is.Equal("no_matching_antigravity_session", repairRun.Execution.UsageCapture.Reason)
	})
}
