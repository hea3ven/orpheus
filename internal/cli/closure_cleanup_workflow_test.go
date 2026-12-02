//go:build integration

package cli_test

import (
	"errors"
	"testing"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowClosureSucceedsWhenWorktreeRemovalFails(t *testing.T) {
	for _, flow := range []publication.IntegrationFlow{publication.IntegrationFlowPullRequest, publication.IntegrationFlowDirectMerge} {
		t.Run(string(flow), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			var taskID string
			var checkout *memoryWorktree
			var repo *memoryWorktreeRepo
			var pr *memoryHostedPR
			if flow == publication.IntegrationFlowPullRequest {
				taskID, checkout, pr = f.withDeliveredPR()
				repo = pr.repo
				pr.state = pullrequest.StateMerged
			} else {
				var direct *memoryDirectGit
				taskID, checkout, direct = f.withCapturedDirectInput()
				repo = direct.repo
				f.run("a\n", "task", "run", taskID)
			}
			f.withWorktreeCleanup(repo)
			dir := checkout.dir
			before, item := f.loadFinalTask(taskID)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Contains(t, repo.worktrees, dir)
			closes := 0
			backend := &publicationSourceFault{memoryTaskBackend: f.backend, beforeClose: func() {
				closes++
				// Introduce local changes after delivery but before cleanup.
				checkout.write("local.txt", "operator-owned changes\n")
			}}
			f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return backend, nil }

			var stdout, stderr string
			if pr != nil {
				stdout, stderr = f.run("", "task", "sync", "--all")
			} else {
				stdout, stderr = f.run("p\n", "task", "run", taskID)
			}
			assert.Contains(t, stderr, "TASK")
			assert.Contains(t, stdout, "task was closed")

			assert.Contains(t, stdout, "Worktree "+dir+" was retained")
			assert.Contains(t, stdout, "worktree contains modified or untracked files")
			assert.Contains(t, repo.worktrees, dir)
			assert.Equal(t, "operator-owned changes\n", checkout.files["local.txt"])
			saved, item := f.loadFinalTask(taskID)
			assert.Equal(t, taskmodel.StatusClosed, item.Status)
			require.NotEmpty(t, saved.Events)
			assert.Equal(t, taskstate.EventTaskClosed, saved.Events[len(saved.Events)-1].Type)
			for _, event := range saved.Events {
				assert.NotEqual(t, taskstate.EventWorktreeRemoved, event.Type)
			}
			checkout.remove("local.txt")
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
				next, err := workstate.Decode(data)
				if err != nil {
					return err
				}
				final := next.Workflows[0].LastPhase().(*work.FinalizationPhase)
				for _, observation := range final.Cleanup {
					if _, removed := observation.(*work.WorktreeRemoved); removed {
						return errors.New("cleanup receipt lost")
					}
				}
				return nil
			}))
			output, _ := f.run("", "task", "sync", "--all")
			assert.Contains(t, output, "cleanup receipt lost")
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			unrecorded, _ := f.loadFinalTask(taskID)
			assert.Equal(t, taskstate.EventTaskClosed, unrecorded.Events[len(unrecorded.Events)-1].Type)
			assert.NotContains(t, repo.worktrees, dir, "native removal survives a failed cleanup receipt")
			f.run("", "task", "sync", "--all")
			cleaned, _ := f.loadFinalTask(taskID)
			assert.Equal(t, 1, closes, "cleanup retries must not repeat source closure")
			assert.NotContains(t, repo.worktrees, dir)
			assert.Equal(t, taskstate.EventWorktreeRemoved, cleaned.Events[len(cleaned.Events)-1].Type)
			assert.Equal(t, before.Runs, cleaned.Runs)
			assert.Equal(t, before.Reviews, cleaned.Reviews)
			facts := taskstate.FinalizationFacts(saved)
			require.NotNil(t, facts.PushedAt)
			assert.Equal(t, facts, taskstate.FinalizationFacts(cleaned), "cleanup retries preserve delivery and closure facts")
			if pr != nil {
				assert.Equal(t, pullrequest.StateMerged, pr.state)
			}
		})
	}
}
