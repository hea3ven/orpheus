//go:build integration

package cli_test

import (
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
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
	stdout, stderr := fixture.run("k\n", "task", "run", "--repo-root", taskID)

	is.Contains(stdout, "Review passed for "+taskID)
	is.Contains(stdout, "publication awaits explicit authorization")
	is.Contains(stderr, "Review blocked for "+taskID+" by check \"status\".")
	is.Contains(stderr, "Autonomous review follow-up for "+taskID+" targets review attempt 1 finding(s) 1.")
	is.NotContains(stderr, "Autonomous review attempt budget exhausted")
	is.Equal("pass\n", repo.worktrees[taskWorkflowRepoRoot].files["filters.conf"])
	checkout := repo.worktrees[taskWorkflowRepoRoot]
	must.NotNil(checkout)
	state, finalTask := fixture.loadFinalTask(taskID)
	is.Empty(finalTask.OrpheusMetadata().PRURL)
	must.Len(state.Runs, 2)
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
	assertUnconsentedPublication(t, state)
	w := &state.Work.Workflows[0]
	must.Len(w.Phases, 6)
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
	is.Equal(state.Runs[0].Completion.Commit, checkout.commits[checkout.head].parent)
	is.Equal(checkout.head, state.Runs[1].Completion.Commit)
	scope := w.Phases[4].(*work.ReviewPhase).Scope
	is.Equal(work.OutputRef{Phase: 3}, scope.Output)
	is.Equal(&work.OutputRef{Phase: 1}, scope.DeltaFrom)
	is.Contains(scope.Requirements, "An open task")
	is.Equal(checkout.initial, w.Context().Baseline.Commit)
	is.Len(checkout.commits, 3)
	is.NotContains(repo.originHeads, checkout.branch)
	must.NotNil(w.FeatureCompletion())
	is.Equal("feat: original feature intent", w.FeatureCompletion().CommitSubject)
}

func TestIntegrationWorkflowTaskRunAttachedManualBlockerRepairsAndApprovalPreparesUnconsentedPublication(t *testing.T) {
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
	stdout, stderr, err := fixture.runError("b\nManual blocker\nRepair the implementation before approval.\nApply the fix.\nf\na\n", "task", "run", "--repo-root", taskID)

	must.NoError(err)
	is.Contains(stdout, "Recorded completion for "+taskID)
	is.Contains(stdout, "Review passed for "+taskID)
	is.Contains(stderr, "-- STEP: implement (agent) --")
	is.Contains(stderr, "-- STEP: repair-findings (agent) --")
	is.Contains(stderr, "-- STEP: approval (manual)")
	is.Contains(stderr, "Review blocked for "+taskID+".")
	is.Contains(stderr, "Autonomous review follow-up for "+taskID+" targets review attempt 1 finding(s) 1.")
	is.NotContains(stdout, "starting a fresh review")
	is.NotContains(stdout, "launching targeted repair")
	is.NotContains(stderr, "Resume with `orpheus task run "+taskID+"`")
	checkout := repo.worktrees[taskWorkflowRepoRoot]
	must.NotNil(checkout)
	is.Contains(stderr, "TASK CHANGES SINCE BASELINE\n"+checkout.initial+" -> "+checkout.head+"\noriginal.txt\nrepair.txt")
	is.Contains(stderr, "GIT STATUS --SHORT (LIVE CHECKOUT)\n(clean)")

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	must.Len(state.Reviews, 2)
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal(1, state.Runs[1].ReviewFollowUp.ReviewAttempt)
	is.Equal([]int{0}, state.Runs[1].ReviewFollowUp.FindingIndexes)
	is.Equal(2, state.Reviews[0].Findings[0].TargetedByRunAttempt)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	assertUnconsentedPublication(t, state)
	w := &state.Work.Workflows[0]
	prior := w.Phases[2].(*work.ReviewPhase)
	current := w.Phases[4].(*work.ReviewPhase)
	is.Equal("main", prior.Scope.Destination.Branch, "review retains the workflow destination")
	is.IsType(&work.RequestedChanges{}, prior.Steps[1].(*work.ManualReviewStep).Decision)
	is.Equal(&work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial}, current.Scope.Destination, "approval cannot rewrite automated review scope")
	is.IsType(&work.ApprovedReview{}, current.Steps[1].(*work.ManualReviewStep).Decision)
	is.IsType(&work.PullRequestTarget{}, w.Phases[5].(*work.PublicationPhase).Target)
	is.Equal([]string{"scope-check", "scope-check"}, script.checkCalls)
	is.NotContains(repo.originHeads, checkout.branch)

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
	_, _, err = fixture.runError("q\n", "task", "run", taskID)
	must.NoError(err)
	final, _ := fixture.loadFinalTask(taskID)
	is.Equal(state.Reviews, final.Reviews, "requirement edits preserve review evidence without rerunning checks")
	is.Equal(state.Runs, final.Runs, "requirement edits do not launch another agent")
	is.Equal(state.Work, final.Work, "requirement edits alone do not append phases or change the pending decision")
	is.Equal([]string{"scope-check", "scope-check"}, script.checkCalls)
	view = inspectTaskRunWorkflow(t, fixture, taskID)
	must.NotNil(view.Pending)
	is.Equal(workflow.InteractionPublication, view.Pending.ID.Kind)
	is.Equal("pull-request", view.Publication.Flow)
	is.Equal(priorReview, view.Publication.Review)
	is.Equal(work.InputReviewed, view.Publication.Input.Provenance)
	is.Equal(checkout.head, view.Revision.Code.Commit, "requirement edits preserve the reviewed output")
	is.Equal("main", view.Publication.Destination.Branch)
	is.Equal(checkout.initial, view.Publication.Destination.Commit)
	assertUnconsentedPublication(t, final)
	is.NotContains(repo.originHeads, checkout.branch)

}

