//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewFreshBlockerDispositionsStartFreshCLIPipeline(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "initial\n") })
	checkout := fixture.captureImplementationBeforeReview(taskID, repo)
	// This journey starts from a new operator output with unresolved prior findings.
	store := workstate.NewStore(fixture.paths)
	priorState, err := store.Load("alpha", taskID)
	must.NoError(err)
	w := priorState.ActiveWorkflow()
	output, ok := w.LatestOutput()
	must.True(ok)
	at := time.Now().UTC()
	w.ReviewContracts = append(w.ReviewContracts, work.ReviewContract{PipelineKey: "prior", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "lint"}}})
	w.Phases = append(w.Phases, &work.ReviewPhase{
		Contract:  len(w.ReviewContracts) - 1,
		StartedAt: at,
		Scope:     work.ReviewScope{Requirements: "Check the filter", Output: output, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial}},
		Steps: []work.ReviewStep{&work.AgentReviewStep{
			Execution: work.AgentExecution{StartedAt: at, Process: &work.ExitedProcess{Code: fixtureExitCode(0), At: at}},
			Report: &work.ReviewReport{Findings: []work.Finding{
				{Classification: work.FindingBlocking, Title: "Lint failure", Description: "The new filter breaks lint."},
				{Classification: work.FindingBlocking, Title: "Compatibility risk", Description: "Older configurations omit the filter."},
			}},
		}},
	})
	_, err = store.Save(priorState, priorState.Version)
	must.NoError(err)
	checkout.write("operator.txt", "direct operator repair\n")
	continuation, err := fixture.taskStore.SeedImplementation("alpha", taskID, implementation.Reservation{Agent: "operator"})
	must.NoError(err)
	_, err = fixture.taskStore.CompleteImplementation(continuation.Address, taskstate.CompleteRunOptions{CommitSubject: "Fix lint", CommitBody: "Repair the configuration", PRDescription: "Search filters", TechnicalExplanation: "Validate the configuration"})
	must.NoError(err)
	_, err = fixture.taskStore.ObserveProcess(continuation.Address, &work.ExitedProcess{Code: fixtureExitCode(0), At: time.Now().UTC()}, 0)
	must.NoError(err)
	operatorCommit := fixture.commitOperatorChanges(checkout, "Fix lint")
	retainedRef := "refs/orpheus/revisions/alpha/" + taskID + "/0/3/output"
	must.NoError(repo.CreateRef(context.Background(), checkout.dir, retainedRef, operatorCommit))
	tree, err := repo.CommitTree(context.Background(), checkout.dir, operatorCommit)
	must.NoError(err)
	afterCont, err := store.Load("alpha", taskID)
	must.NoError(err)
	afterCont.ActiveWorkflow().LastPhase().(*work.ImplementationPhase).Output = &work.CodeOutput{
		CodeIdentity: work.CodeIdentity{Commit: operatorCommit, Tree: tree},
		RetainedRef:  retainedRef,
	}
	_, err = store.Save(afterCont, afterCont.Version)
	must.NoError(err)
	script := fixture.withReviewCommands()
	check := script.check("fresh-check", checkResult{stdout: "fresh pipeline\n"})
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "check", "name": "unit", "command": check}},
		"prior":    {{"kind": "agent_review", "name": "lint"}},
	})
	before, _ := fixture.loadFinalTask(taskID)
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	_, nonInteractiveStderr, err := fixture.runError("a\nVerified\nw\nAccepted\n", "task", "run", taskID)
	must.ErrorIs(err, review.ErrInteractionRequired)
	is.Contains(nonInteractiveStderr, "  ! Prior finding decision input unavailable\n    Resume with: orpheus task run "+taskID+"\n")
	preserved, _ := fixture.loadFinalTask(taskID)
	is.Equal(before, preserved)
	is.Empty(script.checkCalls)
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }

	_, interruptedStderr := fixture.run("q\n", "task", "run", taskID)
	is.Contains(interruptedStderr, "  ! Prior finding decisions interrupted; no fresh review started\n    Resume with: orpheus task run "+taskID+"\n")
	is.NotContains(interruptedStderr, "Fresh review blocker dispositions for ")
	afterInterrupted, _ := fixture.loadFinalTask(taskID)
	is.Equal(before, afterInterrupted)
	is.Empty(script.checkCalls)

	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceledOpts := fixture.options
	canceledOpts.Dependencies.ReviewCandidateGit = cancelAfterDirtyCheckGit{
		ReviewCandidateGit: fixture.options.Dependencies.ReviewCandidateGit,
		cancel:             cancel,
	}
	var canceledStderr bytes.Buffer
	canceledCmd := cli.NewRootCommandWithOptions(canceledOpts)
	canceledCmd.SetContext(cancelCtx)
	canceledCmd.SetIn(strings.NewReader("a\nVerified\nw\nAccepted\n"))
	canceledCmd.SetOut(io.Discard)
	canceledCmd.SetErr(&canceledStderr)
	canceledCmd.SetArgs([]string{"task", "run", taskID})
	err = canceledCmd.Execute()
	must.ErrorIs(err, context.Canceled)
	is.Contains(canceledStderr.String(), "  ! Prior finding decisions interrupted; no fresh review started\n    Resume with: orpheus task run "+taskID+"\n")
	is.NotContains(canceledStderr.String(), "Prior finding decision input unavailable")
	afterCanceled, _ := fixture.loadFinalTask(taskID)
	is.Equal(before, afterCanceled)
	is.Empty(script.checkCalls)

	// If saving the 2nd prior finding's disposition fails, the 1st disposition
	// remains durably saved and retry prompts only for the remaining 2nd blocker.
	secondReceiptErr := errors.New("second disposition receipt failed")
	fixture.rejectWorkWrite(taskID, secondReceiptErr, func(w *work.Workflow) bool {
		for _, phase := range w.Phases {
			rev, ok := phase.(*work.ReviewPhase)
			if !ok || len(rev.Steps) == 0 {
				continue
			}
			step, ok := rev.Steps[0].(*work.AgentReviewStep)
			if !ok || step.Report == nil || len(step.Report.Findings) < 2 {
				continue
			}
			if _, waived := step.Report.Findings[1].Disposition().(*work.WaivedFinding); waived {
				return true
			}
		}
		return false
	})
	_, _, err = fixture.runError("a\nVerified direct repair.\nw\nAccepted compatibility risk.\n", "task", "run", taskID)
	must.ErrorIs(err, secondReceiptErr)
	is.Empty(script.checkCalls, "failed 2nd disposition receipt must not start fresh review")
	partialState, _ := fixture.loadFinalTask(taskID)
	must.Len(partialState.Reviews, 1)
	is.Equal("Verified direct repair.", partialState.Reviews[0].Findings[0].AddressedManually)
	is.Empty(partialState.Reviews[0].Findings[1].Waiver, "failed receipt must not leak 2nd waiver")
	require.NoError(t, state.SetMemoryDataWriteError(fixture.paths, nil))

	// Fresh invocation prompts only for the remaining 2nd blocker and starts the fresh review.
	stdout, stderr := fixture.run("w\nAccepted compatibility risk.\n", "task", "run", taskID)

	is.Equal("fresh pipeline\n", stdout)
	is.Contains(stderr, "◆ PUBLICATION\n")
	is.Contains(stderr, "Open blocking findings from the latest review")
	is.NotContains(stderr, "Manual address reason", "retry must not re-prompt for the already saved 1st finding")
	is.Contains(stderr, "Waiver reason")
	is.Contains(stderr, "  ! Earlier finding 2 waived: Accepted compatibility risk.\n")
	loadedState, _ := fixture.loadFinalTask(taskID)
	must.Len(loadedState.Reviews, 2)
	prior := loadedState.Reviews[0]
	must.Len(prior.Findings, 2)
	is.Equal("Verified direct repair.", prior.Findings[0].AddressedManually)
	is.Equal("Accepted compatibility risk.", prior.Findings[1].Waiver)
	latest, ok := taskstate.LatestReview(loadedState)
	must.True(ok)
	is.Equal(2, latest.Attempt)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Empty(latest.Findings)
	assertPRDelivered(t, loadedState)
	show, _ := fixture.mustExecute("task", "show", "review", taskID, "1")
	is.Contains(show, "Outcome: passed_with_waivers")
}

