package workflow

import (
	"context"
	"strings"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
)

// SyncCandidate identifies one task awaiting post-publication progression.
type SyncCandidate struct {
	Repository task.Repository
	TaskID     string
}

// SyncFailure reports a repository scan or task-state read failure during batch sync.
type SyncFailure struct {
	Repository task.Repository
	TaskID     string
	Operation  string
	Err        error
}

// DiscoverSyncCandidates scans registered repositories for tasks in ExternalReviewPhase
// (non-closed, or closed with an unsettled branch sync) or pending Finalization
// (including direct deliveries and closed-task worktree cleanup). Tasks without local
// workflow history are ignored even if task-source PR metadata is present.
func (s Controller) DiscoverSyncCandidates(ctx context.Context) ([]SyncCandidate, []SyncFailure) {
	candidates := make([]SyncCandidate, 0)
	failures := make([]SyncFailure, 0)
	for _, source := range s.Sources {
		backend, err := s.scanBackend(source)
		if err != nil {
			failures = append(failures, SyncFailure{
				Repository: source.Repository,
				Operation:  "create_scan_backend",
				Err:        err,
			})
			continue
		}

		tasks, err := backend.List(ctx)
		if err != nil {
			failures = append(failures, SyncFailure{
				Repository: source.Repository,
				Operation:  "scan_tasks",
				Err:        err,
			})
			continue
		}

		repoCandidates, repoFailures := s.syncCandidatesForTasks(source, tasks)
		candidates = append(candidates, repoCandidates...)
		failures = append(failures, repoFailures...)
	}
	return candidates, failures
}

func (s Controller) scanBackend(source task.RepositorySource) (task.Lister, error) {
	if s.ScanFactory != nil {
		return s.ScanFactory(source)
	}
	return s.BackendFactory(source)
}

func (s Controller) syncCandidatesForTasks(
	source task.RepositorySource,
	tasks []task.Task,
) ([]SyncCandidate, []SyncFailure) {
	candidates := make([]SyncCandidate, 0)
	failures := make([]SyncFailure, 0)
	for _, taskItem := range tasks {
		if !isSyncRunnableTask(taskItem) {
			continue
		}
		snapshot, err := s.RunStore.LoadForInspection(source.Repository.ID, taskItem.ID, taskItem.Status.Terminal())
		if err != nil {
			failures = append(failures, SyncFailure{
				Repository: source.Repository,
				TaskID:     taskItem.ID,
				Operation:  "load_workflow",
				Err:        err,
			})
			continue
		}
		if !snapshot.Historical && syncPending(taskItem, snapshot.Work, source.Repository.Path) {
			candidates = append(candidates, SyncCandidate{Repository: source.Repository, TaskID: taskItem.ID})
		}
	}
	return candidates, failures
}

// Discovery is advisory. Advance applies the same scope to the owned snapshot
// before it can enter preparation or any other workflow phase.
func syncPending(item task.Task, current *work.State, repoPath string) bool {
	if current == nil {
		return false
	}
	if finalization.Pending(*current, repoPath) {
		return true
	}
	_, external := current.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase)
	return external && (item.Status != task.StatusClosed || externalreview.HasActiveSync(*current))
}

func isSyncRunnableTask(taskItem task.Task) bool {
	if strings.TrimSpace(taskItem.ID) == "" {
		return false
	}
	return taskItem.IssueType != task.IssueTypeEpic && taskItem.Status != task.StatusCancelled
}
