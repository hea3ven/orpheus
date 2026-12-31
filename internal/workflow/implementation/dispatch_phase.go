package implementation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// Presentation supplies frontend-owned streams, output routing, and usage
// warnings for Implementation without exposing execution or persistence.
type Presentation struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	OpenOutput           func(interactive bool) phaseexec.ProcessOutput
	ReportAmbiguousUsage func(string, taskstate.RecordRunUsageOptions)
}

func (p Presentation) openOutput(interactive bool) phaseexec.ProcessOutput {
	if p.OpenOutput != nil {
		return p.OpenOutput(interactive)
	}
	return phaseexec.ProcessOutput{Stdout: p.Stdout, Stderr: p.Stderr}
}

type ExecutionFinished struct {
	Completed bool
}

// Next resolves the implementer command from persisted Workflow.Config,
// reserves the effort, and selects its attached execution.
func (s *Dispatch) Next(current work.State, runner phaseexec.Runner, opts DispatchStartOptions) (phaseexec.Selection[struct{}, ExecutionFinished], error) {
	if s.prepared == nil {
		return phaseexec.Run[struct{}, ExecutionFinished](s.resolveOperation(opts)), nil
	}
	if s.owner == nil {
		return phaseexec.Run[struct{}, ExecutionFinished](s.reserve(opts)), nil
	}
	if !s.executed {
		return phaseexec.Run[struct{}, ExecutionFinished](s.executionOperation(runner, opts)), nil
	}
	p, ok := implementationAt(&current, *s.owner)
	if !ok || s.owner.Workflow != len(current.Workflows)-1 || s.owner.Phase != len(current.Workflows[s.owner.Workflow].Phases)-1 {
		return phaseexec.Selection[struct{}, ExecutionFinished]{}, errors.New("implementation no longer owns its result")
	}
	exit, observed := p.Execution.Process.(*work.ExitedProcess)
	completed := observed && exit.Code != nil && *exit.Code == 0 && p.Completion != nil
	return phaseexec.Return[struct{}](ExecutionFinished{Completed: completed}), nil
}

func (s *Dispatch) resolveOperation(opts DispatchStartOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "resolve implementation agent", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		snapshot := *current
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			prepared, err := s.resolveCommandPhase(ctx, snapshot, opts)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			s.prepared = &prepared
			return phaseexec.Result{}
		}}, nil
	}}
}

func (s *Dispatch) reserve(opts DispatchStartOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "reserve implementation execution", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		e := s.prepared.Execution()
		changed, err := ReserveChange(Reservation{
			Agent:          e.Agent,
			Profile:        e.Profile,
			Selection:      e.AgentSelection(),
			Interactive:    e.Interactive,
			Command:        e.Command,
			Args:           e.Args,
			SessionName:    e.SessionName,
			Session:        e.Session,
			WorkDirectory:  opts.Setup.WorktreePath,
			BaselineCommit: opts.Setup.StartingCommit,
			Branch:         opts.Setup.Branch,
			Worktree:       opts.Setup.WorktreePath,
			ReviewFollowUp: cloneReviewFollowUp(opts.ReviewFollowUp),
			Launch:         e.Launch,
			SupervisorPID:  os.Getpid(),
		}, time.Now().UTC())(current)
		if err != nil {
			return phaseexec.Prepared{}, fmt.Errorf("record run start: %w", err)
		}
		ref := work.AttemptRef{RepositoryID: current.RepositoryID, TaskID: current.TaskID, Workflow: len(current.Workflows) - 1, Phase: len(current.ActiveWorkflow().Phases) - 1}
		s.owner = &ref
		return phaseexec.Prepared{Changed: changed}, nil
	}}
}

func (s *Dispatch) startResult(current work.State, opts DispatchStartOptions) (dispatchStartResult, error) {
	view, err := taskstate.Project(current)
	if err != nil {
		return dispatchStartResult{}, err
	}
	run, ok := taskstate.LatestRun(view)
	if !ok || s.owner == nil || !s.owner.Equal(run.Address) {
		return dispatchStartResult{}, errors.New("implementation no longer owns its result")
	}
	return dispatchStartResult{Setup: opts.Setup, Prepared: *s.prepared, Attempt: run, ExecutionDir: opts.Setup.WorktreePath}, nil
}

