//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/cli"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewPipelineHunkManualCommandFailureRemainsOperationalErrorThroughCLI(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	script := fixture.withReviewCommands()
	manual := script.hunkCommand("hunk-manual", hunkCommandResult{code: 42, stdout: "hunk stdout before failure\n"})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "inspect", "command": manual, "hunk_notes": true}}})

	stdout, stderr, err := fixture.runError("\n", "task", "run", "--pipeline", "standard", taskID)

	must.Error(err)
	is.Contains(stdout, "hunk stdout before failure")
	is.Contains(stderr, "Run manual command for step \"inspect\"")
	is.NotContains(stderr, "Review action")
	is.ErrorContains(err, "run manual step \"inspect\"")
	is.Equal([]string{"hunk-manual"}, script.hunkCalls)
	latest := loadLatestReview(t, fixture, taskID)
	is.Equal(taskstate.ReviewStatusFailed, latest.Status)
	is.Empty(latest.Findings)
	loaded, task := fixture.loadFinalTask(taskID)
	assertTaskNotPublished(t, loaded, task)
}

func TestIntegrationWorkflowTaskReviewConfirmedManualCommandRerunsAfterPauseWithoutReplacingAssessment(t *testing.T) {
	for _, exitCode := range []int{0, 7} {
		t.Run(fmt.Sprintf("rerun exit=%d", exitCode), func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout := fixture.withCapturedImplementation()
			script := fixture.withReviewCommands()
			manual := script.check("manual", checkResult{stdout: "manual command ran inspect\n"}, checkResult{code: exitCode, stdout: "manual command reopened inspect\n"})
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{
				"kind": "manual", "name": "inspect", "command": manual,
				"args": []string{"diff", "$base", "literal $base", "$HOME"},
			}}})
			fixture.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
				assert.Equal(t, []string{"diff", checkout.initial, "literal $base", "$HOME"}, opts.Step.Args)
				return script.runCheck(opts)
			}
			const confirmation = `Run manual command for step "inspect" ("manual" "diff" "$base" "literal $base" "$HOME")`
			repo := fixture.options.Dependencies.FinalizationGit.(reviewPublicationPreview).worktree.repo
			reviewedDestination := checkout.head
			repo.originHeads["main"] = reviewedDestination
			fixture.forceInteractiveReviewOutput(100)

			stdout, stderr := fixture.run("\nv\nNote\nRetain this observation.\nConsider later.\nq\n", "task", "run", "--pipeline", "standard", taskID)
			assert.Contains(t, stdout, "manual command ran inspect")
			assert.Contains(t, stderr, confirmation)
			assert.Contains(t, stderr, "Review paused for "+taskID)
			assert.Contains(t, stderr, "\x1b[34m≡ TASK CHANGES SINCE BASELINE")
			assert.Contains(t, stderr, "\x1b[36m↳ NEXT")
			paused, _ := fixture.loadFinalTask(taskID)
			require.Len(t, paused.Reviews[0].Steps, 1)
			owner := paused.Reviews[0].Steps[0].Address
			pausedReview := paused.Work.Workflows[0].Phases[owner.Phase].(*work.ReviewPhase)
			require.Equal(t, &work.Destination{Remote: "origin", Branch: "main", Commit: reviewedDestination}, pausedReview.Scope.Destination)
			initial := pausedReview.Steps[0].(*work.ManualReviewStep)
			require.NotNil(t, initial.CommandResult)
			require.Empty(t, initial.Findings, "pause discards unsubmitted edits, not command observations")
			assert.Nil(t, initial.Decision)

			repo.originHeads["main"] = checkout.initial
			fixture.options.Environment["NO_COLOR"] = "" // Presence, even with no value, disables color.
			stdout, stderr, err := fixture.runError("\na\n", "task", "run", taskID)
			assert.Contains(t, stdout, "manual command reopened inspect")
			assert.Contains(t, stderr, confirmation)
			assert.Contains(t, stderr, "≡ TASK CHANGES SINCE BASELINE")
			assert.NotContains(t, stderr, "\x1b[34m≡ TASK CHANGES SINCE BASELINE")
			assert.NotContains(t, stderr, "\x1b[36m↳ NEXT")
			assert.Equal(t, []string{"manual", "manual"}, script.checkCalls)
			final, item := fixture.loadFinalTask(taskID)
			require.Len(t, final.Reviews, 1)
			require.Len(t, final.Reviews[0].Steps, 1, "reopening a manual command is not a new assessment")
			assert.True(t, owner.Equal(final.Reviews[0].Steps[0].Address))
			resumedReview := final.Work.Workflows[0].Phases[owner.Phase].(*work.ReviewPhase)
			assert.Equal(t, pausedReview.Scope.Destination, resumedReview.Scope.Destination)
			current := resumedReview.Steps[0].(*work.ManualReviewStep)
			assert.Equal(t, initial.CommandResult, current.CommandResult, "the original observation is immutable")
			assert.Equal(t, initial.Findings, current.Findings)
			assert.Equal(t, 0, *final.Reviews[0].Steps[0].ExitCode)
			if exitCode != 0 {
				require.ErrorContains(t, err, "run manual step \"inspect\"")
				assert.Equal(t, taskstate.ReviewStatusFailed, final.Reviews[0].Status)
				assert.Nil(t, current.Decision)
				assertTaskNotPublished(t, final, item)
			} else {
				require.NoError(t, err, "stderr: %s", stderr)
				assert.Equal(t, taskstate.ReviewStatusPassed, final.Reviews[0].Status)
				assertUnconsentedPublication(t, final)
			}
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.False(t, item.OrpheusMetadata().HasPRURL)
		})
	}
}

