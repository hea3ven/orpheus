package implementation

import (
	"context"
	"log/slog"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// Dispatch selects implementation command resolution, reservation, and attached
// execution on an already prepared checkout.
type Dispatch struct {
	Paths                state.Paths
	Logger               *slog.Logger
	Reporter             progress.Reporter
	UsageCaptureEnv      map[string]string
	InspectResumeSession agent.ResumeSessionInspector
	prepared             *agent.PreparedExecution
	owner                *work.AttemptRef
	executed             bool
	Run                  func(context.Context, ImplementationRun) ImplementationExecution
	BeforeRun            func() error
	Results              phaseexec.AgentResults
}

func (s *Dispatch) reporter() progress.Reporter {
	return progress.OrNop(s.Reporter)
}

// DispatchStartOptions describes the implementation attempt to launch in a
// prepared checkout.
type DispatchStartOptions struct {
	TaskID         string
	Source         task.RepositorySource
	Task           task.Task
	Setup          preparation.Setup
	ReviewFollowUp *taskstate.ReviewFollowUp // Targets admitted by Review before entering Implementation.
}

// DispatchStartResult reports the prepared task run.
type DispatchStartResult struct {
	Repository   task.Repository
	Task         task.Task
	Setup        preparation.Setup
	Prepared     agent.PreparedExecution
	Attempt      taskstate.RunAttempt
	ExecutionDir string
}

func (s Dispatch) startPhase(ctx context.Context, msg string, repoID string, taskID string, attrs ...slog.Attr) logging.Span {
	return logging.Start(ctx, s.Logger, msg, append(dispatchContextAttrs(repoID, taskID), attrs...)...)
}

func dispatchContextAttrs(repoID string, taskID string) []slog.Attr {
	return []slog.Attr{
		slog.String("component", "workflow"),
		slog.String("operation", "task_dispatch"),
		slog.String("repo_id", repoID),
		slog.String("task_id", taskID),
	}
}

func (s Dispatch) resolveCommandPhase(
	ctx context.Context,
	current work.State,
	opts DispatchStartOptions,
) (agent.PreparedExecution, error) {
	span := s.startPhase(ctx, "agent command resolution", opts.Source.Repository.ID, opts.TaskID)
	config, err := agent.LoadConfig(s.Paths)
	if err != nil {
		span.FinishError(ctx, err)
		return agent.PreparedExecution{}, err
	}
	preparation := agent.ImplementationPreparation{
		Paths:            s.Paths,
		RepoID:           opts.Source.Repository.ID,
		TaskID:           opts.TaskID,
		SessionName:      dispatchSessionName(opts.Task, opts.ReviewFollowUp),
		Workdir:          opts.Setup.WorktreePath,
		UsageEnvironment: s.usageCaptureEnvironment(),
	}
	if w := current.ActiveWorkflow(); w != nil {
		preparation.Profile = w.Config.Implementer
		preparation.Interactive = w.Config.Interactive
	}
	if opts.ReviewFollowUp != nil {
		history, err := taskstate.Project(current)
		if err != nil {
			span.FinishError(ctx, err)
			return agent.PreparedExecution{}, err
		}
		preparation.RepairHistory = &history
		preparation.InspectResumeSession = s.InspectResumeSession
	}
	prepared, err := agent.PrepareImplementation(config, preparation)
	if err != nil {
		span.FinishError(ctx, err)
		return agent.PreparedExecution{}, err
	}
	span.Finish(ctx, logging.StatusSuccess)
	if s.Logger != nil {
		execution := prepared.Execution()
		attrs := append(dispatchContextAttrs(opts.Source.Repository.ID, opts.TaskID),
			slog.String("profile", execution.Profile),
			slog.String("harness", execution.Harness),
			slog.String("launch_mode", dispatchLaunchMode(execution.Launch)),
		)
		if execution.Launch != nil && execution.Launch.Mode == taskstate.AgentLaunchResumed {
			attrs = append(attrs, slog.Int("source_attempt", execution.Launch.SourceRunAttempt))
		}
		s.Logger.LogAttrs(ctx, slog.LevelInfo, "selected implementation agent launch", attrs...)
	}
	return prepared, nil
}

func dispatchSessionName(taskItem task.Task, followUp *taskstate.ReviewFollowUp) string {
	if followUp != nil {
		return taskItem.FollowUpSessionName()
	}
	return taskItem.SessionName()
}

func (s Dispatch) usageCaptureEnvironment() map[string]string {
	if s.UsageCaptureEnv != nil {
		return s.UsageCaptureEnv
	}
	return agent.UsageCaptureEnvironment()
}

func dispatchLaunchMode(launch *taskstate.AgentLaunch) string {
	if launch == nil {
		return "fresh"
	}
	return string(launch.Mode)
}

func cloneReviewFollowUp(followUp *taskstate.ReviewFollowUp) *taskstate.ReviewFollowUp {
	if followUp == nil {
		return nil
	}
	return &taskstate.ReviewFollowUp{
		ReviewAttempt:          followUp.ReviewAttempt,
		FindingIndexes:         cloneInts(followUp.FindingIndexes),
		AdvisoryFindingIndexes: cloneInts(followUp.AdvisoryFindingIndexes),
	}
}

func cloneInts(values []int) []int {
	if values == nil {
		return nil
	}
	clone := make([]int, len(values))
	copy(clone, values)
	return clone
}
