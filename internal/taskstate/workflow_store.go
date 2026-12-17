package taskstate

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
)

// WithOwnership gives projections and workflow checkpoints the same task
// session for the entire mutation, including any attached-agent waits.
func (s Store) WithOwnership(ctx context.Context, repoID, taskID, operation string, mutate func(Store) error) (err error) {
	session, err := s.Workflows.Acquire(ctx, repoID, taskID, operation)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, session.Close()) }()
	owned := s
	owned.Workflows = session
	return mutate(owned)
}

// updateWorkflow coordinates a domain mutation, separately from the validated
// atomic adapter, using the same session as the projected views.
func (s Store) updateWorkflow(repoID, taskID string, update func(*work.State) (bool, error)) (TaskState, error) {
	adapter := s.Workflows
	snapshot, err := adapter.Load(repoID, taskID)
	if err != nil {
		return TaskState{}, err
	}
	changed, err := update(&snapshot)
	if err != nil {
		return TaskState{}, err
	}
	if changed {
		version, err := adapter.Save(snapshot, snapshot.Version)
		if err != nil {
			return TaskState{}, err
		}
		snapshot.Version = version
	}
	return Project(snapshot)
}

func viewReviewAt(view TaskState, ref work.AttemptRef) (ReviewAttempt, error) {
	for _, review := range view.Reviews {
		if review.Address.Workflow == ref.Workflow && review.Address.Phase == ref.Phase {
			return review, nil
		}
	}
	return ReviewAttempt{}, errors.New("review address is not present in workflow history")
}

func workUsage(usage *AgentUsage) *work.Usage {
	if usage == nil {
		return nil
	}
	return &work.Usage{InputTokens: int64(usage.InputTokens), CachedInputTokens: int64(usage.CachedInputTokens), OutputTokens: int64(usage.OutputTokens), ReasoningOutputTokens: int64(usage.ReasoningOutputTokens), TotalTokens: int64(usage.TotalTokens)}
}

func mergeObservedSession(existing *work.Session, observed *AgentSession) *work.Session {
	if observed == nil {
		return existing
	}
	session := work.Session{ID: observed.ID, LogPath: observed.LogPath}
	if existing != nil {
		if session.ID == "" {
			session.ID = existing.ID
		}
		if session.LogPath == "" {
			session.LogPath = existing.LogPath
		}
	}
	return &session
}

// ApplyObservedUsage supplements execution facts without inferring missing usage.
func ApplyObservedUsage(execution *work.AgentExecution, opts RecordRunUsageOptions, at time.Time) {
	execution.Session = mergeObservedSession(execution.Session, opts.Session)
	if opts.Timing != nil {
		execution.Timing = new(*opts.Timing)
	}
	if opts.Usage != nil {
		execution.Usage = workUsage(opts.Usage)
	}
	if opts.UsageCost != nil {
		cost := opts.UsageCost
		execution.Cost = &work.UsageCost{Kind: cost.Kind, Currency: cost.Currency, AmountMicroUSD: cost.AmountMicroUSD, Source: cost.Source, Notes: cost.Notes}
		if cost.Pricing != nil {
			pricing := work.UsagePricing(*cost.Pricing)
			execution.Cost.Pricing = &pricing
		}
		if len(cost.PricingContributors) > 0 {
			contributors := make([]work.UsagePricing, len(cost.PricingContributors))
			for i, contributor := range cost.PricingContributors {
				contributors[i] = work.UsagePricing(contributor)
			}
			execution.Cost.PricingContributors = contributors
		}
	}
	if opts.Model != "" {
		execution.ObservedModel = opts.Model
	}
	if !opts.UsageCapture.IsZero() {
		capture := opts.UsageCapture
		if capture.CapturedAt == nil {
			capture.CapturedAt = execution.UsageCapture.CapturedAt
			if capture.CapturedAt == nil && execution.UsageCapture.Status != work.UsageCaptured {
				capture.CapturedAt = &at
			}
		}
		execution.UsageCapture = work.UsageCapture{Status: work.UsageCaptureStatus(capture.Status), Reason: capture.Reason, CandidateCount: capture.CandidateCount, CapturedAt: capture.CapturedAt}
	}
}

// ObservedExecution converts actual process and telemetry observations to domain facts.
func ObservedExecution(view AgentExecution) (work.AgentExecution, error) {
	process := view.Process
	if process == nil && view.Status == RunStatusRunning {
		// This is observed attached supervision, not evidence of a successful
		// child exit. A start failure or exit still needs its own observation.
		process = &work.RunningProcess{}
	}
	if process == nil {
		return work.AgentExecution{}, errors.New("execution requires an explicit observed process result")
	}
	execution := work.AgentExecution{ObservedModel: view.ObservedModel, Profile: view.Profile, Harness: view.Harness, Model: view.Model, Thinking: view.Thinking, Interactive: view.Interactive, SessionName: view.SessionName, Command: view.Command, Args: cloneStrings(view.Args), SupervisorPID: view.SupervisorPID, ChildPID: view.ChildPID, StartedAt: view.StartedAt, Process: process}
	if execution.Profile == "" {
		execution.Profile = view.Agent
	}
	ApplyObservedUsage(&execution, RecordRunUsageOptions{Session: view.Session, Timing: view.Timing, Usage: view.Usage, UsageCost: view.UsageCost, UsageCapture: view.UsageCapture}, view.StartedAt)
	return execution, nil
}

// ReplaceExecutionUsage records a fresh measurement, including an unknown
// cost when the captured tokens cannot be priced.
func (s Store) ReplaceExecutionUsage(ref work.AttemptRef, opts RecordRunUsageOptions) error {
	snapshot, err := s.Workflows.Load(ref.RepositoryID, ref.TaskID)
	if err != nil {
		return err
	}
	execution, err := snapshot.Execution(ref)
	if err != nil {
		return err
	}
	before := *execution
	execution.Usage, execution.Cost = nil, nil
	ApplyObservedUsage(execution, opts, s.nowUTC())
	if reflect.DeepEqual(before, *execution) {
		return nil
	}
	return s.Workflows.SaveRecalculatedUsage(snapshot, ref)
}

// RecordExecutionUsage supplements the exact historical owner with actual native
// observations. Successor validation protects already known immutable evidence.
func (s Store) RecordExecutionUsage(ref work.AttemptRef, opts RecordRunUsageOptions) error {
	_, err := s.updateWorkflow(ref.RepositoryID, ref.TaskID, func(snapshot *work.State) (bool, error) {
		execution, err := snapshot.Execution(ref)
		if err != nil {
			return false, err
		}
		ApplyObservedUsage(execution, opts, s.nowUTC())
		return true, nil
	})
	return err
}
