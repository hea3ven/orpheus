//go:build integration

package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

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
			if test.name == "root" {
				is.NotRegexp(`(?m)^  eval\b`, stdout)
				_, _, err := fixture.execute("eval", "review-context", "--repetitions", "0")
				is.ErrorContains(err, "unknown flag: --repetitions")
			}
		})
	}
}
