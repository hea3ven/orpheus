package review

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// pipelineRunOptions describes one local review pipeline execution.
type pipelineRunOptions struct {
	Effects Effects
	Context context.Context
	Runner  phaseexec.Runner
	current *work.State
	Logger  *slog.Logger

	RepoID       string
	TaskID       string
	Branch       string
	Workdir      string
	Source       task.RepositorySource
	Task         task.Task
	CandidateGit CandidateReader

	Attempt     taskstate.ReviewAttempt
	Pipeline    Pipeline
	SessionName string

	Presentation   Presentation
	Reporter       progress.Reporter
	ValidateAnswer func(context.Context, phaseexec.InputID) error

	AgentConfig     agent.Config
	AgentLauncher   agentexec.Launcher
	Environment     map[string]string
	UsageCaptureEnv map[string]string

	Execution executionRequest
}

// pipelineOutcome records the terminal status from a pipeline execution.
type pipelineOutcome struct {
	ResumeProgress, Paused bool
	Status                 taskstate.ReviewStatus
}

// ManualResult contains a finished draft, or no submission when the operator pauses.
type ManualResult struct {
	Submission *ManualSubmission
	Route      work.LimitRoute
}

// AutomatedBlockerReview carries blocking findings recorded by one automated step.
type AutomatedBlockerReview struct {
	Step     Step
	Blockers []AutomatedBlocker
}

// AutomatedBlocker identifies one persisted review finding and its
// authoritative display number.
type AutomatedBlocker struct {
	Index   int
	Number  int
	Finding taskstate.ReviewFinding
}

// AutomatedBlockerAction records the operator decision for an automated blocker.
type AutomatedBlockerAction string

const (
	AutomatedBlockerActionKeep      AutomatedBlockerAction = "keep"
	AutomatedBlockerActionDowngrade AutomatedBlockerAction = "downgrade"
	AutomatedBlockerActionWaive     AutomatedBlockerAction = "waive"
	AutomatedBlockerActionRestart   AutomatedBlockerAction = "restart"
	AutomatedBlockerActionPause     AutomatedBlockerAction = "pause"
)

// AutomatedBlockerDecision applies one operator decision to a persisted finding.
type AutomatedBlockerDecision struct {
	FindingIndex int
	Action       AutomatedBlockerAction
	Reason       string
}

type stepOutcome struct {
	status  taskstate.ReviewStatus
	stop    bool
	restart bool
}

// ErrManualInputUnavailable reports that an attached manual step could not
// continue because operator input disappeared. The review attempt should remain
// paused for task run resumption instead of being marked failed.
var ErrManualInputUnavailable = errors.New("manual review input unavailable")

// ErrInteractionRequired means the frontend cannot obtain an interactive operator
// decision. Executors must preserve pending work and propagate this error.
var ErrInteractionRequired = errors.New("operator interaction required")

// ErrAutomatedBlockerInputUnavailable reports that automated blocker
// classification could not continue because operator input disappeared. The
// decision remains pending without launching a targeted fix.
var ErrAutomatedBlockerInputUnavailable = errors.New("automated blocker decision input unavailable")

// startPipelineDiagnostics reports one admitted pipeline execution, regardless
// of which caller drives its operations.
func startPipelineDiagnostics(opts pipelineRunOptions) func(pipelineOutcome, error) {
	identity := []slog.Attr{
		slog.String("component", "review"),
		slog.String("operation", "pipeline"),
		slog.String("repo_id", opts.RepoID),
		slog.String("task_id", opts.TaskID),
		slog.Int("attempt", opts.Attempt.Attempt),
		slog.String("pipeline", opts.Pipeline.Name),
	}
	if opts.Logger != nil {
		mode := "fresh"
		if opts.Execution.Resumed() {
			mode = "resumed"
		}
		opts.Logger.LogAttrs(opts.Context, slog.LevelInfo, "using review pipeline", append(identity, slog.String("execution_mode", mode))...)
	}
	span := logging.Start(opts.Context, opts.Logger, "review pipeline", append(identity,
		slog.String("branch", opts.Branch),
		slog.String("cwd", opts.Workdir),
	)...)
	return func(outcome pipelineOutcome, err error) {
		attrs := []slog.Attr{}
		if outcome.Status != "" {
			attrs = append(attrs, slog.String("review_status", string(outcome.Status)))
		}
		span.Finish(opts.Context, reviewPipelineDiagnosticStatus(opts.Context, outcome, err), attrs...)
		if opts.Logger != nil && phaseexec.IsSaveError(err) {
			// Report the impact once; the caller returns the actionable cause.
			opts.Logger.LogAttrs(opts.Context, slog.LevelError, "review stopped with unsaved workflow state", identity...)
		}
	}
}

