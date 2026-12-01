//go:build integration

package cli_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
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
	store := workstate.NewStore(f.paths)
	before, err := store.Load("alpha", taskID)
	require.NoError(t, err)
	t.Cleanup(func() {
		after, err := store.Load("alpha", taskID)
		require.NoError(t, err)
		assert.Equal(t, before, after, "inspection must not change retained history")
	})

	history := readReviewInspectionJSON(t, f, taskID)
	assert.Equal(t, "Alpha Repo", history["repository_name"])
	assert.Equal(t, float64(2), history["current_workflow"])
	attempts := reviewInspectionArray(t, history, "attempts", 3)
	old := attempts[1].(map[string]any)
	assert.Equal(t, float64(1), old["workflow"])
	assert.Equal(t, float64(2), old["attempt"])
	assert.Equal(t, "failed", old["outcome"])
	assert.JSONEq(t, `[
		{"id":1,"title":"Current check report","type":"blocking","status":"open"},
		{"id":2,"title":"Known limitation","type":"blocking","status":"waived"},
		{"id":3,"title":"Verified repair","type":"blocking","status":"fixed"},
		{"id":4,"title":"Optional cleanup","type":"advisory","status":"open"}
	]`, reviewInspectionJSON(t, old["findings"]))
	assert.NotContains(t, reviewInspectionJSON(t, history), "archived check requirements")
	assert.NotContains(t, reviewInspectionJSON(t, history), "Accepted compatibility risk")
	filtered := readReviewInspectionJSON(t, f, taskID, "--workflow", "1")
	assert.Equal(t, attempts[:2], filtered["attempts"])

	workflow, attempt := fmtReviewNumber(t, old["workflow"]), fmtReviewNumber(t, old["attempt"])
	selected := []string{attempt, "--workflow", workflow}
	detail := readReviewInspectionJSON(t, f, taskID, selected...)
	assert.Equal(t, old["findings"], detail["findings"])
	assert.Equal(t, "failed", detail["status"])
	assert.JSONEq(t, `{
		"requirements":"archived check requirements",
		"baseline":{"commit":"archived-baseline","tree":"initial-tree"},
		"revision":{"commit":"fixture-output","tree":"fixture-tree","retained_ref":"refs/orpheus/fixture-output"},
		"delta_from":{"commit":"archived-tip","tree":"archived-tree","retained_ref":"refs/orpheus/archived"},
		"destination":{"remote":"origin","branch":"main","commit":"archived-destination"}
	}`, reviewInspectionJSON(t, detail["scope"]))
	assert.JSONEq(t, `[
		{"id":1,"name":"unit","kind":"check","step":2},
		{"id":2,"name":"reviewer","kind":"agent_review","step":3},
		{"id":3,"name":"approval","kind":"manual","step":4},
		{"id":4,"name":"final-check","kind":"check"}
	]`, reviewInspectionJSON(t, detail["required_steps"]))
	assert.JSONEq(t, `[4]`, reviewInspectionJSON(t, detail["pending_requirements"]))
	assertArchivedReviewSteps(t, f, taskID, selected, detail)
	assertArchivedReviewFindings(t, f, taskID, selected, old)

	prior := readReviewInspectionJSON(t, f, taskID, "1", "--workflow", "1")
	assert.JSONEq(t, `[{"attempt":2,"status":"failed","completion_recorded":false,"required_findings":[2],"advisory_findings":[]}]`, reviewInspectionJSON(t, prior["follow_up_runs"]))
	assert.JSONEq(t, `[
		{"step":1,"task_id":"op-old-proposal","recorded_at":"2026-01-02T03:04:07Z"},
		{"finding":1,"task_id":"op-archived","recorded_at":"2026-01-02T03:04:05Z"}
	]`, reviewInspectionJSON(t, prior["created_tasks"]))
	assertArchivedAuditReceipt(t, f, taskID, prior)
	priorText, _ := f.mustExecute("task", "show", "review", taskID, "1", "--workflow", "1")
	assert.Contains(t, priorText, "Full-task comparison: archived-baseline -> archived-tip")
	assert.Contains(t, priorText, "Run attempt 2: failed (required blocking findings 2;")
	assert.Contains(t, priorText, "op-archived (finding 1)")
	assert.Contains(t, priorText, "op-old-proposal (audit-only, step 1)")
	assert.NotContains(t, priorText, "Workflow next action:")
	assertReviewInspectionLookupErrors(t, f, taskID)
}

func assertArchivedAuditReceipt(t *testing.T, f *workflowFixture, taskID string, attempt map[string]any) {
	t.Helper()
	assert.JSONEq(t, `[
		{"id":1,"title":"archived cleanup","type":"separate_task","status":"open"},
		{"id":2,"title":"Archived blocker","type":"blocking","status":"open"}
	]`, reviewInspectionJSON(t, attempt["findings"]))
	step := readReviewInspectionJSON(t, f, taskID, "1", "--workflow", "1", "--step", "1")
	reviewInspectionArray(t, step, "findings", 0)
	audit := reviewInspectionArray(t, step, "audit_findings", 2)[1].(map[string]any)
	assert.Equal(t, "Old proposal", audit["title"])
	assert.Equal(t, "superseded step", audit["audit_reason"])
	assert.NotContains(t, audit, "id")
	assert.JSONEq(t, `{"step":1,"task_id":"op-old-proposal","recorded_at":"2026-01-02T03:04:07Z"}`, reviewInspectionJSON(t, audit["created_task"]))
	shown, _ := f.mustExecute("task", "show", "review", taskID, "1", "--workflow", "1", "--step", "1")
	assert.Contains(t, shown, "Created follow-up task: op-old-proposal")
	assert.Contains(t, shown, "Created follow-up task at: 2026-01-02T03:04:07Z")
}

