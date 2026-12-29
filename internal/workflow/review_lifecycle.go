package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// resolvedTask carries the resolved task and repository source shared across
// controller phases without review execution or continuation state.
type resolvedTask struct {
	Source task.RepositorySource
	Task   task.Task
}

// RepoID returns the registered repository id.
func (c resolvedTask) RepoID() string { return c.Source.Repository.ID }

// TaskID returns the resolved backend task id.
func (c resolvedTask) TaskID() string { return c.Task.ID }

func (s Controller) resolveTask(ctx context.Context, taskID, operation string, requireActive bool) (resolvedTask, error) {
	resolved, err := task.ResolveTaskSource(s.Sources, strings.TrimSpace(taskID))
	if err != nil {
		return resolvedTask{}, err
	}
	backend, err := s.BackendFactory(resolved.Source)
	if err != nil {
		return resolvedTask{}, fmt.Errorf(
			"%s %s: create backend for repo %s (%s; prefix %s): %w",
			operation,
			resolved.TaskID,
			resolved.Source.Repository.ID,
			resolved.Source.Repository.Name,
			resolved.Source.Repository.TaskIDPrefix,
			err,
		)
	}
	taskItem, err := fetchTask(ctx, backend, resolved, operation, requireActive)
	if err != nil {
		return resolvedTask{}, err
	}
	return resolvedTask{
		Source: resolved.Source,
		Task:   taskItem,
	}, nil
}

// RecordReviewChildPID persists the reviewer's PID before yielding task ownership.
func (s Controller) RecordReviewChildPID(ref work.AttemptRef, pid int) error {
	return review.RecordChildPID(s.runner(ref.RepositoryID, ref.TaskID), ref, pid)
}

func (s Controller) runner(repoID, taskID string) phaseexec.Runner {
	return phaseexec.Runner{Paths: s.Paths, Store: s.WorkStore, RepositoryID: repoID, TaskID: taskID, Logger: s.Logger}
}

func fetchTask(
	ctx context.Context,
	backend task.Getter,
	resolved task.ResolvedTaskSource,
	operation string,
	requireActive bool,
) (task.Task, error) {
	taskItem, err := backend.Get(ctx, resolved.TaskID)
	if err != nil {
		if errors.Is(err, task.ErrNotFound) {
			return task.Task{}, fmt.Errorf(
				"%s %s: task was not found in repo %s (%s; prefix %s): %w",
				operation,
				resolved.TaskID,
				resolved.Source.Repository.ID,
				resolved.Source.Repository.Name,
				resolved.Source.Repository.TaskIDPrefix,
				err,
			)
		}
		return task.Task{}, fmt.Errorf(
			"%s %s: query repo %s (%s; prefix %s): %w",
			operation,
			resolved.TaskID,
			resolved.Source.Repository.ID,
			resolved.Source.Repository.Name,
			resolved.Source.Repository.TaskIDPrefix,
			err,
		)
	}
	if taskItem.ID != resolved.TaskID {
		return task.Task{}, fmt.Errorf("%s %s: task source returned a different task identity", operation, resolved.TaskID)
	}
	if requireActive && !task.IsM2TaskViewItem(taskItem) {
		return task.Task{}, fmt.Errorf(
			"%s %s: item is out of scope for M2 task views; expected an active item, got issue_type=%s status=%s",
			operation,
			resolved.TaskID,
			formatLifecycleTaskField(string(taskItem.IssueType)),
			formatLifecycleTaskField(string(taskItem.Status)),
		)
	}
	return taskItem, nil
}

func formatLifecycleTaskField(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "-"
	}
	return value
}