func TestIntegrationWorkflowTaskReviewImportsHunkNotesWithSelectedDisposition(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		note       review.HunkNote
		wantStatus taskstate.ReviewStatus
		wantType   taskstate.FindingType
		wantOutput string
	}{
		{name: "blocking", input: "\nb\nf\n", note: review.HunkNote{NoteID: "user:1", FilePath: "README.md", NewRange: []int{12, 12}, Body: "This must be fixed before publication."}, wantStatus: taskstate.ReviewStatusBlocked, wantType: taskstate.FindingTypeBlocking, wantOutput: "Imported Hunk note user:1 as blocking finding."},
		{name: "advisory", input: "\nv\na\n", note: review.HunkNote{NoteID: "user:2", FilePath: "docs.md", OldRange: []int{4, 5}, Body: "Consider tightening this wording later."}, wantStatus: taskstate.ReviewStatusPassed, wantType: taskstate.FindingTypeAdvisory, wantOutput: "Imported Hunk note user:2 as advisory finding."},
		{name: "empty", input: "\na\n", note: review.HunkNote{}, wantStatus: taskstate.ReviewStatusPassed},
		{name: "paused import", input: "\nv\nq\n", note: review.HunkNote{NoteID: "user:4", FilePath: "docs.md", Body: "An unsubmitted imported note"}, wantStatus: taskstate.ReviewStatusWaitingForManual, wantOutput: "Imported Hunk note user:4 as advisory finding."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout := fixture.withCapturedImplementation()
			script := fixture.withReviewCommands()
			var notes []review.HunkNote
			if test.note.NoteID != "" {
				notes = []review.HunkNote{test.note}
			}
			manual := script.hunkCommand("hunk", hunkCommandResult{notes: notes, stdout: "hunk command ran\n"})
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{
				"kind": "manual", "name": "inspect", "command": manual,
				"args": []string{"diff", "$base"}, "hunk_notes": true,
			}}})
			fixture.options.Dependencies.ReviewEffects.RunHunkCommand = func(opts review.HunkCommandOptions) (*int, []review.HunkNote, error) {
				is.Equal([]string{"diff", checkout.initial}, opts.Step.Args)
				return script.runHunkCommand(opts)
			}
			if test.wantStatus == taskstate.ReviewStatusBlocked {
				fixture.repairExitsWithoutCompletion()
			}

			stdout, stderr := fixture.run(test.input, "task", "run", "--pipeline", "standard", taskID)

			if test.note.NoteID != "" {
				is.Contains(stdout, "hunk command ran")
				is.Contains(stderr, "Captured 1 Hunk note(s)")
				is.Contains(stderr, test.wantOutput)
			} else {
				is.NotContains(stderr, "Captured 1 Hunk note")
			}
			state, _ := fixture.loadFinalTask(taskID)
			latest, ok := taskstate.LatestReview(state)
			must.True(ok)
			is.Equal(test.wantStatus, latest.Status)
			must.Len(latest.Steps, 1)
			must.NotNil(latest.Steps[0].ExitCode, "command observations survive draft loss")
			is.Zero(*latest.Steps[0].ExitCode)
			if test.wantType == "" {
				is.Empty(latest.Findings)
				return
			}
			must.Len(latest.Findings, 1)
			is.Equal(test.wantType, latest.Findings[0].Type)
			is.Contains(latest.Findings[0].Description, "Note ID: "+test.note.NoteID)
		})
	}
}