func pipelineInteraction(opts pipelineRunOptions, request pipelineRequest) (phaseexec.InputID, pipelineAnswer) {
	switch request := request.(type) {
	case manualAssessmentRequest:
		result, err := opts.Presentation.PromptManualStep(request.Prompt)
		return request.ID, manualAssessmentAnswer{Result: result, Err: err}
	case automatedAssessmentRequest:
		if opts.Presentation.PromptAutomatedBlockers == nil {
			return request.ID, automatedAssessmentAnswer{Unavailable: true}
		}
		decisions, err := opts.Presentation.PromptAutomatedBlockers(opts.TaskID, request.Review)
		return request.ID, automatedAssessmentAnswer{Decisions: decisions, Err: err}
	default:
		panic("unknown review pipeline request")
	}
}

func (s *pipelineExecution) contextCanceled() bool {
	return s.opts.Context != nil && s.opts.Context.Err() != nil
}

func (s *pipelineExecution) finishSaveError(current work.State, cause error) error {
	if a := s.active; a != nil && a.automated != nil {
		return a.automated.finishSaveError(current, s.contextCanceled(), cause)
	}
	return cause
}

func (s *pipelineExecution) finishEmptyStateError(cause error) {
	if a := s.active; a != nil && a.automated != nil {
		a.automated.finishFailure(work.State{}, s.contextCanceled(), cause)
	}
}

// VerifyAfterError selects the final read-only check after a failed step,
// including a failed response or presentation. A previously completed
// verification is never repeated in this invocation.
func (s *pipelineExecution) VerifyAfterError(current work.State, cause error) (phaseexec.Operation, bool) {
	a := s.active
	if a == nil {
		return phaseexec.Operation{}, false
	}
	if a.automated != nil {
		a.automated.finishFailure(current, s.contextCanceled(), cause)
	}
	if a.check == nil || a.verification != checkoutUnverified {
		return phaseexec.Operation{}, false
	}
	s.opts.current = &current
	return s.verifyOperation(), true
}

// needsCheckoutRecovery reports whether the step's checkout violation receipt
// has been committed and still awaits explicit rollback confirmation.
func (s *pipelineExecution) needsCheckoutRecovery(current work.State) bool {
	if s.active == nil || s.active.verification != checkoutVerificationFailed {
		return false
	}
	owner := s.opts.Attempt.Address
	owner.Step = nil
	_, phase, err := currentReview(&current, owner)
	return err == nil && phase.CheckoutRecovery != nil && phase.CheckoutRecovery.RestoredAt == nil
}

// ErrorOutcome maps a manual interruption to an unanswered assessment, without
// executing a check, writing a receipt or starting another attempt. A failed
// safety check is not a pause.
func (s *pipelineExecution) ErrorOutcome(current work.State, cause error) (pipelineOutcome, error) {
	if s.active == nil || s.active.verification == checkoutVerificationFailed || (s.active.step.Kind != KindManual && s.opts.Execution.kind != executionLimit) {
		return pipelineOutcome{}, cause
	}
	if errors.Is(cause, ErrInteractionRequired) {
		s.reportManualOutcome(current)
		s.reportLimitStopOutcome(cause)
		return pipelineOutcome{}, cause
	}
	if s.opts.Context.Err() == nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) && !errors.Is(cause, ErrManualInputUnavailable) {
		return pipelineOutcome{}, cause
	}
	s.opts.current = &current
	latest, err := pipelineReview(s.opts, s.opts.Attempt.Address)
	if err != nil {
		return pipelineOutcome{}, errors.Join(cause, err)
	}
	if latest.Status == taskstate.ReviewStatusFailed {
		return pipelineOutcome{}, cause
	}
	s.reportManualOutcome(current)
	s.reportLimitStopOutcome(cause)
	return pipelineOutcome{Status: latest.Status, Paused: true}, nil
}

