//go:build integration

package cli_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowAgentDoneRecordsCompletionForLocalReviewWithoutCommitting(t *testing.T) {
	for _, mode := range []string{"repo-root", "worktree"} {
		t.Run(mode, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			const localBody = "Created a candidate for local review.\n\nKeep commit details distinct.\n"
			const publicationBody = "Cumulative public change rationale.\n"
			const body = "## PR body\n\nPreserve the final newline.\n"
			const technical = "## Technical explanation\n\nPreserve these exact bytes too.\n"
			files := map[string]string{"/fixture/commit.txt": localBody, "/fixture/publication.txt": publicationBody, "/fixture/body.md": body, "/fixture/technical.md": technical}
			f.options.Dependencies.ReadAgentInputFile = func(path string) ([]byte, error) {
				if content, ok := files[path]; ok {
					return []byte(content), nil
				}
				return nil, fs.ErrNotExist
			}
			args := []string{"agent", "done", "--commit-subject", "Add local review file", "--commit-body-file", "/fixture/commit.txt", "--pr-description-file", "/fixture/body.md", "--technical-explanation-file", "/fixture/technical.md"}
			wantSubject, wantBody := "Add local review file", localBody
			if mode == "worktree" {
				wantSubject, wantBody = "feat: cumulative outcome", publicationBody
				args = append(args, "--publication-commit-subject", wantSubject, "--publication-commit-body-file", "/fixture/publication.txt")
			}
			f.withAttachedAgentCommands(func(options cli.CommandOptions) {
				checkout, err := repo.checkout(options.AgentWorkingDirectory)
				require.NoError(t, err)
				checkout.write("review.txt", "local review output\n")
				before, item := f.loadFinalTask(taskID)

				stdout, stderr, err := executeRootCommand(cli.NewRootCommandWithOptions(options), args...)

				require.NoError(t, err)
				assert.Empty(t, stderr)
				assert.Contains(t, stdout, "Recorded completion for "+taskID)
				assert.Contains(t, stdout, "advance the workflow with `orpheus task run "+taskID+"`")
				state := assertHandoffHasNotCaptured(t, f, taskID, checkout)
				latest := state.Runs[0]
				assert.Equal(t, before.Runs[0].Execution, latest.Execution, "handoff does not claim an agent exit")
				assert.Equal(t, "Add local review file", latest.Completion.CommitSubject)
				assert.Equal(t, localBody, latest.Completion.CommitBody)
				assert.Equal(t, technical, latest.Completion.TechnicalExplanation)
				content := state.Work.Workflows[0].Publication
				require.NotNil(t, content)
				assert.Equal(t, wantSubject, content.CommitSubject)
				assert.Equal(t, wantBody, content.CommitBody)
				assert.Equal(t, body, content.PRDescription)
				_, finalItem := f.loadFinalTask(taskID)
				assert.Equal(t, item, finalItem)
				assert.Equal(t, "local review output\n", checkout.files["review.txt"])
				assert.NotContains(t, checkout.index, "review.txt", "handoff does not stage files")

				context, _, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "agent", "context")
				require.NoError(t, err)
				inspection, _ := f.mustExecute("task", "show", "workflow", taskID)
				for _, rendered := range []string{context, inspection} {
					assert.Contains(t, rendered, wantSubject)
					for _, field := range []string{wantBody, body} {
						for _, line := range strings.Split(field, "\n") {
							if strings.TrimSpace(line) != "" {
								assert.Contains(t, rendered, line)
							}
						}
					}
				}
			})
			run := []string{"task", "run", taskID}
			if mode == "repo-root" {
				run = append(run, "--repo-root")
			}
			f.mustExecute(run...)
		})
	}
}

func TestIntegrationWorkflowAgentDoneRepeatedMainCompletionIsNoopWithGuidance(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	f.withAttachedAgentCommands(func(options cli.CommandOptions) {
		checkout, err := repo.checkout(options.AgentWorkingDirectory)
		require.NoError(t, err)
		_, _, err = executeRootCommand(cli.NewRootCommandWithOptions(options), "agent", "done", "--commit-subject", "First summary", "--commit-body", "First details.", "--pr-description", "Detailed PR body.", "--technical-explanation", "Technical explanation.")
		require.NoError(t, err)
		before := assertHandoffHasNotCaptured(t, f, taskID, checkout)

		stdout, stderr, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "agent", "done", "--commit-subject", "Second summary", "--commit-body", "Second details.", "--pr-description", "Second detailed PR body.", "--technical-explanation", "Second technical explanation.")

		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Contains(t, stdout, "already recorded")
		assert.Contains(t, stdout, "Do not run `orpheus agent done` again")
		assert.Contains(t, stdout, "first completion remains authoritative")
		after := assertHandoffHasNotCaptured(t, f, taskID, checkout)
		assert.Equal(t, before, after, "a repeated handoff changes neither content nor history")
	})
	f.mustExecute("task", "run", "--repo-root", taskID)
}

func TestIntegrationWorkflowAgentDoneAcceptsNoChangeHandoffWithoutClaimingCapturedOutput(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	f.withAttachedAgentCommands(func(options cli.CommandOptions) {
		checkout, err := repo.checkout(options.AgentWorkingDirectory)
		require.NoError(t, err)
		stdout, stderr, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "agent", "done", "--commit-subject", "No changes", "--commit-body", "No change needed.", "--pr-description", "Nothing to publish.", "--technical-explanation", "The existing behavior is correct.")

		require.NoError(t, err)
		assert.Contains(t, stdout, "Recorded completion")
		assert.Empty(t, stderr)
		assertHandoffHasNotCaptured(t, f, taskID, checkout)
	})
	f.mustExecute("task", "run", "--repo-root", taskID)
}

func (f *taskWorkflowFixture) withAttachedAgentCommands(run func(cli.CommandOptions)) {
	f.t.Helper()
	f.withAgentExitingWithoutCompletion(1)
	f.agent.outcomes[0].runCommands = func(options cli.CommandOptions) error {
		run(options)
		return nil
	}
}

func assertHandoffHasNotCaptured(t *testing.T, f *taskWorkflowFixture, taskID string, checkout *memoryWorktree) taskstate.TaskState {
	t.Helper()
	state, item := f.loadFinalTask(taskID)
	require.Len(t, state.Runs, 1)
	latest := state.Runs[0]
	assert.Equal(t, taskstate.RunStatusRunning, latest.Status)
	require.NotNil(t, latest.Completion)
	assert.Empty(t, latest.Completion.Commit)
	assert.Empty(t, latest.Completion.CommitError)
	assert.Equal(t, checkout.initial, checkout.head, "handoff does not create a Git commit")
	assert.Len(t, checkout.commits, 1)
	assertTaskNotPublished(t, state, item)
	return state
}