func TestIntegrationWorkflowTaskReviewImportsHunkSeparateTaskNoteAndCreatesFollowUp(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	script := fixture.withReviewCommands()
	manual := script.hunkCommand("hunk-manual", hunkCommandResult{notes: []review.HunkNote{{NoteID: "user:3", FilePath: "internal/app.go", NewRange: []int{30, 31}, Body: "This helper extraction can be separate."}}})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "inspect", "command": manual, "hunk_notes": true}}})
	input := strings.Join([]string{"", "t", "Extract helper", "Extract the helper later.", "Helper extraction has tests.", "a", "a", ""}, "\n")

	stdout, stderr := fixture.run(input, "task", "run", "--pipeline", "standard", taskID)

	is.Contains(stdout, "Review passed for "+taskID)
	is.Contains(stderr, "Imported Hunk note user:3 as separate-task finding.")
	is.Contains(stderr, "for review finding 1.")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(latest.Findings, 1)
	is.Equal(taskstate.FindingTypeSeparateTask, latest.Findings[0].Type)
	followUp := latest.Findings[0].CreatedTaskID
	must.NotEmpty(followUp)
	is.ElementsMatch([]string{taskID, followUp}, fixture.loadFinalTaskIDs())
	_, created := fixture.loadFinalTask(followUp)
	is.Equal("Extract helper", created.Title)
	is.NotNil(latest.Findings[0].CreatedTaskAt)
}