func reviewPipelineDiagnosticStatus(ctx context.Context, outcome pipelineOutcome, err error) string {
	if err == nil {
		return logging.StatusSuccess
	}
	if ctx != nil && ctx.Err() != nil {
		return "canceled"
	}
	if outcome.Status != "" {
		return string(outcome.Status)
	}
	return logging.StatusFailure
}

func pipelineStartIndex(pipeline Pipeline, stepName string) (int, error) {
	for index, step := range pipeline.Steps {
		if step.Name == stepName {
			return index, nil
		}
	}
	return 0, fmt.Errorf(
		"review pipeline %q does not contain current step %q; restore that step in config.yaml",
		pipeline.Name,
		stepName,
	)
}

func reviewStepAttrs(opts pipelineRunOptions, step Step) []slog.Attr {
	return []slog.Attr{
		slog.String("repo_id", opts.RepoID),
		slog.String("task_id", opts.TaskID),
		slog.Int("attempt", opts.Attempt.Attempt),
		slog.String("pipeline", opts.Pipeline.Name),
		slog.String("step", step.Name),
		slog.String("kind", step.Kind),
		slog.String("cwd", opts.Workdir),
	}
}

func launchAgentReview(
	opts pipelineRunOptions,
	step Step,
	prepared agent.PreparedExecution,
	execution taskstate.AgentExecution,
	output phaseexec.ProcessOutput,
) agent.ExecutionResult {
	attrs := append(reviewCommandAttrs(opts, step),
		slog.String("agent", execution.Agent),
		slog.String("harness", execution.Harness),
	)
	span := logging.Start(opts.Context, opts.Logger, "review command", attrs...)
	attached := phaseexec.AttachedAgents{
		Launcher: opts.AgentLauncher,
		RecordPID: func(owner work.AttemptRef, pid int) error {
			// Persist the child PID synchronously before yielding task ownership.
			_, err := opts.Runner.Commit(context.Background(), ChildPIDChange(owner, pid))
			return err
		},
	}
	result := attached.Run(opts.Context, execution.Address, phaseexec.AgentRun{
		Prepared: prepared, Execution: execution, Workdir: opts.Workdir, Branch: opts.Branch,
		Stdout: output.Stdout, Stderr: output.Stderr,
		UsageEnvironment: usageCaptureEnvironment(opts), CaptureUsage: opts.Effects.CaptureUsage,
		Logger: opts.Logger, Attempt: opts.Attempt.Attempt,
	})
	span.Finish(opts.Context, agentReviewCommandStatus(opts.Context, result.Err), agentReviewCommandExitAttrs(result.Err)...)
	return result
}

func agentReviewCommandStatus(ctx context.Context, err error) string {
	if err == nil {
		return logging.StatusSuccess
	}
	if ctx != nil && ctx.Err() != nil {
		return "canceled"
	}
	if agentexec.IsStartError(err) {
		return "start_failure"
	}
	if _, ok := logging.ExitCode(err); ok {
		return "nonzero_exit"
	}
	return logging.StatusFailure
}

func agentReviewCommandExitAttrs(err error) []slog.Attr {
	if err == nil {
		return []slog.Attr{slog.Int("exit_code", 0)}
	}
	if exitCode, ok := logging.ExitCode(err); ok {
		return []slog.Attr{slog.Int("exit_code", exitCode)}
	}
	return nil
}

type reviewerExecutionRecord struct {
	committed   work.State
	terminalErr error
	usageErr    error
	usage       phaseexec.UsageReceipt
	err         error
}

