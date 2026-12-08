package implementation

import (
	"path/filepath"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDispatchKeepsDirtyCheckoutGuardForIncompleteContinuationHistory(t *testing.T) {
	// The normal projection derives Git facts and the working directory together.
	// Exercise incomplete projections here, not by manufacturing invalid CLI histories.
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	for _, test := range []struct {
		name      string
		runs      []taskstate.RunAttempt
		directory string
	}{
		{name: "completed latest run", directory: "/fixture/repo", runs: []taskstate.RunAttempt{{Attempt: 1, Status: taskstate.RunStatusFailed}, {Attempt: 2, Status: taskstate.RunStatusSucceeded, Completion: &taskstate.Completion{CommitSubject: "done"}}}},
		{name: "unknown run status", directory: "/fixture/repo", runs: []taskstate.RunAttempt{{Attempt: 1, Status: "unknown"}}},
		{name: "missing work directory", runs: []taskstate.RunAttempt{{Attempt: 1, Status: taskstate.RunStatusFailed}}},
		{name: "mismatched work directory", directory: "/fixture/other", runs: []taskstate.RunAttempt{{Attempt: 1, Status: taskstate.RunStatusFailed}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := task.Repository{ID: "alpha", Path: "/fixture/repo", DefaultBranch: "main"}
			item := task.Task{ID: "op-continue", Status: task.StatusInProgress, Metadata: task.Metadata{task.MetadataBranch: "orpheus/op-continue", task.MetadataWorktree: repo.Path}}
			history := taskstate.TaskState{RepoID: repo.ID, TaskID: item.ID, Runs: test.runs, BaselineCommit: "initial-commit", GitFacts: taskstate.GitFacts{Branch: "orpheus/op-continue", Worktree: repo.Path}, WorkDirectory: taskstate.WorkDirectory{Path: test.directory}}
			service := Dispatch{Paths: paths, history: history}
			target := gitmeta.TaskWorktreeSetupResult{Branch: "orpheus/op-continue", WorktreePath: repo.Path}
			assert.False(t, service.continuingRepoRootRun(item, target, tasktarget.TargetRepoRootTeam), "this history must not authorize dirty checkout reuse")
		})
	}
}
