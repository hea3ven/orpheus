package review

import (
	"context"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManualReviewContextComparesRecordedBaselineWithScopedOutput(t *testing.T) {
	snapshot := testutil.ReviewableWork("alpha", "op-review", "/fixture/candidate", "task")
	w := &snapshot.Workflows[0]
	w.ReviewContracts = []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}}
	w.Phases = append(w.Phases, &work.ReviewPhase{
		Scope: work.ReviewScope{
			Requirements: "Task requirements", Output: work.OutputRef{Phase: 1},
			Selected:    &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "reviewed-tip", Tree: "reviewed-tree"}, RetainedRef: "refs/orpheus/reviewed"},
			DeltaFrom:   &work.OutputRef{Phase: 1},
			Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "different-destination"},
		},
		StartedAt: w.Phases[1].(*work.ImplementationPhase).Execution.StartedAt.Add(time.Minute),
	})
	later := *w.Phases[1].(*work.ImplementationPhase)
	later.Output = &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "later-output", Tree: "later-tree"}, RetainedRef: "refs/orpheus/later"}
	w.Phases = append(w.Phases, &later)
	p := ManualStepPrompt{Baseline: w.Context().Baseline.Commit}
	opts := PipelineRunOptions{
		current: &snapshot,
		Workdir: "/fixture/candidate",
		CandidateGit: subjectReader{
			t:       t,
			wantDir: "/fixture/candidate",
			subjects: map[string]string{
				"reviewed-tip":   "Operator subject",
				"fixture-output": "Agent handoff subject",
			},
		},
	}
	require.NoError(t, p.history(opts))
	require.Len(t, p.Revisions, 1)
	full, inc, since := p.Comparisons(1)
	assert.Equal(t, "initial-commit", full.From)
	assert.Equal(t, "reviewed-tip", full.To)
	assert.Equal(t, full.From, inc.From)
	assert.Equal(t, "reviewed-tip", inc.To)
	assert.Empty(t, since.From)
	assert.Equal(t, "Operator subject", p.Revisions[0].Subject)
	assert.Equal(t, "fixture-output", p.Revisions[0].Handoff)
}

func TestHistoricalRangesUseOnlyPrecedingSubmittedManualAssessments(t *testing.T) {
	snapshot := testutil.ReviewableWork("alpha", "op-review", "/fixture/candidate", "task")
	w := snapshot.ActiveWorkflow()
	w.ReviewContracts = []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}}
	at := w.Phases[1].(*work.ImplementationPhase).Execution.StartedAt.Add(time.Minute)
	for _, commit := range []string{"one", "one", "three", "four", "five", "six", "seven"} {
		at = at.Add(time.Minute)
		manual := &work.ManualReviewStep{}
		switch commit {
		case "three", "five":
			manual.Decision = &work.RequestedChanges{At: at}
		case "seven": // Pending, not a submission.
		default:
			manual.Decision = &work.AbortedReview{At: at, Reason: "not submitted"}
		}
		w.Phases = append(w.Phases, &work.ReviewPhase{StartedAt: at, Steps: []work.ReviewStep{manual}, Scope: work.ReviewScope{
			Requirements: "Review", Output: work.OutputRef{Phase: 1}, Selected: &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: commit, Tree: "tree-" + commit}, RetainedRef: "refs/review/" + commit}, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "destination"},
		}})
	}
	p := ManualStepPrompt{Baseline: w.Context().Baseline.Commit}
	require.NoError(t, p.history(PipelineRunOptions{current: &snapshot, CandidateGit: subjectReader{}}))
	require.Len(t, p.Revisions, 7)
	full, inc, since := p.Comparisons(7)
	assert.Equal(t, []string{"initial-commit", "seven", "six", "seven", "five", "seven"}, []string{full.From, full.To, inc.From, inc.To, since.From, since.To})
	_, inc, since = p.Comparisons(5)
	assert.Equal(t, []string{"four", "five", "three", "five"}, []string{inc.From, inc.To, since.From, since.To})
	_, inc, since = p.Comparisons(2)
	assert.Equal(t, "one", inc.From)
	assert.Equal(t, "one", inc.To)
	assert.Empty(t, since.From)
}

type subjectReader struct {
	CandidateReader
	t        *testing.T
	wantDir  string
	subjects map[string]string
}

func (r subjectReader) CommitSubject(_ context.Context, dir, commit string) (string, error) {
	if r.wantDir != "" {
		assert.Equal(r.t, r.wantDir, dir)
	}
	if subject, ok := r.subjects[commit]; ok {
		return subject, nil
	}
	return "subject:" + commit, nil
}