func TestIntegrationWorkflowTaskReviewAutonomousFollowUpResumesCompatiblePiSession(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
	script := fixture.withReviewCommands()
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {
			{"kind": "manual", "name": "approval"},
			{"kind": "check", "name": "status", "command": script.check("status", checkResult{code: 7}, checkResult{})},
		},
	})
	fixture.budget(4)
	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "pi-impl"}, map[string]agent.Profile{
		"pi-impl": {Harness: "pi", Model: "gpt-5"},
	})
	var session taskstate.AgentSession
	var sessionStartedAt time.Time
	expectedSessionDir, err := fixture.paths.DataPath(filepath.Join("repos", "alpha", "sessions", taskID))
	must.NoError(err)
	fixture.options.Environment["PI_CODING_AGENT_DIR"] = "/fixture/private-pi"
	fixture.options.Dependencies.InspectResumeSession = func(harness string, recorded *taskstate.AgentSession, dir string, env map[string]string) (agent.ResumeSessionSnapshot, error) {
		must.Equal("pi", harness)
		must.Equal("/fixture/private-pi", env["PI_CODING_AGENT_DIR"])
		must.Equal(&session, recorded)
		must.Equal(taskWorkflowRepoRoot, dir)
		return agent.ResumeSessionSnapshot{
			Session: session, StartedAt: sessionStartedAt,
		}, nil
	}
	captures := 0
	var resumedCapture agent.UsageCaptureOptions
	fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		captures++
		if captures == 1 {
			sessionStartedAt = opts.StartedAt
			is.Equal("pi", opts.Harness)
			is.Equal(taskWorkflowRepoRoot, opts.ExecutionDir)
			is.Equal(expectedSessionDir, filepath.Dir(opts.SessionPath))
			is.Equal(".jsonl", filepath.Ext(opts.SessionPath))
			session = taskstate.AgentSession{ID: "session-1", LogPath: opts.SessionPath}
			return taskstate.RecordRunUsageOptions{
				Session:      &session,
				Usage:        &taskstate.AgentUsage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session"},
			}
		}
		resumedCapture = opts
		return taskstate.RecordRunUsageOptions{
			Session:      &session,
			Usage:        &taskstate.AgentUsage{InputTokens: 4, OutputTokens: 3, TotalTokens: 7},
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_resumed_pi_session"},
		}
	}
	implementation := aCompletion()
	repair := aRepairCompletion()
	fixture.agent.outcomes = append(fixture.agent.outcomes,
		semanticAgentOutcome{completion: &implementation, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("filters.conf", "initial implementation\n") })},
		semanticAgentOutcome{completion: &repair, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("filters.conf", "repaired\n") }),
			runCommands: func(options cli.CommandOptions) error {
				finding, _, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "task", "show", "review", taskID, "1", "--workflow", "1", "--json")
				must.NoError(err)
				is.Contains(finding, `"exit_code":7`)
				is.NotContains(fixture.agent.contexts[1], "exited with status 7.")
				return nil
			}},
	)

	fixture.mustExecute("task", "start", "--repo-root", "--agent", "pi-impl", taskID)
	runStdout, runStderr := fixture.run("", "task", "run", taskID)
	is.Contains(runStdout, "Recorded completion for "+taskID+"")
	is.Contains(runStderr, "  ◇ 1/2 · approval · manual\n    ⏸ Review paused\n")
	fixture.mustExecute("task", "config", taskID, "--interactive")
	reviewStdout, reviewStderr := fixture.run("a\nk\na\n", "task", "run", taskID)

	is.Contains(reviewStdout, "Recorded completion for "+taskID)
	is.Contains(reviewStderr, "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: pi-impl\n  Follow-up: R1 · finding 1\n")
	is.Contains(reviewStderr, "◆ PUBLICATION\n")
	must.Len(fixture.agent.launches, 2)
	must.Len(fixture.agent.contexts, 2)
	is.Contains(fixture.agent.contexts[0], "- **Implementation attempt:** 1")
	is.Contains(fixture.agent.contexts[0], "- **Interaction:** non-interactive")
	is.Contains(fixture.agent.launches[0].command.Args, "--print")
	resumed := fixture.agent.contexts[1]
	is.Contains(resumed, "- **Interaction:** interactive")
	is.NotContains(fixture.agent.launches[1].command.Args, "--print")
	is.Contains(resumed, "- **Implementation attempt:** 2")
	is.Contains(resumed, "- **Handoff for this attempt:** not recorded")
	is.Contains(resumed, "- **Publication content:** initialized and editable")
	is.Contains(resumed, "## Review follow-up")
	is.Contains(resumed, "orpheus task show review "+taskID+" 1 --workflow 1 --json")
	is.Contains(resumed, "An earlier effort's handoff does not satisfy this attempt")
	is.Contains(resumed, "Omit publication fields unless deliberately updating")
	is.NotContains(resumed, "The first handoff also requires")
	is.NotContains(resumed, implementation.PRDescription)
	is.Equal(session.LogPath, piSessionArgValue(t, fixture.agent.launches[0].command.Args))
	is.Equal(session.LogPath, piSessionArgValue(t, fixture.agent.launches[1].command.Args))
	is.NotContains(fixture.agent.launches[1].command.Args, "--name", "resumed Pi launch preserves original session name")
	must.NotNil(resumedCapture.Launch)
	is.Equal(taskstate.AgentLaunchResumed, resumedCapture.Launch.Mode)
	is.Equal(&session, resumedCapture.Launch.SourceSession)
	is.Empty(resumedCapture.SessionPath, "resumed Pi launch slices its source session rather than allocating a fresh path")
	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	is.Nil(state.Runs[0].Execution.Launch, "initial implementations must not select a prior session")
	must.NotNil(state.Runs[0].Completion)
	is.Equal(implementation.CommitSubject, state.Runs[0].Completion.CommitSubject)
	must.NotNil(state.Runs[1].Completion)
	is.Equal(repair.CommitSubject, state.Runs[1].Completion.CommitSubject)
	is.False(state.Runs[0].Execution.Interactive, "configuration changes leave history intact")
	is.True(state.Runs[1].Execution.Interactive, "the resumed session uses the current workflow setting")
	launch := state.Runs[1].Execution.Launch
	must.NotNil(launch)
	is.Equal(taskstate.AgentLaunchResumed, launch.Mode)
	is.Equal(1, launch.SourceRunAttempt)
	is.Equal(&state.Runs[0].Address, launch.SourceExecution)
	must.NotNil(launch.SourceSession)
	is.Equal(session, *launch.SourceSession)
	stats, _ := fixture.mustExecute("task", "stats", taskID)
	for _, column := range []string{"LAUNCH_MODE", "RESUME_SOURCE", "RESUME_FALLBACK"} {
		is.Contains(stats, column)
	}
	is.Regexp(`resumed\s+run 1 / session session-1`, stats)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
}

type cancelAfterDirtyCheckGit struct {
	review.ReviewCandidateGit
	cancel context.CancelFunc
}

func (g cancelAfterDirtyCheckGit) HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error) {
	dirty, err := g.ReviewCandidateGit.HasWorkingTreeChanges(ctx, dir)
	if err == nil && !dirty && g.cancel != nil {
		g.cancel()
	}
	return dirty, err
}
