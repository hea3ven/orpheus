//go:build workflow

package cli_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewPipelinePassesPromptModelEnvironmentAndChildPIDThroughCLI(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	taskID := fixture.createOpenTask("An open task", "--design", "Review the scope at the parser boundary.")
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "alpha\n") })
	checkout := fixture.captureImplementationBeforeReview(taskID, repo)
	promptAppend := "Review architecture boundaries.\nCall out dependency direction risks."
	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl", Reviewer: "other"}, map[string]agent.Profile{
		"impl":  {Command: "impl"},
		"other": {Command: "must-not-run"},
		"reviewer": {
			Harness:      "pi",
			Model:        "openai-codex/gpt-5.4-mini",
			PromptAppend: promptAppend,
		},
	})
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{review: true, captureContext: true})
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		return taskstate.RecordRunUsageOptions{Model: "openai-codex/gpt-5.4", Usage: &taskstate.AgentUsage{TotalTokens: 42}}
	}
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {
		{"kind": "manual", "name": "inspect"},
		{"kind": "agent_review", "name": "ai-review", "agent": "reviewer"},
	}})
	fixture.run("q\n", "task", "run", taskID)

	var startedPID int
	var startedStatus taskstate.RunStatus
	fixture.agent.afterStart = func() error {
		running, _ := fixture.loadFinalTask(taskID)
		latest, ok := taskstate.LatestReview(running)
		must.True(ok)
		must.Len(latest.Steps, 2)
		must.NotNil(latest.Steps[1].Execution)
		startedPID = latest.Steps[1].Execution.ChildPID
		startedStatus = latest.Steps[1].Execution.Status
		return nil
	}
	stdout, stderr := fixture.run("a\n", "task", "run", taskID)

	is.Empty(stdout)
	is.Equal(4243, startedPID, "reviewer child PID must be persisted before task ownership is yielded")
	is.Equal(taskstate.RunStatusRunning, startedStatus)
	is.Contains(stderr, "◆ PUBLICATION\n")
	approvedIdx := strings.Index(stderr, "    ✓ Approved (")
	usageIdx := strings.Index(stderr, "    ✓ Captured agent usage\n")
	must.NotEqual(-1, approvedIdx)
	must.NotEqual(-1, usageIdx)
	is.Less(approvedIdx, usageIdx)
	is.NotContains(stderr, "Captured agent usage and costs")
	is.NotContains(stderr, "total=42")
	is.Equal([]string{
		"  ◇ 1/2 · inspect · manual",
		"  ◇ 2/2 · ai-review · agent review · reviewer",
	}, extractStepHeadings(stderr))
	must.Len(fixture.agent.contexts, 2)
	is.Contains(fixture.agent.contexts[1], "- **Interaction:** non-interactive")
	is.Contains(fixture.agent.contexts[1], "- **Step occurrence:** 2 (`ai-review`)")
	is.Contains(fixture.agent.contexts[1], "## Latest completion:")
	is.Contains(fixture.agent.contexts[1], aCompletion().TechnicalExplanation)
	is.Contains(fixture.agent.contexts[1], "- Commit: "+checkout.head)
	is.Contains(fixture.agent.contexts[1], "Preserve your configured reviewer focus and supplemental instructions")
	is.NotContains(fixture.agent.contexts[1], "Finding validation rules:")
	is.NotContains(fixture.agent.contexts[1], "Review the scope at the parser boundary.")
	scopeArgs := reviewScopeRead(t, fixture.agent.contexts[1], []string{"task", "show", "review", taskID, "1", "--workflow", "1", "--json"})
	scopeOutput, _ := fixture.mustExecute(scopeArgs...)
	scope := reviewScopeJSON(t, scopeOutput)
	is.Equal("Title: An open task\n\nDescription:\nMake the requested change.\n\nDesign:\nReview the scope at the parser boundary.\n\nAcceptance criteria:\nThe change is ready for review.", scope["requirements"])
	is.Equal(checkout.initial, scope["baseline"].(map[string]any)["commit"])
	is.Equal(checkout.head, scope["revision"].(map[string]any)["commit"])
	is.NotContains(scope, "delta_from")
	must.Len(fixture.agent.launches, 2)
	launch := fixture.agent.launches[1]
	wantPrompt := launch.environment["ORPHEUS_AGENT_PROMPT"]
	bootstrap, supplement, ok := strings.Cut(wantPrompt, "\nSupplemental instructions:\n")
	must.True(ok)
	is.Contains(bootstrap, "Run \x60orpheus agent context\x60 now")
	is.Equal(promptAppend+"\n", supplement)
	is.Equal("pi", launch.command.Command)
	is.False(launch.hasStdin, "reviewer override must not attach stdin")
	for key, want := range map[string]string{
		"ORPHEUS_AGENT_PURPOSE":  "review",
		"ORPHEUS_REVIEW_ATTEMPT": "1",
		"ORPHEUS_REVIEW_STEP":    "ai-review",
		"ORPHEUS_WORKFLOW":       "0",
		"ORPHEUS_PHASE":          "2",
		"ORPHEUS_STEP_INDEX":     "1",
	} {
		is.Equal(want, launch.environment[key], "environment variable %s", key)
	}
	is.NotContains(launch.environment, "ORPHEUS_CONFLICT_FILES")
	is.NotContains(launch.environment, "ORPHEUS_BRANCH_SYNC_INDEX")
	must.NotEmpty(launch.command.Args)
	is.Contains(launch.command.Args, "openai-codex/gpt-5.4-mini")
	is.Equal(wantPrompt, launch.command.Args[len(launch.command.Args)-1])

	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	must.Len(latest.Steps, 2)
	must.NotNil(latest.Steps[1].Execution)
	execution := latest.Steps[1].Execution
	is.Equal(taskstate.RunStatusSucceeded, execution.Status)
	is.Nil(execution.Launch, "review must not acquire an implicit resume")
	is.Equal("pi", execution.Harness)
	is.Equal("openai-codex/gpt-5.4", execution.ObservedModel)
	is.Equal(4243, execution.ChildPID)
	show, _ := fixture.run("", "task", "show", "review", taskID, "1", "--step", "2")
	for _, want := range []string{"Execution:", "Profile: reviewer", "Harness: pi", "Model: openai-codex/gpt-5.4-mini\n", "Observed model: openai-codex/gpt-5.4\n", "Child PID: 4243", "Usage: input=0 cached_input=0 output=0 reasoning_output=0 total=42"} {
		is.Contains(show, want)
	}
	step := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1", "--step", "2")
	facts, ok := step["execution"].(map[string]any)
	must.True(ok)
	is.Equal("openai-codex/gpt-5.4-mini", facts["model"])
	is.Equal("openai-codex/gpt-5.4", facts["observed_model"])
	is.Positive(execution.SupervisorPID)
	is.Contains(execution.SessionName, "Reviewing "+taskID)
}

