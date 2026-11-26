//go:build integration

package cli_test

import (
	"context"
	"github.com/hea3ven/orpheus/internal/workfixture"
	reviewphase "github.com/hea3ven/orpheus/internal/workflow/review"
	"path/filepath"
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
	fixture := newReviewDispatchFixture(t, "op-auto")
	paths := fixture.paths
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "status", "command": fixture.candidateCheck()}}})
	fixture.budget(4)
	fixture.completingRepairs("repairer", 2, true)
	fixture.agent.outcomes[0].completion.CommitSubject = "feat: original feature intent"
	fixture.agent.outcomes[1].completion.CommitSubject = "fix: repair discovered issue"
	stdout, stderr := fixture.run("k\n", "task", "run", "--repo-root", "op-auto")

	is.Contains(stdout, "Review passed for op-auto")
	is.Contains(stdout, "publication awaits explicit authorization")
	is.Contains(stderr, "Review blocked for op-auto by check \"status\".")
	is.Contains(stderr, "Autonomous review follow-up for op-auto targets review attempt 1 finding(s) 1.")
	is.NotContains(stderr, "Autonomous review attempt budget exhausted")
	is.Equal("pass\n", fixture.candidate.contents)
	is.NotEmpty(fixture.candidate.head)
	finalTask, err := fixture.tasks.Get(context.Background(), "op-auto")
	must.NoError(err)
	is.Empty(finalTask.OrpheusMetadata().PRURL)
	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-auto.yaml"), &state))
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
	repair := w.Phases[3].(*work.ImplementationPhase)
	is.Equal("feat: original feature intent", first.Completion.CommitSubject)
	is.Equal("fix: repair discovered issue", repair.Completion.CommitSubject)
	is.Equal(&work.OutputRef{Phase: 1}, repair.Input)
	is.Equal([]work.FindingRef{{Phase: 2, Step: 0, Finding: 0}}, repair.TargetFindings)
	is.Equal("output-1", state.Runs[0].Completion.Commit)
	is.Equal("output-2", state.Runs[1].Completion.Commit)
	scope := w.Phases[4].(*work.ReviewPhase).Scope
	is.Equal(work.OutputRef{Phase: 3}, scope.Output)
	is.Equal(&work.OutputRef{Phase: 1}, scope.DeltaFrom)
	is.Contains(scope.Requirements, "Ready for review")
	is.Equal("initial-commit", w.Context().Baseline.Commit)
	is.Len(fixture.candidate.commits, 2)
	is.Empty(fixture.candidate.pushes)
	must.NotNil(w.FeatureCompletion())
	is.Equal("feat: original feature intent", w.FeatureCompletion().CommitSubject)
}

