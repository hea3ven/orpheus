//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func extractPhaseHeadings(stderr string) []string {
	var headings []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "◆ ") {
			headings = append(headings, line)
		}
	}
	return headings
}

func TestIntegrationWorkflowProgressAnnouncesTaskAndAllSixPhaseEntriesIncludingRepairAndResume(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	pr := f.withPRDelivery(repo)
	f.withWorktreeCleanup(repo)
	f.checkFixtureFile(repo, "filters.conf", "pass\n")
	f.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindCheck, Name: "unit", Command: "candidate-check"},
		{Kind: review.KindAgentReview, Name: "architecture", Agent: "scout"},
		{Kind: review.KindManual, Name: "approval"},
	})
	f.budget(4)
	f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "pass\n") })
	f.configureAgentProfiles(
		agent.AgentDefaults{Implementer: "builder", Reviewer: "scout"},
		map[string]agent.Profile{
			"builder": {Command: "implementer"},
			"scout":   {Command: "reviewer"},
		},
	)
	firstCompletion := aCompletion()
	firstCompletion.PublicationCommitSubject = firstCompletion.CommitSubject
	firstCompletion.PublicationCommitBody = "Initial PR description."
	f.agent.outcomes[0].completion = &firstCompletion
	f.agent.outcomes = append(f.agent.outcomes,
		semanticAgentOutcome{review: true, findings: []taskstate.ReviewFinding{aBlockingFinding()}},
	)
	f.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "pass\n") })
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{review: true})

	// Run 1: Preparation -> Implementation -> Review (send-back) -> Implementation -> Review (pass) -> Publication -> External Review.
	branch, worktreeDir := f.expectedTarget(taskID)
	baseline := repo.originHeads["main"]
	_, stderr1 := f.run("a\n", "task", "run", taskID)

	banner := taskID + "  An open task"
	assert.Equal(t, 1, strings.Count(stderr1, banner), "admitted task banner appears once per invocation")
	assert.Less(t, strings.Index(stderr1, banner), strings.Index(stderr1, "◆ PREPARATION"), "task banner precedes first phase")
	assert.Equal(t, []string{
		"◆ PREPARATION",
		"◆ IMPLEMENTATION",
		"◆ REVIEW",
		"◆ IMPLEMENTATION",
		"◆ REVIEW",
		"◆ PUBLICATION",
		"◆ EXTERNAL REVIEW",
	}, extractPhaseHeadings(stderr1))
	prepBlock := strings.Join([]string{
		"◆ PREPARATION",
		"  ✓ Created branch " + branch,
		"  ✓ Created worktree " + worktreeDir,
		"  ✓ Marked task in progress",
		"  ✓ Established baseline " + baseline[:7],
	}, "\n")
	assert.Contains(t, stderr1, prepBlock+"\n\n◆ IMPLEMENTATION\n", "fresh dedicated preparation reports separate branch and worktree outcomes, activation, and saved baseline before Implementation")
	assert.NotContains(t, stderr1, "Baseline: ", "fresh preparation establishes baseline as an outcome, not pre-existing context")
	assert.Contains(t, stderr1, "◆ IMPLEMENTATION\n  Implementer: builder\n", "first implementation announces selected implementer without Attempt: 1")
	assert.NotContains(t, stderr1, "Attempt: 1\n", "first implementation omits redundant Attempt: 1")
	assert.Contains(t, stderr1, "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: builder\n  Follow-up: R1\n", "follow-up implementation announces saved attempt, implementer, and follow-up revision")
	assert.Equal(t, 2, strings.Count(stderr1, "✓ Agent finished successfully ("), "each completed implementation emits one timed success result")

	savedAfterRun1, _ := f.loadFinalTask(taskID)
	activeRun1 := savedAfterRun1.Work.ActiveWorkflow()
	externalRun1, ok := activeRun1.LastPhase().(*work.ExternalReviewPhase)
	require.True(t, ok)
	pubPhase1 := activeRun1.Phases[externalRun1.Publication.Phase].(*work.PublicationPhase)
	pubContext := strings.Join([]string{
		"◆ PUBLICATION",
		"  Flow: Pull request (ready for review)",
		"  Destination: origin/main",
		"  Input: R1 (" + pubPhase1.Input.Code.Commit[:7] + ")",
	}, "\n")
	assert.Contains(t, stderr1, pubContext+"\n")
	assert.Equal(t, 1, strings.Count(stderr1, "  ✓ Squashed changes into public commit "+pubPhase1.Operation.Public.Commit[:7]+"\n"))
	assert.NotContains(t, stderr1, "  Reviewed: ")
	assert.NotContains(t, stderr1, "  Public commit: ")
	assert.NotContains(t, stderr1, "Destination changed since review")
	assert.NotContains(t, stderr1, "Packaging changed tree")

	// Existing inspection text and JSON remain intact on stdout.
	showText, showErr := f.run("", "task", "show", "workflow", taskID)
	assert.Empty(t, showErr)
	assert.Contains(t, showText, "== EXTERNAL REVIEW ==")
	showJSON := readWorkflowInspection(t, f.workflowFixture, taskID)
	assert.Equal(t, "external_review", showJSON["phase"])

	// Run 2: Resume after PR merge -> External Review (resumed) -> Finalization (fresh).
	pr.state = pullrequest.StateMerged
	_, stderr2 := f.run("", "task", "run", taskID)

	assert.Equal(t, 1, strings.Count(stderr2, banner), "resumed invocation announces task once")
	assert.Less(t, strings.Index(stderr2, banner), strings.Index(stderr2, "◆ EXTERNAL REVIEW · resumed"))
	assert.Equal(t, []string{
		"◆ EXTERNAL REVIEW · resumed",
		"◆ FINALIZATION",
	}, extractPhaseHeadings(stderr2))
}

