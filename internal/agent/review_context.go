package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hea3ven/orpheus/internal/experimentcatalog"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

// ReviewContext is the backend-neutral execution contract rendered for review agents.
type ReviewContext struct {
	Repository ContextRepository
	Task       ContextTask
	Review     ContextReview
}

// ContextReview describes the active review attempt and step.
type ContextReview struct {
	Address            work.AttemptRef
	Attempt            int
	Step               string
	Completion         taskstate.Completion
	OriginalCompletion *taskstate.Completion
	Incremental        *ReviewComparison
}

// ReviewComparison supplies retained commits for incremental guidance only.
type ReviewComparison struct {
	Previous string
	Current  string
	Baseline string
}

// ResolveReview validates the active Orpheus review-agent context.
func (r ActiveContextResolver) ResolveReview(ctx context.Context) (ReviewContext, error) {
	env, err := r.resolveEnvironment()
	if err != nil {
		return ReviewContext{}, err
	}
	if purpose := strings.TrimSpace(r.envValue(envAgentPurpose)); purpose != "review" {
		return ReviewContext{}, fmt.Errorf("%s must be %q for review agent context", envAgentPurpose, "review")
	}
	reviewAttempt, err := r.requiredReviewAttempt()
	if err != nil {
		return ReviewContext{}, err
	}

	repo, source, taskItem, err := r.resolveTask(ctx, env)
	if err != nil {
		return ReviewContext{}, err
	}
	snapshot, err := r.RunStore.Load(repo.ID, env.TaskID)
	if err != nil {
		return ReviewContext{}, fmt.Errorf("load review history for task %s/%s: %w", repo.ID, env.TaskID, err)
	}
	completions, taskTarget, err := r.resolveReviewCompletionRuns(snapshot, repo.ID, env.TaskID)
	if err != nil {
		return ReviewContext{}, err
	}
	candidate, err := r.resolveContextTarget(source, taskItem, env.TaskID, taskTarget)
	if err != nil {
		return ReviewContext{}, err
	}
	if err := validateEnvironmentMatchesTarget(env, candidate); err != nil {
		return ReviewContext{}, err
	}
	if _, err := r.resolveTargetCWD(candidate); err != nil {
		return ReviewContext{}, err
	}

	review, err := r.resolveRunningReview(snapshot, repo.ID, env.TaskID, reviewAttempt)
	if err != nil {
		return ReviewContext{}, err
	}
	comparison, err := incrementalReviewComparison(snapshot, review)
	if err != nil {
		return ReviewContext{}, err
	}
	return ReviewContext{
		Repository: ContextRepository{ID: repo.ID, Name: repo.Name},
		Task:       ContextTask{ID: taskItem.ID, Title: taskItem.Title},
		Review: ContextReview{
			Address:            latestReviewStep(review).Address,
			Attempt:            reviewAttempt,
			Step:               review.Step,
			Incremental:        comparison,
			Completion:         *completions.Latest.Completion,
			OriginalCompletion: originalReviewCompletion(completions),
		},
	}, nil
}

func incrementalReviewComparison(state taskstate.TaskState, review taskstate.ReviewAttempt) (*ReviewComparison, error) {
	if !experimentcatalog.IncrementalReview(state.Work.ActiveWorkflow().Experiments) {
		return nil, nil
	}
	ref, ok := taskstate.LatestCompletedAgentReview(state, review.Pipeline, review.Step)
	if !ok {
		return nil, nil
	}
	previous, err := state.Work.ResolveReviewScope(ref)
	if err != nil {
		return nil, fmt.Errorf("resolve previous reviewer scope: %w", err)
	}
	current, err := state.Work.ResolveReviewScope(review.Address)
	if err != nil {
		return nil, fmt.Errorf("resolve current reviewer scope: %w", err)
	}
	return &ReviewComparison{
		Previous: previous.Revision.Commit,
		Current:  current.Revision.Commit,
		Baseline: current.Baseline.Commit,
	}, nil
}

func originalReviewCompletion(history taskstate.CompletionRunHistory) *taskstate.Completion {
	if history.Latest.Address.Equal(history.Original.Address) {
		return nil
	}
	original := *history.Original.Completion
	return &original
}

func (r ActiveContextResolver) resolveReviewCompletionRuns(
	state taskstate.TaskState,
	repoID string,
	taskID string,
) (taskstate.CompletionRunHistory, taskstate.GitFacts, error) {
	history, historyErr := taskstate.CompletionRunsForReview(state)
	if historyErr != nil {
		return taskstate.CompletionRunHistory{}, taskstate.GitFacts{}, fmt.Errorf(
			"resolve review completion history for task %s/%s: %w",
			repoID,
			taskID,
			historyErr,
		)
	}
	target, ok := taskstate.GitFactsFor(r.Paths, state)
	if !ok {
		return taskstate.CompletionRunHistory{}, taskstate.GitFacts{}, fmt.Errorf(
			"task %s/%s has no taskstate target",
			repoID,
			taskID,
		)
	}
	return history, target, nil
}

func (r ActiveContextResolver) requiredReviewAttempt() (int, error) {
	raw, err := r.requiredEnv(envReviewAttempt)
	if err != nil {
		return 0, err
	}
	attempt, parseErr := strconv.Atoi(raw)
	if parseErr != nil || attempt <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", envReviewAttempt, raw)
	}
	return attempt, nil
}

func (r ActiveContextResolver) resolveRunningReview(state taskstate.TaskState, repoID, taskID string, attempt int) (taskstate.ReviewAttempt, error) {
	ref, err := r.ownerReference(repoID, taskID)
	if err != nil {
		return taskstate.ReviewAttempt{}, err
	}
	if state.Work == nil || ref.Step == nil || ref.BranchSync != nil {
		return taskstate.ReviewAttempt{}, fmt.Errorf("review context requires its workflow-owned step address")
	}
	if err := state.Work.CheckActiveAttempt(ref); err != nil {
		return taskstate.ReviewAttempt{}, err
	}
	review, ok := taskstate.LatestReview(state)
	if !ok {
		return taskstate.ReviewAttempt{}, fmt.Errorf("task %s/%s has no review attempts", repoID, taskID)
	}
	if review.Address.Workflow != ref.Workflow || review.Address.Phase != ref.Phase || review.Attempt != attempt {
		return taskstate.ReviewAttempt{}, fmt.Errorf(
			"latest review attempt for task %s/%s is %d, expected %d from %s",
			repoID,
			taskID,
			review.Attempt,
			attempt,
			envReviewAttempt,
		)
	}
	if review.Status != taskstate.ReviewStatusRunning {
		return taskstate.ReviewAttempt{}, fmt.Errorf(
			"review attempt %d for task %s/%s is %q, expected %q",
			attempt,
			repoID,
			taskID,
			review.Status,
			taskstate.ReviewStatusRunning,
		)
	}
	step := latestReviewStep(review)
	if step.Address.Step == nil || *step.Address.Step != *ref.Step || step.Name != strings.TrimSpace(r.envValue(envReviewStep)) || step.Kind != taskstate.ReviewStepKindAgentReview {
		return taskstate.ReviewAttempt{}, fmt.Errorf(
			"current_step.kind for review step %q on task %s/%s is %q, expected %q",
			step.Name,
			repoID,
			taskID,
			step.Kind,
			"agent_review",
		)
	}
	return review, nil
}

func latestReviewStep(review taskstate.ReviewAttempt) taskstate.ReviewStep {
	if len(review.Steps) == 0 {
		return taskstate.ReviewStep{}
	}
	return review.Steps[len(review.Steps)-1]
}
