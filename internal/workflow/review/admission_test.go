package review_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/require"
)

// The CLI can only request review of its selected output. A stale service
// request or an implementation without output must not even inspect Git.
func TestAdmissionRejectsMissingImplementationOrOutputBeforeEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		phases []work.Phase
		want   string
	}{
		{"stale owner", []work.Phase{&work.PreparationPhase{}}, "review advancement is stale"},
		{"no output", []work.Phase{&work.PreparationPhase{}, &work.ImplementationPhase{}}, "captured implementation output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := work.State{RepositoryID: "repo", TaskID: "task", Workflows: []work.Workflow{{Phases: tc.phases}}}
			owner := work.AttemptRef{RepositoryID: "repo", TaskID: "task", Phase: 1}
			var admission review.Admission
			selection, err := admission.Next(snapshot, review.AdmissionIntent{Owner: owner})
			require.NoError(t, err)
			op, ok := selection.Operation()
			require.True(t, ok)
			prepared, err := op.Prepare(&snapshot)
			require.ErrorContains(t, err, tc.want)
			require.False(t, prepared.Changed)
			require.Nil(t, prepared.Run)
		})
	}
}