func TestIntegrationWorkflowReviewPipelineDispatchesStructuredAntigravityReviewer(t *testing.T) {
	t.Run("unique match", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		fixture := newCommandWorkflow(t).withTaskRunner()
		taskID, _ := fixture.withCapturedImplementation()
		promptAppend := "Focus on correctness and test coverage."
		fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl", Reviewer: "agy-reviewer"}, map[string]agent.Profile{
			"impl": {Command: "impl"},
			"agy-reviewer": {
				Harness:      "antigravity",
				Model:        "gemini-2.5-pro",
				Thinking:     "high",
				PromptAppend: promptAppend,
			},
		})
		sessions := fixture.captureAntigravitySession("agy-review-conv")
		fixture.queueAgentReviewApproval()
		fixture.pipelines("standard", map[string][]map[string]any{"standard": {
			{"kind": "agent_review", "name": "ai-review", "agent": "agy-reviewer"},
		}})

		stdout, stderr := fixture.run("", "task", "run", taskID)

		is.Empty(stdout)
		is.Contains(stderr, "◆ PUBLICATION\n")
		is.NotContains(stderr, "session attribution is ambiguous")
		approvedIdx := strings.Index(stderr, "    ✓ Approved (")
		usageIdx := strings.Index(stderr, "    ✓ Captured agent usage and costs\n")
		must.NotEqual(-1, approvedIdx)
		must.NotEqual(-1, usageIdx)
		is.Less(approvedIdx, usageIdx)
		is.NotContains(stderr, "49500")
		is.NotContains(stderr, "22800")
		must.Len(fixture.agent.launches, 2)
		launch := fixture.agent.launches[1]
		wantPrompt := launch.environment["ORPHEUS_AGENT_PROMPT"]
		is.True(strings.HasPrefix(wantPrompt, "Reviewing "+taskID+" An open task - "))
		is.Contains(wantPrompt, "\nSupplemental instructions:\n"+promptAppend+"\n")
		is.Equal("agy", launch.command.Command)
		is.Equal([]string{
			"--model",
			"gemini-2.5-pro",
			"--dangerously-skip-permissions",
			"--effort",
			"high",
			"--print",
			wantPrompt,
		}, launch.command.Args)

		capture := sessions.onlyCapture(t)
		is.Equal("antigravity", capture.Harness)
		is.Equal(launch.dir, capture.ExecutionDir)
		is.Equal("Reviewing "+taskID+" An open task", capture.SessionName)
		is.Equal(antigravityWorkflowFixtureRoot, capture.Env["ANTIGRAVITY_CLI_DIR"])

		state, _ := fixture.loadFinalTask(taskID)
		latest, ok := taskstate.LatestReview(state)
		must.True(ok)
		must.Len(latest.Steps, 1)
		must.NotNil(latest.Steps[0].Execution)
		execution := latest.Steps[0].Execution
		is.Equal(taskstate.RunStatusSucceeded, execution.Status)
		is.Equal("agy-reviewer", execution.Profile)
		is.Equal("antigravity", execution.Harness)
		is.Equal("gemini-4-neon-high", execution.Model)
		is.Equal("high", execution.Thinking)
		is.Equal(&sessions.session, execution.Session)
		is.Equal("gemini-4-neon-high", execution.ObservedModel)
		is.Equal(&taskstate.AgentUsage{
			InputTokens: 12_000, CachedInputTokens: 10_000, OutputTokens: 800, TotalTokens: 22_800,
		}, execution.Usage)
		must.NotNil(execution.UsageCost)
		is.Equal(int64(49_500), execution.UsageCost.AmountMicroUSD)
		is.Equal(taskstate.UsageCaptureCaptured, execution.UsageCapture.Status)
		is.Equal("matched_antigravity_session", execution.UsageCapture.Reason)
		is.Equal(1, execution.UsageCapture.CandidateCount)

		showReviewOut, showReviewErr := fixture.mustExecute("task", "show", "review", taskID, "1", "--step", "1")
		is.Empty(showReviewErr)
		is.Contains(showReviewOut, "Usage: input=12000 cached_input=10000 output=800 reasoning_output=0 total=22800")
		is.Contains(showReviewOut, "Usage cost: 49500 micro-USD (estimated_api_equivalent; USD; Google Gemini API pricing)")

		closedAt := time.Now().UTC()
		item := fixture.backend.tasks[taskID]
		item.Status = taskmodel.StatusClosed
		item.ClosedAt = &closedAt
		fixture.backend.tasks[taskID] = item

		cohortOut, _ := fixture.mustExecute("task", "stats", "--group", "day", "--view", "reviewer-model", "--detail")
		is.Contains(cohortOut, "gemini-4-neon-high")
		is.Contains(cohortOut, "Model gemini-4-neon-high · antigravity · high")
	})

	t.Run("ambiguous match reports candidate details without selecting session", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		fixture := newCommandWorkflow(t).withTaskRunner()
		taskID, _ := fixture.withCapturedImplementation()
		fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl", Reviewer: "agy-reviewer"}, map[string]agent.Profile{
			"impl": {Command: "impl"},
			"agy-reviewer": {
				Harness:  "antigravity",
				Model:    "gemini-2.5-pro",
				Thinking: "high",
			},
		})
		sessions := fixture.captureAntigravityAmbiguousSessions("agy-review-a", "agy-review-b")
		fixture.queueAgentReviewApproval()
		fixture.pipelines("standard", map[string][]map[string]any{"standard": {
			{"kind": "agent_review", "name": "ai-review", "agent": "agy-reviewer"},
		}})

		stdout, stderr := fixture.run("", "task", "run", taskID)

		is.Empty(stdout)
		is.Contains(stderr, "◆ PUBLICATION\n")
		is.Contains(stderr, "    ✓ Approved (")
		is.NotContains(stderr, "Captured agent usage")
		must.Len(fixture.agent.launches, 2)
		launch := fixture.agent.launches[1]
		sessionName := "Reviewing " + taskID + " An open task"
		capture := sessions.onlyCapture(t)
		is.Equal("antigravity", capture.Harness)
		is.Equal(launch.dir, capture.ExecutionDir)
		is.Equal(sessionName, capture.SessionName)
		assertAmbiguousAntigravityOutput(t, stderr, sessionName, launch.dir, "agy-review-a", "agy-review-b")

		state, _ := fixture.loadFinalTask(taskID)
		latest, ok := taskstate.LatestReview(state)
		must.True(ok)
		must.Len(latest.Steps, 1)
		must.NotNil(latest.Steps[0].Execution)
		execution := latest.Steps[0].Execution
		is.Equal(taskstate.RunStatusSucceeded, execution.Status)
		is.Nil(execution.Session)
		is.Nil(execution.Usage)
		is.Equal(taskstate.UsageCaptureAmbiguous, execution.UsageCapture.Status)
		is.Equal("multiple_matching_antigravity_sessions", execution.UsageCapture.Reason)
		is.Equal(2, execution.UsageCapture.CandidateCount)
	})
}