func TestIntegrationWorkflowProgressDistinguishesGenuineResumptionAndAttachedPrompt(t *testing.T) {
	t.Run("initial finalization after direct delivery is not marked resumed until saved", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _, direct := f.withCapturedDirectInput()

		backend := &publicationSourceFault{memoryTaskBackend: f.backend}
		depErr := errors.New("finalization backend unavailable")
		failFinalizationBackend := false
		direct.beforePush = func(string, string, string) {
			failFinalizationBackend = true
		}
		f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			if failFinalizationBackend {
				failFinalizationBackend = false
				return nil, depErr
			}
			return backend, nil
		}

		_, stderr1, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, depErr)
		assert.Contains(t, stderr1, "◆ PUBLICATION")
		assert.NotContains(t, stderr1, "◆ FINALIZATION", "dependency construction failure must not announce unentered phase")

		// Next invocation enters Finalization for the first time (LastPhase is DirectDelivery Publication, no FinalizationPhase yet).
		closeErr := errors.New("temporary close failure")
		backend.closeError = closeErr
		_, stderr2, err := f.runError("", "task", "run", id)
		require.ErrorIs(t, err, closeErr)
		assert.Equal(t, []string{"◆ FINALIZATION"}, extractPhaseHeadings(stderr2), "first Finalization entry after direct delivery is not a resumption")

		// Now FinalizationPhase exists in history; the retry is a genuine resumption.
		backend.closeError = nil
		_, stderr3 := f.run("", "task", "run", id)
		assert.Equal(t, []string{"◆ FINALIZATION · resumed"}, extractPhaseHeadings(stderr3))
	})

	t.Run("attached publication recovery prompt does not repeat task banner or phase heading", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _, _ := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		git.hook = func(*memoryWorktree) error {
			return errors.New("packaging interrupted")
		}

		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorContains(t, err, "packaging interrupted")
		git.hook = nil

		_, stderr := f.run("r\n", "task", "run", id)
		banner := id + "  An open task"
		assert.Equal(t, 1, strings.Count(stderr, banner), "attached recovery prompt must not repeat task banner")
		assert.Equal(t, []string{
			"◆ PUBLICATION · resumed",
			"◆ EXTERNAL REVIEW",
		}, extractPhaseHeadings(stderr))
	})
}

