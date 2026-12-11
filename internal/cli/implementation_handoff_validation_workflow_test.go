//go:build integration

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowAgentDoneRejectsInvalidCompletionWithoutEffects(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing description", []string{"--pr-description", "PR body.", "--technical-explanation", "Technical explanation."}, "commit body is required"},
		{"missing PR description", []string{"--commit-body", "Commit body.", "--technical-explanation", "Technical explanation."}, "PR description is required"},
		{"multiple PR description sources", []string{"--commit-body", "Commit body.", "--pr-description", "Inline body.", "--pr-description-file", "/fixture/body.md", "--technical-explanation", "Technical explanation."}, "use exactly one of --pr-description or --pr-description-file"},
		{"multiple local body sources", []string{"--commit-body", "inline", "--commit-body-file", "/fixture/body.md", "--technical-explanation", "why"}, "use exactly one of --commit-body or --commit-body-file"},
		{"multiple publication body sources", []string{"--commit-body", "local", "--publication-commit-body", "", "--publication-commit-body-file", "/fixture/body.md"}, "use exactly one of --publication-commit-body or --publication-commit-body-file"},
		{"empty publication body", []string{"--commit-body", "local", "--publication-commit-body", " "}, "publication commit body is required"},
		{"empty PR description", []string{"--commit-body", "local", "--pr-description", " "}, "PR description is required"},
		{"empty publication subject", []string{"--commit-body", "local", "--publication-commit-subject", " "}, "publication commit subject is required"},
		{"missing technical explanation", []string{"--commit-body", "Commit body.", "--pr-description", "PR body."}, "technical explanation is required"},
		{"multiple technical sources", []string{"--commit-body", "Commit body.", "--pr-description", "PR body.", "--technical-explanation", "Inline explanation.", "--technical-explanation-file", "/fixture/technical.md"}, "use exactly one of --technical-explanation or --technical-explanation-file"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			args := append([]string{"agent", "done", "--commit-subject", "Completion"}, test.args...)
			f.withAttachedAgentCommands(func(options cli.CommandOptions) {
				beforeState, before := f.loadFinalTask(taskID)

				stdout, stderr, err := executeRootCommand(cli.NewRootCommandWithOptions(options), args...)

				require.ErrorContains(t, err, test.want)
				assert.Empty(t, stdout)
				assert.Empty(t, stderr)
				state, item := f.loadFinalTask(taskID)
				assert.Equal(t, beforeState, state)
				assert.Equal(t, before, item)
				assertTaskNotPublished(t, state, item)
				assert.Len(t, repo.commits, 1, "invalid handoff does not create a commit")
			})
			f.mustExecute("task", "start", "--repo-root", taskID)
			f.mustExecute("task", "run", taskID)
		})
	}
}
