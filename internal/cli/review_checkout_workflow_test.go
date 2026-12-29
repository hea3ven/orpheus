//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/reviewviewer"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowMutatingCheckOrViewerStopsBeforeDecisions(t *testing.T) {
	for _, kind := range []string{review.KindCheck, review.KindManual} {
		t.Run(kind, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout, selected := fixture.withOperatorReviewCommit()
			var movedCommit string
			if kind == review.KindManual {
				fixture.reviewers(semanticAgentOutcome{})
			} else {
				fixture.reviewers()
			}
			step := map[string]any{"kind": kind, "name": "mutator"}
			if kind == review.KindCheck {
				step["command"] = "mutation"
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {step,
				{"kind": "agent_review", "name": "after-mutation-check"},
			}})
			calls := 0
			fixture.options.Dependencies.ReviewEffects.RunCommand = func(review.CommandOptions) (*int, error) {
				calls++
				if calls == 1 {
					checkout.write("mutation.txt", "committed mutation\n")
					movedCommit = fixture.commitOperatorChanges(checkout, "Unexpected review commit")
					checkout.write("filters.conf", "staged mutation\n")
					checkout.stageWorkingFiles()
					checkout.write("filters.conf", "unstaged mutation\n")
					checkout.write("untracked.txt", "untracked mutation\n")
				}
				code := 0
				if kind == review.KindCheck {
					code = 1
					return &code, checkExit(code)
				}
				return &code, nil
			}
			if kind == review.KindManual {
				fixture.options.Dependencies.ReviewEffects.ViewDiff = func(reviewviewer.Request) ([]reviewviewer.Note, error) {
					_, err := fixture.options.Dependencies.ReviewEffects.RunCommand(review.CommandOptions{})
					return nil, err
				}
				fixture.options.Dependencies.Terminal.AssessReview = func(input io.Reader, prompt review.ManualStepPrompt) (review.ManualResult, error) {
					full, _, _ := prompt.Comparisons(1)
					_, err := prompt.ViewDiff(t.Context(), full, "", input)
					require.NoError(t, err)
					return threadAssessment(review.ManualApprove, review.ThreadEdits{}), nil
				}
			}
			verifyCalls := 0
			baseCapture := fixture.options.Dependencies.ReviewEffects.CaptureCandidate
			fixture.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
				check, err := baseCapture(ctx, dir, candidate, logger, attrs...)
				if err != nil {
					return nil, err
				}
				return func() error {
					verifyCalls++
					return check()
				}, nil
			}
			_, stderr, err := fixture.runError("q\n", "task", "run", taskID)
			require.ErrorContains(t, err, "changes preserved")
			assert.Equal(t, 1, verifyCalls, "step verification must run once without repeating on error recovery")
			assert.NotContains(t, stderr, "Decision for finding")
			assert.NotContains(t, stderr, "Review action")
			assert.Equal(t, 1, calls)
			assert.Equal(t, "unstaged mutation\n", checkout.files["filters.conf"])
			assert.Equal(t, "staged mutation\n", checkout.index["filters.conf"])
			assert.Equal(t, "untracked mutation\n", checkout.files["untracked.txt"])
			assert.Len(t, fixture.agent.launches, 1)
			phase := assertSelectedReviewStops(t, fixture, taskID, selected)
			require.NotNil(t, phase.CheckoutRecovery)
			assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
			switch step := phase.Steps[0].(type) {
			case *work.ManualReviewStep:
				assert.Equal(t, movedCommit, checkout.head)
				assert.Nil(t, step.Decision)
				assert.Len(t, step.ReadOnlyFailures, 1, "the final safety boundary records the violation once")
				assert.Nil(t, step.CommandResult)
			case *work.CheckStep:
				failIdx := strings.Index(stderr, "    ✗ Failed with exit code 1 (")
				recoveryIdx := strings.Index(stderr, "[r] Roll back")
				require.NotEqual(t, -1, failIdx)
				require.NotEqual(t, -1, recoveryIdx)
				assert.Less(t, failIdx, recoveryIdx, "failed mutating check outcome must precede checkout recovery prompt")
				assert.Equal(t, 1, strings.Count(stderr, "Failed with exit code 1"))
				assert.NotContains(t, stderr, "✓ Passed")
				assert.Equal(t, movedCommit, checkout.head)
				assert.Len(t, step.ReadOnlyFailures, 1, "an internal check must not duplicate the final safety receipt")
				assert.Equal(t, 1, *step.Result.ExitCode)
				require.Len(t, step.Findings, 1)
				assert.Equal(t, "Check \"mutator\" failed", step.Findings[0].Title)

				// The committed mutation must not be adopted as an operator fix.
				_, retryOutput, err := fixture.runError("q\n", "task", "run", taskID)
				require.ErrorContains(t, err, "changes preserved")
				assert.Contains(t, retryOutput, "    Restoration target: refs/heads/"+checkout.branch+" at "+selected+"\n")
				assert.Contains(t, retryOutput, "  ! Checkout left untouched; changes preserved in "+checkout.dir+"\n    Resume with: orpheus task run "+taskID+"\n")
				assert.NotContains(t, retryOutput, "Selected review commit:")
				assert.Equal(t, phase, assertSelectedReviewStops(t, fixture, taskID, selected))
				assert.Equal(t, movedCommit, checkout.head)
				assert.Equal(t, 1, calls)
				assert.Equal(t, "staged mutation\n", checkout.index["filters.conf"])
			}
			if kind == review.KindManual {
				assertFreshManualReviewAfterRollback(t, fixture, taskID, checkout, selected)
				assert.Equal(t, 2, calls)
			}
		})
	}
}

func assertFreshManualReviewAfterRollback(t *testing.T, f *taskWorkflowFixture, taskID string, checkout *memoryWorktree, selected string) {
	t.Helper()
	_, _, err := f.runError("r\n", "task", "run", taskID)
	require.ErrorContains(t, err, "review remains failed")
	restored := assertSelectedReviewStops(t, f, taskID, selected)
	require.NotNil(t, restored.CheckoutRecovery.RestoredAt)
	assert.Equal(t, selected, checkout.head)
	want := map[string]string{"filters.conf": "alpha\n", "operator-change.txt": "Operator extension\n"}
	assert.Equal(t, want, checkout.files)
	assert.Equal(t, want, checkout.index)

	f.run("\na\n", "task", "run", taskID)

	retried, _ := f.loadFinalTask(taskID)
	require.Len(t, retried.Reviews, 2)
	assert.Equal(t, taskstate.ReviewStatusFailed, retried.Reviews[0].Status)
	assert.Equal(t, restored, retried.Work.ActiveWorkflow().Phases[retried.Reviews[0].Address.Phase])
	assert.Equal(t, taskstate.ReviewStatusPassed, retried.Reviews[1].Status)
	assert.Len(t, f.agent.launches, 2)
	assert.Equal(t, selected, assertPRDelivered(t, retried).Input.Code.Commit)
}