func TestIntegrationWorkflowTaskReviewManualBlockerExhaustsBudgetWithoutExtraLaunch(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "original\n") })
	fixture.captureImplementationBeforeReview(taskID, repo)
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}}})
	fixture.budget(2)
	fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "one repair\n") })
	stdout, stderr := fixture.run(strings.Join([]string{
		"b", "First blocker", "Fix the first issue.", "Repair it.", "f",
		"b", "Second blocker", "Fix the second issue.", "Repair it.", "f", "",
	}, "\n"), "task", "run", taskID)

	is.Contains(stdout, "Recorded completion for "+taskID)
	is.Equal(2, strings.Count(stderr, "Review blocked for "+taskID+"."))
	is.Contains(stderr, "-- STEP: repair-findings (agent) --")
	is.Contains(stderr, "Autonomous review attempt budget exhausted for "+taskID+" after 2 review attempt(s).")
	is.NotContains(stderr, "run attempt 3")

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	must.Len(state.Reviews, 2)
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal(1, state.Runs[1].ReviewFollowUp.ReviewAttempt)
	is.Equal([]int{0}, state.Runs[1].ReviewFollowUp.FindingIndexes)
	is.Equal(2, state.Reviews[0].Findings[0].TargetedByRunAttempt)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusBlocked, latest.Status)
	is.True(latest.AutonomousBudgetExhausted)
	is.Zero(latest.Findings[0].TargetedByRunAttempt)
}

func TestIntegrationWorkflowTaskRunPreservedManualBlockerExhaustsFreshBudget(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "original\n") })
	fixture.captureImplementationBeforeReview(taskID, repo)
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}}})
	fixture.budget(1)
	fixture.run("b\nManual blocker\nRepair before approval.\nFix it.\nf\n", "task", "run", taskID)
	stdout, stderr := fixture.run("", "task", "run", taskID)

	is.Empty(stdout)
	is.Contains(stderr, "Autonomous review attempt budget exhausted for "+taskID+" after 1 review attempt(s).")
	is.Len(fixture.agent.launches, 1)

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 1)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.True(latest.AutonomousBudgetExhausted)
	is.Zero(latest.Findings[0].TargetedByRunAttempt)
}

func TestIntegrationWorkflowTaskRunAutonomousReviewLoopExhaustsPersistentCheckBlockers(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
	fixture.checkFixtureFile(repo, "filters.conf", "pass\n")
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "unit", "command": "candidate-check"}}})
	fixture.budget(2)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "fail\n") })
	fixture.configureImplementer("repairer", agent.Profile{Command: "unused-implementer"})
	original, repair := aCompletion(), aRepairCompletion()
	fixture.agent.outcomes[0].completion = &original
	fixture.queueRepair(repo, repair, func(w *memoryWorktree) { w.write("filters.conf", "still failing\n") })
	stdout, stderr := fixture.run("k\nk\n", "task", "run", "--repo-root", taskID)

	is.Contains(stdout, "Recorded completion for "+taskID)
	is.NotContains(stdout, "Review passed for "+taskID)
	is.Equal(2, strings.Count(stderr, "Review blocked for "+taskID+" by check \"unit\"."))
	is.Contains(stderr, "Autonomous review follow-up for "+taskID+" targets review attempt 1 finding(s) 1.")
	is.Contains(stderr, "Autonomous review attempt budget exhausted for "+taskID+" after 2 review attempt(s).")

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	must.Len(state.Reviews, 2)
	is.Equal(2, state.Reviews[0].Findings[0].TargetedByRunAttempt)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusBlocked, latest.Status)
	is.True(latest.AutonomousBudgetExhausted)
	must.Len(latest.Findings, 1)
	is.Zero(latest.Findings[0].TargetedByRunAttempt)
	is.Empty(taskstate.FinalizationFacts(state).Commit)

	showStdout, showStderr := fixture.run("", "task", "show", "review", taskID, "2")
	is.Empty(showStderr)
	is.Contains(showStdout, "Autonomous review: attempt budget exhausted")
	is.Contains(showStdout, "Workflow next action: targeted_repair")

	taskStdout, taskStderr := fixture.run("", "task", "show", taskID, "--history")
	is.Empty(taskStderr)
	is.Contains(taskStdout, "Review attempt 2 blocked (autonomous review budget exhausted)")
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
	runStdout, runStderr := fixture.run("", "task", "run", "--repo-root", "--agent", "selected", taskID)
	is.Contains(runStdout, "Recorded completion for "+taskID)
	is.Contains(runStderr, "Review for "+taskID+" is waiting for manual step \"approval\"")
	is.Equal("fail\n", repo.worktrees[taskWorkflowRepoRoot].files["filters.conf"])

	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "other"}, map[string]agent.Profile{"selected": {Command: "unused-implementer"}, "other": {Command: "unused-other"}})

	reviewStdout, reviewStderr := fixture.run("a\nk\na\n", "task", "run", taskID)
	is.Contains(reviewStdout, "Review passed for "+taskID)
	is.Contains(reviewStderr, "Resuming review attempt 1 at manual step \"approval\".")
	is.Contains(reviewStderr, "Review blocked for "+taskID+" by check \"status\".")
	is.Contains(reviewStderr, "Autonomous review follow-up for "+taskID+" targets review attempt 1 finding(s) 1.")
	is.NotContains(reviewStderr, "Autonomous review attempt budget exhausted")
	is.Equal("pass\n", repo.worktrees[taskWorkflowRepoRoot].files["filters.conf"])

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	is.Equal("selected", state.Runs[0].Execution.Agent)
	is.Equal("selected", state.Runs[1].Execution.Agent)
	must.NotNil(state.Runs[1].Execution.Launch)
	is.Equal(taskstate.AgentLaunchFresh, state.Runs[1].Execution.Launch.Mode)
	is.Contains(state.Runs[1].Execution.Launch.FallbackReason, "raw command")
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal([]int{0}, state.Runs[1].ReviewFollowUp.FindingIndexes)
	must.Len(state.Reviews, 2)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	assertUnconsentedPublication(t, state)
}

