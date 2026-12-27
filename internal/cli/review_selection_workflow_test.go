//go:build integration

package cli_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowFreshReviewSelectsBranchTipAndPreparesPublication(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, selected := f.withOperatorReviewCommit()
	implementation := checkout.commits[selected].parent
	f.reviewers(semanticAgentOutcome{captureContext: true})
	f.pipelines("standard", map[string][]map[string]any{"standard": {
		{"kind": "agent_review", "name": "reviewer"},
		{"kind": "manual", "name": "inspect"},
	}})

	stdout, stderr := f.run("a\n", "task", "run", taskID)

	assert.Contains(t, stderr, "Implementation commit: "+implementation)
	assert.Contains(t, stderr, "Selected review commit: "+selected)
	assert.Contains(t, stderr, "\n    "+selected[:7]+" Update operator behavior\n")
	assert.Contains(t, stderr, "  Pipeline: standard\n  Full task: base → R2 ("+selected[:7]+")\n")
	assert.NotContains(t, stderr, "Repair delta:")
	assert.Equal(t, []string{
		"  ◇ 1/2 · reviewer · agent review · reviewer",
		"  ◇ 2/2 · inspect · manual",
	}, extractStepHeadings(stderr))
	assert.Equal(t, 1, strings.Count(stderr, "◆ REVIEW\n"))
	assert.NotContains(t, stderr, "operator-change.txt", "the file list is available on demand")
	require.Len(t, f.agent.contexts, 2)
	args := reviewScopeRead(t, f.agent.contexts[1], []string{"task", "show", "review", taskID, "1", "--workflow", "1", "--json"})
	scopeOutput, _ := f.mustExecute(args...)
	scope := reviewScopeJSON(t, scopeOutput)
	assert.Equal(t, selected, workflowJSONObject(t, scope["revision"])["commit"], "review the selected revision, not the implementation handoff commit")
	assert.Contains(t, f.agent.contexts[1], aCompletion().TechnicalExplanation)
	assert.Contains(t, stdout, "Published "+taskID)
	state, item := f.loadFinalTask(taskID)
	require.Len(t, state.Runs, 1)
	assert.Equal(t, implementation, state.Runs[0].Completion.Commit)
	assert.Equal(t, aCompletion().CommitBody, state.Runs[0].Completion.CommitBody)
	require.Len(t, state.Reviews, 1)
	assert.Equal(t, taskstate.ReviewStatusPassed, state.Reviews[0].Status)
	plan := assertPRDelivered(t, state)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	assert.Equal(t, checkout.head, plan.Operation.Public.Commit)
	assert.Equal(t, work.InputReviewed, plan.Input.Provenance)
	assert.Equal(t, selected, plan.Input.Code.Commit)
	assert.NotContains(t, checkout.refs, plan.Input.Code.RetainedRef)
	shown, _ := f.run("", "task", "show", "review", taskID, "1")
	assert.Contains(t, shown, "Full-task comparison: "+checkout.initial+" -> "+selected)
	view := inspectTaskRunWorkflow(t, f, taskID)
	require.NotNil(t, view.Revision)
	assert.Equal(t, selected, view.Revision.Code.Commit)

	assert.NotContains(t, stderr, "Publication decision")
}

func TestIntegrationWorkflowFreshReviewRetainsAnAmendedOrEarlierBranchTip(t *testing.T) {
	for _, amended := range []bool{true, false} {
		name := "earlier commit"
		if amended {
			name = "amended or rewritten history"
		}
		t.Run(name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout := f.withCapturedImplementation()
			original := checkout.head
			files := checkout.filesAt(original)
			require.NoError(t, checkout.resetTo(checkout.branch, checkout.initial))
			selected := checkout.head
			if amended {
				for path, content := range files {
					checkout.write(path, content)
				}
				selected = f.commitOperatorChanges(checkout, "Amended implementation")
			}
			require.NotEqual(t, original, selected)

			_, disclosure := f.run("", "task", "run", id)

			assert.Contains(t, disclosure, name)
			state, _ := f.loadFinalTask(id)
			assert.Equal(t, original, state.Runs[0].Completion.Commit)
			phase := state.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
			output, err := state.Work.ActiveWorkflow().Output(phase.Scope.RevisionRef(state.Reviews[0].Address.Phase))
			require.NoError(t, err)
			assert.Equal(t, selected, output.Commit)
			assert.Equal(t, selected, checkout.refs[output.RetainedRef])
			if amended {
				assert.Equal(t, memoryTreeID(files), output.Tree)
			}
		})
	}
}