func TestIntegrationWorkflowSelectedRevisionStopsOnCommitMove(t *testing.T) {
	for _, tc := range []struct {
		name, input                   string
		onEntry, interrupted, restore bool
		missingResult                 bool
	}{
		{name: "explicit rollback", input: "r\n", restore: true},
		{name: "quit", input: "q\n"},
		{name: "next step entry", onEntry: true},
		{name: "next step after interruption", onEntry: true, interrupted: true},
		{name: "retry interrupted check", onEntry: true, interrupted: true, missingResult: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout, selected := f.withOperatorReviewCommit()
			var movedCommit string
			moveHead := func() {
				// A new commit with the same tree defeats content-only checks.
				movedCommit = f.commitOperatorChanges(checkout, "Move HEAD without changing files")
			}
			f.pipelines("standard", map[string][]map[string]any{"standard": {
				{"kind": "check", "name": "first", "command": "first"},
				{"kind": "check", "name": "next", "command": "next"},
			}})
			var checkCalls []string
			f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
				checkCalls = append(checkCalls, opts.Step.Name)
				if !tc.onEntry {
					moveHead()
				}
				return fixtureExitCode(0), nil
			}
			if tc.onEntry && !tc.interrupted {
				capture := f.options.Dependencies.ReviewEffects.CaptureCandidate
				var captures int
				f.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
					captures++
					if captures == 2 {
						moveHead()
					}
					return capture(ctx, dir, candidate, logger, attrs...)
				}
			}
			if tc.interrupted {
				// The operator moved HEAD after the first check reservation,
				// either before or after its result was saved.
				var exit *int
				if !tc.missingResult {
					exit = fixtureExitCode(0)
				}
				seedSelectedReviewFirstCheck(t, f, taskID, checkout, exit)
				moveHead()
			}

			_, stderr, err := f.runError(tc.input, "task", "run", taskID)

			if tc.interrupted {
				assert.Empty(t, checkCalls, "resume must refuse before running a check")
			} else {
				assert.Equal(t, []string{"first"}, checkCalls)
			}
			require.NotEmpty(t, movedCommit)
			wantHead := movedCommit
			if tc.restore {
				wantHead = selected
			}
			assert.Equal(t, wantHead, checkout.head)
			assert.Equal(t, wantHead, checkout.refs["refs/heads/"+checkout.branch])
			assert.Equal(t, checkout.filesAt(selected), checkout.filesAt(movedCommit), "this is a commit-only change")
			assert.Equal(t, checkout.initial, checkout.refs["refs/heads/main"], "recovery leaves the destination branch alone")
			phase := assertSelectedReviewStops(t, f, taskID, selected)
			if tc.interrupted {
				require.ErrorContains(t, err, "checkout identity mismatch")
				require.NotNil(t, phase.AdmissionFailure)
				assert.Nil(t, phase.CheckoutRecovery, "entry refusal must not offer destructive recovery")

				require.NoError(t, checkout.resetTo(checkout.branch, selected))
				f.run("", "task", "run", taskID)
				retried, _ := f.loadFinalTask(taskID)
				require.Len(t, retried.Reviews, 2)
				assert.Equal(t, taskstate.ReviewStatusFailed, retried.Reviews[0].Status)
				assert.Len(t, retried.Reviews[0].Steps, 1)
				assert.Equal(t, taskstate.ReviewStatusPassed, retried.Reviews[1].Status)
				assert.Equal(t, []string{"first", "next"}, checkCalls)
				return
			}
			if tc.onEntry {
				require.ErrorContains(t, err, "admit committed review revision")
				assert.NotNil(t, phase.AdmissionFailure)
				return
			}
			require.ErrorContains(t, err, "changes preserved")
			assert.Contains(t, stderr, "    Restoration target: refs/heads/"+checkout.branch+" at "+selected+"\n")
			require.NotNil(t, phase.CheckoutRecovery)
			if tc.restore {
				assert.NotNil(t, phase.CheckoutRecovery.RestoredAt)
				assert.Contains(t, stderr, "  ! Checkout restored. The review step remains failed; no approval or publication was authorized.\n    Retry with: orpheus task run "+taskID+"\n")
			} else {
				assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
				assert.Contains(t, stderr, "  ! Checkout left untouched; changes preserved in "+checkout.dir+"\n    Resume with: orpheus task run "+taskID+"\n")
			}
		})
	}
}

func seedSelectedReviewFirstCheck(t *testing.T, f *taskWorkflowFixture, taskID string, checkout *memoryWorktree, exit *int) {
	t.Helper()
	state, _ := f.loadFinalTask(taskID)
	workflow := state.Work.ActiveWorkflow()
	ref, ok := workflow.LatestOutput()
	require.True(t, ok)
	input, err := workflow.Output(ref)
	require.NoError(t, err)
	selected, err := review.SelectReviewRevision(context.Background(), checkout, review.ReviewRevisionRequest{
		Directory: checkout.dir, Branch: checkout.branch, Ref: "refs/orpheus/fixture-review",
		Comparison: revisions.Record{Commit: input.Commit, Tree: input.Tree, RetainedRef: input.RetainedRef},
	})
	require.NoError(t, err)
	revision := selected.Revision
	attempt, err := f.taskStore.SeedReview("alpha", taskID, review.Reservation{
		Pipeline: "standard",
		Contract: work.ReviewContract{PipelineKey: "standard", Slots: []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "first"}, {Kind: work.ReviewCheck, ConfigKey: "next"}}},
		Scope: work.ReviewScope{
			Requirements: "Make the requested change.", Output: ref,
			Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial},
			Selected:    &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: revision.Commit, Tree: revision.Tree}, RetainedRef: revision.RetainedRef},
		},
	})
	require.NoError(t, err)
	_, err = f.taskStore.ObserveStep("alpha", taskID, attempt.Attempt, review.StepObservation{
		Address: attempt.Address, Kind: review.KindCheck, Name: "first", ExitCode: exit,
	})
	require.NoError(t, err)
}

func TestIntegrationWorkflowManualReviewCanRestartAfterResumeAdmissionFails(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, selected := f.withOperatorReviewCommit()
	f.pipelines("standard", map[string][]map[string]any{"standard": {
		{"kind": "manual", "name": "inspect"},
	}})
	f.run("q\n", "task", "run", taskID)
	paused, _ := f.loadFinalTask(taskID)
	require.Len(t, paused.Reviews, 1)
	require.Equal(t, taskstate.ReviewStatusWaitingForManual, paused.Reviews[0].Status)
	movedCommit := f.commitOperatorChanges(checkout, "Move HEAD before resuming")

	_, _, err := f.runError("a\n", "task", "run", taskID)

	require.ErrorContains(t, err, "checkout identity mismatch")
	failed := assertSelectedReviewStops(t, f, taskID, selected)
	require.NotNil(t, failed.AdmissionFailure)
	require.Nil(t, failed.Steps[0].(*work.ManualReviewStep).Decision)
	assert.Equal(t, movedCommit, checkout.head)
	assert.Nil(t, failed.CheckoutRecovery)

	require.NoError(t, checkout.resetTo(checkout.branch, selected))
	f.run("a\n", "task", "run", taskID)

	retried, _ := f.loadFinalTask(taskID)
	require.Len(t, retried.Reviews, 2)
	assert.Equal(t, taskstate.ReviewStatusFailed, retried.Reviews[0].Status)
	assert.Equal(t, failed, retried.Work.ActiveWorkflow().Phases[retried.Reviews[0].Address.Phase])
	assert.Equal(t, taskstate.ReviewStatusPassed, retried.Reviews[1].Status)
	assertPRDelivered(t, retried)
}

