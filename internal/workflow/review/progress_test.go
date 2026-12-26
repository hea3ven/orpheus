package review_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestThreadActivitySummaryOutcomeFormatsNonZeroCountsAndOmitsEmpty(t *testing.T) {
	t.Run("empty summary omitted", func(t *testing.T) {
		summary := review.ThreadActivitySummary{}
		assert.True(t, summary.Empty())
		_, ok := summary.Outcome()
		assert.False(t, ok)
	})

	for _, tc := range []struct {
		name       string
		summary    review.ThreadActivitySummary
		wantFormat string
		wantArgs   []any
	}{
		{
			name:       "opened only",
			summary:    review.ThreadActivitySummary{Opened: 2},
			wantFormat: "Threads: %d opened",
			wantArgs:   []any{2},
		},
		{
			name:       "single reply and resolutions",
			summary:    review.ThreadActivitySummary{Replies: 1, Resolved: 2},
			wantFormat: "Threads: %d reply · %d resolved",
			wantArgs:   []any{1, 2},
		},
		{
			name:       "plural replies and reopenings",
			summary:    review.ThreadActivitySummary{Opened: 3, Replies: 2, Resolved: 1, Reopened: 1},
			wantFormat: "Threads: %d opened · %d replies · %d resolved · %d reopened",
			wantArgs:   []any{3, 2, 1, 1},
		},
		{
			name:       "reopened only",
			summary:    review.ThreadActivitySummary{Reopened: 2},
			wantFormat: "Threads: %d reopened",
			wantArgs:   []any{2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.False(t, tc.summary.Empty())
			got, ok := tc.summary.Outcome()
			require.True(t, ok)
			assert.Equal(t, progress.OutcomeInfo, got.Kind)
			assert.Equal(t, tc.wantFormat, got.Format)
			assert.Equal(t, tc.wantArgs, got.Args)
			assert.False(t, got.HasDuration)
		})
	}
}

func TestStepThreadActivityCountsOnlyTargetAttemptAndActualTransitions(t *testing.T) {
	at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	stepPtr := func(n int) *int { return &n }

	otherPhaseActor := work.ThreadActor{Phase: 2, Step: stepPtr(1)}
	otherStepActor := work.ThreadActor{Phase: 4, Step: stepPtr(0)}
	implementerActor := work.ThreadActor{Phase: 3, Step: nil}
	targetActor := work.ThreadActor{Phase: 4, Step: stepPtr(1)}

	w := &work.Workflow{
		Threads: []work.ReviewThread{
			{
				// Pre-existing thread from earlier review: target replies, resolves, and reopens it.
				Comments: []work.ThreadComment{
					{Body: "earlier opening", By: otherPhaseActor, At: at},
					{Body: "implementer response", By: implementerActor, At: at.Add(time.Minute)},
					{Body: "target reply", By: targetActor, At: at.Add(2 * time.Minute)},
				},
				Transitions: []work.ThreadTransition{
					{Resolved: true, By: otherStepActor, At: at.Add(time.Minute)},
					{Resolved: false, By: otherStepActor, At: at.Add(90 * time.Second)},
					{Resolved: true, By: targetActor, At: at.Add(3 * time.Minute)},
					{Resolved: false, By: targetActor, At: at.Add(4 * time.Minute)},
				},
			},
			{
				// Thread opened and replied to by target attempt.
				Comments: []work.ThreadComment{
					{Body: "new opening", By: targetActor, At: at.Add(5 * time.Minute)},
					{Body: "follow-up note", By: targetActor, At: at.Add(6 * time.Minute)},
				},
			},
			{
				// Unrelated open thread from another step must not contribute to counts.
				Comments: []work.ThreadComment{
					{Body: "unrelated open thread", By: otherStepActor, At: at.Add(7 * time.Minute)},
				},
			},
		},
	}

	targetOwner := work.AttemptRef{RepositoryID: "alpha", TaskID: "op-1", Workflow: 0, Phase: 4, Step: stepPtr(1)}
	got := review.StepThreadActivity(w, targetOwner)
	assert.Equal(t, review.ThreadActivitySummary{
		Opened:   1,
		Replies:  2,
		Resolved: 1,
		Reopened: 1,
	}, got)

	untouchedOwner := work.AttemptRef{RepositoryID: "alpha", TaskID: "op-1", Workflow: 0, Phase: 4, Step: stepPtr(2)}
	assert.True(t, review.StepThreadActivity(w, untouchedOwner).Empty())
	assert.True(t, review.StepThreadActivity(nil, targetOwner).Empty())
	assert.True(t, review.StepThreadActivity(w, work.AttemptRef{Phase: 4}).Empty())
}