func TestIntegrationWorkflowProgressBatchSyncAnnouncesOnlyAdmittedTasks(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	second := f.createOpenTask("Second synced task")
	secondURL := "https://github.test/org/alpha/pull/43"
	branch, _ := f.expectedTarget(second)
	secondItem := syncTask(second, secondURL)
	secondItem.Title = "Second synced task"
	secondItem.Metadata[taskmodel.MetadataBranch] = branch
	secondItem.Metadata[taskmodel.MetadataWorktree] = taskWorkflowRepoRoot
	f.backend.tasks[second] = secondItem
	seedPublishedPollingTask(t, f.workflowFixture, "alpha", second, taskWorkflowRepoRoot, secondURL)
	f.pr.statuses = map[string]pullrequest.State{
		fixturePRURL: pullrequest.StateOpen,
		secondURL:    pullrequest.StateMerged,
	}

	skipped := f.createOpenTask("Skipped unpublished task")
	f.implementerEditsAndHandsOff(f.pr.repo, func(w *memoryWorktree) { w.write("skip.txt", "local\n") })
	f.captureImplementationBeforeReview(skipped, f.pr.repo)

	_, stderr := f.run("", "task", "sync")

	firstBanner := f.taskID + "  An open task"
	secondBanner := second + "  Second synced task"
	assert.Equal(t, 1, strings.Count(stderr, firstBanner))
	assert.Equal(t, 1, strings.Count(stderr, secondBanner))
	assert.NotContains(t, stderr, skipped, "skipped batch candidate must get no banner")
	assert.Equal(t, []string{
		"◆ EXTERNAL REVIEW · resumed",
		"◆ EXTERNAL REVIEW · resumed",
		"◆ FINALIZATION",
	}, extractPhaseHeadings(stderr))

	// Verify banner-before-phase ordering and invocation-scoped blank-line separation
	// between admitted batch tasks (legacy snapshot output adds its own trailing blank line,
	// so the shared progressRenderer's inter-task blank line produces three newlines before the second banner).
	firstBannerIdx := strings.Index(stderr, firstBanner+"\n\n◆ EXTERNAL REVIEW · resumed\n")
	secondBannerIdx := strings.Index(stderr, "\n\n\n"+secondBanner+"\n\n◆ EXTERNAL REVIEW · resumed\n")
	finalizationIdx := strings.Index(stderr, "◆ FINALIZATION\n")
	require.NotEqual(t, -1, firstBannerIdx, "first task banner must precede its resumed phase heading")
	require.NotEqual(t, -1, secondBannerIdx, "shared batch reporter must separate the second task banner from the prior task")
	require.NotEqual(t, -1, finalizationIdx)
	assert.Less(t, firstBannerIdx, secondBannerIdx)
	assert.Less(t, secondBannerIdx, finalizationIdx)
}

