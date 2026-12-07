package review

import (
	"context"
	"log/slog"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

func (s *Phase) logImplementationHandoff(ctx context.Context, current work.State, attempt taskstate.ReviewAttempt) {
	logger := s.opts.Runner.Logger
	if logger == nil || s.intent.Mode != AdmissionFresh || s.intent.Owner.Phase+1 != attempt.Address.Phase {
		return
	}
	if _, ok := current.ActiveWorkflow().Phases[s.intent.Owner.Phase].(*work.ImplementationPhase); ok {
		logger.LogAttrs(ctx, slog.LevelInfo, "implementation handed off to review", reviewMilestoneAttrs(attempt)...)
	}
}

func (s *Phase) logAdmissionBlocked(ctx context.Context, current work.State) {
	logger := s.opts.Runner.Logger
	if logger == nil || !logger.Enabled(ctx, slog.LevelInfo) {
		return
	}
	prior, ok, err := latestPriorReview(current)
	if err != nil || !ok {
		return
	}
	logger.LogAttrs(ctx, slog.LevelInfo, "fresh review admission blocked by kept prior findings", reviewMilestoneAttrs(prior)...)
}

// A pause is a stopping outcome, not just an outstanding input: an interactive
// review can commit and answer a pending assessment without pausing. Do not
// repeat a previously pending or completed outcome unless the review advanced.
func (s *Phase) logReviewOutcome(ctx context.Context, current work.State, owner work.AttemptRef) {
	if logger := s.opts.Runner.Logger; logger == nil || !logger.Enabled(ctx, slog.LevelError) {
		return
	}
	if latest, err := reviewAt(current, owner); err == nil {
		s.reportReviewOutcome(ctx, latest)
	}
}

func (s *Phase) reportReviewOutcome(ctx context.Context, latest taskstate.ReviewAttempt) {
	logger := s.opts.Runner.Logger
	if logger == nil {
		return
	}
	previous := s.initialReview
	if latest.Address.Equal(previous.Address) && latest.Status == previous.Status && len(latest.Steps) == len(previous.Steps) {
		return
	}
	level := slog.LevelInfo
	step := latest.Step
	var message string
	switch latest.Status {
	case taskstate.ReviewStatusWaitingForManual, taskstate.ReviewStatusWaitingForAutomatedDecision:
		message = "review paused"
	case taskstate.ReviewStatusBlocked:
		message = "review blocked"
	case taskstate.ReviewStatusPassed:
		message = "review passed"
	case taskstate.ReviewStatusAborted:
		message = "review aborted"
	case taskstate.ReviewStatusFailed:
		level = slog.LevelError
		message, step = s.reviewFailureDiagnostic(latest)
	default:
		return
	}
	attrs := append(reviewMilestoneAttrs(latest), slog.String("review_status", string(latest.Status)))
	if step != "" {
		attrs = append(attrs, slog.String("step", step))
	}
	logger.LogAttrs(ctx, level, message, attrs...)
	s.initialReview = latest
}

func (s *Phase) reviewFailureDiagnostic(latest taskstate.ReviewAttempt) (message, step string) {
	if n := len(latest.Steps); n > 0 {
		last := latest.Steps[n-1]
		if last.Execution != nil && last.Execution.Status == taskstate.RunStatusInterrupted {
			return "review stopped after reviewer interruption", last.Name
		}
	}
	// Admission can fail before the attempted step has an occurrence to project.
	if s.pipeline != nil && s.pipeline.active != nil {
		step = s.pipeline.active.step.Name
	}
	return "review stopped with a recorded failure", step
}

func reviewMilestoneAttrs(attempt taskstate.ReviewAttempt) []slog.Attr {
	return []slog.Attr{
		slog.String("component", "review"),
		slog.String("repo_id", attempt.Address.RepositoryID),
		slog.String("task_id", attempt.Address.TaskID),
		slog.Int("workflow", attempt.Address.Workflow+1),
		slog.Int("attempt", attempt.Attempt),
		slog.String("pipeline", attempt.Pipeline),
	}
}