func TestIntegrationWorkflowTaskReviewManualCommandEOFConfirmationHandlesUnavailableInput(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantMessage string
		wantStatus  taskstate.ReviewStatus
	}{
		{name: "empty EOF", input: "", wantMessage: "Review for %s is waiting for manual step \"inspect\" because manual review input is unavailable.", wantStatus: taskstate.ReviewStatusWaitingForManual},
		{name: "ordinary decline", input: "n\n", wantMessage: "Review aborted for %s.", wantStatus: taskstate.ReviewStatusAborted},
		{name: "decline without newline", input: "n", wantMessage: "Review for %s is waiting for manual step", wantStatus: taskstate.ReviewStatusWaitingForManual},
		{name: "explicit pause", input: "q\n", wantMessage: "Review for %s is waiting for manual step", wantStatus: taskstate.ReviewStatusWaitingForManual},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			script := fixture.withReviewCommands()
			manual := script.check("manual")
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "inspect", "command": manual}}})

			stdout, stderr, err := fixture.runError(test.input, "task", "run", "--pipeline", "standard", taskID)

			must.NoError(err)
			is.Empty(stdout)
			is.Contains(stderr, "Run manual command for step \"inspect\"")
			is.Contains(stderr, fmt.Sprintf(test.wantMessage, taskID))
			is.NotContains(stderr, "Review action")
			is.Empty(script.checkCalls)
			state, _ := fixture.loadFinalTask(taskID)
			latest, ok := taskstate.LatestReview(state)
			must.True(ok)
			is.Equal(test.wantStatus, latest.Status)
			must.Len(latest.Steps, 1)
			is.Equal("inspect", latest.Steps[0].Name)
			is.Nil(latest.Steps[0].ExitCode, "a declined or unavailable command cannot invent a native process outcome")
			is.Empty(taskstate.FinalizationFacts(state).Commit)
		})
	}
	for _, test := range []struct {
		name string
		code int
	}{{"canceled after command launch", -1}, {"failure races cancellation", 42}} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			script := fixture.withReviewCommands()
			prior := script.check("prior", checkResult{})
			manual := script.check("manual")
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "prior", "command": prior}, {"kind": "manual", "name": "inspect", "command": manual}}})
			started := make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fixture.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
				if opts.Step.Name != "inspect" {
					return script.runCheck(opts)
				}
				script.checkCalls = append(script.checkCalls, opts.Step.Command)
				close(started)
				<-opts.Context.Done()
				code := test.code
				if code >= 0 {
					return &code, checkExit(code)
				}
				return &code, opts.Context.Err()
			}
			command := cli.NewRootCommandWithOptions(fixture.options)
			command.SetIn(strings.NewReader("\n"))
			var stdout, stderr bytes.Buffer
			command.SetOut(&stdout)
			command.SetErr(&stderr)
			command.SetArgs([]string{"task", "run", taskID})
			done := make(chan error, 1)
			go func() { done <- command.ExecuteContext(ctx) }()
			select {
			case <-started:
				cancel()
			case <-time.After(5 * time.Second):
				t.Fatal("manual command did not launch")
			}
			select {
			case err := <-done:
				if test.code >= 0 {
					require.ErrorIs(t, err, checkExit(test.code))
				} else {
					require.NoError(t, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("canceled manual command did not return")
			}

			paused := loadLatestReview(t, fixture, taskID)
			persisted, _ := fixture.loadFinalTask(taskID)
			step := persisted.Work.Workflows[paused.Address.Workflow].Phases[paused.Address.Phase].(*work.ReviewPhase).Steps[1].(*work.ManualReviewStep)
			if test.code >= 0 {
				assert.Equal(t, taskstate.ReviewStatusFailed, paused.Status)
				require.IsType(t, &work.ExitedProcess{}, step.CommandResult)
				assert.Equal(t, 42, *step.CommandResult.(*work.ExitedProcess).Code)
				assert.Empty(t, step.CommandInterruptions, "cancellation must not reclassify a genuine command failure")
				return
			}
			assert.Nil(t, step.CommandResult, "an interruption is not a successful or failed assessment command result")
			require.Len(t, step.CommandInterruptions, 1)
			require.NotNil(t, step.CommandInterruptions[0].Code)
			assert.Equal(t, -1, *step.CommandInterruptions[0].Code)
			assert.False(t, step.CommandInterruptions[0].At.IsZero())
			require.Equal(t, taskstate.ReviewStatusWaitingForManual, paused.Status)
			require.Len(t, paused.Steps, 2)
			view := inspectTaskRunWorkflow(t, fixture, taskID)
			requirePendingManualReview(t, view)
			require.NotNil(t, view.Step)
			assert.Equal(t, 2, view.Step.Number)
			assert.Equal(t, "resume_review", view.Next.Action)
			assert.Len(t, fixture.agent.launches, 1)

			fixture.options.Dependencies.ReviewEffects.RunCommand = script.runCheck
			script.check("manual", checkResult{})
			fixture.run("\na\n", "task", "run", taskID)

			resumed := loadLatestReview(t, fixture, taskID)
			assert.Equal(t, taskstate.ReviewStatusPassed, resumed.Status)
			assert.Equal(t, paused.Attempt, resumed.Attempt)
			assert.Equal(t, paused.StartedAt, resumed.StartedAt)
			require.Len(t, resumed.Steps, 2)
			assert.Equal(t, paused.Steps[0], resumed.Steps[0], "prior checks must not rerun")
			assert.Equal(t, paused.Steps[1].Address, resumed.Steps[1].Address)
			assert.Equal(t, []string{"prior", "manual", "manual"}, script.checkCalls)
			retained, _ := fixture.loadFinalTask(taskID)
			resumedStep := retained.Work.Workflows[paused.Address.Workflow].Phases[paused.Address.Phase].(*work.ReviewPhase).Steps[1].(*work.ManualReviewStep)
			assert.Equal(t, step.CommandInterruptions, resumedStep.CommandInterruptions, "a successful reopen cannot erase the canceled process observation")
			require.IsType(t, &work.ExitedProcess{}, resumedStep.CommandResult)
			assert.Equal(t, 0, *resumedStep.CommandResult.(*work.ExitedProcess).Code)
		})
	}
}