func TestIntegrationWorkflowProgressHandlesEarlyFailureDependencyFailureAndHeadingWriteErrors(t *testing.T) {
	t.Run("phase failure before reservation still announces the entered phase", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.configureReviewPipeline("strict", []review.Step{{Kind: review.KindManual, Name: "approval"}})
		f.mustExecute("task", "config", id, "--pipeline", "strict")
		f.configureReviewPipeline("standard", []review.Step{{Kind: review.KindManual, Name: "approval"}})

		_, stderr, err := f.runError("", "task", "run", id)
		require.ErrorContains(t, err, "strict")
		assert.Equal(t, []string{
			"◆ IMPLEMENTATION · resumed",
			"◆ REVIEW",
		}, extractPhaseHeadings(stderr))
		state, _ := f.loadFinalTask(id)
		assert.Empty(t, state.Reviews, "failure occurred before Review reservation")
	})

	t.Run("dependency construction failure before preparation does not announce preparation", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.mustExecute("task", "start", id)

		depErr := errors.New("preparation backend unavailable")
		failPreparationBackend := false
		baseFactory := f.options.Dependencies.TaskBackendFactory
		f.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			if failPreparationBackend {
				return nil, depErr
			}
			return baseFactory(source)
		}

		banner := id + "  An open task"
		var stderr bytes.Buffer
		err := f.runWithWriters("", io.Discard, &onMatchOutputWriter{
			target:  &stderr,
			trigger: banner,
			onMatch: func() { failPreparationBackend = true },
		}, "task", "run", id)
		require.ErrorIs(t, err, depErr)
		assert.Contains(t, stderr.String(), banner)
		assert.NotContains(t, stderr.String(), "◆ PREPARATION", "dependency construction failure must not announce unentered phase")
		assert.Len(t, repo.worktrees, 1, "dependency failure must not create a worktree")
		final, _ := f.loadFinalTask(id)
		assert.Empty(t, final.Runs)
		assert.Empty(t, final.Events)
		assert.Nil(t, final.Work.ActiveWorkflow().Context())
	})

	t.Run("failed task banner write stops before preparation starts", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)

		writeErr := errors.New("stderr closed before task banner")
		err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: id + "  An open task", err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, workflow.ErrProgressUnavailable)
		require.ErrorIs(t, err, writeErr)
		assert.Empty(t, f.agent.launches)
		assert.Len(t, repo.worktrees, 1, "preparation must not create worktree when task banner fails")
		final, _ := f.loadFinalTask(id)
		assert.Empty(t, final.Runs)
		assert.Empty(t, final.Events)
	})

	t.Run("failed phase heading write stops before phase work starts", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.configureReviewPipeline("standard", []review.Step{{Kind: review.KindCheck, Name: "unit", Command: "go test"}})
		checkRan := false
		f.options.Dependencies.ReviewEffects.RunCommand = func(review.CommandOptions) (*int, error) {
			checkRan = true
			return nil, nil
		}

		writeErr := errors.New("stderr closed before review")
		err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "◆ REVIEW", err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, workflow.ErrProgressUnavailable)
		require.ErrorIs(t, err, writeErr)
		assert.False(t, checkRan, "review check must not run after failed phase heading write")
		final, _ := f.loadFinalTask(id)
		assert.Empty(t, final.Reviews, "review phase must not be reserved after failed heading write")
		assert.IsType(t, &work.ImplementationPhase{}, final.Work.ActiveWorkflow().LastPhase())
	})

	t.Run("failed preparation context write stops before checkout starts", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.withAgentExitingWithoutCompletion(1)
		f.mustExecute("task", "run", id)

		_, worktreeDir := f.expectedTarget(id)
		delete(repo.worktrees, worktreeDir)
		baseline := repo.originHeads["main"]

		writeErr := errors.New("stderr closed before preparation baseline context")
		err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Baseline: " + baseline[:7], err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, writeErr)
		assert.Nil(t, repo.worktrees[worktreeDir], "failed baseline context write must stop before recreating worktree")
		assert.Len(t, f.agent.launches, 1)
	})

	t.Run("failed implementation context write stops before agent launch and records failed start", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.configureImplementer("builder", agent.Profile{Command: "unused-agent"})
		captures := 0
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			captures++
			return aCapturedPiUsage()
		}

		writeErr := errors.New("stderr closed before implementation context")
		err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Implementer: builder", err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, writeErr)
		assert.Empty(t, f.agent.launches, "agent must not launch after failed implementation context write")
		assert.Zero(t, captures, "usage capture must not run when launch was prevented")
		final, _ := f.loadFinalTask(id)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, taskstate.RunStatusFailed, final.Runs[0].Status)
		assert.Zero(t, final.Runs[0].Execution.ChildPID)
		assertEventTypes(t, final.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunStartFailed)
	})
}