func TestIntegrationWorkflowCanceledRecoveryKeepsChoiceForContinuation(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "mutator", "command": "mutation"}}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fixture.options.Dependencies.ReviewEffects.RunCommand = func(review.CommandOptions) (*int, error) {
		checkout.write("filters.conf", "canceled mutation\n")
		cancel()
		return fixtureExitCode(-1), checkExit(-1)
	}
	var canceledStderr bytes.Buffer
	command := cli.NewRootCommandWithOptions(fixture.options)
	command.SetIn(strings.NewReader("r\n"))
	command.SetOut(io.Discard)
	command.SetErr(&canceledStderr)
	command.SetContext(ctx)
	command.SetArgs([]string{"task", "run", taskID})
	err := command.Execute()
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, canceledStderr.String(), "    ! Check canceled (")
	assert.Contains(t, canceledStderr.String(), "      Retry with: orpheus task run "+taskID+"\n")
	assert.Equal(t, 1, strings.Count(canceledStderr.String(), "Check canceled"))
	assert.NotContains(t, canceledStderr.String(), "Terminated by signal")
	assert.NotContains(t, canceledStderr.String(), "Failed to start")
	assert.NotContains(t, canceledStderr.String(), "Failed with exit code")
	assert.NotContains(t, canceledStderr.String(), "✓ Passed")
	loaded, item := fixture.loadFinalTask(taskID)
	phase := loaded.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	require.NotNil(t, phase.CheckoutRecovery)
	assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
	assert.Equal(t, "canceled mutation\n", checkout.files["filters.conf"])
	assertTaskNotPublished(t, loaded, item)
	for _, when := range []string{"while choosing", "during restoration"} {
		ctx, cancel := context.WithCancel(t.Context())
		var stderr bytes.Buffer
		options := fixture.options
		input := io.Reader(strings.NewReader("r\n"))
		if when == "while choosing" {
			input = cancelingAnswer{Reader: input, cancel: cancel}
		} else {
			options.Dependencies.ReviewEffects.RestoreCandidate = func(_ context.Context, dir string, candidate review.CommittedCandidate) error {
				assert.Equal(t, checkout.dir, dir)
				assert.Equal(t, checkout.head, candidate.Identity.Commit)
				assert.Equal(t, "refs/heads/"+checkout.branch, candidate.Identity.Ref)
				cancel()
				return context.Canceled
			}
		}
		command := cli.NewRootCommandWithOptions(options)
		command.SetContext(ctx)
		command.SetOut(io.Discard)
		command.SetErr(&stderr)
		command.SetArgs([]string{"task", "run", taskID})
		command.SetIn(input)
		err := command.Execute()
		cancel()
		require.ErrorIs(t, err, context.Canceled)
		assert.NotContains(t, stderr.String(), "Checkout restored.")
		if when == "during restoration" {
			assert.Contains(t, stderr.String(), "  ! Checkout restoration canceled; changes may remain in "+checkout.dir+"\n")
		} else {
			assert.Contains(t, stderr.String(), "  ! Checkout recovery canceled; changes preserved in "+checkout.dir+"\n")
		}
		after, _ := fixture.loadFinalTask(taskID)
		candidate := after.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.NotNil(t, candidate.CheckoutRecovery)
		assert.Nil(t, candidate.CheckoutRecovery.RestoredAt)
		assert.Equal(t, phase.Steps, candidate.Steps)
		assert.Equal(t, "canceled mutation\n", checkout.files["filters.conf"])
		if when == "during restoration" {
			require.Len(t, candidate.CheckoutRecovery.Failures, 1)
			assert.Equal(t, context.Canceled.Error(), candidate.CheckoutRecovery.Failures[0].Reason)
		} else {
			assert.Equal(t, loaded, after)
		}
	}
	_, stderr, err := fixture.runError("r\n", "task", "run", taskID)
	require.ErrorContains(t, err, "review remains failed")
	assert.Contains(t, stderr, "  ! Checkout restored. The review step remains failed; no approval or publication was authorized.\n    Retry with: orpheus task run "+taskID+"\n")
	assert.Equal(t, "alpha\n", checkout.files["filters.conf"])
	assert.Equal(t, checkout.files, checkout.index)
	assert.Equal(t, taskstate.ReviewStatusFailed, loadLatestReview(t, fixture, taskID).Status)
}

func TestIntegrationWorkflowZeroExitCheckFailingFinalVerificationNeverClaimsPass(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := f.withCapturedImplementation()
	f.forceInteractiveReviewOutput(80)
	f.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindCheck, Name: "unit", Command: "mutating-zero-exit"},
		{Kind: review.KindCheck, Name: "later-check", Command: "must-not-run"},
	})

	verifyCalls := 0
	baseCapture := f.options.Dependencies.ReviewEffects.CaptureCandidate
	f.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
		check, err := baseCapture(ctx, dir, candidate, logger, attrs...)
		if err != nil {
			return nil, err
		}
		return func() error {
			verifyCalls++
			return check()
		}, nil
	}
	var checkCalls []string
	f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
		checkCalls = append(checkCalls, opts.Step.Name)
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(opts.Stdout, "check stdout %02d\n", i)
		}
		checkout.write("late.txt", "mutated during zero-exit check\n")
		return fixtureExitCode(0), nil
	}

	var stdout bytes.Buffer
	stderr := newCLIVisualTerminal(80)
	err := f.runWithWriters("q\n", &stdout, stderr, "task", "run", taskID)
	require.ErrorContains(t, err, "changes preserved")
	assert.Equal(t, 1, verifyCalls)
	assert.Equal(t, []string{"unit"}, checkCalls)
	assert.Empty(t, stdout.String())
	visible := stderr.Visible()
	assert.Contains(t, visible, "check stdout 06")
	assert.Contains(t, visible, "check stdout 35")
	assert.NotContains(t, visible, "check stdout 05")
	tailEndIdx := strings.Index(visible, "check stdout 35")
	disclosureIdx := strings.Index(visible, "Review checkout violation:")
	recoveryIdx := strings.Index(visible, "[r] Roll back")
	require.NotEqual(t, -1, tailEndIdx)
	require.NotEqual(t, -1, disclosureIdx)
	require.NotEqual(t, -1, recoveryIdx)
	assert.Less(t, tailEndIdx, disclosureIdx, "expanded check output must precede checkout violation disclosure")
	assert.Less(t, disclosureIdx, recoveryIdx)
	assert.NotContains(t, visible, "✓ Passed", "pass must not be claimed when post-execution verification fails")

	saved, item := f.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(saved)
	require.True(t, ok)
	assert.Equal(t, taskstate.ReviewStatusFailed, latest.Status)
	require.Len(t, latest.Steps, 1)
	require.NotNil(t, latest.Steps[0].ExitCode)
	assert.Equal(t, 0, *latest.Steps[0].ExitCode)
	phase := saved.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	require.NotNil(t, phase.CheckoutRecovery)
	assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
	assert.Len(t, phase.Steps[0].(*work.CheckStep).ReadOnlyFailures, 1)
	assert.Equal(t, "mutated during zero-exit check\n", checkout.files["late.txt"])
	assertTaskNotPublished(t, saved, item)
}

