//go:build integration

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/pullrequest"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
)

func TestIntegrationWorkflowPRSyncUsesVerifiedDeliveryAndOnlyRemovesDedicatedCheckout(t *testing.T) {
	for _, mode := range []string{"dedicated worktree", "repository root"} {
		t.Run(mode, func(t *testing.T) {
			var options []string
			if mode == "repository root" {
				options = []string{"--repo-root"}
			}
			f := newDeliveredSyncFixture(t, options...)
			_, item := f.loadFinalTask(f.taskID)
			observations := f.pr.statusReads
			stdout, stderr := f.run("", "status")
			assert.Empty(t, stderr)
			for _, want := range []string{"Reviewing", f.taskID, item.Title, fixturePRURL} {
				assert.Contains(t, stdout, want)
			}
			assert.NotContains(t, stdout, "needs PR")
			assert.Equal(t, observations, f.pr.statusReads, "status is read-only")

			// A verified receipt remains authoritative if the source loses the URL.
			published, item := f.loadFinalTask(f.taskID)
			delete(item.Metadata, taskmodel.MetadataPRURL)
			f.backend.tasks[item.ID] = item
			stdout, _ = f.run("", "task", "run", f.taskID)
			assert.Contains(t, stdout, fixturePRURL)
			assert.Contains(t, stdout, "is still open for review")
			afterRun, item := f.loadFinalTask(f.taskID)
			assert.Equal(t, published.Runs, afterRun.Runs)
			assert.Equal(t, published.Reviews, afterRun.Reviews)
			assert.Empty(t, item.OrpheusMetadata().PRURL)
			assert.Equal(t, observations+1, f.pr.statusReads)
			f.pr.state = pullrequest.StateMerged

			stdout, _ = f.run("", "task", "run", f.taskID)

			assert.Contains(t, stdout, "PR "+fixturePRURL+" is merged")
			assert.Contains(t, stdout, "Backend task was closed")
			state, item := f.loadFinalTask(f.taskID)
			assert.Equal(t, taskmodel.StatusClosed, item.Status)
			assert.Empty(t, item.OrpheusMetadata().PRURL)
			assert.Equal(t, observations+2, f.pr.statusReads)
			last := len(state.Events) - 1
			if mode == "repository root" {
				assert.Equal(t, taskWorkflowRepoRoot, f.checkout.dir)
				assert.Contains(t, f.pr.repo.worktrees, f.checkout.dir)
				assertMergedAudit(t, state.Events[last], fixturePRURL)
			} else {
				assert.Contains(t, stdout, "Worktree "+f.checkout.dir+" was removed")
				assert.NotContains(t, f.pr.repo.worktrees, f.checkout.dir)
				assertMergedAudit(t, state.Events[last-1], fixturePRURL)
				assert.Equal(t, taskstate.EventWorktreeRemoved, state.Events[last].Type)
				assert.Equal(t, f.checkout.dir, state.Events[last].Worktree)
			}
			stdout, stderr = f.run("", "status", "--full")
			assert.Empty(t, stderr)
			assert.Contains(t, stdout, "Done / closed")
			assert.Contains(t, stdout, f.taskID)
		})
	}
}
