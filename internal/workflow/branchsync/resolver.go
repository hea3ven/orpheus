package branchsync

import (
	"context"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// ConflictResolver resolves merge conflicts left in a task branch worktree.
type ConflictResolver interface {
	PrepareSyncConflictResolution(
		ctx context.Context,
		opts ConflictResolutionOptions,
	) (PreparedConflictResolution, error)
}

// ConflictResolutionExecution pairs the observed resolver result with an
// optional one-shot callback that finalizes the frontend's live output display
// and releases deferred diagnostics once conflict resolution verification
// settles.
type ConflictResolutionExecution struct {
	Result       agent.ExecutionResult
	FinishOutput func(phaseexec.OutputDisposition)
}

// PreparedConflictResolution describes a selected conflict-repair agent launch.
type PreparedConflictResolution struct {
	Execution taskstate.AgentExecution
	Execute   func(context.Context, taskstate.AgentExecution) ConflictResolutionExecution
}

// ConflictResolutionOptions describes one conflicted task branch repair.
type ConflictResolutionOptions struct {
	Address       work.AttemptRef
	Repository    task.Repository
	Task          task.Task
	Branch        string
	Worktree      string
	DefaultBranch string
	PRURL         string
	ConflictFiles []string
	// RecordChildPID persists the direct resolver PID at the launcher boundary.
	RecordChildPID func(int) error
}
