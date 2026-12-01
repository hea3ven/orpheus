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
	Findings []reviewReadFindingRef `json:"findings"`
}

type reviewReadAttempt struct {
	reviewReadIdentity
	reviewReadSummary
	StartedAt                           time.Time               `json:"started_at,omitzero"`
	LastResultObservedAt                *time.Time              `json:"last_result_observed_at,omitempty"`
	Scope                               *reviewReadScope        `json:"scope,omitempty"`
	RequiredSteps                       []reviewReadRequirement `json:"required_steps"`
	Steps                               []reviewReadStepRef     `json:"steps"`
	PendingRequirements                 []int                   `json:"pending_requirements"`
	FollowUpRuns                        []reviewReadFollowUpRun `json:"follow_up_runs"`
	CreatedTasks                        []reviewReadCreatedTask `json:"created_tasks"`
	AutonomousBudgetExhausted           bool                    `json:"autonomous_budget_exhausted,omitempty"`
	AutomatedBlockerDecisionKept        bool                    `json:"automated_blocker_decision_kept,omitempty"`
	AutomatedBlockerDecisionInterrupted bool                    `json:"automated_blocker_decision_interrupted,omitempty"`
	Failure                             *reviewReadObservation  `json:"failure,omitempty"`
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
	ID   int                 `json:"id"`
	Name string              `json:"name"`
	Kind work.ReviewStepKind `json:"kind"`
	Step int                 `json:"step,omitempty"`
}

type reviewReadStepRef struct {
	ID          int              `json:"id"`
	Requirement int              `json:"requirement"`
	Name        string           `json:"name"`
	Kind        string           `json:"kind"`
	Outcome     work.StepOutcome `json:"outcome,omitempty"`
	Superseded  bool             `json:"superseded"`
}

type reviewReadFindingRef struct {
	ID     int                   `json:"id"`
	Title  string                `json:"title"`
	Type   taskstate.FindingType `json:"type"`
	Status string                `json:"status"`
}

type reviewReadCreatedTask struct {
	Finding    int        `json:"finding,omitempty"`
	Step       int        `json:"step,omitempty"`
	TaskID     string     `json:"task_id"`
	RecordedAt *time.Time `json:"recorded_at,omitempty"`
}

type reviewReadFollowUpRun struct {
	Attempt          int                 `json:"attempt"`
	Status           taskstate.RunStatus `json:"status"`
	Completion       bool                `json:"completion_recorded"`
	RequiredFindings []int               `json:"required_findings"`
	AdvisoryFindings []int               `json:"advisory_findings"`
}

// reviewReadSource joins the existing review projection to its validated domain
// phase. All scopes translate the same authoritative finding indexes to public IDs.
type reviewReadSource struct {
	attempt  taskstate.ReviewAttempt
	workflow *work.Workflow
	phase    *work.ReviewPhase
	findings []reviewReadFindingEntry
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
	s := reviewReadSource{attempt: attempt, findings: reviewReadFindingEntries(attempt)}
	if state.Work != nil {
		s.workflow = &state.Work.Workflows[attempt.Address.Workflow]
		s.phase = s.workflow.Phases[attempt.Address.Phase].(*work.ReviewPhase)
	}
	return s
}

func (s reviewReadSource) summary() reviewReadSummary {
	summary := reviewReadSummary{
		reviewReadAttemptRef: s.ref(), Status: s.attempt.Status, Outcome: s.attempt.Outcome,
		Pipeline: s.attempt.Pipeline, Findings: []reviewReadFindingRef{},
	}
	for _, entry := range s.findings {
		if entry.id > 0 {
			summary.Findings = append(summary.Findings, entry.ref())
		}
	}
	return summary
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
		return s.stepDetail(identity, state, steps[scope.stepNumber-1]), nil
	case scope.findingNumber > 0:
		for _, entry := range s.findings {
			if entry.id == scope.findingNumber {
				return s.findingDetail(identity, state, entry), nil
			}
		}
		return nil, fmt.Errorf("authoritative finding number %d is out of range for review attempt %d in workflow %d (has %d authoritative finding(s))",
			scope.findingNumber, s.attempt.Attempt, s.ref().Workflow, len(s.summary().Findings))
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
		FollowUpRuns: s.followUpRuns(state, 0), CreatedTasks: []reviewReadCreatedTask{},
		AutonomousBudgetExhausted:           s.attempt.AutonomousBudgetExhausted,
		AutomatedBlockerDecisionKept:        s.attempt.AutomatedBlockerDecisionKept,
		AutomatedBlockerDecisionInterrupted: s.attempt.AutomatedBlockerDecisionInterrupted,
	}
	for _, requirement := range required {
		if requirement.Step == 0 || steps[requirement.Step-1].Outcome == work.StepPending {
			view.PendingRequirements = append(view.PendingRequirements, requirement.ID)
		}
	}
	for _, entry := range s.findings {
		if receipt := entry.createdTask(); receipt != nil {
			view.CreatedTasks = append(view.CreatedTasks, *receipt)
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
	steps := make([]reviewReadStepRef, 0, len(s.attempt.Steps))
	for i, step := range s.attempt.Steps {
		ref := reviewReadStepRef{ID: i + 1, Name: step.Name, Kind: step.Kind}
		if s.phase != nil {
			owned := s.phase.Steps[i]
			ref.Requirement = step.Slot + 1
			ref.Outcome = work.ReviewStepOutcome(owned)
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

func (s reviewReadSource) followUpRuns(state taskstate.TaskState, findingID int) []reviewReadFollowUpRun {
	links := []reviewReadFollowUpRun{}
	for _, run := range state.Runs {
		f := run.ReviewFollowUp
		if run.Address.Workflow != s.attempt.Address.Workflow || f == nil || f.ReviewAttempt != s.attempt.Attempt {
			continue
		}
		required := reviewReadLinkedFindings(s.findings, f.FindingIndexes, findingID)
		advisory := reviewReadLinkedFindings(s.findings, f.AdvisoryFindingIndexes, findingID)
		if len(required)+len(advisory) > 0 {
			links = append(links, reviewReadFollowUpRun{
				Attempt: run.Attempt, Status: run.Status, Completion: run.Completion != nil, RequiredFindings: required, AdvisoryFindings: advisory,
			})
		}
	}
	return links
}

func reviewReadLinkedFindings(entries []reviewReadFindingEntry, indexes []int, findingID int) []int {
	linked := []int{}
	for _, index := range indexes {
		if index < 0 || index >= len(entries) {
			continue
		}
		id := entries[index].id
		if id > 0 && (findingID == 0 || findingID == id) {
			linked = append(linked, id)
		}
	}
	return linked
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
