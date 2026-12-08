package cli

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/status"
)

func TestTaskViewJSONDetailDoesNotExposeTaskSourceLifecycleStates(t *testing.T) {
	for _, detail := range []status.Detail{
		{Kind: status.DetailUnknownTaskStatus, State: "deferred"},
		{Kind: status.DetailParentNotReady, State: "in_progress"},
	} {
		if got := taskViewJSONDetailFor(detail).State; got != "" {
			t.Fatalf("detail %q state = %q, must not expose task-source lifecycle state", detail.Kind, got)
		}
	}

	localState := taskViewJSONDetailFor(status.Detail{
		Kind:  status.DetailReviewUnknownState,
		State: "interrupted",
	})
	if localState.State != "interrupted" {
		t.Fatalf("local review state = %q, want Orpheus-owned state", localState.State)
	}
}