func TestIntegrationWorkflowTaskRunAttachedManualBlockerRepairsAndApprovalPreparesUnconsentedPublication(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewDispatchFixture(t, "op-manual")
	paths := fixture.paths
	scopeCheck := fixture.check("scope-check", checkResult{}, checkResult{})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "scope-check", "command": scopeCheck}, {"kind": "manual", "name": "approval"}}})
	fixture.candidate.destinationHeads = map[string]string{"main": "initial-commit", "release/final": "approved-destination-head"}
	fixture.budget(4)
	fixture.completingRepairs("repairer", 2, true)
	fixture.agent.outcomes[1].mutateCandidate = func() { fixture.candidate.contents = "manual blocker repaired\n" }
	fixture.candidate.diffStats = map[[2]string]string{
		{"initial-commit", "output-1"}: " original.txt | 1 +\n 1 file changed, 1 insertion(+)\n",
		{"initial-commit", "output-2"}: " original.txt | 1 +\n repair.txt | 1 +\n 2 files changed, 2 insertions(+)\n",
	}
	stdout, stderr, err := fixture.runError("b\nManual blocker\nRepair the implementation before approval.\nApply the fix.\nf\na\n", "task", "run", "--repo-root", "op-manual")

	must.NoError(err)
	is.Contains(stdout, "Recorded completion for op-manual")
	is.Contains(stdout, "Review passed for op-manual")
	is.Contains(stderr, "-- STEP: implement (agent) --")
	is.Contains(stderr, "-- STEP: repair-findings (agent) --")
	is.Contains(stderr, "-- STEP: approval (manual)")
	is.Contains(stderr, "Review blocked for op-manual.")
	is.Contains(stderr, "Autonomous review follow-up for op-manual targets review attempt 1 finding(s) 1.")
	is.NotContains(stdout, "starting a fresh review")
	is.NotContains(stdout, "launching targeted repair")
	is.NotContains(stderr, "Resume with `orpheus task run op-manual`")
	is.Contains(stderr, "TASK CHANGES SINCE BASELINE\ninitial-commit -> output-2\n original.txt | 1 +\n repair.txt | 1 +\n 2 files changed, 2 insertions(+)")
	is.Contains(stderr, "GIT STATUS --SHORT (LIVE CHECKOUT)\n(clean)")
	is.Equal([]diffStatRequest{
		{dir: taskWorkflowRepoRoot, baseline: "initial-commit", revision: "output-1"},
		{dir: taskWorkflowRepoRoot, baseline: "initial-commit", revision: "output-2"},
	}, fixture.candidate.diffStatRequests)

	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-manual.yaml"), &state))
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
	is.Equal(&work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}, current.Scope.Destination, "approval cannot rewrite automated review scope")
	is.IsType(&work.ApprovedReview{}, current.Steps[1].(*work.ManualReviewStep).Decision)
	is.IsType(&work.PullRequestTarget{}, w.Phases[5].(*work.PublicationPhase).Target)
	is.Equal([]string{"scope-check", "scope-check"}, fixture.checkCalls)
	is.Empty(fixture.candidate.pushes)

	view := fixture.inspectWorkflow("op-manual")
	priorReview := view.Publication.Review
	item := fixture.backend.tasks["op-manual"]
	item.Title = "Updated task title"
	item.Description = "Updated task description"
	item.AcceptanceCriteria = "Updated acceptance criteria"
	fixture.backend.tasks["op-manual"] = item
	registered := fixture.loadFinalRegistry()
	registered.Repos[0].DefaultBranch = "release/final"
	must.NoError(fixture.registryStore.Save(registered))
	_, _, err = fixture.runError("q\n", "task", "run", "op-manual")
	must.NoError(err)
	final, _ := fixture.loadFinalTask("op-manual")
	is.Equal(state.Reviews, final.Reviews, "requirement edits preserve review evidence without rerunning checks")
	is.Equal(state.Runs, final.Runs, "requirement edits do not launch another agent")
	is.Equal(state.Work, final.Work, "requirement edits alone do not append phases or change the pending decision")
	is.Equal([]string{"scope-check", "scope-check"}, fixture.checkCalls)
	view = fixture.inspectWorkflow("op-manual")
	must.NotNil(view.Pending)
	is.Equal(workflow.InteractionPublication, view.Pending.ID.Kind)
	is.Equal("pull-request", view.Publication.Flow)
	is.Equal(priorReview, view.Publication.Review)
	is.Equal(work.InputReviewed, view.Publication.Input.Provenance)
	is.Equal("output-2", view.Revision.Code.Commit, "requirement edits preserve the reviewed output")
	is.Equal("main", view.Publication.Destination.Branch)
	is.Equal("initial-commit", view.Publication.Destination.Commit)
	assertUnconsentedPublication(t, final)
	is.Empty(fixture.candidate.pushes)

}

func TestIntegrationWorkflowTaskReviewManualBlockerExhaustsBudgetWithoutExtraLaunch(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-manual-loop", "Manual loop", "Repair manual blockers.")
	paths := fixture.paths
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}}})
	fixture.budget(2)
	fixture.completingRepairs("repairer", 1, false)
	stdout, stderr := fixture.run(strings.Join([]string{
		"b", "First blocker", "Fix the first issue.", "Repair it.", "f",
		"b", "Second blocker", "Fix the second issue.", "Repair it.", "f", "",
	}, "\n"), "task", "run", "op-manual-loop")

	is.Contains(stdout, "Recorded completion for op-manual-loop")
	is.Equal(2, strings.Count(stderr, "Review blocked for op-manual-loop."))
	is.Contains(stderr, "-- STEP: repair-findings (agent) --")
	is.Contains(stderr, "Autonomous review attempt budget exhausted for op-manual-loop after 2 review attempt(s).")
	is.NotContains(stderr, "run attempt 3")

	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-manual-loop.yaml"), &state))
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
	fixture := newReviewWorkflowFixture(t, "op-manual-budget", "Manual budget", "Keep the manual blocker.")
	paths := fixture.paths
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}}})
	fixture.budget(1)
	runStore := workfixture.NewStore(paths)
	reviewAttempt, err := beginConfiguredFixtureReview(fixture, runStore, "op-manual-budget", reviewphase.Reservation{
		Pipeline: "standard"})
	must.NoError(err)
	reviewAttempt, err = runStore.SeedManual(reviewAttempt.Address, "approval")
	must.NoError(err)
	actor := reviewAttempt.Steps[len(reviewAttempt.Steps)-1].Address
	_, err = seedFixtureManualFinding(paths, actor, work.Finding{
		Classification: work.FindingBlocking, Title: "Manual blocker", Description: "Repair before approval.", Dispositions: []work.FindingDisposition{&work.RepairRequired{}},
	})
	must.NoError(err)
	_, err = runStore.SeedManualDecision(actor, taskstate.ReviewStatusBlocked)
	must.NoError(err)
	stdout, stderr := fixture.run("", "task", "run", "op-manual-budget")

	is.Empty(stdout)
	is.Contains(stderr, "Autonomous review attempt budget exhausted for op-manual-budget after 1 review attempt(s).")
	is.Empty(fixture.agent.launches)

	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-manual-budget.yaml"), &state))
	must.Len(state.Runs, 1)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.True(latest.AutonomousBudgetExhausted)
	is.Zero(latest.Findings[0].TargetedByRunAttempt)
}

