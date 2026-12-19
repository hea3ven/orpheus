package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

type reviewReadIdentity struct {
	TaskID         string `json:"task_id"`
	RepositoryName string `json:"repository_name"`
}

type reviewReadAttemptRef struct {
	Workflow int `json:"workflow"`
	Attempt  int `json:"attempt"`
}

type reviewReadHistory struct {
	reviewReadIdentity
	CurrentWorkflow int                 `json:"current_workflow,omitempty"`
	Workflow        int                 `json:"workflow,omitempty"`
	Attempts        []reviewReadSummary `json:"attempts"`
}

type reviewReadSummary struct {
	reviewReadAttemptRef
	Status   taskstate.ReviewStatus `json:"status"`
	Outcome  work.ReviewOutcome     `json:"outcome,omitempty"`
	Pipeline string                 `json:"pipeline"`
}

type reviewReadAttempt struct {
	reviewReadIdentity
	reviewReadSummary
	StartedAt                           time.Time                     `json:"started_at,omitzero"`
	LastResultObservedAt                *time.Time                    `json:"last_result_observed_at,omitempty"`
	Scope                               *reviewReadScope              `json:"scope,omitempty"`
	RequiredSteps                       []reviewReadRequirement       `json:"required_steps"`
	Steps                               []reviewReadStepRef           `json:"steps"`
	PendingRequirements                 []int                         `json:"pending_requirements"`
	FollowUpRuns                        []reviewReadFollowUpRun       `json:"follow_up_runs"`
	CreatedTasks                        []taskstate.ReviewCreatedTask `json:"created_tasks,omitempty"`
	AutonomousBudgetExhausted           bool                          `json:"autonomous_budget_exhausted,omitempty"`
	AutomatedBlockerDecisionKept        bool                          `json:"automated_blocker_decision_kept,omitempty"`
	AutomatedBlockerDecisionInterrupted bool                          `json:"automated_blocker_decision_interrupted,omitempty"`
	Failure                             *reviewReadObservation        `json:"failure,omitempty"`
}

type reviewReadScope struct {
	Requirements string                `json:"requirements"`
	Baseline     reviewReadRevision    `json:"baseline"`
	Revision     reviewReadRevision    `json:"revision"`
	DeltaFrom    *reviewReadRevision   `json:"delta_from,omitempty"`
	Destination  reviewReadDestination `json:"destination"`
}

type reviewReadRevision struct {
	Commit      string `json:"commit"`
	Tree        string `json:"tree"`
	RetainedRef string `json:"retained_ref,omitempty"`
}

