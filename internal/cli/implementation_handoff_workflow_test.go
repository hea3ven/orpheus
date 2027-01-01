//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowAgentDoneRecordsCompletionForLocalReviewWithoutCommitting(t *testing.T) {
	for _, mode := range []string{"repo-root", "worktree"} {
		t.Run(mode, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			f.backend = f.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
			const design = "Split parsing from the review effect."
			taskID := f.createOpenTask("An open task", "--design", design)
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
				if mode == "worktree" {
					assertFirstHandoffContext(t, options, taskID, design)
				}
				branch := checkout.branch
				checkout.branch = "operator-branch"
				_, _, err = executeRootCommand(cli.NewRootCommandWithOptions(options), args...)
				require.ErrorContains(t, err, `current Git branch is "operator-branch"`)
				unchanged, unchangedItem := f.loadFinalTask(taskID)
				assert.Equal(t, before, unchanged)
				assert.Equal(t, item, unchangedItem)
				checkout.branch = branch

				cause := errors.New("Git inspection unavailable")
				failingGit := options
				failingGit.Dependencies.AgentGit = failingAgentGit{err: cause}
				_, _, err = executeRootCommand(cli.NewRootCommandWithOptions(failingGit), args...)
				require.ErrorIs(t, err, cause)
				require.ErrorContains(t, err, "inspect current Git branch")
				unchanged, unchangedItem = f.loadFinalTask(taskID)
				assert.Equal(t, before, unchanged)
				assert.Equal(t, item, unchangedItem)
				assert.Nil(t, unchanged.Runs[0].Completion)
				assert.Equal(t, taskstate.RunStatusRunning, unchanged.Runs[0].Status)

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
				options.Dependencies.Terminal.OutputIsTerminal = func(io.Writer) bool { return true }
				inspection, _, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "task", "show", "workflow", taskID)
				require.NoError(t, err)
				assert.Contains(t, inspection, "◆ IMPLEMENTATION", "workflow inspection uses the invocation terminal")
				assert.Contains(t, context, "- **Handoff for this attempt:** recorded")
				assert.Contains(t, context, "Do not submit another one")
				assert.Contains(t, context, "- **Publication content:** initialized and editable")
				assert.Contains(t, context, "orpheus task show workflow "+taskID+" --json")
				for _, field := range []string{wantSubject, wantBody, body} {
					for _, line := range strings.Split(field, "\n") {
						if strings.TrimSpace(line) != "" {
							assert.Contains(t, inspection, line)
							assert.NotContains(t, context, line)
						}
					}
				}
			})
			if mode == "repo-root" {
				f.mustExecute("task", "start", "--repo-root", taskID)
			} else {
				f.mustExecute("task", "start", "--interactive", taskID)
			}
			f.mustExecute("task", "run", taskID)
		})
	}
}

func assertFirstHandoffContext(t *testing.T, options cli.CommandOptions, taskID, design string) {
	t.Helper()
	output, _, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "agent", "context")
	require.NoError(t, err)
	for _, text := range []string{
		"# Orpheus agent context", "- **Task:** `" + taskID + "` | An open task",
		"- **Purpose:** implementation", "- **Workflow:** 1", "- **Implementation attempt:** 1",
		"- **Interaction:** interactive", "may ask the human operator",
		"- **Handoff for this attempt:** not recorded", "- **Publication content:** not initialized",
		"## Read before work", "orpheus task show " + taskID + " --json",
		"description, design, and acceptance criteria", "## Execution contract", "Leave changes uncommitted",
		"do not run `orpheus task run`", "## Finish this attempt", "The first handoff also requires",
		"orpheus repo config get alpha summary-guidance --json", "orpheus agent done --help",
		"reporting files in a private temporary directory outside the checkout",
	} {
		assert.Contains(t, output, text)
	}
	for _, text := range []string{options.AgentWorkingDirectory, "orpheus/" + taskID, design,
		"Make the requested change.", "The change is ready for review.", "Safe reporting text:", "base64 --decode"} {
		assert.NotContains(t, output, text)
	}
	task, _, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "task", "show", taskID, "--json")
	require.NoError(t, err)
	assert.Contains(t, task, design)
	guidance, _, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "repo", "config", "get", "alpha", "summary-guidance", "--json")
	require.NoError(t, err)
	assert.Contains(t, guidance, "80 characters or fewer")
	help, _, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "agent", "done", "--help")
	require.NoError(t, err)
	for _, text := range []string{
		"first handoff requires a cumulative PR description", "or its file flag, not both",
		"reviewer-facing technical explanation", "read-only when delivery is first authorized by task run",
		"Never place generated prose inside a double-quoted shell argument", "base64 --decode",
		"Verify every reporting command succeeded",
	} {
		assert.Contains(t, help, text)
	}
	assertSafeCompletionExample(t, help)
	_, laterExample, ok := strings.Cut(help, "Later handoff without publication updates:")
	require.True(t, ok)
	assert.Contains(t, laterExample, "report_dir=$(mktemp -d /tmp/orpheus-completion.") // orpheus:allow-absolute-tmp-path -- Asserts a help example outside the checkout; does not access the path.
	assert.Contains(t, laterExample, `--commit-body-file "$report_dir/commit-body.md"`)
	assert.Contains(t, laterExample, `--technical-explanation-file "$report_dir/technical-explanation.md"`)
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
		assertEventTypes(t, before.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventCompletionRecorded)
		// A repeated report remains a no-op even if Git can no longer inspect the checkout.
		options.Dependencies.AgentGit = &memoryWorktreeRepo{}

		stdout, stderr, err := executeRootCommand(cli.NewRootCommandWithOptions(options), "agent", "done", "--commit-subject", "Second summary", "--commit-body", "Second details.", "--pr-description", "Second detailed PR body.", "--technical-explanation", "Second technical explanation.")

		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Contains(t, stdout, "already recorded")
		assert.Contains(t, stdout, "Do not run `orpheus agent done` again")
		assert.Contains(t, stdout, "first completion remains authoritative")
		assert.NotContains(t, strings.ToLower(stdout), "diagnostic")
		after := assertHandoffHasNotCaptured(t, f, taskID, checkout)
		assert.Equal(t, before, after, "a repeated handoff changes neither content nor history")
	})
	f.mustExecute("task", "start", "--repo-root", taskID)
	f.mustExecute("task", "run", taskID)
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
	f.mustExecute("task", "start", "--repo-root", taskID)
	f.mustExecute("task", "run", taskID)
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

