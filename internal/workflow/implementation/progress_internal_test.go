package implementation

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFollowUpContextFieldFormatsFindingCounts(t *testing.T) {
	exitZero := 0
	exitAt := time.Date(2026, time.January, 1, 0, 2, 0, 0, time.UTC)
	completedAt := time.Date(2026, time.January, 1, 0, 1, 0, 0, time.UTC)
	w := &work.Workflow{
		Phases: []work.Phase{
			&work.ImplementationPhase{
				Execution: work.AgentExecution{
					StartedAt: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
					Process:   &work.ExitedProcess{At: exitAt, Code: &exitZero},
				},
				Completion: &work.Completion{
					CommitSubject: "feat: initial",
					CommitBody:    "Initial.",
					CompletedAt:   completedAt,
				},
				Output: &work.CodeOutput{
					CodeIdentity: work.CodeIdentity{
						Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
						Tree:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
					},
					RetainedRef: "refs/orpheus/revisions/r/t/0/0/output",
				},
			},
		},
	}
	input := work.OutputRef{Phase: 0}
	phase := &work.ImplementationPhase{Input: &input}

	for _, tc := range []struct {
		name     string
		followUp *taskstate.ReviewFollowUp
		want     progress.Field
	}{
		{
			name:     "generic follow-up",
			followUp: &taskstate.ReviewFollowUp{ReviewAttempt: 1},
			want:     progress.Fieldf("Follow-up", "%s", "R1"),
		},
		{
			name:     "single finding",
			followUp: &taskstate.ReviewFollowUp{ReviewAttempt: 1, FindingIndexes: []int{0}},
			want:     progress.Fieldf("Follow-up", "%s · finding %s", "R1", "1"),
		},
		{
			name:     "multiple findings use plural label",
			followUp: &taskstate.ReviewFollowUp{ReviewAttempt: 1, FindingIndexes: []int{0, 2}},
			want:     progress.Fieldf("Follow-up", "%s · findings %s", "R1", "1, 3"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := followUpContextField(w, phase, tc.followUp)
			require.True(t, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
