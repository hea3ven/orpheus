//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowManualReviewCreatesOnlySelectedFollowUp(t *testing.T) {
	for _, pauseFirst := range []bool{false, true} {
		name := "attached approval"
		if pauseFirst {
			name = "approval after pause"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			script := fixture.withReviewCommands()
			prior := script.check("prior", checkResult{})
			fixture.configureReviewPipeline("standard", []review.Step{
				{Kind: review.KindCheck, Name: "prior", Command: prior},
				{Kind: review.KindManual, Name: "inspect"},
			})
			const proposal = "t\nFollow-up\nExtract helper later\n\nExtract helper\nExtract the helper later.\nHelper extraction has tests.\n"
			var paused taskstate.ReviewAttempt
			if pauseFirst {
				fixture.run(proposal+"q\n", "task", "run", taskID)
				paused = loadLatestReview(t, fixture, taskID)
				require.Equal(t, taskstate.ReviewStatusWaitingForManual, paused.Status)
				assert.Empty(t, paused.Findings, "unsubmitted proposals are discarded")
				assert.Equal(t, []string{taskID}, fixture.loadFinalTaskIDs())
			}

			stdout, stderr := fixture.run(proposal+"a\n1\n", "task", "run", taskID)

			assert.Contains(t, stdout, "Review passed for "+taskID)
			assert.Contains(t, stderr, "Create follow-up tasks [numbers, a=all, n=none]")
			state, _ := fixture.loadFinalTask(taskID)
			require.Len(t, state.Reviews, 1)
			latest := state.Reviews[0]
			assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
			if pauseFirst {
				assert.Equal(t, paused.StartedAt, latest.StartedAt)
				assert.Equal(t, paused.Steps[0], latest.Steps[0])
			}
			require.Len(t, latest.Findings, 1)
			followUp := latest.Findings[0].CreatedTaskID
			require.NotEmpty(t, followUp)
			assert.NotNil(t, latest.Findings[0].CreatedTaskAt)
			assert.Contains(t, stderr, "Created follow-up task "+followUp+" for review finding 1.")
			_, created := fixture.loadFinalTask(followUp)
			assert.Equal(t, "Extract helper", created.Title)
			assert.Equal(t, "Extract the helper later.\n\nProvenance:\nDiscovered during review of "+taskID+" in repository alpha (review attempt 1, finding 1). Review step: inspect.", created.Description)
			assert.Equal(t, "Helper extraction has tests.", created.AcceptanceCriteria)
			assert.Equal(t, taskmodel.StatusOpen, created.Status)
			assert.Equal(t, []string{"prior"}, script.checkCalls)
			assert.Len(t, fixture.agent.launches, 1)
			assertUnconsentedPublication(t, state)
			shown, _ := fixture.mustExecute("task", "show", taskID, "--history")
			assert.Contains(t, shown, latest.StartedAt.Format(time.RFC3339)+" Review attempt 1 started")
			assert.Contains(t, shown, latest.Findings[0].CreatedTaskAt.Format(time.RFC3339)+" Review attempt 1 finding 1 (workflow 1) created follow-up task "+followUp)

			_, stderr = fixture.run("", "task", "run", taskID)
			assert.NotContains(t, stderr, "Create follow-up tasks")
			assert.ElementsMatch(t, []string{taskID, followUp}, fixture.loadFinalTaskIDs())
		})
	}
}

