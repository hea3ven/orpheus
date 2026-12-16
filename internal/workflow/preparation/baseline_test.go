package preparation_test

import (
	"errors"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const revisionFixtureDir = "/fixture/task"

func TestRevisionBaselineCanRetainExistingCommitDuringUnfinishedOperation(t *testing.T) {
	commit, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const ref = "refs/orpheus/baseline"
	g := &testutil.RevisionCommands{
		Head: gitmeta.CheckoutIdentity{Commit: commit, Ref: "refs/heads/task"},
		Refs: map[string]string{}, Trees: map[string]string{commit: tree},
		OperationError: errors.New("native merge active"), Dirty: true,
	}

	saved, err := preparation.PrepareBaseline(t.Context(), g, revisionFixtureDir, "task", ref, nil)

	require.NoError(t, err, "retaining an existing commit must not require a settled index")
	assert.Equal(t, revisions.Record{Commit: commit, Tree: tree, RetainedRef: ref}, saved)
	assert.Equal(t, commit, g.Refs[ref])
	verified, err := preparation.PrepareBaseline(t.Context(), g, revisionFixtureDir, "task", ref, &saved)
	require.NoError(t, err)
	assert.Equal(t, saved, verified)
}