func (s *Dispatch) executionOperation(runner phaseexec.Runner, opts DispatchStartOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "execute implementation", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		p, err := currentImplementation(current, *s.owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if _, running := p.Execution.Process.(*work.RunningProcess); !running {
			return phaseexec.Prepared{}, errors.New("implementation is no longer reserved for attached execution")
		}
		start, err := s.startResult(*current, opts)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		launchFields := buildLaunchContextFields(*current, p, start)
		repoID, taskID := current.RepositoryID, current.TaskID
		startedAt := start.Attempt.Execution.StartedAt
		return phaseexec.Prepared{ReloadAfterEffect: true, Run: func(ctx context.Context) phaseexec.Result {
			if err := s.reporter().Context(launchFields...); err != nil {
				err := recordExecution(ctx, runner, start.Attempt.Address, agent.ExecutionResult{Err: err}).err
				s.executed = true
				return phaseexec.Result{Err: err}
			}
			output := s.Presentation.openOutput(start.Attempt.Execution.Interactive)
			var result agent.ExecutionResult
			var finishOnce sync.Once
			finishOutput := func(disposition phaseexec.OutputDisposition) {
				finishOnce.Do(func() {
					output.Close(disposition)
					if s.Presentation.ReportAmbiguousUsage != nil {
						s.Presentation.ReportAmbiguousUsage(start.Attempt.Execution.Harness, result.Usage)
					}
				})
			}
			defer finishOutput(phaseexec.OutputExpanded)
			result = s.launchAgent(ctx, runner, repoID, taskID, start, output)
			recorded := recordExecution(ctx, runner, start.Attempt.Address, result)
			s.executed = true
			finishOutput(executionOutputDisposition(ctx, result, recorded))
			reportExecutionResult(s.reporter(), opts.TaskID, startedAt, result, recorded)
			return phaseexec.Result{Err: recorded.err}
		}}, nil
	}}
}

func (s *Dispatch) launchAgent(
	ctx context.Context,
	runner phaseexec.Runner,
	repoID string,
	taskID string,
	start dispatchStartResult,
	output phaseexec.ProcessOutput,
) agent.ExecutionResult {
	span := logging.Start(ctx, s.Logger, "attached agent process", processAttrs(repoID, taskID, start)...)
	attached := phaseexec.AttachedAgents{
		Launcher: s.AgentLauncher,
		RecordPID: func(owner work.AttemptRef, pid int) error {
			return RecordChildPID(runner, owner, pid)
		},
	}
	env := make(map[string]string, 2)
	s.Paths.PropagateEnvironment(env)
	result := attached.Run(ctx, start.Attempt.Address, phaseexec.AgentRun{
		Prepared:         start.Prepared,
		Execution:        start.Attempt.Execution,
		Workdir:          start.ExecutionDir,
		Branch:           start.Setup.Branch,
		Environment:      env,
		Stdin:            s.Presentation.Stdin,
		Stdout:           output.Stdout,
		Stderr:           output.Stderr,
		UsageEnvironment: s.usageCaptureEnvironment(),
		CaptureUsage:     s.CaptureUsage,
		Logger:           s.Logger,
		Attempt:          start.Attempt.Attempt,
	})
	if result.Err == nil {
		span.Finish(ctx, logging.StatusSuccess, slog.String("lifecycle_outcome", "success"), slog.Int("exit_code", 0))
	} else {
		span.Finish(ctx, processStatus(ctx, result.Err), processOutcomeAttrs(ctx, result.Err)...)
	}
	return result
}

func processAttrs(repoID string, taskID string, start dispatchStartResult) []slog.Attr {
	return []slog.Attr{
		slog.String("component", "workflow"),
		slog.String("operation", "task_run_agent_process"),
		slog.String("repo_id", repoID),
		slog.String("task_id", taskID),
		slog.Int("attempt", start.Attempt.Attempt),
		slog.String("purpose", string(start.Attempt.Execution.Purpose)),
		slog.String("agent", start.Attempt.Execution.Agent),
		slog.String("profile", start.Attempt.Execution.Profile),
		slog.String("harness", start.Attempt.Execution.Harness),
		slog.Int("arg_count", len(start.Attempt.Execution.Args)),
		slog.String("execution_dir", start.ExecutionDir),
		slog.String("branch", start.Setup.Branch),
		slog.String("worktree_lifecycle", string(start.Setup.Lifecycle)),
	}
}