func recordAgentReviewExecution(opts pipelineRunOptions, step Step, address work.AttemptRef, result agent.ExecutionResult, checkoutErr error) reviewerExecutionRecord {
	var process work.ProcessResult
	childPID := 0
	switch {
	case !result.Started:
		reason := "reviewer did not start"
		if result.Err != nil {
			reason = result.Err.Error()
		}
		process = &work.StartFailedProcess{At: time.Now().UTC(), Reason: reason}
	case result.Exit != nil:
		code := result.Exit.Code
		childPID = result.Exit.PID
		if code < 0 {
			process = &work.InterruptedProcess{At: result.Exit.At, Reason: "reviewer terminated by signal", Trigger: "reviewer_process"}
		} else {
			process = &work.ExitedProcess{At: result.Exit.At, Code: &code}
		}
	default:
		// Leave the execution unresolved/running. Missing exit observations do
		// not prove absence of a child or authorize another reviewer/capture.
		return reviewerExecutionRecord{err: errors.Join(result.Err, errors.New("reviewer exit is unresolved; inspect execution recovery before retrying"))}
	}
	observation := ProcessObservation{Address: address, Process: process, ChildPID: childPID}
	if _, exited := process.(*work.ExitedProcess); exited && checkoutErr == nil && !phaseexec.IsSaveError(result.Err) {
		observation.CheckoutVerifiedAt = new(time.Now().UTC())
	}
	if checkoutErr != nil {
		observation.ReadOnlyFailure = &work.ReadOnlyFailure{
			At:     time.Now().UTC(),
			Kind:   classifyCheckoutFailure(checkoutErr),
			Reason: checkoutErr.Error(),
		}
	}
	if result.Err != nil && result.Exit != nil && result.Exit.Code == 0 {
		observation.ExecutionFailure = &work.ReviewExecutionFailure{At: time.Now().UTC(), Reason: result.Err.Error()}
	}
	committed, terminalErr, usageErr := (phaseexec.AgentResults{Commit: opts.Runner.Commit}).ProcessThenUsage(opts.Context,
		ProcessChange(observation), UsageChange(address, result.Usage))
	rec := reviewerExecutionRecord{committed: committed}
	if terminalErr != nil {
		rec.terminalErr = fmt.Errorf("task run %s: record reviewer %q outcome: %w", opts.TaskID, step.Name, terminalErr)
	}
	if usageErr != nil {
		rec.usageErr = fmt.Errorf("task run %s: record reviewer %q usage: %w", opts.TaskID, step.Name, usageErr)
	} else {
		rec.usage = phaseexec.ConfirmedUsage(result.Started, result.Usage)
	}
	rec.err = errors.Join(rec.terminalErr, rec.usageErr)
	return rec
}

func usageCaptureEnvironment(opts pipelineRunOptions) map[string]string {
	if opts.UsageCaptureEnv != nil {
		return opts.UsageCaptureEnv
	}
	return agent.UsageCaptureEnvironment()
}

func automatedBlockersForStep(reviewAttempt taskstate.ReviewAttempt, stepName string) []AutomatedBlocker {
	blockers := make([]AutomatedBlocker, 0)
	authoritativeNumber := 0
	for index, finding := range reviewAttempt.Findings {
		if taskstate.AuditOnlyReviewFinding(reviewAttempt, finding) {
			continue
		}
		authoritativeNumber++
		if finding.Step != stepName || !taskstate.IsOpenBlockingReviewFinding(finding) {
			continue
		}
		blockers = append(blockers, AutomatedBlocker{
			Index:   index,
			Number:  authoritativeNumber,
			Finding: finding,
		})
	}
	return blockers
}

func automatedBlockerControlAction(decisions []AutomatedBlockerDecision) (AutomatedBlockerAction, bool, error) {
	var action AutomatedBlockerAction
	for _, decision := range decisions {
		if decision.Action != AutomatedBlockerActionRestart && decision.Action != AutomatedBlockerActionPause {
			continue
		}
		if action != "" && action != decision.Action {
			return "", false, errors.New("restart and pause cannot be selected together")
		}
		action = decision.Action
	}
	return action, action != "", nil
}