type reviewReadDestination struct {
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

type reviewReadRequirement struct {
	ID         int                 `json:"id"`
	Name       string              `json:"name"`
	Kind       work.ReviewStepKind `json:"kind"`
	Step       int                 `json:"step,omitempty"`
	Outcome    work.StepOutcome    `json:"outcome,omitempty"`
	SkipReason string              `json:"skip_reason,omitempty"`
}

type reviewReadStepRef struct {
	ID          int                 `json:"id"`
	Requirement int                 `json:"requirement"`
	Name        string              `json:"name"`
	Kind        string              `json:"kind"`
	Command     string              `json:"command,omitempty"`
	ExitCode    *int                `json:"exit_code,omitempty"`
	LimitRoute  work.LimitRoute     `json:"limit_route,omitempty"`
	Repairs     *int                `json:"completed_repairs,omitempty"`
	Verdict     *work.ReviewVerdict `json:"verdict,omitempty"`
	Outcome     work.StepOutcome    `json:"outcome,omitempty"`
	Superseded  bool                `json:"superseded"`
}

type reviewReadFollowUpRun struct {
	Attempt    int                 `json:"attempt"`
	Status     taskstate.RunStatus `json:"status"`
	Completion bool                `json:"completion_recorded"`
}

// reviewReadSource joins a review projection to its validated domain phase.
type reviewReadSource struct {
	attempt  taskstate.ReviewAttempt
	workflow *work.Workflow
	phase    *work.ReviewPhase
}

func selectReviewRead(identity reviewReadIdentity, state taskstate.TaskState, scope reviewShowScope) (any, error) {
	current := state.CurrentWorkflow + 1
	if scope.workflow > current {
		return nil, fmt.Errorf("workflow %d was not found for task %s", scope.workflow, identity.TaskID)
	}
	if scope.reviewAttempt == 0 {
		return readReviewHistory(identity, state, scope.workflow), nil
	}
	number := scope.workflow
	if number == 0 {
		number = current
	}
	for _, attempt := range state.Reviews {
		if attempt.Address.Workflow+1 == number && attempt.Attempt == scope.reviewAttempt {
			return newReviewReadSource(state, attempt).selectDetail(identity, state, scope)
		}
	}
	return nil, fmt.Errorf("review attempt %d was not found for task %s in workflow %d", scope.reviewAttempt, identity.TaskID, number)
}

func readReviewHistory(identity reviewReadIdentity, state taskstate.TaskState, number int) reviewReadHistory {
	history := reviewReadHistory{
		reviewReadIdentity: identity, CurrentWorkflow: state.CurrentWorkflow + 1,
		Workflow: number, Attempts: []reviewReadSummary{},
	}
	for _, attempt := range state.Reviews {
		if number == 0 || attempt.Address.Workflow+1 == number {
			history.Attempts = append(history.Attempts, newReviewReadSource(state, attempt).summary())
		}
	}
	return history
}

func newReviewReadSource(state taskstate.TaskState, attempt taskstate.ReviewAttempt) reviewReadSource {
	s := reviewReadSource{attempt: attempt}
	if state.Work != nil {
		s.workflow = &state.Work.Workflows[attempt.Address.Workflow]
		s.phase = s.workflow.Phases[attempt.Address.Phase].(*work.ReviewPhase)
	}
	return s
}

func (s reviewReadSource) summary() reviewReadSummary {
	return reviewReadSummary{reviewReadAttemptRef: s.ref(), Status: s.attempt.Status, Outcome: s.attempt.Outcome, Pipeline: s.attempt.Pipeline}
}

func (s reviewReadSource) ref() reviewReadAttemptRef {
	return reviewReadAttemptRef{Workflow: s.attempt.Address.Workflow + 1, Attempt: s.attempt.Attempt}
}

func (s reviewReadSource) selectDetail(identity reviewReadIdentity, state taskstate.TaskState, scope reviewShowScope) (any, error) {
	switch {
	case scope.stepNumber > 0:
		if scope.stepNumber > len(s.attempt.Steps) {
			return nil, fmt.Errorf("step %d was not found for review attempt %d in workflow %d (has %d recorded step(s))",
				scope.stepNumber, s.attempt.Attempt, s.ref().Workflow, len(s.attempt.Steps))
		}
		_, steps := s.steps()
		return s.stepDetail(identity, steps[scope.stepNumber-1]), nil
	default:
		return s.attemptDetail(identity, state)
	}
}

func (s reviewReadSource) attemptDetail(identity reviewReadIdentity, state taskstate.TaskState) (reviewReadAttempt, error) {
	required, steps := s.steps()
	view := reviewReadAttempt{
		reviewReadIdentity: identity, reviewReadSummary: s.summary(),
		StartedAt: s.attempt.StartedAt.UTC(), LastResultObservedAt: reviewReadTime(s.attempt.LastResultObservedAt),
		RequiredSteps: required, Steps: steps, PendingRequirements: []int{},
		FollowUpRuns:                        s.followUpRuns(state),
		CreatedTasks:                        s.attempt.CreatedTasks,
		AutonomousBudgetExhausted:           s.attempt.AutonomousBudgetExhausted,
		AutomatedBlockerDecisionKept:        s.attempt.AutomatedBlockerDecisionKept,
		AutomatedBlockerDecisionInterrupted: s.attempt.AutomatedBlockerDecisionInterrupted,
	}
	for _, requirement := range required {
		if requirement.Outcome == work.StepSkipped {
			continue
		}
		outcome := work.StepPending
		if requirement.Step != 0 {
			outcome = steps[requirement.Step-1].Outcome
		}
		if outcome == work.StepPending || outcome == work.StepInterrupted {
			view.PendingRequirements = append(view.PendingRequirements, requirement.ID)
		}
	}
	if s.phase != nil {
		scope, err := state.Work.ResolveReviewScope(s.attempt.Address)
		if err != nil {
			return reviewReadAttempt{}, err
		}
		view.Scope, view.Failure = readReviewScope(scope), readReviewFailure(s.phase)
	}
	return view, nil
}

func (s reviewReadSource) steps() ([]reviewReadRequirement, []reviewReadStepRef) {
	requirements := []reviewReadRequirement{}
	if s.phase != nil {
		for i, slot := range s.workflow.ReviewContracts[s.phase.Contract].Slots {
			requirements = append(requirements, reviewReadRequirement{ID: i + 1, Name: slot.ConfigKey, Kind: slot.Kind})
		}
	}
	if h := s.attempt.AgentHandoff; h != nil {
		for _, skipped := range h.Skipped {
			requirements[skipped.Slot].Outcome = work.StepSkipped
			requirements[skipped.Slot].SkipReason = "autonomous follow-up limit"
		}
	}
	steps := make([]reviewReadStepRef, 0, len(s.attempt.Steps))
	for i, step := range s.attempt.Steps {
		ref := reviewReadStepRef{ID: i + 1, Name: step.Name, Kind: step.Kind, Command: step.Command, ExitCode: step.ExitCode, Verdict: step.Verdict, Outcome: step.Outcome}
		if step.BudgetStop != nil {
			ref.Repairs = &step.BudgetStop.Used
		}
		if step.LimitDecision != nil {
			ref.LimitRoute = step.LimitDecision.Route
		}
		if s.phase != nil {
			ref.Requirement = step.Slot + 1
			latest := &requirements[ref.Requirement-1].Step
			if *latest > 0 {
				steps[*latest-1].Superseded = true
			}
			*latest = ref.ID
		}
		steps = append(steps, ref)
	}
	return requirements, steps
}

func readReviewScope(scope work.ResolvedReviewScope) *reviewReadScope {
	view := &reviewReadScope{
		Requirements: scope.Requirements,
		Baseline:     reviewReadRevision{Commit: scope.Baseline.Commit, Tree: scope.Baseline.Tree},
		Revision:     reviewReadRevision{Commit: scope.Revision.Commit, Tree: scope.Revision.Tree, RetainedRef: scope.Revision.RetainedRef},
		Destination:  reviewReadDestination{Remote: scope.Destination.Remote, Branch: scope.Destination.Branch, Commit: scope.Destination.Commit},
	}
	if from := scope.DeltaFrom; from != nil {
		view.DeltaFrom = &reviewReadRevision{Commit: from.Commit, Tree: from.Tree, RetainedRef: from.RetainedRef}
	}
	return view
}

func (s reviewReadSource) followUpRuns(state taskstate.TaskState) []reviewReadFollowUpRun {
	links := []reviewReadFollowUpRun{}
	for _, run := range state.Runs {
		f := run.ReviewFollowUp
		if run.Address.Workflow == s.attempt.Address.Workflow && f != nil && f.ReviewAttempt == s.attempt.Attempt {
			links = append(links, reviewReadFollowUpRun{Attempt: run.Attempt, Status: run.Status, Completion: run.Completion != nil})
		}
	}
	return links
}

func reviewReadTime(at *time.Time) *time.Time {
	if at == nil || at.IsZero() {
		return nil
	}
	utc := at.UTC()
	return &utc
}

func compactReviewText(value string) string {
	return strings.Join(strings.Fields(value), " ")
}