// A created task and its receipt are separate facts: failure to save the
// receipt is not permission to retry; failure to print it must not erase it.
func TestIntegrationWorkflowFollowUpCreationStopsAtTheFirstUnreportedTask(t *testing.T) {
	for _, stop := range []string{"receipt", "output"} {
		t.Run(stop, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, _ := f.withCapturedImplementation()
			f.configureReviewPipeline("standard", []review.Step{{Kind: review.KindManual, Name: "inspect"}})
			const draft = "v\nA note\nNot a task.\n\n" +
				"t\nFirst proposal\nEvidence one.\n\nFirst task\nFirst description.\nFirst criteria.\n" +
				"t\nSecond proposal\nEvidence two.\n\nSecond task\nSecond description.\nSecond criteria.\na\nq\n"
			_, _, err := f.runError(draft, "task", "run", id)
			require.ErrorIs(t, err, review.ErrInteractionRequired)
			before, _ := f.loadFinalTask(id)
			require.Len(t, before.Reviews, 1)
			require.Len(t, before.Reviews[0].Findings, 3)
			fault := errors.New("follow-up " + stop + " unavailable")
			var diagnostics bytes.Buffer
			var output io.Writer = &diagnostics
			if stop == "receipt" {
				f.rejectWorkWrite(id, fault, func(w *work.Workflow) bool {
					phase := w.LastPhase().(*work.ReviewPhase)
					return phase.Steps[0].(*work.ManualReviewStep).Findings[2].CreatedTask != nil
				})
			} else {
				output = followUpReportWriter{buffer: &diagnostics, onCreated: func(line string) error {
					finding := loadLatestReview(t, f, id).Findings[2]
					require.NotEmpty(t, finding.CreatedTaskID, "the receipt must be durable before its ID is reported")
					assert.Contains(t, line, "Created follow-up task "+finding.CreatedTaskID+" for review finding 3.")
					return fault
				}}
			}

			err = f.runWithWriters("2,1,2\n", io.Discard, output, "task", "run", id)

			require.ErrorIs(t, err, fault)
			assert.Contains(t, diagnostics.String(), "1. First task (review finding 2)")
			assert.Contains(t, diagnostics.String(), "2. Second task (review finding 3)")
			assert.NotContains(t, diagnostics.String(), "Created follow-up task")
			ids := f.loadFinalTaskIDs()
			require.Len(t, ids, 2, "stop without retrying or creating the next proposal")
			for _, createdID := range ids {
				if createdID == id {
					continue
				}
				_, created := f.loadFinalTask(createdID)
				assert.Equal(t, "Second task", created.Title)
				assert.Equal(t, "Second description.\n\nProvenance:\nDiscovered during review of "+id+" in repository alpha (review attempt 1, finding 3). Review step: inspect.", created.Description)
				assert.Equal(t, "Second criteria.", created.AcceptanceCriteria)
			}
			after, _ := f.loadFinalTask(id)
			assert.Equal(t, before.Runs, after.Runs)
			assert.Equal(t, before.Reviews[0].Status, after.Reviews[0].Status)
			assert.IsType(t, &work.ReviewPhase{}, after.Work.ActiveWorkflow().LastPhase())
			if stop == "receipt" {
				assert.Equal(t, before.Work, after.Work, "a failed receipt must not invent an observed task ID")
				return
			}
			require.ErrorIs(t, err, review.ErrPresentationUnavailable)
			observed := after.Reviews[0].Findings[2]
			require.NotEmpty(t, observed.CreatedTaskID)
			assert.NotEqual(t, id, observed.CreatedTaskID)
			assert.Contains(t, ids, observed.CreatedTaskID)
			assert.Empty(t, after.Reviews[0].Findings[1].CreatedTaskID)
			_, stderr := f.run("1\n", "task", "run", id)
			assert.Contains(t, stderr, "1. First task (review finding 2)")
			assert.NotContains(t, stderr, "Second task (review finding 3)")
			finished := loadLatestReview(t, f, id)
			assert.Equal(t, observed, finished.Findings[2])
			firstID := finished.Findings[1].CreatedTaskID
			require.NotEmpty(t, firstID)
			_, first := f.loadFinalTask(firstID)
			assert.Equal(t, "First task", first.Title)
			assert.ElementsMatch(t, []string{id, observed.CreatedTaskID, firstID}, f.loadFinalTaskIDs())
		})
	}
}

type followUpReportWriter struct {
	buffer    *bytes.Buffer
	onCreated func(string) error
}

func (w followUpReportWriter) Write(p []byte) (int, error) {
	if line := string(p); strings.HasPrefix(line, "Created follow-up task ") {
		if err := w.onCreated(line); err != nil {
			return 0, err
		}
	}
	return w.buffer.Write(p)
}

func TestIntegrationWorkflowTaskReviewCanAbortWhenSeparateTaskCreationFails(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		return reviewCreateFailureBackend{memoryTaskBackend: fixture.backend, err: errors.New("database locked")}, nil
	}
	const proposal = "t\nFollow-up\nExtract helper later\n\nExtract helper\nExtract the helper later.\nHelper extraction has tests.\na\n1\n"
	headBefore := checkout.head
	_, _, err := fixture.runError(proposal, "task", "run", taskID)
	require.ErrorIs(t, err, review.ErrInteractionRequired, "EOF at failure confirmation preserves approval")
	assert.Equal(t, taskstate.ReviewStatusPassed, loadLatestReview(t, fixture, taskID).Status)
	assert.Equal(t, []string{taskID}, fixture.loadFinalTaskIDs())

	stdout, stderr := fixture.run("1\nn\n", "task", "run", taskID)

	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "Failed to create follow-up task for review finding 1")
	assert.Equal(t, headBefore, checkout.head)
	latest := loadLatestReview(t, fixture, taskID)
	assert.Equal(t, taskstate.ReviewStatusAborted, latest.Status)
	require.Len(t, latest.Findings, 1)
	assert.Empty(t, latest.Findings[0].CreatedTaskID)
	assert.Nil(t, latest.Findings[0].CreatedTaskAt)
	assert.Equal(t, []string{taskID}, fixture.loadFinalTaskIDs())
	state, item := fixture.loadFinalTask(taskID)
	assertTaskNotPublished(t, state, item)
}

type reviewCreateFailureBackend struct {
	*memoryTaskBackend
	err error
}

func (b reviewCreateFailureBackend) Create(context.Context, taskmodel.CreateOptions) (taskmodel.Task, error) {
	return taskmodel.Task{}, b.err
}
