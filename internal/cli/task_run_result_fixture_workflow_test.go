//go:build integration

package cli_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runWithoutReviewDecision lets the simulated terminal reach EOF without an assessment.
func runWithoutReviewDecision(t *testing.T, fixture *taskWorkflowFixture, taskID string) workflowInspection {
	t.Helper()
	fixture.mustExecute("task", "run", taskID)
	return inspectTaskRunWorkflow(t, fixture, taskID)
}

func requirePendingManualReview(t *testing.T, view workflowInspection) *workflowInspectionDecision {
	t.Helper()
	require.NotNil(t, view.Pending, "task is waiting for a review decision")
	require.Equal(t, "manual_review", view.Pending.Kind)
	return view.Pending
}

func assertCapturedFiles(t *testing.T, view workflowInspection, checkout *memoryWorktree, want map[string]string) string {
	t.Helper()
	require.NotNil(t, view.Revision, "task has captured output")
	commit := view.Revision.Code.Commit
	assert.Equal(t, want, checkout.filesAt(commit), "captured files at %s", commit)
	return commit
}

func inspectTaskRunWorkflow(t *testing.T, fixture *taskWorkflowFixture, taskID string) workflowInspection {
	t.Helper()
	inspection, stderr := fixture.mustExecute("task", "show", "workflow", taskID, "--json")
	assert.Empty(t, stderr)
	var view workflowInspection
	require.NoError(t, json.Unmarshal([]byte(inspection), &view))
	return view
}

// These are consumer fields used by the task-run journeys, not the production DTO.
type workflowInspection struct {
	PhaseNumber int `json:"phase_number"`
	Step        *struct {
		Number int `json:"number"`
	} `json:"step"`
	Work *struct {
		Directory string `json:"directory"`
	} `json:"work"`
	Revision *struct {
		Code struct {
			Commit string `json:"commit"`
			Tree   string `json:"tree"`
		} `json:"code"`
	} `json:"revision"`
	Findings []json.RawMessage `json:"findings"`
	Next     struct {
		Action   string `json:"action"`
		Attempt  int    `json:"attempt"`
		Advice   string `json:"advice"`
		Recovery *struct {
			Condition string `json:"condition"`
			Reason    string `json:"reason"`
		} `json:"recovery"`
	} `json:"next"`
	Pending     *workflowInspectionDecision `json:"pending"`
	Publication *struct {
		PhaseNumber int `json:"phase_number"`
		Review      struct {
			Workflow int `json:"workflow"`
			Attempt  int `json:"attempt"`
		} `json:"review"`
		ReviewOutcome string `json:"review_outcome"`
		Flow          string `json:"flow"`
		Operation     string `json:"operation"`
		PRDraft       *bool  `json:"pr_draft"`
		Consented     bool   `json:"consented"`
		Destination   struct {
			Branch string `json:"branch"`
			Commit string `json:"commit"`
		} `json:"destination"`
		ReviewedDestination struct {
			Commit string `json:"commit"`
		} `json:"reviewed_destination"`
		Input struct {
			Code struct {
				Commit string `json:"commit"`
				Tree   string `json:"tree"`
			} `json:"code"`
			Provenance string `json:"provenance"`
		} `json:"input"`
		PROutcome *struct {
			State string `json:"state"`
		} `json:"pr_outcome"`
	} `json:"publication"`
	PublicationContent json.RawMessage  `json:"publication_content"`
	Published          *json.RawMessage `json:"published"`
	Closure            *json.RawMessage `json:"closure"`
	ClosureIntentAt    *string          `json:"closure_intent_at"`
}

type workflowInspectionDecision struct {
	ID        string           `json:"id"`
	Kind      string           `json:"kind"`
	Responses []string         `json:"responses"`
	Findings  []map[string]any `json:"findings"`
}

func readWorkflowInspection(t *testing.T, f *workflowFixture, taskID string) map[string]any {
	t.Helper()
	stdout, stderr := f.mustExecute("task", "show", "workflow", taskID, "--json")
	assert.Empty(t, stderr)
	var read map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &read))
	return read
}

func workflowJSONObject(t *testing.T, value any) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	require.True(t, ok, "expected JSON object, got %v", value)
	return object
}
