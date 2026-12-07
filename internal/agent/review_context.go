package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"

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

	step, err := r.resolveRunningReviewStep(snapshot, repo.ID, env.TaskID, reviewAttempt)
	if err != nil {
		return ReviewContext{}, err
	}
	return ReviewContext{
		Repository: ContextRepository{ID: repo.ID, Name: repo.Name},
		Task:       ContextTask{ID: taskItem.ID, Title: taskItem.Title},
		Review: ContextReview{
			Address:            step.Address,
			Attempt:            reviewAttempt,
			Step:               step.Name,
			Completion:         *completions.Latest.Completion,
			OriginalCompletion: originalReviewCompletion(completions),
		},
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

func (r ActiveContextResolver) resolveRunningReviewStep(state taskstate.TaskState, repoID, taskID string, attempt int) (taskstate.ReviewStep, error) {
	ref, err := r.ownerReference(repoID, taskID)
	if err != nil {
		return taskstate.ReviewStep{}, err
	}
	if state.Work == nil || ref.Step == nil || ref.BranchSync != nil {
		return taskstate.ReviewStep{}, fmt.Errorf("review context requires its workflow-owned step address")
	}
	if err := state.Work.CheckActiveAttempt(ref); err != nil {
		return taskstate.ReviewStep{}, err
	}
	review, ok := taskstate.LatestReview(state)
	if !ok {
		return taskstate.ReviewStep{}, fmt.Errorf("task %s/%s has no review attempts", repoID, taskID)
	}
	if review.Address.Workflow != ref.Workflow || review.Address.Phase != ref.Phase || review.Attempt != attempt {
		return taskstate.ReviewStep{}, fmt.Errorf(
			"latest review attempt for task %s/%s is %d, expected %d from %s",
			repoID,
			taskID,
			review.Attempt,
			attempt,
			envReviewAttempt,
		)
	}
	if review.Status != taskstate.ReviewStatusRunning {
		return taskstate.ReviewStep{}, fmt.Errorf(
			"review attempt %d for task %s/%s is %q, expected %q",
			attempt,
			repoID,
			taskID,
			review.Status,
			taskstate.ReviewStatusRunning,
		)
	}
	step := latestReviewStep(review)
	if step.Address.Step == nil || *step.Address.Step != *ref.Step || step.Name != strings.TrimSpace(r.envValue(envReviewStep)) || step.Kind != "agent_review" {
		return taskstate.ReviewStep{}, fmt.Errorf(
			"current_step.kind for review step %q on task %s/%s is %q, expected %q",
			step.Name,
			repoID,
			taskID,
			step.Kind,
			"agent_review",
		)
	}
	return step, nil
}

func latestReviewStep(review taskstate.ReviewAttempt) taskstate.ReviewStep {
	if len(review.Steps) == 0 {
		return taskstate.ReviewStep{}
	}
	return review.Steps[len(review.Steps)-1]
}