func TestIntegrationWorkflowTaskRunAutonomousReviewLoopExhaustsPersistentCheckBlockers(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewDispatchFixture(t, "op-stubborn")
	paths := fixture.paths
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "unit", "command": fixture.candidateCheck()}}})
	fixture.budget(2)
	fixture.completingRepairs("repairer", 2, false)
	stdout, stderr := fixture.run("k\nk\n", "task", "run", "--repo-root", "op-stubborn")

	is.Contains(stdout, "Recorded completion for op-stubborn")
	is.NotContains(stdout, "Review passed for op-stubborn")
	is.Equal(2, strings.Count(stderr, "Review blocked for op-stubborn by check \"unit\"."))
	is.Contains(stderr, "Autonomous review follow-up for op-stubborn targets review attempt 1 finding(s) 1.")
	is.Contains(stderr, "Autonomous review attempt budget exhausted for op-stubborn after 2 review attempt(s).")

	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-stubborn.yaml"), &state))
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

	showStdout, showStderr := fixture.run("", "task", "show", "review", "op-stubborn", "2")
	is.Empty(showStderr)
	is.Contains(showStdout, "Autonomous review: attempt budget exhausted")
	is.Contains(showStdout, "Workflow next action: targeted_repair")

	taskStdout, taskStderr := fixture.run("", "task", "show", "op-stubborn")
	is.Empty(taskStderr)
	is.Contains(taskStdout, "Review attempt 2 blocked (autonomous review budget exhausted)")
}

func TestIntegrationWorkflowTaskReviewResumedAutonomousFollowUpPreservesSelectedImplementer(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewDispatchFixture(t, "op-resume")
	paths := fixture.paths
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}, {"kind": "check", "name": "status", "command": fixture.candidateCheck()}}})
	fixture.budget(4)
	fixture.completingRepairs("selected", 2, true)
	runStdout, runStderr := fixture.run("", "task", "run", "--repo-root", "--agent", "selected", "op-resume")
	is.Contains(runStdout, "Recorded completion for op-resume")
	is.Contains(runStderr, "Review for op-resume is waiting for manual step \"approval\"")
	is.Equal("fail\n", fixture.candidate.contents)

	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "other"}, map[string]agent.Profile{"selected": {Command: "unused-implementer"}, "other": {Command: "unused-other"}})

	reviewStdout, reviewStderr := fixture.run("a\nk\na\n", "task", "run", "op-resume")
	is.Contains(reviewStdout, "Review passed for op-resume")
	is.Contains(reviewStderr, "Resuming review attempt 1 at manual step \"approval\".")
	is.Contains(reviewStderr, "Review blocked for op-resume by check \"status\".")
	is.Contains(reviewStderr, "Autonomous review follow-up for op-resume targets review attempt 1 finding(s) 1.")
	is.NotContains(reviewStderr, "Autonomous review attempt budget exhausted")
	is.Equal("pass\n", fixture.candidate.contents)

	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-resume.yaml"), &state))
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
	fixture := newReviewWorkflowFixture(t, "op-main", "Original implementation", "Implemented the main task.")
	fixture.budget(3)
	fixture.completingRepairs("repairer", 2, false)
	fixture.agent.outcomes[0].completion.CommitSubject = "First fix"
	fixture.agent.outcomes[0].completion.CommitBody = "Addressed the first review blocker."
	fixture.agent.outcomes[1].completion.CommitSubject = "Latest fix"
	fixture.agent.outcomes[1].completion.CommitBody = "Addressed the most recent review blocker."
	stdout, stderr := fixture.run("b\nFirst blocker\nRepair one.\nFix one.\nf\nb\nSecond blocker\nRepair two.\nFix two.\nf\na\n", "task", "run", "op-main")

	is.Contains(stderr, "○ ORIGINAL COMPLETION\nOriginal implementation")
	is.Contains(stderr, "LOCAL COMMIT BODY\nImplemented the main task.")
	is.Contains(stderr, "TECHNICAL EXPLANATION\nTechnical explanation.")
	is.Contains(stderr, "● LATEST FIX COMPLETION\nLatest fix")
	is.Contains(stderr, "LOCAL COMMIT BODY\nAddressed the most recent review blocker.")
	is.Contains(stderr, "TECHNICAL EXPLANATION\nTechnical explanation.")
	is.NotContains(stderr, "Latest completion: Latest fix")
	is.NotContains(stderr, "Latest fix completion: First fix")
	is.Contains(stdout, "Review passed for op-main")

	message := fixture.candidate.commits[0]
	is.Equal("Original implementation\n\nImplemented the main task.", message)
}