func TestIntegrationWorkflowAgentReviewFailingFinalVerificationNeverClaimsVerdict(t *testing.T) {
	for _, verdict := range []string{"approve", "send-back"} {
		t.Run(verdict, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout := f.withCapturedImplementation()
			f.forceInteractiveReviewOutput(80)
			f.pipelines("standard", map[string][]map[string]any{"standard": {
				{"kind": "agent_review", "name": "ai-review"},
				{"kind": "check", "name": "later-check", "command": "must-not-run"},
			}})
			var builder strings.Builder
			for i := 1; i <= 35; i++ {
				fmt.Fprintf(&builder, "agent stdout %02d\n", i)
			}
			f.reviewers(semanticAgentOutcome{
				verdict: verdict,
				stdout:  builder.String(),
				editWorktree: func(dir string) error {
					require.Equal(t, checkout.dir, dir)
					checkout.write("late.txt", "mutated during agent review\n")
					return nil
				},
			})

			var checkCalls []string
			f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
				checkCalls = append(checkCalls, opts.Step.Name)
				return fixtureExitCode(0), nil
			}
			verifyCalls := 0
			baseCapture := f.options.Dependencies.ReviewEffects.CaptureCandidate
			f.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
				check, err := baseCapture(ctx, dir, candidate, logger, attrs...)
				if err != nil {
					return nil, err
				}
				return func() error {
					verifyCalls++
					return check()
				}, nil
			}

			var stdout bytes.Buffer
			stderr := newCLIVisualTerminal(80)
			err := f.runWithWriters("q\n", &stdout, stderr, "task", "run", taskID)
			require.ErrorContains(t, err, "changes preserved")
			assert.Equal(t, 1, verifyCalls)
			assert.Empty(t, checkCalls, "failed verification must not run subsequent pipeline checks")
			assert.Empty(t, stdout.String())
			visible := stderr.Visible()
			assert.Contains(t, visible, "agent stdout 06")
			assert.Contains(t, visible, "agent stdout 35")
			assert.NotContains(t, visible, "agent stdout 05")
			tailEndIdx := strings.Index(visible, "agent stdout 35")
			failIdx := strings.Index(visible, "    ✗ Reviewer modified read-only checkout (")
			disclosureIdx := strings.Index(visible, "Review checkout violation:")
			recoveryIdx := strings.Index(visible, "[r] Roll back")
			require.NotEqual(t, -1, tailEndIdx)
			require.NotEqual(t, -1, failIdx)
			require.NotEqual(t, -1, disclosureIdx)
			require.NotEqual(t, -1, recoveryIdx)
			assert.Less(t, tailEndIdx, failIdx, "expanded reviewer output must precede failure receipt")
			assert.Less(t, failIdx, disclosureIdx)
			assert.Less(t, disclosureIdx, recoveryIdx)
			assert.NotContains(t, visible, "✓ Approved", "approval must not be claimed when post-execution verification fails")
			assert.NotContains(t, visible, "↩ Sent back for changes", "send-back must not be claimed when post-execution verification fails")

			saved, item := f.loadFinalTask(taskID)
			require.Len(t, saved.Runs, 1, "failed verification must not dispatch repair")
			latest, ok := taskstate.LatestReview(saved)
			require.True(t, ok)
			assert.Equal(t, taskstate.ReviewStatusFailed, latest.Status)
			require.Len(t, latest.Steps, 1)
			require.NotNil(t, latest.Steps[0].Execution)
			assert.Equal(t, taskstate.RunStatusSucceeded, latest.Steps[0].Execution.Status)
			require.NotNil(t, latest.Steps[0].Verdict)
			assert.Equal(t, verdict, string(latest.Steps[0].Verdict.Decision))
			phase := saved.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
			require.NotNil(t, phase.CheckoutRecovery)
			assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
			step := phase.Steps[0].(*work.AgentReviewStep)
			assert.Nil(t, step.CheckoutVerifiedAt)
			assert.Len(t, step.ReadOnlyFailures, 1)
			assert.Equal(t, "mutated during agent review\n", checkout.files["late.txt"])
			assertTaskNotPublished(t, saved, item)
		})
	}
}

// Model cancellation as a complete affirmative answer is returned by the terminal.
type cancelingAnswer struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelingAnswer) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.cancel()
	return n, err
}

func TestIntegrationWorkflowReviewMutationRequiresExplicitRecoveryAndRemainsFailed(t *testing.T) {
	for _, tc := range []struct {
		name, input                           string
		noninteractive, restored, failRestore bool
	}{
		{name: "rollback", input: "r\n", restored: true},
		{name: "quit", input: "q\n"},
		{name: "EOF"},
		{name: "partial answer at EOF", input: "r"},
		{name: "noninteractive", input: "r\n", noninteractive: true},
		{name: "failed restoration", input: "r\n", failRestore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout := fixture.withCapturedImplementation()
			reviewed := checkout.head
			fixture.reviewers(semanticAgentOutcome{
				findings: []taskstate.ReviewFinding{aBlockingFinding()},
				editWorktree: func(dir string) error {
					require.Equal(t, checkout.dir, dir)
					checkout.write("filters.conf", "reviewer mutation\n")
					return nil
				},
			})
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {
				{"kind": "agent_review", "name": "ai-review"},
				{"kind": "check", "name": "later-check", "command": "must-not-run"},
			}})
			fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return !tc.noninteractive }
			if tc.failRestore {
				checkout.restoreError = errors.New("checkout locked")
			}

			_, stderr, err := fixture.runError(tc.input, "task", "run", taskID)
			require.ErrorContains(t, err, "changes preserved")
			assert.Contains(t, stderr, "    ✗ Reviewer modified read-only checkout (")
			assert.NotContains(t, stderr, "✓ Approved")
			assert.NotContains(t, stderr, "↩ Sent back for changes")
			assert.Contains(t, stderr, "  ! Review checkout violation:")
			assert.Contains(t, stderr, "    Checkout: "+checkout.dir+"\n")
			assert.Contains(t, stderr, "    Restoration target: refs/heads/"+checkout.branch+" at "+reviewed+"\n")
			assert.Contains(t, stderr, "staged, unstaged, and non-ignored untracked")
			assert.Contains(t, stderr, "Ignored files and unrelated branches are preserved")
			assert.Contains(t, stderr, "Review remains failed; restoration does not pass the step or authorize delivery.")
			assert.Contains(t, stderr, reviewed)
			assert.NotContains(t, stderr, "Decision for finding")
			loaded, item := fixture.loadFinalTask(taskID)
			require.Len(t, loaded.Runs, 1, "a reviewer that changed the checkout cannot trigger repair")
			require.Len(t, loaded.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			require.NotNil(t, loaded.Reviews[0].Steps[0].Execution)
			assert.Equal(t, taskstate.RunStatusSucceeded, loaded.Reviews[0].Steps[0].Execution.Status)
			assert.Equal(t, work.VerdictSendBack, loaded.Reviews[0].Steps[0].Verdict.Decision)
			assert.Contains(t, readThreadFixture(t, fixture, taskID).Comments[0].Body, aBlockingFinding().Description)
			phase := loaded.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
			require.NotNil(t, phase.CheckoutRecovery)
			assert.Equal(t, work.CheckoutFailureViolation, phase.CheckoutRecovery.Kind)
			assert.Nil(t, phase.Steps[0].(*work.AgentReviewStep).CheckoutVerifiedAt)
			require.Len(t, phase.Steps[0].(*work.AgentReviewStep).ReadOnlyFailures, 1, "post-execution verification records the checkout violation once")
			assert.Equal(t, work.CheckoutFailureViolation, phase.Steps[0].(*work.AgentReviewStep).ReadOnlyFailures[0].Kind)
			if tc.restored {
				require.NotNil(t, phase.CheckoutRecovery.RestoredAt)
				assert.Contains(t, stderr, "  ! Checkout restored. The review step remains failed; no approval or publication was authorized.\n    Retry with: orpheus task run "+taskID+"\n")
				assert.Equal(t, "alpha\n", checkout.files["filters.conf"])
			} else {
				assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
				assert.Equal(t, "reviewer mutation\n", checkout.files["filters.conf"])
				if tc.failRestore {
					assert.Contains(t, stderr, "  ✗ Checkout restoration failed; changes may remain in "+checkout.dir+"\n")
				} else if tc.name == "quit" {
					assert.Contains(t, stderr, "  ! Checkout left untouched; changes preserved in "+checkout.dir+"\n    Resume with: orpheus task run "+taskID+"\n")
				} else {
					assert.Contains(t, stderr, "  ! Checkout recovery input unavailable; changes preserved in "+checkout.dir+"\n    Resume with: orpheus task run "+taskID+"\n")
				}
				if tc.name == "quit" {
					shown, _ := fixture.mustExecute("task", "show", taskID)
					assert.Contains(t, shown, "Status: needs_attention")
					assert.Contains(t, shown, "Review checkout changed")
					assert.Contains(t, shown, "run task run to choose rollback or quit without restoring")
					assert.NotContains(t, shown, "agent exited without completion")

					shownJSON, _ := fixture.mustExecute("task", "show", taskID, "--json")
					var detail struct {
						Status     string
						NextAction string `json:"next_action"`
						Detail     struct {
							Kind    string
							Attempt int
						}
					}
					require.NoError(t, json.Unmarshal([]byte(shownJSON), &detail))
					assert.Equal(t, "needs_attention", detail.Status)
					assert.Equal(t, "review_checkout_recovery", detail.Detail.Kind)
					assert.Equal(t, 1, detail.Detail.Attempt)
					assert.Equal(t, "recover_review_checkout", detail.NextAction)
				}
				if tc.failRestore {
					require.ErrorContains(t, err, "rollback failed or incomplete")
					assert.NotContains(t, stderr, "Checkout restored.")
					require.Len(t, phase.CheckoutRecovery.Failures, 1)
					assert.Contains(t, phase.CheckoutRecovery.Failures[0].Reason, "checkout locked")
				}
				stepsBeforeRetry := phase.Steps
				if tc.noninteractive {
					require.ErrorIs(t, err, review.ErrInteractionRequired)
					assert.Contains(t, err.Error(), "for task "+taskID)
					assert.Contains(t, err.Error(), "orpheus task run "+taskID)

					// Resumed noninteractive checkout recovery keeps the pending choice
					// and identifies the task without replaying the reviewer.
					_, resumedStderr, resumedErr := fixture.runError("r\n", "task", "run", taskID)
					require.ErrorIs(t, resumedErr, review.ErrInteractionRequired)
					assert.Contains(t, resumedErr.Error(), "for task "+taskID)
					assert.Contains(t, resumedErr.Error(), "orpheus task run "+taskID)
					assert.Contains(t, resumedStderr, "  ! Checkout recovery input unavailable; changes preserved in "+checkout.dir+"\n    Resume with: orpheus task run "+taskID+"\n")
					assert.Equal(t, "reviewer mutation\n", checkout.files["filters.conf"])
					assert.Len(t, fixture.agent.launches, 2, "resumed noninteractive recovery must not replay review")
				}
				// Continuation resolves the durable choice before another agent or check.
				checkout.restoreError = nil
				fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
				_, stderr, err = fixture.runError("r\n", "task", "run", taskID)
				require.ErrorContains(t, err, "review remains failed")
				assert.Contains(t, stderr, "Checkout restored.")
				assert.Equal(t, "alpha\n", checkout.files["filters.conf"])
				loaded, item = fixture.loadFinalTask(taskID)
				require.Len(t, loaded.Reviews, 1)
				assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
				phase = loaded.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
				assert.Equal(t, stepsBeforeRetry, phase.Steps, "restoration preserves findings and read-only violations")
				require.NotNil(t, phase.CheckoutRecovery.RestoredAt)
				assert.Len(t, phase.Steps[0].(*work.AgentReviewStep).ReadOnlyFailures, 1, "restoration preserves the single checkout violation receipt")
			}
			assert.Len(t, fixture.agent.launches, 2, "continuation must not launch review again")
			assert.Len(t, checkout.commits, 2)
			assert.Equal(t, reviewed, checkout.head)
			assertTaskNotPublished(t, loaded, item)
			if tc.restored {
				script := fixture.withReviewCommands()
				script.check("must-not-run", checkResult{})
				fixture.reviewers(semanticAgentOutcome{})
				fixture.run("q\n", "task", "run", taskID)
				fresh, _ := fixture.loadFinalTask(taskID)
				require.Len(t, fresh.Reviews, 2)
				assert.Equal(t, taskstate.ReviewStatusFailed, fresh.Reviews[0].Status)
				assert.Equal(t, taskstate.ReviewStatusPassed, fresh.Reviews[1].Status)
				assert.Equal(t, []string{"must-not-run"}, script.checkCalls)
				assertPRDelivered(t, fresh)
			}
		})
	}
}

