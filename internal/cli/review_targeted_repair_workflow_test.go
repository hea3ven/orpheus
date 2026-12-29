//go:build workflow

package cli_test

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowThreadedReviewRetainsReplyOnlyFollowUp(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	f.options.Environment["ORPHEUS_EXPERIMENT_REVIEW_SCOPE"] = "incremental"
	id, checkout := f.withCapturedImplementation()
	commit := checkout.head
	check := f.withReviewCommands()
	check.check("checks", checkResult{}, checkResult{})
	pipelines := map[string][]map[string]any{
		"quick": {{"kind": "manual", "name": "quick"}},
		"strict": {
			{"kind": "check", "name": "checks", "command": "checks"},
			{"kind": "agent_review", "name": "correctness"}, {"kind": "agent_review", "name": "usability"},
			{"kind": "manual", "name": "local-review"},
		},
	}
	f.pipelines("quick", pipelines)
	const opening = "\x1b[31mWhat happens to the cursor?\x1b[0m\n\nCheck the last match.\a"
	f.reviewers(semanticAgentOutcome{noVerdict: true, captureContext: true, err: checkExit(7), runCommands: func(opts cli.CommandOptions) error {
		require.NoError(t, recordThreadFixture(opts, opening))
		for range 2 {
			_, err := agentSubcommand(opts, "agent", "review", "verdict", "send-back")
			require.NoError(t, err)
		}
		_, err := agentSubcommand(opts, "agent", "review", "verdict", "approve")
		require.ErrorContains(t, err, "already send-back")
		_, err = agentSubcommand(opts, "agent", "thread", "resolve", "T-01")
		return err
	}})
	reply := func(body string) func(cli.CommandOptions) error {
		return func(opts cli.CommandOptions) error {
			_, err := agentSubcommand(opts, "agent", "thread", "reopen", "T-01")
			require.Error(t, err)
			const checked = "/fixture/report/reply.md "
			opts.Dependencies.ReadAgentInputFile = func(path string) ([]byte, error) {
				if path == checked {
					return []byte(body), nil
				}
				return []byte("Different file"), nil
			}
			_, err = agentSubcommand(opts, "agent", "thread", "reply", "T-01", "--body-file", "/fixture/report/subdir/../reply.md ")
			return err
		}
	}
	crash := errors.New("implementation stopped after replying")
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{err: crash, captureContext: true, runCommands: reply("Investigating the boundary.")})
	interrupted := errors.New("could not reserve follow-up")
	f.rejectWorkWrite(id, interrupted, func(w *work.Workflow) bool {
		attempt, ok := w.LastPhase().(*work.ImplementationPhase)
		return ok && attempt.FollowUp != nil
	})
	f.mustExecute("task", "config", id, "--pipeline", "strict")
	dispatchGit := f.options.Dependencies.DispatchGit
	unavailable := errors.New("checkout setup unavailable")
	f.options.Dependencies.DispatchGit = unavailablePreparation{Git: dispatchGit, err: unavailable}
	_, stderr1, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, interrupted)
	assert.Contains(t, stderr1, "    ↩ Sent back for changes (")
	assert.Contains(t, stderr1, "    Threads: 1 opened · 1 resolved\n")
	assert.NotContains(t, stderr1, "T-01")
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	sentBack, _ := f.loadFinalTask(id)
	require.Len(t, sentBack.Runs, 1)
	require.Equal(t, taskstate.ReviewStatusBlocked, sentBack.Reviews[0].Status)
	assertGenericFollowUpInspection(t, f, id)
	_, _, err = f.runError("", "task", "config", id, "--pipeline", "typo")
	require.ErrorContains(t, err, "does not match a configured review pipeline")
	retained, _ := f.loadFinalTask(id)
	assert.Equal(t, sentBack.Work, retained.Work, "invalid pipeline must not mutate workflow")
	f.pipelines("quick", map[string][]map[string]any{"quick": pipelines["quick"]})
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorContains(t, err, `review pipeline "strict" does not match a configured review pipeline`)
	retained, _ = f.loadFinalTask(id)
	assert.Equal(t, sentBack.Work, retained.Work, "missing configured pipeline must not reserve a follow-up")
	assert.Len(t, f.agent.launches, 2, "missing configured pipeline must not launch an implementer")
	assert.Equal(t, commit, checkout.head)
	f.pipelines("quick", pipelines)
	_, stderrUnavailable, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, unavailable, "resuming a saved send-back verifies the recorded checkout before launching repair")
	assert.Equal(t, []string{"◆ REVIEW · resumed"}, extractPhaseHeadings(stderrUnavailable))
	retained, _ = f.loadFinalTask(id)
	assert.Equal(t, sentBack.Work, retained.Work)
	assert.Len(t, f.agent.launches, 2)

	minimalGit := &minimalCheckoutOnlyGit{checkout: dispatchGit, err: errors.New("resumed repair repeated preparation")}
	f.options.Dependencies.DispatchGit = minimalGit
	_, stderrRetry, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, crash)
	assert.Equal(t, 1, minimalGit.pathModeCalls)
	assert.Equal(t, 1, minimalGit.worktreeRootCalls)
	assert.Equal(t, 1, minimalGit.branchCalls)
	assert.Equal(t, []string{"◆ REVIEW · resumed", "◆ IMPLEMENTATION"}, extractPhaseHeadings(stderrRetry))
	assert.Contains(t, stderrRetry, "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: implementer\n  Follow-up: R1\n")
	assert.NotContains(t, stderrRetry, "    ↩ Sent back for changes")
	assert.NotContains(t, stderrRetry, "    Threads:")
	failed, _ := f.loadFinalTask(id)
	assertGenericFollowUpInspection(t, f, id)
	require.Len(t, failed.Reviews, 1)
	require.Len(t, failed.Reviews[0].Steps, 2, "send-back defers all remaining steps")
	assert.Equal(t, work.VerdictSendBack, failed.Reviews[0].Steps[1].Verdict.Decision)
	assert.Equal(t, taskstate.RunStatusFailed, failed.Reviews[0].Steps[1].Execution.Status)
	assert.Equal(t, taskstate.ReviewStatusBlocked, failed.Reviews[0].Status)
	assert.Contains(t, f.agent.contexts[2], "Review the threads and take whatever action is appropriate.")
	assert.NotContains(t, f.agent.contexts[2], opening)
	assert.Equal(t, "Investigating the boundary.", readThreadFixture(t, f, id).Comments[1].Body)

	repair := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair, runCommands: reply("The selection was already cleared.")})
	f.reviewers(semanticAgentOutcome{captureContext: true, runCommands: func(opts cli.CommandOptions) error {
		_, err := agentSubcommand(opts, "agent", "thread", "reopen", "T-01")
		return err
	}}, semanticAgentOutcome{captureContext: true, runCommands: func(opts cli.CommandOptions) error {
		_, err := agentSubcommand(opts, "agent", "thread", "resolve", "T-01")
		require.ErrorContains(t, err, "originating review step")
		return nil
	}})
	f.options.Dependencies.Terminal.AssessReview = func(_ io.Reader, prompt review.ManualStepPrompt) (review.ManualResult, error) {
		require.Len(t, prompt.Threads, 1)
		assert.Equal(t, "open", prompt.Threads[0].Status)
		assert.Equal(t, opening, prompt.Threads[0].Comments[0].Body)
		return threadAssessment(review.ManualApprove, review.ThreadEdits{Openings: [][]string{{"Keep this other thread open."}}, Updates: []review.ThreadUpdate{{ID: "T-01", Resolved: new(true)}}}), nil
	}
	_, stderr := f.run("", "task", "run", id)
	assert.Equal(t, 2, minimalGit.pathModeCalls, "retrying failed generic follow-up checks recorded checkout once without repeating Preparation")
	assert.Equal(t, 2, minimalGit.worktreeRootCalls)
	assert.Equal(t, 2, minimalGit.branchCalls)
	assert.Equal(t, []string{"◆ IMPLEMENTATION · resumed", "◆ IMPLEMENTATION", "◆ REVIEW", "◆ PUBLICATION", "◆ EXTERNAL REVIEW"}, extractPhaseHeadings(stderr))
	assert.Contains(t, stderr, "◆ IMPLEMENTATION · resumed\n  Attempt: 2\n  Status: previous attempt exited with error\n\n◆ IMPLEMENTATION\n  Attempt: 3\n  Implementer: implementer\n  Follow-up: R1\n")
	assert.Contains(t, stderr, "  ✓ No changes; reused R1 ("+commit[:7]+")\n")
	assert.NotContains(t, stderr, "Committed R2", "reply-only follow-up must reuse R1 without creating a new commit")
	assert.NotContains(t, stderr, "Retained output:", "in-visit unchanged capture must not also emit pre-existing output context")
	correctnessIdx := strings.Index(stderr, "  ◇ 2/4 · correctness · agent review · reviewer\n")
	usabilityIdx := strings.Index(stderr, "  ◇ 3/4 · usability · agent review · reviewer\n")
	manualIdx := strings.Index(stderr, "  ◇ 4/4 · local-review · manual\n")
	require.NotEqual(t, -1, correctnessIdx)
	require.NotEqual(t, -1, usabilityIdx)
	require.NotEqual(t, -1, manualIdx)
	correctnessSection := stderr[correctnessIdx:usabilityIdx]
	usabilitySection := stderr[usabilityIdx:manualIdx]
	assert.Contains(t, correctnessSection, "    ✓ Approved (")
	assert.Contains(t, correctnessSection, "    Threads: 1 reopened\n")
	assert.NotContains(t, correctnessSection, "reply", "implementer replies must not be attributed to the reviewer")
	assert.Contains(t, usabilitySection, "    ✓ Approved (")
	assert.NotContains(t, usabilitySection, "    Threads:", "clean approval with no thread activity must omit empty summary despite open threads")
	pubIdx := strings.Index(stderr, "◆ PUBLICATION\n")
	require.NotEqual(t, -1, pubIdx)
	manualSection := stderr[manualIdx:pubIdx]
	assert.Contains(t, manualSection, "    ✓ Approved\n")
	assert.NotContains(t, manualSection, "✓ Approved (")
	assert.Contains(t, manualSection, "    Threads: 1 opened · 1 resolved\n")
	assert.NotContains(t, manualSection, "T-01")
	assert.NotContains(t, manualSection, "T-02")
	assert.NotContains(t, manualSection, "Next:")
	assert.NotContains(t, stderr, "Submitted manual review")
	final, item := f.loadFinalTask(id)
	assert.Equal(t, []string{"checks", "checks"}, check.checkCalls)
	require.Len(t, final.Reviews, 2)
	assert.Equal(t, taskstate.ReviewStatusPassed, final.Reviews[1].Status)
	assert.Equal(t, "strict", final.Reviews[1].Pipeline)
	require.Len(t, final.Runs, 3)
	assert.Equal(t, commit, final.Runs[2].Completion.Commit, "reply-only follow-up must retain the exact reviewed commit")
	assert.Empty(t, final.Runs[2].ReviewFollowUp.FindingIndexes)
	require.Len(t, f.agent.contexts, 6)
	correctness, usability := f.agent.contexts[4], f.agent.contexts[5]
	assert.Contains(t, correctness, "unchanged since your last completed review (`"+commit+"`)")
	assert.Contains(t, correctness, "outstanding findings and follow-up responses")
	assert.Contains(t, correctness, "git diff "+checkout.initial+" "+commit)
	assert.Contains(t, usability, "Cover the complete change set", "this reviewer was not reached on the first attempt")
	assertPRDelivered(t, final)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	thread := readThreadFixture(t, f, id)
	assert.Equal(t, commit, thread.Revision)
	assert.Equal(t, "correctness", thread.OpenedBy.Step)
	assert.Equal(t, "resolved", thread.Status)
	require.Len(t, thread.Comments, 3)
	assert.Equal(t, 2, thread.Comments[1].Author.ImplementationAttempt)
	assert.Equal(t, 3, thread.Comments[2].Author.ImplementationAttempt)
	assert.Equal(t, "The selection was already cleared.", thread.Comments[2].Body)
	require.Len(t, thread.Transitions, 3)
	assert.Equal(t, "operator", thread.Transitions[2].Author.Role)
	list, _ := f.mustExecute("task", "show", "thread", id, "--workflow", "1", "--json")
	var summaries []taskstate.ThreadSummary
	require.NoError(t, json.Unmarshal([]byte(list), &summaries))
	require.Len(t, summaries, 2)
	assert.Equal(t, "\x1b[31mWhat happens to the cursor?\x1b[0m", summaries[0].Preview)
	assert.Equal(t, opening, thread.Comments[0].Body, "JSON retains the original comment")
	assert.Equal(t, "open", summaries[1].Status)
	assert.NotContains(t, list, "Check the last match.")
	textList, _ := f.mustExecute("task", "show", "thread", id)
	assert.Contains(t, textList, "T-01 [resolved] What happens to the cursor?\n")
	assert.NotContains(t, textList, "\x1b")
	agentDetail, _ := f.mustExecute("task", "show", "thread", id, "T-01")
	assert.Contains(t, agentDetail, "What happens to the cursor?\n\nCheck the last match.\n")
	assert.NotContains(t, agentDetail, "\x1b")
	assert.NotContains(t, agentDetail, "\a")
	assert.Contains(t, agentDetail, "opened by reviewer · pass 1 · strict/correctness (step 2)")
	assert.Contains(t, agentDetail, "implementer · pass 1 · implementation attempt 3")
	manualDetail, _ := f.mustExecute("task", "show", "thread", id, "T-02")
	assert.Contains(t, manualDetail, "opened by operator · pass 2 · strict/local-review (step 4)")
	assert.Contains(t, manualDetail, "operator · pass 2 · strict/local-review (step 4)\nKeep this other thread open.")
}

func assertGenericFollowUpInspection(t *testing.T, f *taskWorkflowFixture, id string) {
	t.Helper()
	view := inspectTaskRunWorkflow(t, f, id)
	assert.Equal(t, "review_follow_up", view.Next.Action)
	assert.Equal(t, 1, view.Next.Attempt, "action identifies the originating review")
	assert.Empty(t, view.Findings, "generic follow-up does not target findings")
}

func readThreadFixture(t *testing.T, f *taskWorkflowFixture, id string) taskstate.ThreadView {
	t.Helper()
	output, _ := f.mustExecute("task", "show", "thread", id, "T-01", "--json")
	var thread taskstate.ThreadView
	require.NoError(t, json.Unmarshal([]byte(output), &thread))
	return thread
}
