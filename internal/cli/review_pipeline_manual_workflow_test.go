//go:build integration

package cli_test

import (
	"errors"
	"io"
	"testing"

	"github.com/hea3ven/orpheus/internal/reviewviewer"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowViewerFailureAndInterruptedAssessmentKeepPriorCheckAndSelectedScope(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, selected := f.withOperatorReviewCommit()
	script := f.withReviewCommands()
	script.check("prior", checkResult{})
	f.configureReviewPipeline("standard", []review.Step{{Kind: review.KindCheck, Name: "prior", Command: "prior"}, {Kind: review.KindManual, Name: "inspect"}})
	calls := 0
	failure := errors.New("viewer failed")
	f.options.Dependencies.ReviewEffects.ViewDiff = func(req reviewviewer.Request) ([]reviewviewer.Note, error) {
		calls++
		assert.Equal(t, "git", req.Viewer)
		assert.Equal(t, selected, req.To)
		assert.Equal(t, "operator-change.txt", req.Path)
		assert.False(t, req.ReadOnly)
		return nil, failure
	}
	f.options.Dependencies.Terminal.AssessReview = func(input io.Reader, p review.ManualStepPrompt) (review.ManualResult, error) {
		assert.Zero(t, calls, "no viewer on entry")
		full, _, since := p.Comparisons(1)
		assert.Empty(t, since.From)
		files, err := p.Files(full)
		require.NoError(t, err)
		require.Len(t, files, 2)
		assert.Equal(t, "operator-change.txt", files[1].Path)
		_, err = p.ViewDiff(t.Context(), full, files[1].Path, input)
		require.ErrorIs(t, err, failure)
		return review.ManualResult{}, review.ErrManualInputUnavailable
	}
	_, firstStderr := f.run("", "task", "run", id)
	assert.Contains(t, firstStderr, "    ⏸ Review paused\n      Resume with: orpheus task run "+id+"\n")
	assert.NotContains(t, firstStderr, "✓ Approved")
	assert.NotContains(t, firstStderr, "Threads:")
	assert.NotContains(t, firstStderr, "Submitted manual review")
	paused, item := f.loadFinalTask(id)
	assertTaskNotPublished(t, paused, item)
	require.Len(t, paused.Reviews, 1)
	assert.Equal(t, taskstate.ReviewStatusWaitingForManual, paused.Reviews[0].Status)
	assert.Equal(t, selected, checkout.head)
	pausedPhase := paused.Work.ActiveWorkflow().Phases[paused.Reviews[0].Address.Phase].(*work.ReviewPhase)
	require.NotNil(t, pausedPhase.Scope.Destination)
	originalDestination := *pausedPhase.Scope.Destination
	require.Len(t, paused.Reviews[0].Steps, 2)
	originalStepAddress := paused.Reviews[0].Steps[1].Address

	repo := f.options.Dependencies.ReviewCandidateGit.(*memoryWorktreeRepo)
	movedOriginMain := repo.advanceOriginMain("Advance origin/main while manual review is paused")
	require.NotEqual(t, originalDestination.Commit, movedOriginMain)

	f.options.Dependencies.Terminal.AssessReview = scriptedAssessment
	_, stderr := f.run("a\n", "task", "run", id)
	assert.Contains(t, stderr, "Full task: base → R2 ("+selected[:7]+")")
	assert.Contains(t, stderr, "    ✓ Approved\n")
	assert.NotContains(t, stderr, "✓ Approved (")
	assert.NotContains(t, stderr, "Submitted manual review")
	assert.NotContains(t, stderr, "Git status")
	resumed, _ := f.loadFinalTask(id)
	require.Len(t, resumed.Reviews, 1)
	resumedPhase := resumed.Work.ActiveWorkflow().Phases[resumed.Reviews[0].Address.Phase].(*work.ReviewPhase)
	require.NotNil(t, resumedPhase.Scope.Destination)
	assert.Equal(t, originalDestination, *resumedPhase.Scope.Destination, "resuming a paused manual step must preserve the recorded destination scope")
	assert.Equal(t, originalStepAddress, resumed.Reviews[0].Steps[1].Address, "resuming a paused manual step must reuse its step address")
	assert.Equal(t, paused.Reviews[0].Steps[0], resumed.Reviews[0].Steps[0])
	assert.Equal(t, []string{"prior"}, script.checkCalls)
	assert.Equal(t, 1, calls, "no automatic viewer replay")
	assertPRDelivered(t, resumed)
}
