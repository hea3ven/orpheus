package implementation_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const revisionFixtureDir = "/fixture/task"

func TestRevisionCaptureReusesAnUnchangedIndexAndKeepsTheRecordedOutput(t *testing.T) {
	commit, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	identity := gitmeta.CheckoutIdentity{Commit: commit, Ref: "refs/heads/task"}
	g := &testutil.RevisionCommands{Head: identity, Refs: map[string]string{}, Trees: map[string]string{commit: tree}, Index: tree}

	req := implementation.RevisionCapture{Directory: revisionFixtureDir, Input: identity, Ref: "refs/orpheus/capture", Message: "Complete without further edits"}

	first, err := implementation.CaptureRevision(t.Context(), g, req)

	require.NoError(t, err)
	assert.Equal(t, revisions.Record{Commit: commit, Tree: tree, RetainedRef: req.Ref + "/output", Reused: true}, first)
	assert.Equal(t, map[string]string{req.Ref + "/input": commit, req.Ref + "/output": commit}, g.Refs)
	g.Head.Commit = strings.Repeat("c", 40)
	g.Dirty = true
	retry, err := implementation.CaptureRevision(t.Context(), g, req)
	require.NoError(t, err)
	assert.Equal(t, first, retry, "a retry uses retained output, not later operator work")
}

func TestRevisionCaptureDoesNotAdoptUnknownOrUnfinishedWork(t *testing.T) {
	input, operator := strings.Repeat("a", 40), strings.Repeat("c", 40)
	const ref = "refs/orpheus/capture"
	wanted := gitmeta.CheckoutIdentity{Commit: input, Ref: "refs/heads/task"}
	unowned := gitmeta.CheckoutIdentity{Commit: operator, Ref: wanted.Ref}
	unfinished := errors.New("native merge active")
	for _, tc := range []struct {
		name    string
		head    gitmeta.CheckoutIdentity
		action  string
		opError error
		want    string
	}{
		{"ordinary operator commit", unowned, "commit", nil, "reflog does not identify this effort"},
		{"different effort sharing the action prefix", unowned, "orpheus revision " + ref + "/other", nil, "reflog does not identify this effort"},
		{"same input on another branch", gitmeta.CheckoutIdentity{Commit: input, Ref: "refs/heads/other"}, "", nil, "requires HEAD attached"},
		{"unfinished operation", wanted, "", unfinished, "native merge active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs := map[string]string{ref + "/input": input}
			g := &testutil.RevisionCommands{
				Head: tc.head, Refs: maps.Clone(refs), Parents: []string{input},
				Entry: gitmeta.ReflogEntry{Commit: operator, Action: tc.action}, OperationError: tc.opError,
			}

			req := implementation.RevisionCapture{Directory: revisionFixtureDir, Input: wanted, Ref: ref, Message: "Complete task"}

			_, err := implementation.CaptureRevision(t.Context(), g, req)

			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, refs, g.Refs, "refusal must not bless the observed output")
			assert.Equal(t, tc.head, g.Head)
		})
	}
}