func assertArchivedReviewSteps(t *testing.T, f *workflowFixture, taskID string, selected []string, detail map[string]any) {
	t.Helper()
	steps := reviewInspectionArray(t, detail, "steps", 4)
	for i, want := range []struct {
		name, audit, description string
		code                     int
		superseded               bool
	}{
		{name: "unit", code: 1, superseded: true, audit: "superseded step", description: "The first check failed."},
		{name: "unit", code: 7},
		{name: "reviewer", code: 9, audit: "failed reviewer", description: "Persisted before the reviewer failed."},
	} {
		ref := steps[i].(map[string]any)
		assert.Equal(t, float64(i+1), ref["id"])
		assert.Equal(t, want.name, ref["name"])
		assert.Equal(t, want.superseded, ref["superseded"])
		args := append(append([]string{}, selected...), "--step", fmtReviewNumber(t, ref["id"]))
		step := readReviewInspectionJSON(t, f, taskID, args...)
		assert.Equal(t, ref["id"], step["id"])
		assert.Equal(t, want.name, step["name"])
		assert.Equal(t, "failed", step["outcome"])
		result := step["result"].(map[string]any)
		assert.Equal(t, "exited", result["kind"])
		assert.Equal(t, float64(want.code), result["exit_code"])
		assert.NotContains(t, result, "stdout")
		assert.NotContains(t, result, "stderr")
		if want.audit == "" {
			assert.Equal(t, detail["findings"], step["findings"])
			reviewInspectionArray(t, step, "audit_findings", 0)
			assert.NotContains(t, step, "execution")
			continue
		}
		reviewInspectionArray(t, step, "findings", 0)
		audit := reviewInspectionArray(t, step, "audit_findings", 1)[0].(map[string]any)
		assert.Equal(t, want.audit, audit["audit_reason"])
		assert.Equal(t, want.description, audit["description"])
		assert.NotContains(t, audit, "id")
		assert.NotContains(t, audit, "status")
		if want.name == "reviewer" {
			execution := step["execution"].(map[string]any)
			assert.Equal(t, "failed", execution["status"])
			assert.Equal(t, float64(1000), execution["duration_millis"])
			assert.NotContains(t, execution, "usage")
			assert.Equal(t, "Investigate before acting.", audit["suggested_action"])
		}
	}
	manual := readReviewInspectionJSON(t, f, taskID, "2", "--workflow", "1", "--step", "4")
	reviewInspectionArray(t, manual, "findings", 0)
	assessment, ok := manual["assessment"].(map[string]any)
	require.True(t, ok)
	assert.JSONEq(t, `[{"workflow":1,"attempt":1,"finding":2}]`, reviewInspectionJSON(t, assessment["targets"]))

	step, _ := f.mustExecute("task", "show", "review", taskID, "2", "--workflow", "1", "--step", "1")
	assert.Contains(t, step, "Step 1: unit (check) · failed · superseded")
	assert.Contains(t, step, "Audit-only: superseded step")
	assert.Contains(t, step, "The first check failed.")
}

func assertArchivedReviewFindings(t *testing.T, f *workflowFixture, taskID string, selected []string, summary map[string]any) {
	t.Helper()
	for _, raw := range reviewInspectionArray(t, summary, "findings", 4) {
		ref := raw.(map[string]any)
		args := append(append([]string{}, selected...), fmtReviewNumber(t, ref["id"]))
		finding := readReviewInspectionJSON(t, f, taskID, args...)
		for key, value := range ref {
			assert.Equal(t, value, finding[key])
		}
		assert.Equal(t, float64(2), finding["step"])
		assert.NotEmpty(t, finding["description"])
		assert.NotContains(t, finding, "resolution")
		assert.NotContains(t, finding, "disposition")
		switch ref["id"] {
		case float64(2):
			assert.Equal(t, "Accepted compatibility risk.", finding["status_reason"])
			assert.Equal(t, "2026-01-02T03:04:11Z", finding["status_recorded_at"])
		case float64(3):
			assert.Equal(t, "Verified in the checkout.", finding["status_reason"])
			assert.Equal(t, "2026-01-02T03:04:11Z", finding["status_recorded_at"])
		case float64(4):
			assert.Equal(t, "Extract a helper.", finding["suggested_action"])
			assert.Equal(t, "", finding["status_reason"])
			assert.Contains(t, finding, "status_recorded_at")
			assert.Nil(t, finding["status_recorded_at"])
		}
	}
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
		{[]string{"2", "1", "--step", "1"}, "cannot be combined with a finding number"},
		{[]string{"2", "--step=", "--workflow", "1"}, "--step must be a positive integer"},
		{[]string{"2"}, "review attempt 2 was not found"},
		{[]string{"2", "--workflow", "1", "--step", "5"}, "step 5 was not found"},
		{[]string{"2", "--workflow", "1", "5"}, "has 4 authoritative finding(s)"},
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
