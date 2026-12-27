package cli

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/mattn/go-runewidth"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowHeadersPresentPhaseFactsAndWrapCompleteIdentitiesAtDisplayWidth(t *testing.T) {
	revision := &workflow.RevisionView{Number: 2, Code: work.CodeIdentity{Commit: "retained-output"}}
	view := workflow.View{TaskID: "op-42", Title: "Deliver output", Workflow: 2, WorkflowCount: 2, PhaseAttempt: 2, Context: &work.WorkContext{Directory: "/fixture/worktree", TaskBranch: "orpheus/op-42", Baseline: work.CodeIdentity{Commit: "task-baseline"}}, Execution: &workflow.ExecutionView{Profile: "repairer"}, Start: revision, Revision: revision, Scope: &workflow.ScopeView{Baseline: "task-baseline", Head: "retained-output"}, Findings: []work.FindingRef{{Phase: 2, Step: 0, Finding: 3}}, Published: &workflow.PublishedView{Revision: revision, PublicCommit: "public-1", PRURL: "https://example.test/pr/42"}, Publication: &workflow.PublicationView{ReviewAttempt: 2, ReviewOutcome: work.ReviewPassed, Flow: "direct-merge", Destination: work.Destination{Remote: "origin", Branch: "main"}, PRURL: "https://example.test/pr/42", PRState: "merged", PublicCommit: "public-2", PROutcome: &work.PROutcome{State: work.PRMerged}}, Closure: &work.TaskClosure{Reason: "pr_merged"}, Step: &workflow.StepView{Name: "checks", Kind: "check", Attempt: 2}}
	for _, tc := range []struct {
		phase workflow.PhaseKind
		facts []string
	}{
		{workflow.PhasePreparation, []string{"== PREPARATION | attempt 2 ==", "WORKDIR", "/fixture/worktree", "BRANCH", "orpheus/op-42", "BASELINE", "task-baseline"}},
		{workflow.PhaseImplementation, []string{"AGENT", "repairer (implementer)", "START", "R2 | retained-output", "FINDINGS", "finding 4"}},
		{workflow.PhaseReview, []string{"REVISION", "Full task | task-baseline -> retained-output", "PUBLISHED", "public-1", "PR", "https://example.test/pr/42", "-- STEP: checks (check) | attempt 2 --"}},
		{workflow.PhasePublication, []string{"REVIEW", "Attempt 2 passed", "FLOW", "direct-merge", "DESTINATION", "origin/main"}},
		{workflow.PhaseExternalReview, []string{"PR", "https://example.test/pr/42 | merged", "PUBLISHED", "public-2", "DESTINATION", "origin/main"}},
		{workflow.PhaseFinalization, []string{"REVIEWED", "retained-output", "DELIVERY", "https://example.test/pr/42 | merged", "CLOSURE", "pr_merged"}},
	} {
		t.Run(string(tc.phase), func(t *testing.T) {
			var output bytes.Buffer
			command := &cobra.Command{}
			command.SetOut(&output)
			command.SetErr(io.Discard)
			headers := newWorkflowHeaders(command, TerminalCapabilities{OutputIsTerminal: func(io.Writer) bool { return false }, OutputWidth: func(io.Writer) (int, bool) { return 0, false }}, false)
			view.Phase = tc.phase
			require.NoError(t, headers.Render(view))
			assert.Contains(t, output.String(), "WORKFLOW     2")
			assert.NotContains(t, output.String(), "\x1b")
			for _, fact := range tc.facts {
				assert.Contains(t, output.String(), fact)
			}
		})
	}

	for _, width := range []int{18, 40} {
		var output bytes.Buffer
		headers := &workflowHeaders{output: &output, terminal: TerminalCapabilities{OutputWidth: func(io.Writer) (int, bool) { return width, true }}}
		value := "/fixture/界界/long-token-without-spaces/e\u0301/retained-identity"
		require.NoError(t, headers.field(workflowHeaderField{label: "WORKDIR", value: value}))
		var reconstructed strings.Builder
		for index, line := range strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n") {
			assert.LessOrEqual(t, runewidth.StringWidth(line), width)
			if width == 18 && index == 0 {
				assert.Equal(t, "WORKDIR", line)
				continue
			}
			if width == 18 {
				reconstructed.WriteString(strings.TrimPrefix(line, "  "))
			} else {
				reconstructed.WriteString(line[13:])
			}
		}
		assert.Equal(t, value, reconstructed.String(), "wrapping must preserve every identity character")
	}
}