type failingAgentGit struct {
	err error
}

func (g failingAgentGit) CurrentBranch(context.Context, string) (string, error) {
	return "", g.err
}

func TestIntegrationWorkflowAgentDoneFollowUpReplacesOnlySuppliedPublicationFields(t *testing.T) {
	for _, tc := range []struct {
		name            string
		flags           []string
		wantSubject     string
		wantBody        string
		wantDescription string
	}{
		{
			name:            "no publication update keeps original fields",
			wantSubject:     "feat: task filters",
			wantBody:        "Original public rationale.",
			wantDescription: "Original cumulative PR description.",
		},
		{
			name:            "subject only",
			flags:           []string{"--publication-commit-subject", "feat: validated task filters"},
			wantSubject:     "feat: validated task filters",
			wantBody:        "Original public rationale.",
			wantDescription: "Original cumulative PR description.",
		},
		{
			name:            "body only",
			flags:           []string{"--publication-commit-body", "Updated cumulative rationale."},
			wantSubject:     "feat: task filters",
			wantBody:        "Updated cumulative rationale.",
			wantDescription: "Original cumulative PR description.",
		},
		{
			name:            "PR description only",
			flags:           []string{"--pr-description", "Updated user-facing description."},
			wantSubject:     "feat: task filters",
			wantBody:        "Original public rationale.",
			wantDescription: "Updated user-facing description.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
			f.configureImplementer("implementer", agent.Profile{Command: "unused-agent"})
			f.agent.outcomes = []semanticAgentOutcome{
				{
					runCommands: func(options cli.CommandOptions) error {
						checkout, err := repo.checkout(options.AgentWorkingDirectory)
						require.NoError(t, err)
						checkout.write("filters.conf", "v1\n")
						_, _, err = executeRootCommand(cli.NewRootCommandWithOptions(options),
							"agent", "done",
							"--commit-subject", "feat: task filters",
							"--commit-body", "Original public rationale.",
							"--pr-description", "Original cumulative PR description.",
							"--technical-explanation", "Initial technical detail.",
						)
						return err
					},
				},
				{
					runCommands: func(options cli.CommandOptions) error {
						checkout, err := repo.checkout(options.AgentWorkingDirectory)
						require.NoError(t, err)
						checkout.write("filters.conf", "v2\n")
						args := append([]string{
							"agent", "done",
							"--commit-subject", "fix: repair",
							"--commit-body", "Local repair rationale.",
							"--technical-explanation", "Repair detail.",
						}, tc.flags...)
						_, _, err = executeRootCommand(cli.NewRootCommandWithOptions(options), args...)
						return err
					},
				},
			}
			// Run 1 captures initial output and requests changes in manual review; Run 2 performs repair.
			f.run("b\nq\n", "task", "run", taskID)

			after, _ := f.loadFinalTask(taskID)
			require.Len(t, after.Runs, 2)
			assert.Equal(t, "fix: repair", after.Runs[1].Completion.CommitSubject)
			assert.Equal(t, "Local repair rationale.", after.Runs[1].Completion.CommitBody)
			require.NotNil(t, after.Work)
			pub := after.Work.ActiveWorkflow().Publication
			require.NotNil(t, pub)
			assert.Equal(t, work.PublicationContent{
				CommitSubject: tc.wantSubject,
				CommitBody:    tc.wantBody,
				PRDescription: tc.wantDescription,
			}, *pub)
		})
	}
}