func runStepCommandWithOutput(
	opts pipelineRunOptions,
	step Step,
	env map[string]string,
	stdout io.Writer,
	stderr io.Writer,
) (*int, error) {
	if opts.Effects.RunCommand != nil {
		return opts.Effects.RunCommand(CommandOptions{Context: opts.Context, Step: step, Workdir: opts.Workdir, Environment: mergeEnvironment(opts.Environment, env), Stdout: stdout, Stderr: stderr})
	}
	span := logging.Start(opts.Context, opts.Logger, "review command",
		reviewCommandAttrs(opts, step)...,
	)
	process := exec.CommandContext(opts.Context, executable(opts.Environment, step.Command), step.Args...)
	process.Dir = opts.Workdir
	process.Env = mergeEnvironment(opts.Environment, env)
	process.Stdout = stdout
	process.Stderr = stderr

	err := process.Run()
	finishAttrs := reviewCommandExitAttrs(process, err)
	span.Finish(opts.Context, reviewCommandStatus(opts.Context, process, err), finishAttrs...)
	if process.ProcessState == nil {
		return nil, err
	}
	exitCode := process.ProcessState.ExitCode()
	return &exitCode, err
}

func reviewCommandAttrs(opts pipelineRunOptions, step Step) []slog.Attr {
	attrs := []slog.Attr{
		slog.String("component", "review"),
		slog.String("operation", step.Kind+"_command"),
	}
	return append(attrs, reviewStepAttrs(opts, step)...)
}

func reviewCommandStatus(ctx context.Context, process *exec.Cmd, err error) string {
	if err == nil {
		return logging.StatusSuccess
	}
	if ctx != nil && ctx.Err() != nil {
		return "canceled"
	}
	if process == nil || process.ProcessState == nil {
		return "start_failure"
	}
	if _, ok := logging.ExitCode(err); ok {
		return "nonzero_exit"
	}
	return logging.StatusFailure
}

func reviewCommandExitAttrs(process *exec.Cmd, err error) []slog.Attr {
	if process != nil && process.ProcessState != nil {
		return []slog.Attr{slog.Int("exit_code", process.ProcessState.ExitCode())}
	}
	if exitCode, ok := logging.ExitCode(err); ok {
		return []slog.Attr{slog.Int("exit_code", exitCode)}
	}
	return nil
}

func executable(environment map[string]string, name string) string {
	if filepath.IsAbs(name) || strings.ContainsRune(name, os.PathSeparator) {
		return name
	}
	pathValue := os.Getenv("PATH")
	if environment != nil {
		pathValue = environment["PATH"]
	}
	for _, directory := range filepath.SplitList(pathValue) {
		candidate := filepath.Join(directory, name)
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			absolute, absErr := filepath.Abs(candidate)
			if absErr == nil {
				return absolute
			}
		}
	}
	return filepath.Join(os.TempDir(), "orpheus-missing-executable", filepath.Base(name))
}

func environmentEntries(values map[string]string) []string {
	if values == nil {
		return nil
	}
	entries := make([]string, 0, len(values))
	for key, value := range values {
		entries = append(entries, key+"="+value)
	}
	slices.Sort(entries)
	return entries
}

func mergeEnvironment(base map[string]string, overrides map[string]string) []string {
	merged := make(map[string]string, len(base)+len(overrides))
	if base == nil {
		for _, entry := range os.Environ() {
			if key, value, ok := strings.Cut(entry, "="); ok {
				merged[key] = value
			}
		}
	} else {
		maps.Copy(merged, base)
	}
	maps.Copy(merged, overrides)
	return environmentEntries(merged)
}

func stepEnvironment(opts pipelineRunOptions, stepName string, prompt string) map[string]string {
	return map[string]string{
		"ORPHEUS_REPO_ID":        opts.RepoID,
		"ORPHEUS_TASK_ID":        opts.TaskID,
		"ORPHEUS_WORKTREE":       opts.Workdir,
		"ORPHEUS_BRANCH":         opts.Branch,
		"ORPHEUS_AGENT_PROMPT":   prompt,
		"ORPHEUS_AGENT_PURPOSE":  "review",
		"ORPHEUS_REVIEW_ATTEMPT": strconv.Itoa(opts.Attempt.Attempt),
		"ORPHEUS_REVIEW_STEP":    stepName,
	}
}

func commandLine(step Step) string {
	parts := make([]string, 0, len(step.Args)+1)
	parts = append(parts, strconv.Quote(step.Command))
	for _, arg := range step.Args {
		parts = append(parts, strconv.Quote(arg))
	}
	return strings.Join(parts, " ")
}
