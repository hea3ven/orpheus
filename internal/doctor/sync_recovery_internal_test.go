package doctor

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
)

func TestClassifySyncConflictRecoveryRejectsOwnershipMismatch(t *testing.T) {
	operation := taskstate.SyncConflictOperation{
		Branch:   "orpheus/op-1",
		Worktree: "/fixture/op-1",
		Phase:    taskstate.SyncConflictPhasePrepared,
	}
	diagnosis := classifySyncConflictRecovery(registry.Repo{}, taskstate.TaskState{}, operation, nil, externalreview.LocalGit{})
	if diagnosis.outcome != "ownership_mismatch" {
		t.Fatalf("outcome = %q, want ownership_mismatch", diagnosis.outcome)
	}
}