func TestIntegrationWorkflowTaskReviewMarksFailedWhenCandidateChangesMutateDuringManualStep(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
		checkout.write("filters.conf", "manual mutation\n")
		return threadAssessment(review.ManualApprove, review.ThreadEdits{Openings: [][]string{{"Unsubmitted comment"}}}), nil
	}
	stdout, stderr, err := fixture.runError("q\n", "task", "run", taskID)

	must.Error(err)
	is.Empty(stdout)
	is.ErrorContains(err, "review step changed the checkout")
	is.Equal("manual mutation\n", checkout.files["filters.conf"])
	is.Equal("alpha\n", checkout.index["filters.conf"])
	is.Contains(stderr, "Roll back discards")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusFailed, latest.Status)
	is.Empty(state.Work.ActiveWorkflow().Threads, "failed verification must not submit draft comments")
	is.NotContains(stderr, "✓ Approved", "failed verification must not emit an approval receipt")
	is.NotContains(stderr, "Threads:", "failed verification must not report unsubmitted thread activity")
	is.NotContains(stderr, "⏸ Review paused", "failed verification is not a pause")
	is.NotContains(stderr, "Submitted manual review", "failed verification is not a successful Finish")
	is.Empty(taskstate.FinalizationFacts(state).Commit)

	// Canceling context while manual review mutates checkout still runs the
	// WithoutCancel final checkout check and records CheckoutRecovery instead of pausing.
	f2 := newCommandWorkflow(t).withTaskRunner()
	id2, checkout2 := f2.withCapturedImplementation()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f2.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
		checkout2.write("filters.conf", "mutated before cancel\n")
		cancel()
		return review.ManualResult{}, context.Canceled
	}
	cmd := cli.NewRootCommandWithOptions(f2.options)
	cmd.SetContext(ctx)
	cmd.SetIn(strings.NewReader("q\n"))
	var cancelStderr bytes.Buffer
	cmd.SetOut(io.Discard)
	cmd.SetErr(&cancelStderr)
	cmd.SetArgs([]string{"task", "run", id2})
	err = cmd.Execute()
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "review step changed the checkout")
	assert.NotContains(t, cancelStderr.String(), "Review paused")
	saved2, _ := f2.loadFinalTask(id2)
	phase2 := saved2.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	require.NotNil(t, phase2.CheckoutRecovery)
	assert.Nil(t, phase2.Steps[0].(*work.ManualReviewStep).Decision)
}

func assertSelectedReviewStops(t *testing.T, f *taskWorkflowFixture, taskID, selected string) *work.ReviewPhase {
	t.Helper()
	state, item := f.loadFinalTask(taskID)
	require.Len(t, state.Reviews, 1)
	assert.Equal(t, taskstate.ReviewStatusFailed, state.Reviews[0].Status)
	require.Len(t, state.Reviews[0].Steps, 1)
	assertTaskNotPublished(t, state, item)
	phase := state.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	require.NotNil(t, phase.Scope.Selected)
	assert.Equal(t, selected, phase.Scope.Selected.Commit)
	return phase
}