func TestIntegrationWorkflowProgressPreparationIncompleteFailureAndMissingWorktreeRecreation(t *testing.T) {
	t.Run("incomplete checkout failure after branch creation does not manufacture successes", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		addErr := errors.New("directory already exists")
		git := &failingAddWorktreeGit{memoryWorktreeRepo: repo, addErr: addErr}
		f.options.Dependencies.DispatchGit = git
		f.withAgentExitingWithoutCompletion(1)
		branch, worktreeDir := f.expectedTarget(id)
		baseline := repo.originHeads["main"]

		_, stderr1, err := f.runError("", "task", "run", id)
		require.ErrorIs(t, err, addErr)
		assert.Contains(t, stderr1, "◆ PREPARATION\n")
		assert.NotContains(t, stderr1, "Created branch", "incomplete checkout observation must not fabricate branch creation")
		assert.NotContains(t, stderr1, "Created worktree")
		assert.NotContains(t, stderr1, "Marked task in progress")
		assert.NotContains(t, stderr1, "Established baseline")
		assert.NotEmpty(t, repo.refs["refs/heads/"+branch], "branch already existed when AddWorktree failed")
		assert.Nil(t, repo.worktrees[worktreeDir])

		// Retry after resolving the worktree obstacle recreates on the existing branch without claiming branch creation.
		git.addErr = nil
		_, stderr2 := f.run("", "task", "run", id)
		expected := strings.Join([]string{
			"◆ PREPARATION",
			"  ✓ Recreated worktree " + worktreeDir + " on " + branch,
			"  ✓ Marked task in progress",
			"  ✓ Established baseline " + baseline[:7],
		}, "\n")
		assert.Contains(t, stderr2, expected+"\n\n◆ IMPLEMENTATION\n")
		assert.NotContains(t, stderr2, "Created branch")
	})

	t.Run("missing established worktree probes silently then reports recreation with baseline context", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		branch, worktreeDir := f.expectedTarget(id)
		baseline := repo.originHeads["main"]
		f.withAgentExitingWithoutCompletion(2)
		f.mustExecute("task", "run", id)

		// Advance HEAD beyond baseline and remove the worktree directory so reuseOnly probes and retries coordinated creation.
		checkout, err := repo.checkout(worktreeDir)
		require.NoError(t, err)
		checkout.write("work.txt", "progress\n")
		laterHead := f.commitOperatorChanges(checkout, "Later commit")
		require.NotEqual(t, baseline, laterHead)
		delete(repo.worktrees, worktreeDir)

		_, stderr := f.run("", "task", "run", id)
		expected := strings.Join([]string{
			"◆ PREPARATION",
			"  Baseline: " + baseline[:7],
			"",
			"  ✓ Recreated worktree " + worktreeDir + " on " + branch,
		}, "\n")
		assert.Contains(t, stderr, expected+"\n\n◆ IMPLEMENTATION\n")
		assert.Equal(t, 1, strings.Count(stderr, "Baseline: "), "baseline context is not repeated after reuse probe")
		assert.NotContains(t, stderr, "Baseline: "+laterHead[:7], "baseline context shows original baseline, not current HEAD")
		assert.NotContains(t, stderr, "Created branch")
		assert.NotContains(t, stderr, "Marked task in progress")
		assert.NotContains(t, stderr, "Established baseline")
	})
}

type failingAddWorktreeGit struct {
	*memoryWorktreeRepo
	addErr error
}

func (g *failingAddWorktreeGit) AddWorktree(ctx context.Context, repoRoot, worktreePath, branch string) error {
	if g.addErr != nil {
		return g.addErr
	}
	return g.memoryWorktreeRepo.AddWorktree(ctx, repoRoot, worktreePath, branch)
}

type onMatchOutputWriter struct {
	target  io.Writer
	trigger string
	onMatch func()
}

func (w *onMatchOutputWriter) Write(p []byte) (int, error) {
	if w.onMatch != nil && strings.Contains(string(p), w.trigger) {
		w.onMatch()
	}
	return w.target.Write(p)
}
