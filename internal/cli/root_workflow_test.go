//go:build integration

package cli_test

import (
	"encoding/base64"
	"regexp"
	"strings"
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

func assertSafeFindingExample(t *testing.T, output string) {
	t.Helper()
	assertSafeReportingGuidance(t, output)

	for _, want := range []string{
		"Always use `--description-file` for a generated finding description.",
		"`--task-description-file` and `--task-acceptance-criteria-file`",
		"outside the candidate worktree",
		"printf '%s' '",
		"| base64 --decode >\"$report_dir/finding.md\"",
		"--title 'Missing validation for O'\\''Brien IDs'",
		"--suggested-action 'Validate O'\\''Brien IDs before saving'",
		"--task-title 'Extract O'\\''Brien validation helper'",
		"do not blindly retry a finding",
	} {
		assert.Contains(t, output, want)
	}
	for _, unsafe := range []string{
		"--title \"",
		"--suggested-action \"",
		"--task-title \"",
	} {
		assert.NotContains(t, output, unsafe)
	}

	separateTaskExample := renderedSeparateTaskExample(t, output)
	for _, want := range []string{
		"report_dir=$(mktemp -d /tmp/orpheus-review.XXXXXX)", // orpheus:allow-absolute-tmp-path -- verifies the operator-visible completion command, not a fixture path.
		"printf '%s' '",
		"| base64 --decode >\"$report_dir/finding.md\"",
		"| base64 --decode >\"$report_dir/task-description.md\"",
		"| base64 --decode >\"$report_dir/acceptance.md\"",
		"--description-file \"$report_dir/finding.md\"",
	} {
		assert.Contains(t, separateTaskExample, want)
	}
	assertDelimiterSurvivesTransport(t, separateTaskExample, "finding.md")
}

func renderedSeparateTaskExample(t *testing.T, output string) string {
	t.Helper()

	findingOffset := strings.Index(output, "  --type separate-task \\\n")
	require.GreaterOrEqual(t, findingOffset, 0)
	startOffset := strings.LastIndex(output[:findingOffset], "```bash\n")
	require.GreaterOrEqual(t, startOffset, 0)
	endOffset := strings.Index(output[findingOffset:], "```\n")
	require.GreaterOrEqual(t, endOffset, 0)

	return output[startOffset : findingOffset+endOffset+len("```\n")]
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
	{name: "task sync", args: []string{"task", "sync", "--help"}, want: []string{"integration branch", "conflict-free branches unchanged", "configured conflict resolver"}},
	{
		name: "task run",
		args: []string{"task", "run", "--help"},
		want: []string{
			"selects the next safe transition",
			"Configured pipelines may include check, manual, and agent_review steps.",
			"Use `task show review` to inspect review findings",
			"Direct delivery closes the task and attempts safe cleanup in the same run",
			"PR delivery stops for external review",
			"`task sync` to reconcile PRs or retry unfinished finalization",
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
			"Audit-only reports are available through --step",
		},
	},
	{
		name: "agent review add",
		args: []string{"agent", "review", "add", "--help"},
		want: []string{
			"Record one finding from an attached agent_review pipeline step.",
			"Review is strictly read-only", "Use one call per distinct finding",
			"Exit 0 after a completed review", "exit nonzero only for an operational review failure",
			"audit-only", "inspect them by step occurrence with task show review",
			"The operator owns manual review", "workflow advancement, and publication", "Do not call `orpheus agent done`",
			"trigger targeted repair without a per-finding prompt",
			"At the autonomous repair limit, Orpheus requires a manual assessment before another repair",
			"`--type` must be exactly one of `blocking`, `advisory`, or `separate-task`",
			"`--title` is required", "exactly one of `--description` or `--description-file`",
			"Blocking findings require `--suggested-action`", "Separate-task findings require `--task-title`",
			"exactly one of `--task-description` or `--task-description-file`",
			"exactly one of `--task-acceptance-criteria` or `--task-acceptance-criteria-file`",
			"outside the candidate worktree", "Never place generated prose inside a double-quoted shell argument",
			"base64 --decode", "`'O'\\''Brien'`", "do not blindly retry a finding",
			"--type blocking", "--type separate-task", `--description-file "$report_dir/finding.md"`,
		},
	},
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
			if test.name == "agent review add" {
				assertSafeFindingExample(t, stdout)
			}
			if test.name == "root" {
				is.NotRegexp(`(?m)^  eval\b`, stdout)
				_, _, err := fixture.execute("eval", "review-context", "--repetitions", "0")
				is.ErrorContains(err, "unknown flag: --repetitions")
			}
		})
	}
}