func processStatus(ctx context.Context, err error) string {
	if processCanceled(ctx, err) {
		return "canceled"
	}
	return logging.StatusFailure
}

func processOutcomeAttrs(ctx context.Context, err error) []slog.Attr {
	outcome := "runtime_failure"
	if processCanceled(ctx, err) {
		outcome = "canceled"
	} else if agentexec.IsStartError(err) {
		outcome = "start_failure"
	} else if _, ok := logging.ExitCode(err); ok {
		outcome = "nonzero_exit"
	}
	attrs := []slog.Attr{slog.String("lifecycle_outcome", outcome)}
	if exitCode, ok := logging.ExitCode(err); ok {
		attrs = append(attrs, slog.Int("exit_code", exitCode))
	}
	return attrs
}

func processCanceled(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil
}

type executionRecord struct {
	completionKnown bool
	completed       bool
	usage           phaseexec.UsageReceipt
	err             error
}

func executionOutputDisposition(ctx context.Context, result agent.ExecutionResult, recorded executionRecord) phaseexec.OutputDisposition {
	if ctx.Err() == nil && result.Err == nil && recorded.err == nil &&
		result.Started && result.Exit != nil && result.Exit.Code == 0 &&
		recorded.completionKnown && recorded.completed {
		return phaseexec.OutputTail
	}
	return phaseexec.OutputExpanded
}

// recordExecution preserves usage-before-process independent persistence, even
// when usage or launch reporting fails. Completion is never inferred from exit.
func recordExecution(ctx context.Context, runner phaseexec.Runner, owner work.AttemptRef, result agent.ExecutionResult) executionRecord {
	process := func(current *work.State) (bool, error) {
		var observed work.ProcessResult
		pid := 0
		switch {
		case !result.Started:
			if result.Err == nil {
				return false, errors.New("launcher supplied no observed startup or outcome")
			}
			observed = &work.StartFailedProcess{At: time.Now().UTC(), Reason: result.Err.Error()}
		case result.Exit != nil:
			code := result.Exit.Code
			pid = result.Exit.PID
			observed = &work.ExitedProcess{At: result.Exit.At, Code: &code}
		default:
			return false, errors.New("implementation exit is unresolved; inspect execution recovery before retrying")
		}
		return ProcessChange(owner, observed, pid)(current)
	}
	if !result.Started {
		_, err := runner.Commit(context.WithoutCancel(ctx), process)
		return executionRecord{err: errors.Join(result.Err, err)}
	}
	committed, usageErr, processErr := runner.CommitPair(ctx, UsageChange(owner, result.Usage), process)
	rec := executionRecord{}
	if usageErr != nil {
		usageErr = fmt.Errorf("record implementation usage: %w", usageErr)
	} else {
		rec.usage = phaseexec.ConfirmedUsage(result.Started, result.Usage)
	}
	if p, ok := implementationAt(&committed, owner); ok {
		rec.completionKnown = true
		rec.completed = p.Completion != nil
	}
	rec.err = errors.Join(result.Err, usageErr, processErr)
	return rec
}

func implementationAt(current *work.State, owner work.AttemptRef) (*work.ImplementationPhase, bool) {
	if current == nil || owner.RepositoryID != current.RepositoryID || owner.TaskID != current.TaskID ||
		owner.Workflow < 0 || owner.Workflow >= len(current.Workflows) || owner.Step != nil || owner.BranchSync != nil {
		return nil, false
	}
	w := &current.Workflows[owner.Workflow]
	if owner.Phase < 0 || owner.Phase >= len(w.Phases) {
		return nil, false
	}
	p, ok := w.Phases[owner.Phase].(*work.ImplementationPhase)
	return p, ok && p != nil
}