func TestIntegrationWorkflowCheckoutRecoveryDistinguishesFailedReceiptAndDisclosureErrors(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := f.withCapturedImplementation()
	reviewed := checkout.head
	f.reviewers(semanticAgentOutcome{
		editWorktree: func(dir string) error {
			require.Equal(t, checkout.dir, dir)
			checkout.write("filters.conf", "reviewer mutation\n")
			return nil
		},
	})
	f.pipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "agent_review", "name": "ai-review"}},
	})

	_, _, err := f.runError("q\n", "task", "run", taskID)
	require.ErrorContains(t, err, "changes preserved")

	// Failed mandatory disclosure write must stop before prompting or restoring.
	disclosureErr := errors.New("stderr closed before checkout violation disclosure")
	err = f.runWithWriters("r\n", io.Discard, failingOutputWriter{trigger: "Review checkout violation:", err: disclosureErr}, "task", "run", taskID)
	require.ErrorIs(t, err, review.ErrPresentationUnavailable)
	require.ErrorIs(t, err, disclosureErr)
	assert.Equal(t, "reviewer mutation\n", checkout.files["filters.conf"], "failed disclosure must not restore the checkout")
	beforeReceiptFault, item := f.loadFinalTask(taskID)
	assert.Nil(t, beforeReceiptFault.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase).CheckoutRecovery.RestoredAt)
	assertTaskNotPublished(t, beforeReceiptFault, item)

	// When Git restoration succeeds but saving the local receipt fails, distinguish
	// the unsaved receipt from a verified restoration without authorizing delivery.
	restoreCalls := 0
	origRestore := f.options.Dependencies.ReviewEffects.RestoreCandidate
	f.options.Dependencies.ReviewEffects.RestoreCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate) error {
		restoreCalls++
		return origRestore(ctx, dir, candidate)
	}
	stepsBefore := beforeReceiptFault.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps
	receiptFault := errors.New("recovery receipt save failed")
	f.rejectWorkWrite(taskID, receiptFault, func(w *work.Workflow) bool {
		phase, ok := w.LastPhase().(*work.ReviewPhase)
		return ok && phase.CheckoutRecovery != nil && phase.CheckoutRecovery.RestoredAt != nil
	})
	_, receiptStderr, err := f.runError("r\n", "task", "run", taskID)
	require.ErrorIs(t, err, receiptFault)
	require.ErrorContains(t, err, "review remains failed")
	assert.Equal(t, 1, restoreCalls, "failed receipt save must not automatically retry restoration")
	assert.Equal(t, "alpha\n", checkout.files["filters.conf"], "checkout restoration effect succeeded despite save failure")
	assert.Contains(t, receiptStderr, "  ! Checkout restored, but the local recovery receipt could not be saved\n    The review step remains failed; no approval or publication was authorized.\n    Retry with: orpheus task run "+taskID+"\n")
	assert.NotContains(t, receiptStderr, "Checkout restored. The review step remains failed")
	afterReceiptFault, item := f.loadFinalTask(taskID)
	assert.Nil(t, afterReceiptFault.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase).CheckoutRecovery.RestoredAt)
	assert.Equal(t, stepsBefore, afterReceiptFault.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps)
	assert.Equal(t, taskstate.ReviewStatusFailed, afterReceiptFault.Reviews[0].Status)
	assertTaskNotPublished(t, afterReceiptFault, item)

	// Once persistence recovers, verified restoration reports the saved receipt
	// while still keeping the review failed and unpublished.
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	_, verifiedStderr, err := f.runError("r\n", "task", "run", taskID)
	require.ErrorContains(t, err, "review remains failed")
	assert.Equal(t, 2, restoreCalls)
	assert.Contains(t, verifiedStderr, "  ! Checkout restored. The review step remains failed; no approval or publication was authorized.\n    Retry with: orpheus task run "+taskID+"\n")
	assert.NotContains(t, verifiedStderr, "local recovery receipt could not be saved")
	verified, item := f.loadFinalTask(taskID)
	require.NotNil(t, verified.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase).CheckoutRecovery.RestoredAt)
	assert.Equal(t, stepsBefore, verified.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps)
	assert.Equal(t, reviewed, checkout.head)
	assert.Equal(t, taskstate.ReviewStatusFailed, verified.Reviews[0].Status)
	assertTaskNotPublished(t, verified, item)
}