func TestIntegrationWorkflowFreshReviewReportsSelectionBeforeReservation(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, selected := f.withOperatorReviewCommit()
	implementation := checkout.commits[selected].parent
	script := f.withReviewCommands()
	f.pipelines("standard", map[string][]map[string]any{"standard": {
		{"kind": "check", "name": "check", "command": script.check("check", checkResult{})},
	}})
	before, _ := f.loadFinalTask(taskID)

	err := f.runWithWriters("", io.Discard, selectionOutput(func() error { return io.ErrClosedPipe }), "task", "run", taskID)

	require.ErrorIs(t, err, io.ErrClosedPipe)
	interrupted, item := f.loadFinalTask(taskID)
	assert.Equal(t, before, interrupted, "an unreported selection must not leave a reserved review")
	assertTaskNotPublished(t, interrupted, item)
	assert.Empty(t, script.checkCalls)
	assert.Equal(t, selected, checkout.head)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := cli.NewRootCommandWithOptions(f.options)
	cmd.SetOut(io.Discard)
	cmd.SetErr(selectionOutput(func() error {
		// The destination was read, but the review is not reserved yet.
		cancel()
		return nil
	}))
	cmd.SetArgs([]string{"task", "run", taskID})
	err = cmd.ExecuteContext(ctx)
	require.ErrorIs(t, err, context.Canceled)
	after, _ := f.loadFinalTask(taskID)
	assert.Equal(t, before, after, "canceling admission must not reserve a review")
	assert.Empty(t, script.checkCalls)

	stdout, stderr := f.run("", "task", "run", taskID)

	assert.Contains(t, stderr, "Implementation commit: "+implementation)
	assert.Contains(t, stderr, "Selected review commit: "+selected)
	assert.Contains(t, stderr, "\n    "+selected[:7]+" Update operator behavior\n")
	assert.Contains(t, stdout, "Review passed for "+taskID)
	assert.Equal(t, []string{"check"}, script.checkCalls)
}

type selectionOutput func() error

