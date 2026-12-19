//go:build integration

package cli_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func archivedReviewerRetry(at time.Time) []work.ReviewStep {
	return []work.ReviewStep{
		&work.AgentReviewStep{Slot: 0, Execution: work.AgentExecution{
			StartedAt: at, Process: &work.ExitedProcess{Code: fixtureExitCode(0), At: at},
		}, Report: &work.ReviewReport{Findings: []work.Finding{
			{Title: "Old blocker", Classification: work.FindingBlocking, Description: "The first reviewer requested changes."},
			{Title: "Old proposal", Classification: work.FindingSeparateTask, Description: "Track separately.",
				Proposal:    &work.FollowUpProposal{Title: "Old proposal", Description: "Clean up the old path.", AcceptanceCriteria: "Remove the old path."},
				CreatedTask: &work.CreatedFollowUp{TaskID: "op-old-proposal", ObservedAt: at.Add(2 * time.Second)}},
		}}},
		&work.AgentReviewStep{Slot: 0, Execution: work.AgentExecution{
			StartedAt: at.Add(time.Second), Process: &work.ExitedProcess{Code: fixtureExitCode(0), At: at.Add(time.Second)},
		}},
	}
}

func archivedReviewInspection(at time.Time) *work.ReviewPhase {
	return &work.ReviewPhase{
		Contract: 1, StartedAt: at,
		Scope: work.ReviewScope{
			Requirements: "archived check requirements", Output: work.OutputRef{Phase: 1}, DeltaFrom: &work.OutputRef{Phase: 2},
			Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "archived-destination"},
		},
		Steps: []work.ReviewStep{
			&work.CheckStep{Slot: 0, Result: &work.CheckResult{ExitCode: fixtureExitCode(1), FinishedAt: at.Add(time.Second)}, Findings: []work.Finding{
				{Title: "Old check report", Classification: work.FindingBlocking, Description: "The first check failed."},
			}},
			&work.CheckStep{Slot: 0, Result: &work.CheckResult{ExitCode: fixtureExitCode(7), FinishedAt: at.Add(2 * time.Second)}, Findings: []work.Finding{
				{Title: "Current check report", Classification: work.FindingBlocking, Description: "The retry also failed."},
				{Title: "Known limitation", Classification: work.FindingBlocking, Description: "Still applicable on this revision.", Dispositions: []work.FindingDisposition{
					&work.WaivedFinding{Waiver: work.Waiver{Reason: "Accepted compatibility risk.", At: at.Add(3 * time.Second)}},
				}},
				{Title: "Verified repair", Classification: work.FindingBlocking, Description: "Operator verified this separately.", Dispositions: []work.FindingDisposition{
					&work.AddressedFinding{Waiver: work.Waiver{Reason: "Verified in the checkout.", At: at.Add(3 * time.Second)}},
				}},
				{Title: "Optional cleanup", Classification: work.FindingAdvisory, Description: "Consider simplifying the helper.", SuggestedAction: "Extract a helper."},
			}},
			&work.AgentReviewStep{Slot: 1, Execution: work.AgentExecution{
				Profile: "reviewer", StartedAt: at.Add(4 * time.Second), Process: &work.ExitedProcess{Code: fixtureExitCode(9), At: at.Add(5 * time.Second)},
			}, Report: &work.ReviewReport{Findings: []work.Finding{
				{Title: "Unverified reviewer report", Classification: work.FindingBlocking, Description: "Persisted before the reviewer failed.", SuggestedAction: "Investigate before acting."},
			}}},
			&work.ManualReviewStep{Slot: 2, Decision: &work.RequestedChanges{At: at.Add(6 * time.Second), Targets: []work.FindingRef{
				{Phase: 2, Step: 2, Finding: 1},
			}}},
		},
	}
}

