//go:build integration

package cli_test

import (
	"context"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type disappearingConflictGit struct {
	*memorySyncGit
	beginCalls int
}

func (g *disappearingConflictGit) BeginTaskBranchConflictResolution(
	_ context.Context,
	opts gitmeta.TaskBranchSyncOptions,
) (gitmeta.TaskBranchSyncResult, error) {
	if err := g.validate(opts); err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	g.beginCalls++
	g.conflicts = nil
	g.behind = false
	return g.result(opts, gitmeta.TaskBranchSyncAlreadyCurrent), nil
}

func TestIntegrationWorkflowTaskSyncAllClearsConflictThatDisappearsAfterPreflight(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	f.syncGit.behind = true
	f.syncGit.conflicts = []string{"conflict.txt"}
	git := &disappearingConflictGit{memorySyncGit: f.syncGit}
	f.options.Dependencies.SyncGit = git
	head := f.checkout.head

	stdout, stderr := f.run("", "task", "sync", "--all")

	assert.Contains(t, stderr, "EXTERNAL REVIEW")
	assert.Contains(t, stdout, "Open/in-review PRs (1):")
	assert.Contains(t, stdout, f.taskID+" (alpha): PR "+fixturePRURL+" is still open for review")
	assert.Equal(t, 1, git.beginCalls)
	assert.Equal(t, head, f.checkout.head)
	assert.Equal(t, head, f.remoteHead())
	assert.Len(t, f.agent.launches, 1)
	assert.Zero(t, f.syncGit.commits)
	assert.Zero(t, f.syncGit.rollbacks)
	state, _ := f.loadFinalTask(f.taskID)
	assert.Nil(t, state.ActiveSyncConflict)
	for _, event := range state.Events {
		require.NotEqual(t, taskstate.EventSyncConflictFinished, event.Type)
		require.NotEqual(t, taskstate.EventSyncConflictFailed, event.Type)
	}
}
