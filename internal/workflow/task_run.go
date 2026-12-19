package workflow

import (
	"context"
	"errors"
	"fmt"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"strings"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

// TaskRunAction describes the work an operator can expect from task run.
// This projection never authorizes or selects execution.
type TaskRunAction string

const (
	TaskRunActionStartImplementation   TaskRunAction = "start_implementation"
	TaskRunActionTargetedRepair        TaskRunAction = "targeted_repair"
	TaskRunActionReviewFollowUp        TaskRunAction = "review_follow_up"
	TaskRunActionFinishImplementation  TaskRunAction = "finish_implementation"
	TaskRunActionStartReview           TaskRunAction = "start_review"
	TaskRunActionResumeReview          TaskRunAction = "resume_review"
	TaskRunActionRecoverReviewCheckout TaskRunAction = "recover_review_checkout"
	TaskRunActionPreparePublication    TaskRunAction = "prepare_publication"
	TaskRunActionPublish               TaskRunAction = "publish"
	TaskRunActionAwaitDecision         TaskRunAction = "await_decision"
	TaskRunActionRetryFinalization     TaskRunAction = "retry_finalization"
	TaskRunActionImplementationActive  TaskRunAction = "implementation_active"
	TaskRunActionReviewActive          TaskRunAction = "review_active"
	TaskRunActionOpenPR                TaskRunAction = "open_pr"
	TaskRunActionCompleted             TaskRunAction = "completed"
	TaskRunActionNeedsAttention        TaskRunAction = "needs_attention"
)

// TaskRunAttentionReason distinguishes workflow-owned reasons to stop.
type TaskRunAttentionReason string

const (
	TaskRunAttentionSourceConflict   TaskRunAttentionReason = "source_conflict"
	TaskRunAttentionPRClosedUnmerged TaskRunAttentionReason = "pr_closed_unmerged"
	TaskRunAttentionUnexpectedPRURL  TaskRunAttentionReason = "unexpected_pr_url"
)

// TaskRunRoute is read-only advice derived from current task state.
type TaskRunRoute struct {
	Action          TaskRunAction
	Attempt         int
	Step            string
	PRURL           string
	Advice          string
	Recovery        *phaseexec.AttachedExecutionInspection
	AttentionReason TaskRunAttentionReason `json:"-"`
	Owner           *work.AttemptRef
}

// PrepareTaskRunOptions supplies the workflow-owned state and process facts
// needed to reconcile stale attached work before selecting its route.
type PrepareTaskRunOptions struct {
	Runner  phaseexec.Runner
	Task    task.Task
	Probe   phaseexec.ProcessProbe
	Trigger string
}

// PreparedTaskRun is the reloaded task state, recovery inspection, and route
// selected after workflow reconciliation.
type PreparedTaskRun struct {
	State            taskstate.TaskState
	Inspection       phaseexec.AttachedExecutionInspection
	ReviewInspection phaseexec.AttachedExecutionInspection
	Route            TaskRunRoute
}

// PrepareTaskRun reconciles active implementation or review execution under
// task ownership, reloads state, and selects the next route.
func PrepareTaskRun(ctx context.Context, opts PrepareTaskRunOptions) (PreparedTaskRun, error) {
	prepared, err := reconcileTaskRun(ctx, opts)
	if err != nil {
		return PreparedTaskRun{}, err
	}
	route, err := SelectTaskRunRoute(opts.Task, prepared.State)
	if err != nil {
		return PreparedTaskRun{}, err
	}
	applyExecutionRecovery(&route, prepared.State, opts.Probe)
	prepared.Route = route
	return prepared, nil
}

func reconcileTaskRun(ctx context.Context, opts PrepareTaskRunOptions) (PreparedTaskRun, error) {
	load := func() (taskstate.TaskState, error) {
		current, err := opts.Runner.Load(ctx)
		if err != nil {
			return taskstate.TaskState{}, err
		}
		return taskstate.Project(current)
	}
	taskState, err := load()
	if err != nil {
		return PreparedTaskRun{}, err
	}
	var inspection phaseexec.AttachedExecutionInspection
	if active, ok := taskstate.ActiveRun(taskState); ok {
		inspection, err = implementation.ReconcileRun(ctx, opts.Runner, active.Attempt, opts.Trigger, opts.Probe)
		if err != nil {
			return PreparedTaskRun{}, err
		}
		taskState, err = load()
		if err != nil {
			return PreparedTaskRun{}, fmt.Errorf("reload reconciled local task-state: %w", err)
		}
	}
	var reviewInspection phaseexec.AttachedExecutionInspection
	if execution, ok := review.ActiveExecution(taskState); ok {
		reviewInspection, err = review.ReconcileExecution(ctx, opts.Runner, execution.Attempt, opts.Trigger, opts.Probe)
		if err != nil {
			return PreparedTaskRun{}, err
		}
		taskState, err = load()
		if err != nil {
			return PreparedTaskRun{}, fmt.Errorf("reload reconciled review state: %w", err)
		}
	}
	return PreparedTaskRun{State: taskState, Inspection: inspection, ReviewInspection: reviewInspection}, nil
}

// SelectTaskRunRoute derives legal work from the last typed occurrence.
// Unexpected source PR metadata without local workflow history surfaces as needing attention.
func SelectTaskRunRoute(item task.Task, view taskstate.TaskState) (TaskRunRoute, error) {
	if item.Status.Terminal() {
		return TaskRunRoute{}, fmt.Errorf("task %s is %s", item.ID, item.Status)
	}
	if view.Work == nil || len(view.Work.Workflows) == 0 {
		if url := unexpectedPRURL(item); url != "" {
			return TaskRunRoute{
				Action:          TaskRunActionNeedsAttention,
				AttentionReason: TaskRunAttentionUnexpectedPRURL,
				PRURL:           url,
				Advice:          unexpectedPRURLAdvice(url),
			}, nil
		}
		return TaskRunRoute{Action: TaskRunActionStartImplementation}, nil
	}
	snapshot := view.Work
	canonical, err := taskstate.Project(*snapshot)
	if err != nil {
		return TaskRunRoute{}, err
	}
	w := &snapshot.Workflows[len(snapshot.Workflows)-1]
	route, err := phaseRoute(item, canonical, w)
	if len(w.Phases) > 0 {
		owner := work.AttemptRef{RepositoryID: snapshot.RepositoryID, TaskID: snapshot.TaskID, Workflow: len(snapshot.Workflows) - 1, Phase: len(w.Phases) - 1}
		if p, ok := w.LastPhase().(*work.ReviewPhase); ok && len(p.Steps) > 0 {
			index := len(p.Steps) - 1
			owner.Step = &index
		}
		if p, ok := w.LastPhase().(*work.ExternalReviewPhase); ok && len(p.BranchSyncs) > 0 {
			index := len(p.BranchSyncs) - 1
			owner.BranchSync = &index
		}
		route.Owner = &owner
	}
	return route, err
}

func phaseRoute(item task.Task, view taskstate.TaskState, w *work.Workflow) (TaskRunRoute, error) {
	if advice := sourceWorkAdvice(item, view); advice != "" {
		return TaskRunRoute{Action: TaskRunActionNeedsAttention, AttentionReason: TaskRunAttentionSourceConflict, Advice: advice}, nil
	}
	switch p := w.LastPhase().(type) {
	case nil, *work.PreparationPhase:
		return TaskRunRoute{Action: TaskRunActionStartImplementation}, nil
	case *work.ImplementationPhase:
		run, ok := taskstate.LatestRun(view)
		if !ok {
			return TaskRunRoute{}, errors.New("implementation projection is missing its phase owner")
		}
		if _, running := p.Execution.Process.(*work.RunningProcess); running {
			return TaskRunRoute{Action: TaskRunActionImplementationActive, Attempt: run.Attempt}, nil
		}
		exit, observed := p.Execution.Process.(*work.ExitedProcess)
		if observed && exit.Code != nil && *exit.Code == 0 && p.Completion != nil {
			if p.Output == nil {
				return TaskRunRoute{Action: TaskRunActionFinishImplementation}, nil
			}
			return TaskRunRoute{Action: TaskRunActionStartReview}, nil
		}
		if p.FollowUp != nil {
			return TaskRunRoute{Action: TaskRunActionReviewFollowUp, Attempt: run.ReviewFollowUp.ReviewAttempt}, nil
		}
		if len(p.TargetFindings) > 0 {
			return TaskRunRoute{Action: TaskRunActionTargetedRepair}, nil
		}
		return TaskRunRoute{Action: TaskRunActionStartImplementation}, nil
	case *work.ReviewPhase:
		latest, ok := taskstate.LatestReview(view)
		if !ok {
			return TaskRunRoute{}, errors.New("review projection is missing its phase owner")
		}
		return reviewRunAdvice(view, latest), nil
	case *work.PublicationPhase:
		if p.NeedsPublicationRecovery() {
			return TaskRunRoute{Action: TaskRunActionAwaitDecision}, nil
		}
		return TaskRunRoute{Action: TaskRunActionPublish}, nil
	case *work.ExternalReviewPhase:
		return externalReviewRoute(w, p), nil
	case *work.FinalizationPhase:
		if p.Closure != nil {
			return TaskRunRoute{Action: TaskRunActionCompleted}, nil
		}
		return TaskRunRoute{Action: TaskRunActionRetryFinalization}, nil
	default:
		return TaskRunRoute{}, errors.New("unsupported workflow phase")
	}
}

func reviewRunAdvice(state taskstate.TaskState, latest taskstate.ReviewAttempt) TaskRunRoute {
	route := TaskRunRoute{Attempt: latest.Attempt}
	switch review.ProgressFor(state, latest, false) {
	case review.ReviewRecoverCheckout:
		route.Action = TaskRunActionRecoverReviewCheckout
		route.Advice = "Review checkout changed; run task run to choose rollback or quit without restoring. No further review or publication is authorized."
	case review.ReviewActive:
		route.Action = TaskRunActionReviewActive
	case review.ReviewHandoff:
		route.Action, route.Step = TaskRunActionResumeReview, latest.Step
		route.Advice = "Autonomous follow-up limit reached; run task run to choose how to proceed. No route approves the revision."
	case review.ReviewContinue:
		route.Action, route.Step = TaskRunActionResumeReview, latest.Step
		if len(latest.Steps) > 0 {
			step := latest.Steps[len(latest.Steps)-1]
			switch {
			case step.Kind == taskstate.ReviewStepKindCheck && (step.Outcome == work.StepPending || step.Outcome == work.StepInterrupted):
				route.Advice = "Check outcome unknown. Make sure the original command has stopped before using task run to retry the check."
			case latest.Status == taskstate.ReviewStatusWaitingForAutomatedDecision && step.Kind == taskstate.ReviewStepKindCheck && step.ExitCode != nil && *step.ExitCode != 0:
				route.Advice = "The pending decision applies only on the reviewed commit. If the task branch has a different commit, task run selects a fresh review and asks for dispositions of prior blockers instead."
			}
		}
	case review.ReviewRequestRepair:
		followUp, _ := review.RepairTargets(state, latest)
		route.Action = TaskRunActionReviewFollowUp
		if len(followUp.FindingIndexes) > 0 {
			route.Action = TaskRunActionTargetedRepair
		}
	case review.ReviewPassed:
		route.Action = TaskRunActionPreparePublication
	default:
		route.Action = TaskRunActionStartReview
	}
	return route
}

func unexpectedPRURL(item task.Task) string {
	return strings.TrimSpace(item.OrpheusMetadata().PRURL)
}

func unexpectedPRURLAdvice(url string) string {
	return fmt.Sprintf("task has %s=%s without local workflow history; inspect or clear the metadata before continuing", task.MetadataPRURL, url)
}

const prClosedUnmergedAdvice = "PR is closed without merge; use `orpheus task cancel` to retire this task"

func sourceWorkAdvice(item task.Task, view taskstate.TaskState) string {
	if item.Status != task.StatusOpen {
		return ""
	}
	run, ok := taskstate.LatestRun(view)
	if !ok {
		return ""
	}
	activity := string(run.Status)
	if run.Status == taskstate.RunStatusRunning {
		activity = "is running"
	}
	return fmt.Sprintf("task lifecycle conflicts with local run attempt %d (%s); inspect workflow state before continuing", run.Attempt, activity)
}

func externalReviewRoute(w *work.Workflow, p *work.ExternalReviewPhase) TaskRunRoute {
	if p.Outcome != nil && p.Outcome.State == work.PRClosedUnmerged {
		return TaskRunRoute{Action: TaskRunActionNeedsAttention, AttentionReason: TaskRunAttentionPRClosedUnmerged, Advice: prClosedUnmergedAdvice}
	}
	if p.Outcome != nil && p.Outcome.State == work.PRMerged {
		return TaskRunRoute{Action: TaskRunActionRetryFinalization}
	}
	publication := w.Phases[p.Publication.Phase].(*work.PublicationPhase)
	delivery := publication.Delivery.(*work.PullRequestDelivery)
	return TaskRunRoute{Action: TaskRunActionOpenPR, PRURL: delivery.PullRequest.URL}
}
