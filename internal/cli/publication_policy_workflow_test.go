//go:build workflow

package cli_test

import (
	"fmt"
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowConfiguredPublicationPolicyEndToEnd(t *testing.T) {
	for _, global := range []bool{false, true} {
		t.Run(fmt.Sprintf("global_%t", global), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			f.backend = f.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
			taskID := f.createOpenTask("Configure publication", "--external-ref", "  TREX-1234 ")
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			completion := implementation.CompleteOptions{CommitSubject: "Replaced the config for abc", CommitBody: "Replaced the config used for publication validation.", PRDescription: "## Configured publication\n\nReplaced the config used for publication validation.", TechnicalExplanation: "Technical explanation."}
			f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("config.txt", "replacement\n") })
			f.agent.outcomes[0].completion = &completion
			pr := f.withPRDelivery(repo)
			if global {
				f.setConfig("publication", map[string]any{"summary_guidance": "Write a concise global release note.", "summary_guidance_style": registry.SummaryGuidanceStyleCapitalized, "title_template": "[{{external_ref}}] {{summary}}", "pr_draft": true})
			} else {
				f.setConfig("publication", map[string]any{"integration_flow": "direct-merge", "pr_draft": true})
				for _, args := range [][]string{
					{"repo", "config", "set", "alpha", "pr-draft", "false"},
					{"repo", "config", "set", "alpha", "integration-flow", "pull-request"},
					{"repo", "config", "set", "alpha", "summary-style", registry.SummaryGuidanceStyleCapitalized},
					{"repo", "config", "set", "alpha", "title-template", "[{{external_ref}}] {{summary}}"},
				} {
					stdout, stderr := f.run("", args...)
					assert.Empty(t, stderr)
					assert.NotEmpty(t, stdout)
				}

			}
			stdout, stderr := f.run("", "task", "run", taskID)

			assert.Contains(t, stderr, "  ◇ 1/1 · local-review · manual\n    ⏸ Review paused\n      Resume with: orpheus task run "+taskID+"\n")
			assert.Contains(t, stdout, "Recorded completion for "+taskID)
			require.Len(t, f.agent.contexts, 1)
			assert.Contains(t, f.agent.contexts[0], "orpheus repo config get alpha summary-guidance --json")
			guidance := f.readRepoConfigJSON("summary-guidance")["summary-guidance"]
			effective := workflowJSONObject(t, guidance["effective"])
			if global {
				assert.Equal(t, summaryInstructions("custom", "Write a concise global release note."), effective)
				assert.Equal(t, "global", guidance["origin"])
			} else {
				assert.Equal(t, "capitalized", effective["style"])
				assert.Contains(t, effective["instructions"], "Replaced the config for abc")
				assert.Equal(t, "repository", guidance["origin"])
			}
			state, _ := f.loadFinalTask(taskID)
			assertCompletionRecorded(t, completion, state.Runs[0].Completion)
			if global {
				f.mustExecute("task", "config", taskID, "--pr-draft=false")
				f.mustExecute("task", "config", taskID, "--pr-draft=")
			}
			stdout, stderr = f.run("a\n", "task", "run", taskID)

			assert.Empty(t, stdout)
			assert.Contains(t, stderr, taskID+"  Configure publication\n")
			assert.Contains(t, stderr, "  ✓ Created PR "+fixturePRURL+"\n")
			public := repo.originHeads["orpheus/"+taskID]
			assert.Equal(t, "Replaced the config for abc\n\nReplaced the config used for publication validation.", repo.commits[public].message)
			require.NotNil(t, pr.request)
			assert.Equal(t, "[TREX-1234] Replaced the config for abc", pr.request.Title)
			assert.Equal(t, global, pr.request.Draft, "repository false overrides global true; otherwise inherit global true")
			assert.Contains(t, pr.request.Body, completion.PRDescription)
			_, item := f.loadFinalTask(taskID)
			assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
			state, _ = f.loadFinalTask(taskID)
			var publicationEvents []taskstate.EventType
			for _, event := range state.Events {
				if event.Type == taskstate.EventChangesPushed || event.Type == taskstate.EventPRObserved {
					publicationEvents = append(publicationEvents, event.Type)
				}
			}
			assert.Equal(t, []taskstate.EventType{taskstate.EventChangesPushed, taskstate.EventPRObserved}, publicationEvents)
		})
	}
}

func TestIntegrationWorkflowMissingPublicationExternalReferenceBlocksDispatchAndPublicationEndToEnd(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "alpha\n") })
	pr := f.withPRDelivery(repo)
	f.run("", "repo", "config", "set", "alpha", "title-template", "[{{external_ref}}] {{summary}}")

	stdout, stderr, err := f.runError("", "task", "run", taskID)

	require.ErrorContains(t, err, "missing required external reference")
	assert.ErrorContains(t, err, "orpheus task edit "+taskID+" --external-ref <reference>")
	assert.Empty(t, stdout)
	assert.Empty(t, stderr)
	assert.Empty(t, f.agent.launches)
	assert.Len(t, repo.worktrees, 1, "no task checkout before eligibility passes")
	state, _ := f.loadFinalTask(taskID)
	assert.Empty(t, state.Runs)
	f.run("", "repo", "config", "set", "alpha", "title-template", "")
	stdout, stderr = f.run("", "task", "run", taskID)
	assert.Contains(t, stderr, "  ◇ 1/1 · local-review · manual\n    ⏸ Review paused\n")
	assert.Contains(t, stdout, "Recorded completion for "+taskID)
	state, _ = f.loadFinalTask(taskID)
	_, ok := taskstate.LatestRun(state)
	require.True(t, ok)
	f.run("", "repo", "config", "set", "alpha", "title-template", "[{{external_ref}}] {{summary}}")

	stdout, stderr, err = f.runError("a\n", "task", "run", taskID)

	require.ErrorContains(t, err, "requires a task external reference")
	assert.Empty(t, stdout)
	assert.Nil(t, pr.request)
	assert.NotContains(t, repo.originHeads, "orpheus/"+taskID)
	item := f.backend.tasks[taskID]
	item.ExternalRef = "TREX-4321"
	f.backend.tasks[taskID] = item
	stdout, stderr = f.run("", "task", "run", taskID)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, taskID+"  An open task\n")
	assert.Contains(t, stderr, "  ✓ Created PR "+fixturePRURL+"\n")
	_, item = f.loadFinalTask(taskID)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	require.NotNil(t, pr.request)
	assert.Equal(t, "[TREX-4321] feat: add search filters", pr.request.Title, "current title policy derives from locked authored subject")
}