func assertArchivedReviewInspection(t *testing.T, f *workflowFixture, taskID string) {
	t.Helper()
	history := readReviewInspectionJSON(t, f, taskID)
	assert.Equal(t, "Alpha Repo", history["repository_name"])
	assert.Equal(t, float64(2), history["current_workflow"])
	attempts := reviewInspectionArray(t, history, "attempts", 3)
	old := attempts[1].(map[string]any)
	assert.Equal(t, float64(1), old["workflow"])
	assert.Equal(t, float64(2), old["attempt"])
	assert.Equal(t, "failed", old["outcome"])
	assert.NotContains(t, old, "findings")
	filtered := readReviewInspectionJSON(t, f, taskID, "--workflow", "1")
	assert.Equal(t, attempts[:2], filtered["attempts"])
	detail := readReviewInspectionJSON(t, f, taskID, "2", "--workflow", "1")
	assert.Equal(t, "failed", detail["status"])
	assert.JSONEq(t, `{"requirements":"archived check requirements","baseline":{"commit":"archived-baseline","tree":"initial-tree"},"revision":{"commit":"fixture-output","tree":"fixture-tree","retained_ref":"refs/orpheus/fixture-output"},"delta_from":{"commit":"archived-tip","tree":"archived-tree","retained_ref":"refs/orpheus/archived"},"destination":{"remote":"origin","branch":"main","commit":"archived-destination"}}`, reviewInspectionJSON(t, detail["scope"]))
	assert.JSONEq(t, `[4]`, reviewInspectionJSON(t, detail["pending_requirements"]))
	steps := reviewInspectionArray(t, detail, "steps", 4)
	assert.Equal(t, true, steps[0].(map[string]any)["superseded"])
	for i, exit := range []int{1, 7, 9} {
		step := readReviewInspectionJSON(t, f, taskID, "2", "--workflow", "1", "--step", strconv.Itoa(i+1))
		result := step["result"].(map[string]any)
		assert.Equal(t, "exited", result["kind"])
		assert.Equal(t, float64(exit), result["exit_code"])
		assert.NotContains(t, step, "audit_findings")
		assert.NotContains(t, result, "stdout")
	}
	manual := readReviewInspectionJSON(t, f, taskID, "2", "--workflow", "1", "--step", "4")
	assert.Equal(t, "changes_requested", manual["assessment"].(map[string]any)["kind"])
	prior := readReviewInspectionJSON(t, f, taskID, "1", "--workflow", "1")
	assert.JSONEq(t, `[{"attempt":2,"status":"failed","completion_recorded":false}]`, reviewInspectionJSON(t, prior["follow_up_runs"]))
	assert.NotContains(t, prior, "findings")
	assert.Equal(t, true, prior["autonomous_budget_exhausted"])
	for _, step := range reviewInspectionArray(t, prior, "steps", 3) {
		assert.NotContains(t, step, "completed_repairs", "a phase-level stop has no reviewer address")
	}
	assert.JSONEq(t, `[
		{"step":1,"task_id":"op-old-proposal","recorded_at":"2026-01-02T03:04:07Z"},
		{"step":3,"task_id":"op-archived","recorded_at":"2026-01-02T03:04:05Z"}
	]`, reviewInspectionJSON(t, prior["created_tasks"]))
	assertReviewInspectionLookupErrors(t, f, taskID)
}

func assertReviewInspectionLookupErrors(t *testing.T, f *workflowFixture, taskID string) {
	t.Helper()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--workflow", "0"}, "--workflow must be a positive integer"},
		{[]string{"--workflow", "3"}, "workflow 3 was not found"},
		{[]string{"--step", "1"}, "--step requires a review attempt"},
		{[]string{"2", "--step=", "--workflow", "1"}, "--step must be a positive integer"},
		{[]string{"2"}, "review attempt 2 was not found"},
		{[]string{"2", "--workflow", "1", "--step", "5"}, "step 5 was not found"},
		{[]string{"2", "--workflow", "1", "5"}, "accepts between 1 and 2"},
	} {
		stdout, _, err := f.execute(append([]string{"task", "show", "review", taskID, "--json"}, tc.args...)...)
		assert.ErrorContains(t, err, tc.want, "%v", tc.args)
		assert.Empty(t, stdout, "%v", tc.args)
	}
}

func readReviewInspectionJSON(t *testing.T, f *workflowFixture, taskID string, args ...string) map[string]any {
	t.Helper()
	stdout, stderr := f.mustExecute(append([]string{"task", "show", "review", taskID, "--json"}, args...)...)
	assert.Empty(t, stderr)
	var view map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &view))
	return view
}

func reviewInspectionArray(t *testing.T, view map[string]any, key string, count int) []any {
	t.Helper()
	items, ok := view[key].([]any)
	require.True(t, ok, "%s must be an array, even when empty", key)
	require.Len(t, items, count, key)
	return items
}

func reviewInspectionJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return string(encoded)
}

func fmtReviewNumber(t *testing.T, value any) string {
	t.Helper()
	number, ok := value.(float64)
	require.True(t, ok, "expected a numeric review reference, got %v", value)
	return strconv.Itoa(int(number))
}