func TestIntegrationWorkflowCheckoutInspectionFailureDistinguishedFromViolation(t *testing.T) {
	t.Run("agent review inspection timeout preserves state without claiming modification", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, checkout := f.withCapturedImplementation()
		reviewed := checkout.head
		f.forceInteractiveReviewOutput(400)
		f.pipelines("standard", map[string][]map[string]any{"standard": {
			{"kind": "agent_review", "name": "ai-review"},
			{"kind": "check", "name": "later-check", "command": "must-not-run"},
		}})
		var builder strings.Builder
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(&builder, "agent stdout %02d\n", i)
		}
		f.reviewers(semanticAgentOutcome{
			verdict: "approve",
			stdout:  builder.String(),
			editWorktree: func(dir string) error {
				require.Equal(t, checkout.dir, dir)
				checkout.nextStatusError = fmt.Errorf("git status timed out: %w", context.DeadlineExceeded)
				return nil
			},
		})
		var checkCalls []string
		f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
			checkCalls = append(checkCalls, opts.Step.Name)
			return fixtureExitCode(0), nil
		}
		verifyCalls := 0
		baseCapture := f.options.Dependencies.ReviewEffects.CaptureCandidate
		f.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
			check, err := baseCapture(ctx, dir, candidate, logger, attrs...)
			if err != nil {
				return nil, err
			}
			return func() error {
				verifyCalls++
				return check()
			}, nil
		}
		restoreCalls := 0
		baseRestore := f.options.Dependencies.ReviewEffects.RestoreCandidate
		f.options.Dependencies.ReviewEffects.RestoreCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate) error {
			restoreCalls++
			return baseRestore(ctx, dir, candidate)
		}

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(400)
		err := f.runWithWriters("q\n", &stdout, stderr, "task", "run", taskID)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "review checkout verification failed")
		require.ErrorContains(t, err, "could not inspect review checkout")
		assert.NotContains(t, err.Error(), "review step changed the checkout")
		assert.NotContains(t, err.Error(), "review checkout violation")
		assert.Equal(t, 1, verifyCalls)
		assert.Equal(t, 0, restoreCalls, "inspection failure must not automatically restore the checkout")
		assert.Empty(t, checkCalls, "inspection failure must not run subsequent checks")
		assert.Empty(t, stdout.String())

		visible := stderr.Visible()
		assert.Contains(t, visible, "agent stdout 06")
		assert.Contains(t, visible, "agent stdout 35")
		assert.NotContains(t, visible, "agent stdout 05")
		tailEndIdx := strings.Index(visible, "agent stdout 35")
		stepOutcomeIdx := strings.Index(visible, "    ! Checkout verification failed (")
		disclosureIdx := strings.Index(visible, "  ! Review checkout verification failed:")
		recoveryIdx := strings.Index(visible, "[r] Roll back (discard any changes), [q] Quit without restoring:")
		require.NotEqual(t, -1, tailEndIdx)
		require.NotEqual(t, -1, stepOutcomeIdx)
		require.NotEqual(t, -1, disclosureIdx)
		require.NotEqual(t, -1, recoveryIdx)
		assert.Less(t, tailEndIdx, stepOutcomeIdx, "expanded reviewer output must precede verification failure outcome")
		assert.Less(t, stepOutcomeIdx, disclosureIdx)
		assert.Less(t, disclosureIdx, recoveryIdx)
		assert.Contains(t, visible, "git status timed out: context deadline exceeded")
		assert.Contains(t, visible, "    Checkout: "+checkout.dir+"\n")
		assert.Contains(t, visible, "    Restoration target: refs/heads/"+checkout.branch+" at "+reviewed+"\n")
		assert.Contains(t, visible, "Orpheus could not confirm whether the checkout changed.")
		assert.Contains(t, visible, "Quit without restoring leaves the checkout untouched for inspection.")
		assert.Contains(t, visible, "  ! Checkout left untouched; checkout state unverified in "+checkout.dir+"\n    Resume with: orpheus task run "+taskID)
		assert.NotContains(t, visible, "Reviewer modified read-only checkout")
		assert.NotContains(t, visible, "Review checkout violation:")
		assert.NotContains(t, visible, "changes preserved")
		assert.NotContains(t, visible, "✓ Approved")
		assert.NotContains(t, visible, "↩ Sent back for changes")

		saved, item := f.loadFinalTask(taskID)
		require.Len(t, saved.Runs, 1, "inspection failure must not dispatch repair")
		require.Len(t, saved.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusFailed, saved.Reviews[0].Status)
		phase := saved.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.NotNil(t, phase.CheckoutRecovery)
		assert.Equal(t, work.CheckoutFailureInspection, phase.CheckoutRecovery.Kind)
		assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
		assert.Contains(t, phase.CheckoutRecovery.Reason, "git status timed out: context deadline exceeded")
		assert.NotContains(t, phase.CheckoutRecovery.Reason, "review step changed the checkout")
		step := phase.Steps[0].(*work.AgentReviewStep)
		assert.Nil(t, step.CheckoutVerifiedAt)
		require.NotNil(t, step.Verdict)
		assert.Equal(t, work.VerdictApprove, step.Verdict.Decision)
		require.Len(t, step.ReadOnlyFailures, 1)
		assert.Equal(t, work.CheckoutFailureInspection, step.ReadOnlyFailures[0].Kind)
		assert.Contains(t, step.ReadOnlyFailures[0].Reason, "git status timed out: context deadline exceeded")
		assert.Equal(t, "alpha\n", checkout.files["filters.conf"])
		assert.Equal(t, reviewed, checkout.head)
		assertTaskNotPublished(t, saved, item)

		shown, _ := f.mustExecute("task", "show", taskID)
		assert.Contains(t, shown, "Status: needs_attention")
		assert.Contains(t, shown, "Review checkout could not be verified")
		assert.NotContains(t, shown, "Review checkout changed")

		attemptJSON, _ := f.mustExecute("task", "show", "review", taskID, "1", "--json")
		var attemptDetail struct {
			Failure *struct {
				Kind   string `json:"kind"`
				Reason string `json:"reason"`
			} `json:"failure"`
		}
		require.NoError(t, json.Unmarshal([]byte(attemptJSON), &attemptDetail))
		require.NotNil(t, attemptDetail.Failure)
		assert.Equal(t, "checkout_verification_failed", attemptDetail.Failure.Kind)
		assert.Contains(t, attemptDetail.Failure.Reason, "git status timed out: context deadline exceeded")
		assert.NotContains(t, attemptDetail.Failure.Reason, "review step changed the checkout")

		stepJSON, _ := f.mustExecute("task", "show", "review", taskID, "1", "--step", "1", "--json")
		var stepDetail struct {
			ReadOnlyFailures []struct {
				Kind   string `json:"kind"`
				Reason string `json:"reason"`
			} `json:"read_only_failures"`
		}
		require.NoError(t, json.Unmarshal([]byte(stepJSON), &stepDetail))
		require.Len(t, stepDetail.ReadOnlyFailures, 1)
		assert.Equal(t, "checkout_verification_failed", stepDetail.ReadOnlyFailures[0].Kind)
		assert.Contains(t, stepDetail.ReadOnlyFailures[0].Reason, "git status timed out: context deadline exceeded")

		// EOF / non-interactive resume leaves the checkout untouched without claiming changes exist.
		eofTerm := newCLIVisualTerminal(400)
		err = f.runWithWriters("", io.Discard, eofTerm, "task", "run", taskID)
		eofStderr := eofTerm.Visible()
		require.ErrorContains(t, err, "review checkout verification failed")
		assert.Equal(t, 0, restoreCalls)
		assert.Contains(t, eofStderr, "  ! Checkout recovery input unavailable; checkout left untouched in "+checkout.dir+"\n")
		assert.NotContains(t, eofStderr, "changes preserved")

		// Resuming without restoring preserves the distinction without invoking restoration.
		retryTerm := newCLIVisualTerminal(400)
		err = f.runWithWriters("q\n", io.Discard, retryTerm, "task", "run", taskID)
		retryStderr := retryTerm.Visible()
		require.ErrorContains(t, err, "review checkout verification failed")
		assert.NotContains(t, err.Error(), "review checkout violation")
		assert.Equal(t, 0, restoreCalls)
		assert.Contains(t, retryStderr, "  ! Review checkout verification failed:")
		assert.Contains(t, retryStderr, "[r] Roll back (discard any changes), [q] Quit without restoring:")
		assert.Contains(t, retryStderr, "  ! Checkout left untouched; checkout state unverified in "+checkout.dir+"\n")
		assert.NotContains(t, retryStderr, "Review checkout violation:")
		assert.NotContains(t, retryStderr, "changes preserved")

		// Explicit restoration consent still works and keeps the review failed.
		restoreTerm := newCLIVisualTerminal(400)
		err = f.runWithWriters("r\n", io.Discard, restoreTerm, "task", "run", taskID)
		restoreStderr := restoreTerm.Visible()
		require.ErrorContains(t, err, "review remains failed")
		assert.Equal(t, 1, restoreCalls)
		assert.Contains(t, restoreStderr, "  ! Checkout restored. The review step remains failed; no approval or publication was authorized.\n")
		restoredState, item := f.loadFinalTask(taskID)
		restoredPhase := restoredState.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.NotNil(t, restoredPhase.CheckoutRecovery.RestoredAt)
		assert.Equal(t, work.CheckoutFailureInspection, restoredPhase.CheckoutRecovery.Kind)
		assert.Equal(t, taskstate.ReviewStatusFailed, restoredState.Reviews[0].Status)
		assertTaskNotPublished(t, restoredState, item)
	})

	t.Run("zero-exit check inspection failure expands output and does not claim pass or violation", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, checkout := f.withCapturedImplementation()
		f.forceInteractiveReviewOutput(400)
		f.configureReviewPipeline("standard", []review.Step{
			{Kind: review.KindCheck, Name: "unit", Command: "check-with-git-error"},
			{Kind: review.KindCheck, Name: "later-check", Command: "must-not-run"},
		})
		statusErr := errors.New("git status failed: unable to create index.lock")
		var checkCalls []string
		f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
			checkCalls = append(checkCalls, opts.Step.Name)
			for i := 1; i <= 35; i++ {
				fmt.Fprintf(opts.Stdout, "check stdout %02d\n", i)
			}
			checkout.nextStatusError = statusErr
			return fixtureExitCode(0), nil
		}
		restoreCalls := 0
		baseRestore := f.options.Dependencies.ReviewEffects.RestoreCandidate
		f.options.Dependencies.ReviewEffects.RestoreCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate) error {
			restoreCalls++
			return baseRestore(ctx, dir, candidate)
		}

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(400)
		err := f.runWithWriters("q\n", &stdout, stderr, "task", "run", taskID)
		require.ErrorIs(t, err, statusErr)
		require.ErrorContains(t, err, "review checkout verification failed")
		assert.NotContains(t, err.Error(), "review step changed the checkout")
		assert.Equal(t, []string{"unit"}, checkCalls)
		assert.Equal(t, 0, restoreCalls)
		assert.Empty(t, stdout.String())

		visible := stderr.Visible()
		assert.Contains(t, visible, "check stdout 06")
		assert.Contains(t, visible, "check stdout 35")
		assert.NotContains(t, visible, "check stdout 05")
		tailEndIdx := strings.Index(visible, "check stdout 35")
		disclosureIdx := strings.Index(visible, "  ! Review checkout verification failed:")
		recoveryIdx := strings.Index(visible, "[r] Roll back (discard any changes), [q] Quit without restoring:")
		require.NotEqual(t, -1, tailEndIdx)
		require.NotEqual(t, -1, disclosureIdx)
		require.NotEqual(t, -1, recoveryIdx)
		assert.Less(t, tailEndIdx, disclosureIdx, "expanded check output must precede verification failure disclosure")
		assert.Less(t, disclosureIdx, recoveryIdx)
		assert.Contains(t, visible, "git status failed: unable to create index.lock")
		assert.Contains(t, visible, "  ! Checkout left untouched; checkout state unverified in "+checkout.dir+"\n")
		assert.NotContains(t, visible, "✓ Passed")
		assert.NotContains(t, visible, "Review checkout violation:")
		assert.NotContains(t, visible, "changes preserved")

		saved, item := f.loadFinalTask(taskID)
		latest, ok := taskstate.LatestReview(saved)
		require.True(t, ok)
		assert.Equal(t, taskstate.ReviewStatusFailed, latest.Status)
		require.Len(t, latest.Steps, 1)
		require.NotNil(t, latest.Steps[0].ExitCode)
		assert.Equal(t, 0, *latest.Steps[0].ExitCode)
		phase := saved.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.NotNil(t, phase.CheckoutRecovery)
		assert.Equal(t, work.CheckoutFailureInspection, phase.CheckoutRecovery.Kind)
		assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
		checkStep := phase.Steps[0].(*work.CheckStep)
		require.Len(t, checkStep.ReadOnlyFailures, 1)
		assert.Equal(t, work.CheckoutFailureInspection, checkStep.ReadOnlyFailures[0].Kind)
		assertTaskNotPublished(t, saved, item)
	})

	t.Run("manual review inspection failure refuses approval without claiming modification", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, checkout := f.withCapturedImplementation()
		identityErr := errors.New("read HEAD commit: fatal: bad object HEAD")
		f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
			checkout.nextIdentityError = identityErr
			return threadAssessment(review.ManualApprove, review.ThreadEdits{Openings: [][]string{{"Unsubmitted comment"}}}), nil
		}
		restoreCalls := 0
		baseRestore := f.options.Dependencies.ReviewEffects.RestoreCandidate
		f.options.Dependencies.ReviewEffects.RestoreCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate) error {
			restoreCalls++
			return baseRestore(ctx, dir, candidate)
		}

		stdout, stderr, err := f.runError("q\n", "task", "run", taskID)
		require.ErrorIs(t, err, identityErr)
		require.ErrorContains(t, err, "review checkout verification failed")
		assert.NotContains(t, err.Error(), "review step changed the checkout")
		assert.Empty(t, stdout)
		assert.Equal(t, 0, restoreCalls)
		assert.Contains(t, stderr, "  ! Review checkout verification failed:")
		assert.Contains(t, stderr, "read HEAD commit: fatal: bad object HEAD")
		assert.Contains(t, stderr, "[r] Roll back (discard any changes), [q] Quit without restoring:")
		assert.Contains(t, stderr, "  ! Checkout left untouched; checkout state unverified in "+checkout.dir+"\n")
		assert.NotContains(t, stderr, "Review checkout violation:")
		assert.NotContains(t, stderr, "changes preserved")
		assert.NotContains(t, stderr, "✓ Approved")
		assert.NotContains(t, stderr, "Threads:")
		assert.NotContains(t, stderr, "⏸ Review paused")

		saved, item := f.loadFinalTask(taskID)
		latest, ok := taskstate.LatestReview(saved)
		require.True(t, ok)
		assert.Equal(t, taskstate.ReviewStatusFailed, latest.Status)
		assert.Empty(t, saved.Work.ActiveWorkflow().Threads, "inspection failure must not submit draft comments")
		phase := saved.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.NotNil(t, phase.CheckoutRecovery)
		assert.Equal(t, work.CheckoutFailureInspection, phase.CheckoutRecovery.Kind)
		assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
		manualStep := phase.Steps[0].(*work.ManualReviewStep)
		assert.Nil(t, manualStep.Decision)
		require.Len(t, manualStep.ReadOnlyFailures, 1)
		assert.Equal(t, work.CheckoutFailureInspection, manualStep.ReadOnlyFailures[0].Kind)
		assertTaskNotPublished(t, saved, item)
	})

	t.Run("confirmed branch change is reported as checkout violation", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, checkout := f.withCapturedImplementation()
		reviewedBranch := checkout.branch
		f.pipelines("standard", map[string][]map[string]any{"standard": {
			{"kind": "agent_review", "name": "ai-review"},
		}})
		f.reviewers(semanticAgentOutcome{
			verdict: "approve",
			editWorktree: func(dir string) error {
				require.Equal(t, checkout.dir, dir)
				checkout.branch = "unexpected-branch"
				return nil
			},
		})

		_, stderr, err := f.runError("q\n", "task", "run", taskID)
		require.ErrorIs(t, err, revisions.ErrCheckoutIdentityMismatch)
		require.ErrorContains(t, err, "review step changed the checkout")
		require.ErrorContains(t, err, "review checkout violation")
		assert.Contains(t, stderr, "    ✗ Reviewer modified read-only checkout (")
		assert.Contains(t, stderr, "  ! Review checkout violation:")
		assert.Contains(t, stderr, "    Restoration target: refs/heads/"+reviewedBranch+" at "+checkout.head+"\n")
		assert.Contains(t, stderr, "[r] Roll back (discard changes), [q] Quit without restoring:")
		assert.Contains(t, stderr, "  ! Checkout left untouched; changes preserved in "+checkout.dir+"\n")
		assert.NotContains(t, stderr, "Checkout verification failed")
		assert.NotContains(t, stderr, "Review checkout verification failed:")
		assert.NotContains(t, stderr, "✓ Approved")

		saved, item := f.loadFinalTask(taskID)
		phase := saved.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.NotNil(t, phase.CheckoutRecovery)
		assert.Equal(t, work.CheckoutFailureViolation, phase.CheckoutRecovery.Kind)
		assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
		step := phase.Steps[0].(*work.AgentReviewStep)
		assert.Nil(t, step.CheckoutVerifiedAt)
		require.Len(t, step.ReadOnlyFailures, 1)
		assert.Equal(t, work.CheckoutFailureViolation, step.ReadOnlyFailures[0].Kind)
		assert.Equal(t, "unexpected-branch", checkout.branch)
		assertTaskNotPublished(t, saved, item)

		shown, _ := f.mustExecute("task", "show", taskID)
		assert.Contains(t, shown, "Review checkout changed")
		attemptJSON, _ := f.mustExecute("task", "show", "review", taskID, "1", "--json")
		var attemptDetail struct {
			Failure *struct {
				Kind   string `json:"kind"`
				Reason string `json:"reason"`
			} `json:"failure"`
		}
		require.NoError(t, json.Unmarshal([]byte(attemptJSON), &attemptDetail))
		require.NotNil(t, attemptDetail.Failure)
		assert.Equal(t, "checkout_violation", attemptDetail.Failure.Kind)
		assert.Contains(t, attemptDetail.Failure.Reason, "review step changed the checkout")
		stepJSON, _ := f.mustExecute("task", "show", "review", taskID, "1", "--step", "1", "--json")
		var stepDetail struct {
			ReadOnlyFailures []struct {
				Kind string `json:"kind"`
			} `json:"read_only_failures"`
		}
		require.NoError(t, json.Unmarshal([]byte(stepJSON), &stepDetail))
		require.Len(t, stepDetail.ReadOnlyFailures, 1)
		assert.Equal(t, "checkout_violation", stepDetail.ReadOnlyFailures[0].Kind)
	})
}
