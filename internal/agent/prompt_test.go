package agent_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
)

func TestRenderBootstrapPromptTellsAgentToFetchContext(t *testing.T) {
	is := assert.New(t)

	prompt := agent.RenderBootstrapPrompt()

	is.Contains(prompt, "You are an agent dispatched by Orpheus.")
	is.Contains(prompt, "Run `orpheus agent context` now")
	is.Contains(prompt, "task instructions")
	is.Contains(prompt, "execution contract")
	is.NotContains(prompt, "Task:")
	is.NotContains(prompt, "Repository:")
	is.NotContains(prompt, "Summary:")
	is.NotContains(prompt, "Beads")
	is.NotContains(prompt, "bd")
}

func TestRenderEffectivePromptAppendsSupplementalInstructions(t *testing.T) {
	is := assert.New(t)

	blank := agent.RenderEffectivePrompt(" \n\t ")
	is.Equal(agent.RenderBootstrapPrompt(), blank)

	prompt := agent.RenderEffectivePrompt("Review architecture boundaries.\nCheck dependency direction.")
	is.Contains(prompt, agent.RenderBootstrapPrompt())
	is.Contains(prompt, "\nSupplemental instructions:\n")
	is.Contains(prompt, "Review architecture boundaries.\nCheck dependency direction.\n")
	is.Less(
		strings.Index(prompt, "Run `orpheus agent context` now"),
		strings.Index(prompt, "Supplemental instructions:"),
	)
}

func TestAgentDoneHelpSafelyTransportsCompletionText(t *testing.T) {
	output := agent.AgentDoneHelp()

	for _, want := range []string{
		"Never place generated prose inside a double-quoted shell argument.",
		"JSON string escaping is not Bash quoting",
		"backticks and `$()` command substitutions",
		"Prefer the existing file flags for multiline or Markdown content.",
		"Do not place arbitrary raw text in a fixed-delimiter heredoc",
		"base64-encode generated file contents",
		"`'O'\\''Brien'`",
		"printf '%s' '",
		"| base64 --decode >\"$report_dir/pr-description.md\"",
		"--commit-subject 'fix: preserve O'\\''Brien reporting'",
		"--commit-body 'Preserve O'\\''Brien reporting text.'",
		"--pr-description-file \"$report_dir/pr-description.md\"",
		"--technical-explanation-file \"$report_dir/technical-explanation.md\"",
		"Verify every reporting command succeeded before exiting or retrying it.",
	} {
		assert.Contains(t, output, want)
	}
	assertBase64PayloadCarriesStandaloneDelimiterLine(t, output, "IyMgUHJlc2VydmUgbGl0ZXJhbCBNYXJrZG93bgoKS2VlcCBgYmFja3RpY2tzYCwgJChjb21tYW5kcyksIGEgc3RhbmRhbG9uZSBkZWxpbWl0ZXI6CkVPRgphbmQgTydCcmllbiBhcyB3cml0dGVuLgo=")
	for _, unsafe := range []string{
		"--commit-subject \"",
		"--commit-body \"",
		"--pr-description \"",
		"--technical-explanation \"",
	} {
		assert.NotContains(t, output, unsafe)
	}
}

func assertBase64PayloadCarriesStandaloneDelimiterLine(t *testing.T, output string, payload string) {
	t.Helper()

	assert.Contains(t, output, payload)
	assert.NotContains(t, payload, "'")
	decoded, err := base64.StdEncoding.DecodeString(payload)
	assert.NoError(t, err)
	assert.Contains(t, string(decoded), "\nEOF\n")
	assert.NotContains(t, output, "<<'EOF'")
}

func TestRenderConflictResolutionContextConstrainsAgentScope(t *testing.T) {
	output := agent.RenderConflictResolutionContext(agent.ConflictResolutionContext{
		Destination: work.Destination{Remote: "origin", Branch: "release/fixed", Commit: "destination-head"},
		Repository: agent.ContextRepository{
			ID:            "alpha",
			Name:          "Alpha Repo",
			Root:          "/repo/alpha",
			DefaultBranch: "main",
		},
		Task: agent.ContextTask{
			ID:          "op-1",
			Title:       "Resolve sync",
			Description: "Original task context.",
		},
		Target: agent.ContextTarget{
			Kind:             agent.ExecutionTargetWorktree,
			Branch:           "orpheus/op-1",
			Path:             "/worktrees/op-1",
			CurrentDirectory: "/worktrees/op-1",
		},
		PRURL:         "https://github.test/org/repo/pull/42",
		ConflictFiles: []string{"conflict.txt", " café\n.txt "},
	})

	for _, want := range []string{
		"# Orpheus Sync Conflict Resolution Context",
		"- ID: op-1",
		"- Pull request: https://github.test/org/repo/pull/42",
		"- Registered default branch: main",
		"- Integration destination: origin/release/fixed at destination-head",
		"- Current branch: orpheus/op-1",
		"Resolve only the merge conflicts",
		"Do not implement unrelated task changes",
		`  - "conflict.txt"`,
		`  - " café\n.txt "`,
		"non-interactive sync conflict-resolution session",
		"Do not run `orpheus agent done` or `orpheus task run`",
		"Do not create commits, push branches",
		"Leave the merge in progress",
		"Orpheus sync will commit and push after you exit",
	} {
		assert.Contains(t, output, want)
	}
	assert.NotContains(t, output, "one-time completion handoff")
	assert.NotContains(t, output, "PR-ready completion data")
}

func TestRenderActiveContextKeepsLockedPublicationReadOnly(t *testing.T) {
	ctx := agent.ActiveContext{
		Repository:             agent.ContextRepository{Name: "O'Brien $(do-not-expand)"},
		Task:                   agent.ContextTask{ID: "op-1"},
		PublicationInitialized: true,
		PublicationLocked:      true,
	}

	output := agent.RenderActiveContext(ctx)

	assert.Contains(t, output, "initialized and locked (read-only)")
	assert.Contains(t, output, "Do not supply publication fields; they are locked.")
	assert.Contains(t, output, "orpheus task show workflow op-1 --json")
	assert.Contains(t, output, `orpheus repo config get 'O'\''Brien $(do-not-expand)' summary-guidance --json`)
	assert.Contains(t, output, "do not ask the human operator")
	assert.NotContains(t, output, "The first handoff also requires")
}
