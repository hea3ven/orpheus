//go:build integration

package cli_test

import (
	"encoding/base64"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assertSafeCompletionExample(t *testing.T, output string) {
	t.Helper()
	assertSafeReportingGuidance(t, output)

	for _, want := range []string{
		"Prefer the existing file flags for multiline or Markdown content.",
		"printf '%s' '",
		"| base64 --decode >\"$report_dir/pr-description.md\"",
		"--commit-subject 'fix: preserve O'\\''Brien reporting'",
		"--commit-body 'Preserve O'\\''Brien reporting text.'",
		"--pr-description-file \"$report_dir/pr-description.md\"",
		"--technical-explanation-file \"$report_dir/technical-explanation.md\"",
	} {
		assert.Contains(t, output, want)
	}
	assertDelimiterSurvivesTransport(t, output, "pr-description.md")
	for _, unsafe := range []string{
		"--commit-subject \"",
		"--commit-body \"",
		"--pr-description \"",
		"--technical-explanation \"",
	} {
		assert.NotContains(t, output, unsafe)
	}
}

func assertSafeReportingGuidance(t *testing.T, output string) {
	t.Helper()
	for _, want := range []string{
		"Never place generated prose inside a double-quoted shell argument.",
		"JSON string escaping is not Bash quoting",
		"backticks and `$()` command substitutions",
		"Do not place arbitrary raw text in a fixed-delimiter heredoc",
		"base64-encode generated file contents",
		"`'O'\\''Brien'`",
		"Verify every reporting command succeeded before exiting or retrying it.",
	} {
		assert.Contains(t, output, want)
	}
	assert.NotContains(t, output, "<<'EOF'")
}

func assertDelimiterSurvivesTransport(t *testing.T, example, filename string) {
	t.Helper()
	pattern := `(?m)^printf '%s' '([A-Za-z0-9+/=]+)' \| base64 --decode >"\$report_dir/` + regexp.QuoteMeta(filename) + `"$`
	match := regexp.MustCompile(pattern).FindStringSubmatch(example)
	require.Len(t, match, 2, "expected single-quoted payload for %s", filename)
	decoded, err := base64.StdEncoding.DecodeString(match[1])
	require.NoError(t, err)
	assert.Contains(t, string(decoded), "\nEOF\n")
}

type reviewWorkflowHelpCase struct {
	name string
	args []string
	want []string
}

var reviewWorkflowHelpCases = []reviewWorkflowHelpCase{
	{name: "root", args: []string{"--help"}, want: []string{"Orpheus", "Usage:", "-v, --verbose", "INFO and above", "--debug", "DEBUG and above", "overrides --verbose"}},
	{name: "repo list", args: []string{"repo", "list", "--help"}, want: []string{"human-readable table", "--json", "agents and tooling"}},
	{name: "task", args: []string{"task", "--help"}, want: []string{"Available Commands:"}},
	{name: "task list", args: []string{"task", "list", "--help"}, want: []string{"--repo", "repository"}},
	{name: "task show", args: []string{"task", "show", "--help"}, want: []string{"--history", "chronological order", "--json", "closed and cancelled"}},
	{name: "task block", args: []string{"task", "block", "--help"}, want: []string{"block <id>", "safely inactive", "review/publication boundaries", "without stopping existing executions", "not a persistent manual hold"}},
	{name: "task unblock", args: []string{"task", "unblock", "--help"}, want: []string{"unblock <id>", "recorded pre-block lifecycle", "automatic reopening takes precedence", "existing workflow gates still apply"}},
	{name: "task sync", args: []string{"task", "sync", "--help"}, want: []string{"registered repositories", "conflict-free branches unchanged", "configured conflict resolver", "orpheus task run <task-id>"}},
	{
		name: "task run",
		args: []string{"task", "run", "--help"},
		want: []string{
			"selects the next safe transition",
			"Configured pipelines may include check, manual, and agent_review steps.",
			"Use `task show review` for outcomes and check results",
			"Direct delivery closes the task and attempts safe cleanup in the same run",
			"PR delivery stops for external review",
			"Use `task sync` to batch-reconcile published tasks across all registered repositories",
			"Operator decisions require interactive stdin",
			"Publication authorization continues delivery in this invocation",
			"Rerun `task run <task-id>` to retry interrupted publication",
		},
	},
	{
		name: "task show review",
		args: []string{"task", "show", "review", "--help"},
		want: []string{
			"without advancing the workflow",
			"--step 3",
			"--workflow 1 --json",
			"including its decision or check result",
		},
	},
	{name: "agent thread open", args: []string{"agent", "thread", "open", "--help"}, want: []string{"--body-file", "outside the checkout"}},
	{name: "agent review verdict", args: []string{"agent", "review", "verdict", "--help"}, want: []string{"approve|send-back", "active reviewer's final decision"}},
}

func TestIntegrationWorkflowReviewWorkflowCommandHelpExplainsResponsibilitiesAndNextCommands(t *testing.T) {
	t.Parallel()
	for _, test := range reviewWorkflowHelpCases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			is := assert.New(t)

			stdout, stderr := fixture.mustExecute(test.args...)

			is.Empty(stderr)
			for _, want := range test.want {
				is.Contains(stdout, want)
			}
			if test.name == "root" {
				is.NotRegexp(`(?m)^  eval\b`, stdout)
				_, _, err := fixture.execute("eval", "review-context", "--repetitions", "0")
				is.ErrorContains(err, "unknown flag: --repetitions")
			}
		})
	}
}
