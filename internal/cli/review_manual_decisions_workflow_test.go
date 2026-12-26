//go:build integration

package cli_test

import (
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewApprovalRecordsPassedAttemptAndPublishes(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()

	fixture.run("q\n", "task", "run", taskID)
	fixture.pipelines("default", map[string][]map[string]any{"default": {{"kind": "check", "name": "unrelated", "command": "must-not-run"}}})

	stdout, stderr := fixture.run("x\na\n", "task", "run", taskID)

	is.Contains(stderr, taskID+" · R1 (")
	is.NotContains(stderr, "LOCAL COMMIT BODY")
	is.NotContains(stderr, "GIT STATUS")
	is.Contains(stderr, "-- STEP: local-review (manual)")
	is.Contains(stdout, "Review passed for "+taskID)

	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Equal("default", latest.Pipeline)
	must.Len(latest.Steps, 1)
	is.Equal("local-review", latest.Steps[0].Name)
	is.Empty(latest.Findings)
	assertPRDelivered(t, state)
	_, task := fixture.loadFinalTask(taskID)
	is.Equal(taskmodel.StatusInProgress, task.Status)
	is.Equal(fixturePRURL, task.OrpheusMetadata().PRURL)
}

func TestIntegrationWorkflowTaskReviewResumesManualWaitingAttempt(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	head := checkout.head[:7]
	check := fixture.withReviewCommands().check("lint", checkResult{stdout: "lint ran\n"})
	fixture.reviewers(semanticAgentOutcome{runCommands: func(opts cli.CommandOptions) error {
		return recordThreadFixture(opts, "Document the architecture boundary.")
	}}, semanticAgentOutcome{})
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		return aCapturedPiUsage()
	}
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {
			{"kind": "check", "name": "lint", "command": check},
			{"kind": "agent_review", "name": "architecture"},
			{"kind": "agent_review", "name": "security"},
			{"kind": "manual", "name": "inspect"},
		},
	})
	_, firstStderr := fixture.run("q\n", "task", "run", taskID)
	is.Equal([]string{
		"◆ IMPLEMENTATION · resumed",
		"◆ REVIEW",
	}, extractPhaseHeadings(firstStderr))
	is.Contains(firstStderr, "◆ REVIEW\n  Pipeline: standard\n  Full task: base → R1 ("+head+")\n\n  ◇ 1/4 · lint · check\n")
	must.Equal([]string{
		"  ◇ 1/4 · lint · check",
		"  ◇ 2/4 · architecture · agent review · reviewer",
		"  ◇ 3/4 · security · agent review · reviewer",
		"  ◇ 4/4 · inspect · manual",
	}, extractStepHeadings(firstStderr))
	steps := strings.Split(firstStderr, "\n  ◇ ")
	must.Len(steps, 5)
	is.Regexp(`    ✓ Approved \(.+\)\n    Threads: 1 opened\n    ✓ Captured agent usage and costs\n`, steps[2])
	is.Regexp(`    ✓ Approved \(.+\)\n    ✓ Captured agent usage and costs\n`, steps[3])
	is.NotContains(steps[3], "Threads:")
	paused := loadLatestReview(t, fixture, taskID)
	must.Equal(taskstate.ReviewStatusWaitingForManual, paused.Status)

	stdout, stderr := fixture.run("a\n", "task", "run", taskID)

	is.Contains(stdout, "Review passed for "+taskID)
	is.Contains(stderr, "Resuming review attempt 1 at manual step \"inspect\".")
	is.Contains(stderr, "-- STEP: inspect (manual)")
	is.Equal([]string{
		"◆ REVIEW · resumed",
		"◆ PUBLICATION",
		"◆ EXTERNAL REVIEW",
	}, extractPhaseHeadings(stderr))
	resumedScope := "◆ REVIEW · resumed\n  Pipeline: standard\n  Full task: base → R1 (" + head + ")\n"
	is.Contains(stderr, resumedScope)
	is.Less(strings.Index(stderr, resumedScope), strings.Index(stderr, "  ◇ 4/4 · inspect · manual\n"))
	is.Equal([]string{
		"  ◇ 4/4 · inspect · manual",
	}, extractStepHeadings(stderr), "resumed manual step re-emits heading without replaying earlier slots")
	is.NotContains(stderr, "    ✓ Approved (")
	is.NotContains(stderr, "    Threads:")
	is.NotContains(stderr, "Captured agent usage")
	is.NotContains(stdout, "lint ran")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(paused.Attempt, latest.Attempt)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(paused.Steps, 4)
	must.Len(latest.Steps, 4)
	is.Equal(paused.Steps[:3], latest.Steps[:3])
	is.Equal(paused.Steps[3].Address, latest.Steps[3].Address)
}

func TestIntegrationWorkflowTaskReviewRejectsConflictingPipelineForManualWaitingAttempt(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "manual", "name": "inspect"}},
		"other":    {{"kind": "manual", "name": "other-inspect"}},
	})
	fixture.run("q\n", "task", "run", taskID)
	paused := loadLatestReview(t, fixture, taskID)
	must.Equal(taskstate.ReviewStatusWaitingForManual, paused.Status)

	stdout, _, err := fixture.runError("", "task", "run", "--pipeline", "other", taskID)
	must.Error(err)
	is.Empty(stdout)
	is.ErrorContains(err, "unknown flag: --pipeline")

	// Updating workflow config while paused records the override for future fresh
	// reviews without replacing the paused review attempt's recorded pipeline.
	fixture.mustExecute("task", "config", "--pipeline", "other", taskID)
	fixture.run("q\n", "task", "run", taskID)
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusWaitingForManual, latest.Status)
	is.Equal("standard", latest.Pipeline)
	is.Equal("inspect", latest.Step)
	is.Equal(paused, latest)
}