func TestIntegrationWorkflowTaskReviewQuitPausesAndResumeRepairsBeforePublication(t *testing.T) {
	fixture := newReviewWorkflowFixture(t, "op-main", "Review pause", "Resume the same assessment and repair its findings.")
	first := fixture.check("scope", checkResult{}, checkResult{})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "scope", "command": first}, {"kind": "manual", "name": "approval"}}})
	fixture.completingRepairs("recorder", 1, false)
	stdout, stderr := fixture.run("b\nBug\nMust fix\nPatch it\nq\n", "task", "run", "op-main")
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "Review paused for op-main")
	paused, item := fixture.loadFinalTask("op-main")
	require.Len(t, paused.Reviews, 1)
	require.Equal(t, taskstate.ReviewStatusWaitingForManual, paused.Reviews[0].Status)
	require.Len(t, paused.Reviews[0].Steps, 2)
	require.Empty(t, paused.Reviews[0].Findings, "pause does not submit the draft blocker")
	owner := paused.Reviews[0].Steps[1].Address
	manual := paused.Work.Workflows[0].Phases[owner.Phase].(*work.ReviewPhase).Steps[*owner.Step].(*work.ManualReviewStep)
	assert.Nil(t, manual.Decision)
	assert.Empty(t, fixture.agent.launches)
	assert.Equal(t, []string{"scope"}, fixture.checkCalls)
	assertTaskNotPublished(t, paused, item)

	stdout, stderr = fixture.run("b\nBug\nMust fix\nPatch it\nf\na\n", "task", "run", "op-main")
	assert.Contains(t, stdout, "Review passed for op-main")
	assert.Contains(t, stderr, "Resuming review attempt 1 at manual step \"approval\"")
	assert.NotContains(t, stderr, "Existing blocking findings")
	final, item := fixture.loadFinalTask("op-main")
	require.Len(t, final.Runs, 2)
	require.Len(t, final.Reviews, 2)
	assert.Equal(t, paused.Reviews[0].StartedAt, final.Reviews[0].StartedAt)
	assert.True(t, owner.Equal(final.Reviews[0].Steps[1].Address))
	assert.IsType(t, &work.RequestedChanges{}, final.Work.Workflows[0].Phases[owner.Phase].(*work.ReviewPhase).Steps[*owner.Step].(*work.ManualReviewStep).Decision)
	assert.Equal(t, []int{0}, final.Runs[1].ReviewFollowUp.FindingIndexes)
	assert.Equal(t, 2, final.Reviews[0].Findings[0].TargetedByRunAttempt)
	assert.Equal(t, []string{"scope", "scope"}, fixture.checkCalls, "resumption skips completed scope check; repair starts a fresh pipeline")
	assert.Len(t, fixture.agent.launches, 1)
	assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	assertUnconsentedPublication(t, final)
	assert.Empty(t, fixture.candidate.pushes)
	assert.Empty(t, fixture.tasks.closed)
}
