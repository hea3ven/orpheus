//go:build integration

package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowCompletionProtocolFiniteValuesAndFilesystemFallback(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	assertCompletionChoices(t, fixture, []string{"task", "create", "--type", ""}, []string{"epic", "task"})
	assertCompletionChoices(t, fixture, []string{"status", "--sort", ""}, []string{"created", "status", "updated"})
	assertCompletionChoices(t, fixture, []string{"task", "list", "--sort", ""}, []string{"created", "status", "updated"})
	assertCompletionChoices(t, fixture, []string{"task", "list", "--status", ""}, []string{"blocked", "cancelled", "closed", "idle", "needs-attention", "ready", "reviewing", "working"})
	assertCompletionChoices(t, fixture, []string{"task", "stats", "--group", ""}, []string{"day", "month", "week"})
	assertCompletionChoices(t, fixture, []string{"task", "stats", "--view", ""}, []string{"consumption", "implementation", "implementation-model", "model-pair", "review", "reviewer-model", "throughput"})
	assertCompletionChoices(t, fixture, []string{"agent", "review", "add", "--type", ""}, []string{"advisory", "blocking", "separate-task"})

	completion, _ := fixture.mustExecute("__complete", "")
	assert.Contains(t, completion, "task\t")
	assert.NotContains(t, completion, "eval\t")

	completion, stderr := fixture.mustExecute("__complete", "task", "r")
	assert.Contains(t, completion, "run\t")
	assert.Contains(t, stderr, "Completion ended with directive")
	completion, _ = fixture.mustExecute("__complete", "task", "d")
	assert.Contains(t, completion, "dir\t")

	stdout, _, err := fixture.execute("__complete", "repo", "add", "")
	require.NoError(t, err)
	assert.Equal(t, ":0\n", stdout, "directory arguments retain normal filesystem completion")
}

func TestIntegrationWorkflowCompletionGeneratorsRemainCleanForAllSupportedShells(t *testing.T) {
	t.Parallel()
	for _, shell := range []struct {
		name  string
		hooks []string
	}{
		{"bash", []string{"__start_orpheus", "complete -o default"}},
		{"zsh", []string{"#compdef orpheus", "compdef _orpheus orpheus"}},
		{"fish", []string{"function __orpheus", "complete -c orpheus"}},
		{"powershell", []string{"Register-ArgumentCompleter", "-CommandName 'orpheus'"}},
	} {
		t.Run(shell.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			stdout, stderr := fixture.mustExecute("completion", shell.name)
			for _, hook := range shell.hooks {
				assert.Contains(t, stdout, hook)
			}
			assert.Empty(t, stderr)
		})
	}
}
