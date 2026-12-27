//go:build integration

package cli_test

import (
	"context"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type disappearingConflictGit struct {
	*memorySyncGit
	beginCalls int
}

func (g *disappearingConflictGit) Contains(ctx context.Context, dir, tip, ancestor string) (bool, error) {
	g.beginCalls++
	g.conflicts = nil
	g.behind = false
	return g.memorySyncGit.Contains(ctx, dir, tip, ancestor)
}

func TestIntegrationWorkflowTaskSyncClearsConflictThatDisappearsAfterPreflight(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	f.syncGit.behind = true
	f.syncGit.conflicts = []string{"conflict.txt"}
	git := &disappearingConflictGit{memorySyncGit: f.syncGit}
	f.options.Dependencies.SyncGit = git
	head := f.checkout.head

	stdout, stderr := f.run("", "task", "sync")

	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "◆ EXTERNAL REVIEW · resumed\n")
	assert.Contains(t, stderr, "  PR: "+fixturePRURL+"\n")
	assert.Contains(t, stderr, "  PR still open\n")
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
