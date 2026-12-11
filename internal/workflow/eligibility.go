package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/readiness"
	"github.com/hea3ven/orpheus/internal/task"
)

// EligibilityContextError reports task-source read failures encountered while
// inspecting relationship context for initial task eligibility.
type EligibilityContextError struct {
	Operation string
	TaskID    string
	Failures  []task.RepoFailure
}

func (e EligibilityContextError) Error() string {
	messages := make([]string, 0, len(e.Failures))
	for _, failure := range e.Failures {
		if failure.Err != nil {
			messages = append(messages, failure.Err.Error())
		}
	}
	if len(messages) == 0 {
		return fmt.Sprintf("%s %s: cannot verify task eligibility", e.Operation, e.TaskID)
	}
	return fmt.Sprintf("%s %s: cannot verify task eligibility: %s", e.Operation, e.TaskID, strings.Join(messages, "; "))
}

func (e EligibilityContextError) Unwrap() []error {
	errs := make([]error, 0, len(e.Failures))
	for _, failure := range e.Failures {
		if failure.Err != nil {
			errs = append(errs, failure.Err)
		}
	}
	return errs
}

func (s Controller) scanFactory() task.BackendFactory {
	if s.ScanFactory != nil {
		return s.ScanFactory
	}
	return func(source task.RepositorySource) (task.ReadBackend, error) {
		return s.BackendFactory(source)
	}
}

// validateInitialEligibility checks readiness rules before starting or
// preparing an open task. Retries and repairs after activation do not re-run it.
func (s Controller) validateInitialEligibility(ctx context.Context, base ReviewContext, operation string) error {
	item := base.Task
	if item.Status == task.StatusInProgress {
		return nil
	}
	if item.Status == task.StatusBlocked {
		return fmt.Errorf("%s %s: not eligible for dispatch: task is blocked", operation, item.ID)
	}
	if item.Status != task.StatusOpen {
		statusText := strings.TrimSpace(string(item.Status))
		if statusText == "" {
			statusText = "unknown"
		}
		return fmt.Errorf("%s %s: not eligible for dispatch: status %s is not locally actionable", operation, item.ID, statusText)
	}
	if url := unexpectedPRURL(item); url != "" {
		return fmt.Errorf("%s %s: %s", operation, item.ID, unexpectedPRURLAdvice(url))
	}

	aggregator, err := task.NewAggregatorWithLogger(s.Sources, s.scanFactory(), s.Logger, s.Paths)
	if err != nil {
		return fmt.Errorf("%s %s: initialize task aggregator: %w", operation, item.ID, err)
	}
	candidate := task.RepoTask{Repository: base.Source.Repository, Task: item}
	snapshot := aggregator.SnapshotForTaskStatus(ctx, candidate)
	if snapshot.HasFailures() {
		return EligibilityContextError{Operation: operation, TaskID: item.ID, Failures: snapshot.Failures}
	}
	if len(snapshot.Repositories) == 0 {
		return fmt.Errorf("%s %s: task missing from eligibility snapshot", operation, item.ID)
	}
	repoSnapshot := snapshot.Repositories[0]
	result := readiness.EvaluateInitialReadiness(
		repoSnapshot.Repository,
		item,
		eligibilityTaskIndex(repoSnapshot),
		eligibilityTaskFailures(item.ID, repoSnapshot.RelationshipContextFailures),
	)
	if !result.Ready() {
		return fmt.Errorf("%s %s: not eligible for dispatch: %s", operation, item.ID, result.Detail(item.ID))
	}
	return nil
}

func eligibilityTaskIndex(repoSnapshot task.RepositorySnapshot) map[string]task.Task {
	index := make(map[string]task.Task, len(repoSnapshot.RelationshipTasks)+len(repoSnapshot.Tasks))
	for _, related := range repoSnapshot.RelationshipTasks {
		if id := strings.TrimSpace(related.ID); id != "" {
			index[id] = related
		}
	}
	for _, listed := range repoSnapshot.Tasks {
		if id := strings.TrimSpace(listed.ID); id != "" {
			index[id] = listed
		}
	}
	return index
}

func eligibilityTaskFailures(taskID string, all []task.RelationshipContextFailure) []task.RelationshipContextFailure {
	target := strings.TrimSpace(taskID)
	var failures []task.RelationshipContextFailure
	for _, failure := range all {
		if strings.TrimSpace(failure.TaskID) == target {
			failures = append(failures, failure)
		}
	}
	return failures
}

// IsEligibilityContextError reports whether err contains task-source failures
// encountered during initial eligibility verification.
func IsEligibilityContextError(err error) (EligibilityContextError, bool) {
	var target EligibilityContextError
	if errors.As(err, &target) {
		return target, true
	}
	return EligibilityContextError{}, false
}

// recheckInitialParent verifies the immediate parent epic under the mutation
// lock so a concurrent epic block cannot race workflow creation.
func (s Controller) recheckInitialParent(ctx context.Context, base ReviewContext, operation string) error {
	parentID := strings.TrimSpace(base.Task.Relations.ParentID)
	if base.Task.Status != task.StatusOpen || parentID == "" {
		return nil
	}
	reader := s.Parents
	if reader == nil {
		backend, err := s.BackendFactory(base.Source)
		if err != nil {
			return err
		}
		reader = backend
	}
	parent, err := reader.Get(ctx, parentID)
	if err != nil {
		return fmt.Errorf("%s %s: cannot inspect immediate parent epic %s: %w", operation, base.TaskID(), parentID, err)
	}
	gate := readiness.EvaluateParentEpicGate(base.Task, []task.Task{parent})
	if gate.State != readiness.ParentEpicGateAllowed {
		return fmt.Errorf("%s %s: not eligible for dispatch: %s", operation, base.TaskID(), gate.Detail())
	}
	return nil
}
