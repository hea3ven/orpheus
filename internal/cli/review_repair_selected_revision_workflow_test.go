//go:build integration

package cli_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	implementationCommit = "output-1"
	selectedReviewCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestIntegrationWorkflowRepairCapturesOutputOnSelectedReviewRevision(t *testing.T) {
	f := reviewFixtureWithOperatorCommit(t)
	f.pipelines("standard", map[string][]map[string]any{"standard": {
		{"kind": "check", "name": "check", "command": f.check("check", checkResult{code: 7}, checkResult{})},
	}})
	f.budget(2)
	f.completingRepairs("repairer", 1, true)

	stdout, _ := f.run("k\n", "task", "run", "op-selected")

	assert.Contains(t, stdout, "Review passed for op-selected")
	state, _ := f.loadFinalTask("op-selected")
	require.Len(t, state.Runs, 2)
	require.Len(t, state.Reviews, 2)
	require.Len(t, f.git.captured, 2)
	assert.Equal(t, selectedReviewCommit, f.git.captured[1].Input.Commit)
	assert.Equal(t, implementationCommit, state.Runs[0].Completion.Commit)
	assert.Equal(t, "output-2", state.Runs[1].Completion.Commit)
	w := state.Work.ActiveWorkflow()
	fresh := w.Phases[state.Reviews[1].Address.Phase].(*work.ReviewPhase)
	require.NotNil(t, fresh.Scope.DeltaFrom)
	delta, err := w.Output(*fresh.Scope.DeltaFrom)
	require.NoError(t, err)
	assert.Equal(t, selectedReviewCommit, delta.Commit)
}

func reviewFixtureWithOperatorCommit(t *testing.T) *reviewWorkflowFixture {
	t.Helper()
	f := newReviewWorkflowFixture(t, "op-selected", "Implement original change", "Document implementation only.")
	initial, _ := f.loadFinalTask("op-selected")
	run, ok := taskstate.LatestRun(initial)
	require.True(t, ok)
	capture := implementation.Service{Paths: f.paths, Store: workstate.NewStore(f.paths), Git: f.candidate}
	output, err := capture.Capture(context.Background(), run.Address)
	require.NoError(t, err)
	require.Equal(t, implementationCommit, output.Commit)
	moveReviewFixtureHead(f, selectedReviewCommit)
	f.candidate.addedReviewCommits = []string{"0123456 Extend coverage", "bbbbbbb Update operator behavior"}
	return f
}

// Change commit identity without changing the working tree, so a content-only
// checkout check cannot detect the move.
func moveReviewFixtureHead(f *reviewWorkflowFixture, commit string) {
	f.candidate.head = commit
	f.git.heads[taskWorkflowRepoRoot] = commit
	f.git.trees[commit] = fmt.Sprintf("tree-%x", sha256.Sum256([]byte(f.candidate.contents)))
}