func (onSelection selectionOutput) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "Selected review commit:") {
		if err := onSelection(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func assertPausedCheckInspectionAndDirtyRefusal(t *testing.T, f *taskWorkflowFixture, taskID string, checkout *memoryWorktree, before taskstate.TaskState) {
	t.Helper()
	refs := maps.Clone(checkout.refs)
	probeError := errors.New("checkout identity probe")
	checkout.nextIdentityError = probeError

	view := inspectTaskRunWorkflow(t, f, taskID)

	assert.Contains(t, view.Next.Advice, "only on the reviewed commit")
	assert.Contains(t, view.Next.Advice, "fresh review")
	require.NotNil(t, view.Pending)
	assert.ErrorIs(t, checkout.nextIdentityError, probeError, "inspection must not probe the live checkout")
	inspected, _ := f.loadFinalTask(taskID)
	assert.Equal(t, before, inspected)
	assert.Equal(t, refs, checkout.refs)
	checkout.nextIdentityError = nil

	checkout.write("uncommitted.txt", "keep this edit\n")
	_, stderr, err := f.runError("", "task", "run", taskID)
	require.ErrorContains(t, err, "uncommitted changes")
	assert.NotContains(t, stderr, "Selected review commit:")
	refused, _ := f.loadFinalTask(taskID)
	assert.Equal(t, before, refused, "dirty replacement checkout must leave the old decision intact")
	assert.Equal(t, refs, checkout.refs)
	assert.Equal(t, "keep this edit\n", checkout.files["uncommitted.txt"])
	checkout.remove("uncommitted.txt")
}

func TestIntegrationWorkflowOperatorCommitStartsReviewAfterFailedCheck(t *testing.T) {
	for _, paused := range []bool{false, true} {
		name := "failed review"
		if paused {
			name = "pending decision"
		}
		t.Run(name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout, selected := f.withOperatorReviewCommit()
			f.pipelines("standard", map[string][]map[string]any{
				"standard": {
					{"kind": "check", "name": "first", "command": "first"},
					{"kind": "check", "name": "environment", "command": "environment"},
				},
				"quick": {{"kind": "check", "name": "smoke", "command": "smoke"}},
			})
			f.mustExecute("repo", "config", "set", "alpha", "review-pipeline", "standard")
			f.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.standard", "quick")
			var observed []string
			f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
				observed = append(observed, opts.Step.Name+"@"+checkout.head)
				if opts.Step.Name == "environment" && checkout.head == selected {
					if paused {
						return fixtureExitCode(7), checkExit(7)
					}
					return nil, errors.New("configured executable unavailable")
				}
				return fixtureExitCode(0), nil
			}
			_, _, err := f.runError("p\n", "task", "run", taskID)
			before, _ := f.loadFinalTask(taskID)
			require.Len(t, before.Reviews, 1)
			prior := before.Reviews[0]
			if paused {
				require.NoError(t, err)
				require.Equal(t, taskstate.ReviewStatusWaitingForAutomatedDecision, prior.Status)
				require.Len(t, prior.Findings, 1)
			} else {
				require.ErrorContains(t, err, "configured executable unavailable")
				require.Equal(t, taskstate.ReviewStatusFailed, prior.Status)
			}
			oldPhase := before.Work.ActiveWorkflow().Phases[prior.Address.Phase].(*work.ReviewPhase)
			checkout.write("check.conf", "environment fixed\n")
			fixCommit := f.commitOperatorChanges(checkout, "Fix check environment")
			if paused {
				// The new pipeline no longer contains the live position of the old
				// decision. Continuing its contract before replacement would fail.
				f.pipelines("standard", map[string][]map[string]any{
					"standard": {
						{"kind": "check", "name": "first", "command": "first"},
						{"kind": "check", "name": "fixed-environment", "command": "fixed-environment"},
					},
					"quick": {{"kind": "check", "name": "smoke", "command": "smoke"}},
				})
				assertPausedCheckInspectionAndDirtyRefusal(t, f, taskID, checkout, before)

				// Failed changed-candidate disclosure must prevent aborting the paused check or reserving a replacement.
				writeErr := errors.New("stderr closed before replacement disclosure")
				err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Selected review commit:", err: writeErr}, "task", "run", taskID)
				require.ErrorIs(t, err, review.ErrPresentationUnavailable)
				require.ErrorIs(t, err, writeErr)
				afterDisclosureErr, _ := f.loadFinalTask(taskID)
				assert.Equal(t, before, afterDisclosureErr, "failed replacement disclosure must not abort the paused review or reserve a replacement")
				assert.Len(t, observed, 2, "failed replacement disclosure must not run checks")

				// Updating workflow pipeline config before replacement is allowed and
				// does not mutate the paused review's contract.
				f.mustExecute("task", "config", taskID, "--pipeline", "quick")
				_, stderr := f.run("k\n", "task", "run", taskID)
				assert.Contains(t, stderr, fixCommit[:7]+" Fix check environment")
				assert.Contains(t, stderr, "addressed manually")
				assert.Contains(t, stderr, "  ! Earlier finding 1 remains open\n")
				assert.Contains(t, stderr, "  ✗ Fresh review blocked by remaining prior findings\n    Resume with: orpheus task run "+taskID+"\n")
				assert.NotContains(t, stderr, "Resuming review attempt")
				stopped, item := f.loadFinalTask(taskID)
				require.Len(t, stopped.Reviews, 1)
				assertTaskNotPublished(t, stopped, item)
				assert.Len(t, f.agent.launches, 1, "only the initial implementer ran")
				assert.Len(t, observed, 2, "keeping an unresolved blocker prevents fresh review")
				assert.Equal(t, before.Work.ActiveWorkflow().ReviewContracts, stopped.Work.ActiveWorkflow().ReviewContracts)
				f.mustExecute("task", "config", taskID, "--pipeline", "")
			}

			input := ""
			if paused {
				input = "a\nFixed the check environment in the new commit.\n"
			}
			stdout, stderr := f.run(input, "task", "run", taskID)

			assert.Contains(t, stderr, "Previous review commit: "+selected)
			assert.Contains(t, stderr, "Selected review commit: "+fixCommit)
			assert.Contains(t, stderr, fixCommit[:7]+" Fix check environment")
			if paused {
				assert.Contains(t, stderr, "  ! Earlier finding 1 marked addressed manually: Fixed the check environment in the new commit.\n")
			}
			assert.NotContains(t, stderr, "Resuming review attempt")
			assert.Contains(t, stdout, "Review passed for "+taskID)
			lastStep := "environment"
			if paused {
				lastStep = "fixed-environment"
			}
			assert.Equal(t, []string{"first@" + selected, "environment@" + selected,
				"first@" + fixCommit, lastStep + "@" + fixCommit}, observed)
			assert.Len(t, f.agent.launches, 1, "only the initial implementer ran")
			assert.Equal(t, checkout.filesAt(fixCommit), checkout.filesAt(checkout.head))
			final, _ := f.loadFinalTask(taskID)
			require.Len(t, final.Runs, 1)
			require.Len(t, final.Reviews, 2)
			assert.Equal(t, prior.Steps[0], final.Reviews[0].Steps[0])
			assert.Equal(t, prior.Steps[1].ExitCode, final.Reviews[0].Steps[1].ExitCode)
			assert.Equal(t, prior.Steps[1].Address, final.Reviews[0].Steps[1].Address)
			w := final.Work.ActiveWorkflow()
			require.Len(t, w.ReviewContracts, 2, "only the replacement captures a new contract")
			assert.Equal(t, before.Work.ActiveWorkflow().ReviewContracts[0], w.ReviewContracts[0])
			historicalPhase := w.Phases[prior.Address.Phase].(*work.ReviewPhase)
			assert.Equal(t, oldPhase.Contract, historicalPhase.Contract)
			assert.Equal(t, oldPhase.Scope, historicalPhase.Scope)
			if paused {
				historical := final.Reviews[0]
				assert.NotEqual(t, taskstate.ReviewStatusPassed, historical.Status)
				require.Len(t, historical.Findings, 1)
				assert.Equal(t, prior.Findings[0].Address, historical.Findings[0].Address)
				assert.Equal(t, prior.Findings[0].Title, historical.Findings[0].Title)
				assert.Equal(t, "Fixed the check environment in the new commit.", historical.Findings[0].AddressedManually)
			} else {
				assert.Equal(t, oldPhase, historicalPhase)
			}
			assert.Equal(t, "standard", final.Reviews[1].Pipeline)
			assert.Empty(t, final.Reviews[1].Findings)
			assert.Equal(t, fixCommit, assertPRDelivered(t, final).Input.Code.Commit)
		})
	}
}
