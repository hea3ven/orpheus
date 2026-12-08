//go:build integration

package cli_test

import (
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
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

	stdout, _ := fixture.run("a\n", "task", "run", taskID)

	is.Contains(stdout, "Review passed for "+taskID)
	must.Len(fixture.agent.contexts, 2)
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
	is.Equal("review", launch.environment["ORPHEUS_AGENT_PURPOSE"])
	is.Equal("ai-review", launch.environment["ORPHEUS_REVIEW_STEP"])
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
