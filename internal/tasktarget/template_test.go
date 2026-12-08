package tasktarget_test

import (
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/testutil"
)

func TestExpectedTargetsForTaskOrRecordedBranchUsesBackendMetadataAfterLocalDefault(t *testing.T) {
	paths, err := state.NewPaths(testutil.CanonicalTempDir(t), testutil.CanonicalTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	repo := task.Repository{
		ID: "alpha", Name: "Alpha", Path: filepath.Join(testutil.CanonicalTempDir(t), "repo"), DefaultBranch: "main",
		BranchTemplate: "changed/{{task_title}}",
	}
	taskItem := task.Task{
		ID: "op-7", Title: "Original branch",
		Metadata: task.Metadata{task.MetadataBranch: "feature/Original-branch"},
	}
	targets, err := tasktarget.ExpectedTargetsForTaskOrRecordedBranch(repo, taskItem, "main", paths)
	if err != nil {
		t.Fatal(err)
	}
	if targets.RepoRootTeam.Branch != "feature/Original-branch" {
		t.Fatalf("repo-root target = %#v, want backend-recorded branch", targets.RepoRootTeam)
	}
}