func assertUnconsentedPublication(t *testing.T, state taskstate.TaskState) {
	t.Helper()
	require.NotNil(t, state.Work)
	w := &state.Work.Workflows[len(state.Work.Workflows)-1]
	plan, ok := w.LastPhase().(*work.PublicationPhase)
	require.True(t, ok, "passed review prepares immutable publication intent")
	assert.Nil(t, plan.Consent, "approval is not publication authorization")
	assert.Nil(t, plan.Delivery, "retaining local commits is not publication")
	assert.Empty(t, taskstate.FinalizationFacts(state).Commit)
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
	stdout, stderr := fixture.run("b\nFirst blocker\nRepair one.\nFix one.\nf\nb\nSecond blocker\nRepair two.\nFix two.\nf\na\n", "task", "run", taskID)

	is.Contains(stderr, "○ ORIGINAL COMPLETION\nfeat: add search filters")
	is.Contains(stderr, "LOCAL COMMIT BODY\nFilter search results by repository.")
	is.Contains(stderr, "TECHNICAL EXPLANATION\nApply the repository filter before paginating results.")
	is.Contains(stderr, "● LATEST FIX COMPLETION\nLatest fix")
	is.Contains(stderr, "LOCAL COMMIT BODY\nAddressed the most recent review blocker.")
	is.Contains(stderr, "TECHNICAL EXPLANATION\nValidate the repository before querying.")
	is.NotContains(stderr, "Latest completion: Latest fix")
	is.NotContains(stderr, "Latest fix completion: First fix")
	is.Contains(stdout, "Review passed for "+taskID)

	message := checkout.commits[checkout.commits[checkout.commits[checkout.head].parent].parent].message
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
	stdout, stderr := fixture.run("b\nBug\nMust fix\nPatch it\nq\n", "task", "run", taskID)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "Review paused for "+taskID)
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

	stdout, stderr = fixture.run("b\nBug\nMust fix\nPatch it\nf\na\n", "task", "run", taskID)
	assert.Contains(t, stdout, "Review passed for "+taskID)
	assert.Contains(t, stderr, "Resuming review attempt 1 at manual step \"approval\"")
	assert.NotContains(t, stderr, "Existing blocking findings")
	final, item := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 2)
	require.Len(t, final.Reviews, 2)
	assert.Equal(t, paused.Reviews[0].StartedAt, final.Reviews[0].StartedAt)
	assert.True(t, owner.Equal(final.Reviews[0].Steps[1].Address))
	assert.IsType(t, &work.RequestedChanges{}, final.Work.Workflows[0].Phases[owner.Phase].(*work.ReviewPhase).Steps[*owner.Step].(*work.ManualReviewStep).Decision)
	assert.Equal(t, []int{0}, final.Runs[1].ReviewFollowUp.FindingIndexes)
	assert.Equal(t, 2, final.Reviews[0].Findings[0].TargetedByRunAttempt)
	assert.Equal(t, []string{"scope", "scope"}, script.checkCalls, "resumption skips completed scope check; repair starts a fresh pipeline")
	assert.Len(t, fixture.agent.launches, 2)
	assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	assertUnconsentedPublication(t, final)
	assert.NotContains(t, repo.originHeads, checkout.branch)
}
