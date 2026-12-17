// Package doctor contains local diagnostics and safe repair routines.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
)

const (
	OutcomeWouldRecover = "would_recover"
	OutcomeRecovered    = "recovered"
	OutcomeUnknown      = "unknown"
	OutcomeAmbiguous    = "ambiguous"
)

// Options describes one doctor diagnostics run.
type Options struct {
	Logger           *slog.Logger
	Effects          Effects
	Paths            state.Paths
	Registry         registry.Registry
	Sources          []task.RepositorySource
	BackendFactory   task.BackendFactory
	Fix              bool
	RecalculateUsage bool
	Env              map[string]string
	Probe            phaseexec.ProcessProbe
	CleanupGit       tasktarget.CleanupGit
}

// Result summarizes one doctor diagnostics run.
type Result struct {
	Rows               []Row
	ImplementationRows []ImplementationRunRow
	ReviewRows         []ReviewRow
	SyncConflictRows   []SyncConflictRow
	WorktreeRows       []WorktreeRow
	Summary            Summary
}

// ImplementationRunRow describes stale attached-process recovery diagnostics.
type ImplementationRunRow struct {
	RepoID  string
	TaskID  string
	Attempt int
	Outcome string
	Reason  string
}

// SyncConflictRow describes one persisted sync-conflict recovery operation.
type SyncConflictRow struct {
	RepoID  string
	TaskID  string
	Outcome string
	Reason  string
}

// WorktreeRow describes a closed-task worktree cleanup decision.
type WorktreeRow struct {
	RepoID   string
	TaskID   string
	Outcome  finalization.WorktreeCleanupOutcome
	Worktree string
	Reason   string
}

// ReviewRow describes stale reviewer recovery diagnostics.
type ReviewRow struct {
	RepoID  string
	TaskID  string
	Attempt int
	Step    string
	Outcome string
	Reason  string
}

// Summary contains operator/script-friendly diagnostic counts.
type Summary struct {
	Checked            int
	Recoverable        int
	Recovered          int
	UnresolvedUnknowns int
	Ambiguous          int
}

// Row describes one agent usage telemetry diagnostic.
type Row struct {
	RepoID         string
	TaskID         string
	Activity       string
	Attempt        int
	Step           string
	Gap            string
	Outcome        string
	Reason         string
	CandidateCount int
	SessionID      string
	LogPath        string
	Model          string
	TotalTokens    *int
	CostMicroUSD   *int64
	Candidates     []taskstate.UsageCaptureCandidate
}

type executionRef struct {
	repoID             string
	taskID             string
	activity           string
	attempt            int
	step               string
	execution          taskstate.AgentExecution
	executionDirs      []string
	executionDirGroups [][]string
	upperBoundAt       time.Time
}

// Run executes doctor diagnostics across registered repositories and local task state.
func Run(ctx context.Context, opts Options) (Result, error) {
	opts = opts.withDefaults()
	store := taskstate.NewStore(opts.Paths)
	env := opts.Env
	if env == nil {
		env = agent.UsageCaptureEnvironment()
	}

	usage := usageReader{
		environment: env, capture: opts.Effects.CaptureUsage, sameSession: opts.Effects.SameSession,
		recalculate: opts.RecalculateUsage,
	}
	var result Result
	var sources map[string]task.RepositorySource
	if opts.BackendFactory != nil {
		sources = doctorSourcesByRepoID(opts.Sources)
	}
	for _, repo := range opts.Registry.Repos {
		taskIDs, err := store.TaskIDs(repo.ID)
		if err != nil {
			return Result{}, fmt.Errorf("doctor repo %s: %w", repo.ID, err)
		}
		source, sourceOK := sources[repo.ID]
		backend, backendErr := opts.openBackend(source, sourceOK)
		for _, taskID := range taskIDs {
			diagnose := func(store taskstate.Store) error {
				taskState, err := loadDoctorTask(store, repo.ID, taskID, backend)
				if err != nil || taskState.Historical {
					return err
				}
				if opts.RecalculateUsage {
					return diagnoseTaskUsage(&result, opts.Paths, store, usage, repo, taskState, opts.Fix)
				}
				if err := diagnoseClosedTaskWorktree(ctx, &result, opts, store, source, sourceOK, backend, backendErr, taskState); err != nil {
					return fmt.Errorf("worktree cleanup: %w", err)
				}
				return diagnoseTask(ctx, &result, opts, store, usage, repo, taskState)
			}
			if opts.Fix {
				err = store.WithOwnership(ctx, repo.ID, taskID, "doctor --fix", diagnose)
			} else {
				err = diagnose(store)
			}
			if err != nil {
				return Result{}, fmt.Errorf("doctor repo %s task %s: %w", repo.ID, taskID, err)
			}
		}
	}
	return result, nil
}

func (opts Options) openBackend(source task.RepositorySource, registered bool) (task.Getter, error) {
	if !registered {
		return nil, nil
	}
	backend, err := opts.BackendFactory(source)
	if err != nil {
		return nil, err
	}
	return backend, nil
}

func loadDoctorTask(store taskstate.Store, repoID, taskID string, backend task.Getter) (taskstate.TaskState, error) {
	snapshot, err := store.LoadForInspection(repoID, taskID, false)
	if !errors.Is(err, workstate.ErrPreThreadActive) || backend == nil {
		return snapshot, err
	}
	// Direct source closure or cancellation may have no local finalization receipt.
	item, readErr := backend.Get(context.Background(), taskID)
	if readErr != nil {
		return taskstate.TaskState{}, errors.Join(err, readErr)
	}
	if !item.Status.Terminal() {
		return snapshot, err
	}
	return store.LoadForInspection(repoID, taskID, true)
}

func doctorSourcesByRepoID(sources []task.RepositorySource) map[string]task.RepositorySource {
	byID := make(map[string]task.RepositorySource, len(sources))
	for _, source := range sources {
		byID[source.Repository.ID] = source
	}
	return byID
}

func diagnoseClosedTaskWorktree(
	ctx context.Context,
	result *Result,
	opts Options,
	store taskstate.Store,
	source task.RepositorySource,
	sourceOK bool,
	backend task.Getter,
	backendErr error,
	taskState taskstate.TaskState,
) error {
	worktree := recordedWorktree(opts.Paths, taskState)
	if worktree == "" || recordedWorktreeIsRepositoryRoot(source.Repository, worktree) {
		return nil
	}
	if !sourceOK {
		return nil
	}
	if recordedDedicatedWorktreeIsAbsent(context.Background(), opts.Paths, source.Repository, taskState, opts.CleanupGit, opts.Effects.WorktreeExists) {
		return nil
	}
	taskItem, lookupReason := closedTaskWorktreeSourceTask(context.Background(), backend, backendErr, taskState.TaskID)
	if lookupReason != "" {
		result.WorktreeRows = append(result.WorktreeRows, WorktreeRow{RepoID: source.Repository.ID, TaskID: taskState.TaskID, Outcome: finalization.WorktreeCleanupUnsafe, Worktree: worktree, Reason: lookupReason})
		return nil
	}
	if !taskItem.Status.Terminal() {
		return nil
	}

	cleanupOpts := finalization.ClosedTaskWorktreeCleanupOptions{
		Paths: opts.Paths, Repository: source.Repository, Task: taskItem, TaskState: taskState, Fix: opts.Fix, Git: opts.CleanupGit, Recorder: store,
	}
	var cleanup finalization.WorktreeCleanupResult
	if opts.Fix {
		err := state.WithGlobalMutationLockLogger(ctx, opts.Paths, "doctor closed-task worktree cleanup", opts.Logger, func() error {
			confirmed, err := backend.Get(context.Background(), taskState.TaskID)
			if err != nil {
				return fmt.Errorf("confirm task source closure before cleanup: %w", err)
			}
			if !confirmed.Status.Terminal() {
				cleanup = finalization.WorktreeCleanupResult{Outcome: finalization.WorktreeCleanupNotApplicable}
				return nil
			}
			cleanupOpts.Task = confirmed
			ctx := gitmeta.ContextWithLogger(context.Background(), logging.ForTask(opts.Logger, source.Repository.ID, taskState.TaskID))
			cleanup = finalization.CleanClosedTaskWorktree(ctx, cleanupOpts)
			return nil
		})
		if err != nil {
			cleanup = finalization.WorktreeCleanupResult{Outcome: finalization.WorktreeCleanupUnsafe, Worktree: worktree, Reason: "acquire cleanup mutation lock: " + err.Error()}
		}
	} else {
		cleanup = finalization.CleanClosedTaskWorktree(context.Background(), cleanupOpts)
	}
	if cleanup.Outcome == finalization.WorktreeCleanupNotApplicable || (!opts.Fix && cleanup.Outcome == finalization.WorktreeCleanupAlreadyAbsent) {
		return nil
	}
	result.WorktreeRows = append(result.WorktreeRows, WorktreeRow{RepoID: source.Repository.ID, TaskID: taskState.TaskID, Outcome: cleanup.Outcome, Worktree: cleanup.Worktree, Reason: cleanup.Reason})
	return nil
}

func closedTaskWorktreeSourceTask(ctx context.Context, backend task.Getter, backendErr error, taskID string) (task.Task, string) {
	if backendErr != nil {
		return task.Task{}, "query task source before cleanup: " + backendErr.Error()
	}
	taskItem, err := backend.Get(ctx, taskID)
	if err != nil {
		return task.Task{}, "query task source before cleanup: " + err.Error()
	}
	return taskItem, ""
}

func recordedWorktreeIsRepositoryRoot(repo task.Repository, worktree string) bool {
	return filepath.Clean(worktree) == filepath.Clean(repo.Path)
}

func recordedDedicatedWorktreeIsAbsent(
	ctx context.Context,
	paths state.Paths,
	repo task.Repository,
	taskState taskstate.TaskState,
	gitState tasktarget.CleanupGit,
	exists func(string) bool,
) bool {
	facts, ok := taskstate.GitFactsFor(paths, taskState)
	if !ok {
		return false
	}
	targets, err := tasktarget.ExpectedTargetsForTaskOrRecordedBranch(repo, task.Task{ID: taskState.TaskID}, facts.Branch, paths)
	if err != nil {
		return false
	}
	target, err := tasktarget.ClassifyGitFacts(facts, targets)
	if err != nil || target.Kind != tasktarget.TargetWorktreeTeam {
		return false
	}
	if directory, recorded := taskstate.WorkDirectoryFor(paths, taskState); recorded && filepath.Clean(directory.Path) != target.Worktree {
		return false
	}
	if exists(target.Worktree) {
		return false
	}
	inspection := tasktarget.InspectClosedTaskWorktree(ctx, gitState, tasktarget.TaskWorktreeOptions{
		RepoID: repo.ID, RepoName: repo.Name, RepoPath: repo.Path, DefaultBranch: repo.DefaultBranch,
		TaskID: taskState.TaskID, Branch: target.Branch, Paths: paths,
	})
	return inspection.Outcome == tasktarget.ClosedTaskWorktreeAbsent
}

func recordedWorktree(paths state.Paths, taskState taskstate.TaskState) string {
	if facts, ok := taskstate.GitFactsFor(paths, taskState); ok && strings.TrimSpace(facts.Worktree) != "" {
		return facts.Worktree
	}
	if directory, ok := taskstate.WorkDirectoryFor(paths, taskState); ok {
		return directory.Path
	}
	return ""
}

func diagnoseTask(
	ctx context.Context,
	result *Result,
	opts Options,
	store taskstate.Store,
	usage usageReader,
	repo registry.Repo,
	taskState taskstate.TaskState,
) error {
	paths, fix, probe, git := opts.Paths, opts.Fix, opts.Probe, opts.Effects.SyncGit
	runner := phaseexec.Runner{Store: store.Workflows, Paths: paths, RepositoryID: repo.ID, TaskID: taskState.TaskID, Logger: opts.Logger}
	if err := diagnoseImplementationRunRecovery(ctx, result, runner, taskState, fix, probe); err != nil {
		return err
	}
	if err := diagnoseReviewRecovery(ctx, result, runner, taskState, fix, probe); err != nil {
		return err
	}
	if fix {
		if err := state.WithGlobalMutationLockLogger(ctx, paths, "doctor sync recovery", opts.Logger, func() error {
			current, err := store.Load(repo.ID, taskState.TaskID)
			if err != nil {
				return fmt.Errorf("reload task state for locked sync recovery: %w", err)
			}
			return diagnoseSyncConflictRecovery(result, runner, repo, current, fix, probe, git)
		}); err != nil {
			return err
		}
	} else if err := diagnoseSyncConflictRecovery(result, runner, repo, taskState, fix, probe, git); err != nil {
		return err
	}
	// Recovery mutates lifecycle facts. Reload before telemetry diagnostics so
	// they cannot overwrite stale running-review state or persist against an
	// execution that just became interrupted.
	var err error
	taskState, err = store.Load(repo.ID, taskState.TaskID)
	if err != nil {
		return fmt.Errorf("reload task state after recovery diagnostics: %w", err)
	}
	return diagnoseTaskUsage(result, paths, store, usage, repo, taskState, fix)
}

func diagnoseTaskUsage(
	result *Result,
	paths state.Paths,
	store taskstate.Store,
	usage usageReader,
	repo registry.Repo,
	taskState taskstate.TaskState,
	fix bool,
) error {
	executionDirs := taskExecutionDirs(paths, repo, taskState)
	if err := diagnoseImplementationExecutions(result, store, usage, repo, taskState, executionDirs, fix); err != nil {
		return err
	}
	if err := diagnoseReviewExecutions(result, store, usage, repo, taskState, executionDirs, fix); err != nil {
		return err
	}
	return diagnoseSyncConflictExecutions(result, paths, store, usage, repo, taskState, fix)
}

func diagnoseImplementationRunRecovery(
	ctx context.Context,
	result *Result,
	runner phaseexec.Runner,
	taskState taskstate.TaskState,
	fix bool,
	probe phaseexec.ProcessProbe,
) error {
	run, ok := taskstate.ActiveRun(taskState)
	if !ok {
		return nil
	}
	inspection := implementation.InspectRun(run, probe)
	if inspection.Condition == phaseexec.AttachedExecutionNotRunning {
		return nil
	}
	outcome := string(inspection.Condition)
	if fix && inspection.Condition == phaseexec.AttachedExecutionRecoverable {
		reconciled, err := implementation.ReconcileRun(ctx, runner, run.Attempt, "doctor_fix", probe)
		switch {
		case err != nil:
			outcome = "interruption_failed"
			inspection.Reason = "interruption_record_failed: " + err.Error()
		case reconciled.Condition == phaseexec.AttachedExecutionRecoverable:
			outcome = "interrupted"
		default:
			outcome = string(reconciled.Condition)
			inspection.Reason = "diagnosed_attempt_no_longer_active"
		}
	}
	result.ImplementationRows = append(result.ImplementationRows, ImplementationRunRow{
		RepoID: runner.RepositoryID, TaskID: taskState.TaskID, Attempt: run.Attempt, Outcome: outcome, Reason: inspection.Reason,
	})
	return nil
}

func diagnoseReviewRecovery(
	ctx context.Context,
	result *Result,
	runner phaseexec.Runner,
	taskState taskstate.TaskState,
	fix bool,
	probe phaseexec.ProcessProbe,
) error {
	execution, ok := review.ActiveExecution(taskState)
	if !ok {
		return nil
	}
	inspection := phaseexec.InspectAttachedExecution(execution.Execution, probe)
	outcome := string(inspection.Condition)
	if fix && inspection.Condition == phaseexec.AttachedExecutionRecoverable {
		reconciled, err := review.ReconcileExecution(ctx, runner, execution.Attempt, "doctor_fix", probe)
		switch {
		case err != nil:
			outcome = "interruption_failed"
			inspection.Reason = "interruption_record_failed: " + err.Error()
		case reconciled.Condition == phaseexec.AttachedExecutionRecoverable:
			outcome = "interrupted"
		default:
			outcome = string(reconciled.Condition)
			inspection.Reason = "diagnosed_attempt_no_longer_active"
		}
	}
	result.ReviewRows = append(result.ReviewRows, ReviewRow{
		RepoID: runner.RepositoryID, TaskID: taskState.TaskID, Attempt: execution.Attempt, Step: execution.StepName, Outcome: outcome, Reason: inspection.Reason,
	})
	return nil
}

type syncConflictRecoveryDiagnosis struct {
	outcome    string
	reason     string
	remoteHead string
	syncOpts   branchsync.TaskBranchSyncOptions
	checkpoint branchsync.TaskBranchConflictCheckpoint
}

func diagnoseSyncConflictRecovery(
	result *Result,
	runner phaseexec.Runner,
	repo registry.Repo,
	taskState taskstate.TaskState,
	fix bool,
	probe phaseexec.ProcessProbe,
	git branchsync.RecoveryGit,
) error {
	operation := taskState.ActiveSyncConflict
	if operation == nil {
		return nil
	}
	diagnosis := classifySyncConflictRecovery(repo, taskState, *operation, probe, git)
	if fix {
		diagnosis = repairSyncConflictRecovery(runner, *operation, diagnosis, git)
	}
	result.SyncConflictRows = append(result.SyncConflictRows, SyncConflictRow{
		RepoID: repo.ID, TaskID: taskState.TaskID, Outcome: diagnosis.outcome, Reason: diagnosis.reason,
	})
	return nil
}

func classifySyncConflictRecovery(
	repo registry.Repo,
	taskState taskstate.TaskState,
	operation taskstate.SyncConflictOperation,
	probe phaseexec.ProcessProbe,
	git branchsync.RecoveryGit,
) syncConflictRecoveryDiagnosis {
	if !syncConflictOwnershipMatches(taskState, operation) {
		return syncConflictRecoveryDiagnosis{outcome: "ownership_mismatch", reason: "current persisted task ownership does not match the recovery operation"}
	}

	inspection := syncConflictExecutionInspection(operation.Execution, probe)
	if inspection.Condition == phaseexec.AttachedExecutionLive {
		return syncConflictRecoveryDiagnosis{outcome: "live", reason: inspection.Reason}
	}
	if inspection.Condition == phaseexec.AttachedExecutionUnverifiable {
		return syncConflictRecoveryDiagnosis{outcome: "unverifiable", reason: inspection.Reason}
	}
	return classifyRecoverableSyncConflict(repo, operation, inspection, git)
}

func syncConflictOwnershipMatches(taskState taskstate.TaskState, operation taskstate.SyncConflictOperation) bool {
	return strings.TrimSpace(taskState.GitFacts.Branch) != "" &&
		strings.TrimSpace(taskState.GitFacts.Worktree) != "" &&
		taskState.GitFacts.Branch == operation.Branch &&
		taskState.GitFacts.Worktree == operation.Worktree &&
		taskState.WorkDirectory.Path == operation.Worktree
}

func classifyRecoverableSyncConflict(
	repo registry.Repo,
	operation taskstate.SyncConflictOperation,
	inspection phaseexec.AttachedExecutionInspection,
	git branchsync.RecoveryGit,
) syncConflictRecoveryDiagnosis {
	syncOpts := branchsync.TaskBranchSyncOptions{
		RepoPath: repo.Path, DefaultBranch: operation.DefaultBranch, Branch: operation.Branch, Worktree: operation.Worktree,
	}
	remoteHead, err := branchsync.InspectRemoteTaskBranchHead(context.Background(), git, syncOpts)
	if err != nil {
		return syncConflictRecoveryDiagnosis{outcome: "unverifiable", reason: "remote inspection failed: " + err.Error()}
	}
	diagnosis := syncConflictRecoveryDiagnosis{
		remoteHead: remoteHead,
		syncOpts:   syncOpts,
		checkpoint: branchsync.TaskBranchConflictCheckpoint{
			LocalHead:   operation.Checkpoint.LocalHead,
			RemoteHead:  operation.Checkpoint.RemoteHead,
			MergeSource: operation.Checkpoint.MergeSource,
		},
	}
	if operation.LocalHead != "" && remoteHead == operation.LocalHead {
		diagnosis.outcome = "pushed"
		diagnosis.reason = "remote task branch matches the recorded local completion"
		return diagnosis
	}
	if remoteHead != operation.Checkpoint.RemoteHead {
		diagnosis.outcome = "remote_ambiguous"
		diagnosis.reason = "remote task branch changed from the recorded checkpoint"
		return diagnosis
	}
	if err := branchsync.InspectTaskBranchConflictRollbackEligibility(context.Background(), git, syncOpts, diagnosis.checkpoint, operation.LocalHead); err != nil {
		diagnosis.outcome, diagnosis.reason = "locally_incompatible", err.Error()
		return diagnosis
	}
	diagnosis.outcome, diagnosis.reason = "rollbackable", inspection.Reason
	return diagnosis
}

func repairSyncConflictRecovery(
	runner phaseexec.Runner,
	operation taskstate.SyncConflictOperation,
	diagnosis syncConflictRecoveryDiagnosis,
	git branchsync.RecoveryGit,
) syncConflictRecoveryDiagnosis {
	switch diagnosis.outcome {
	case "pushed":
		return finishPushedSyncConflictRecovery(runner, operation, diagnosis)
	case "rollbackable":
		return rollbackSyncConflictRecovery(runner, operation, diagnosis, git)
	default:
		return diagnosis
	}
}

func finishPushedSyncConflictRecovery(
	runner phaseexec.Runner,
	operation taskstate.SyncConflictOperation,
	diagnosis syncConflictRecoveryDiagnosis,
) syncConflictRecoveryDiagnosis {
	_, err := runner.CommitHeld(context.Background(), externalreview.PushChange(operation.Address, diagnosis.remoteHead))
	if err != nil {
		diagnosis.outcome, diagnosis.reason = "state_transition_failed", err.Error()
	}

	return diagnosis
}

func rollbackSyncConflictRecovery(
	runner phaseexec.Runner,
	operation taskstate.SyncConflictOperation,
	diagnosis syncConflictRecoveryDiagnosis,
	git branchsync.RecoveryGit,
) syncConflictRecoveryDiagnosis {
	if err := branchsync.InspectTaskBranchConflictRollbackEligibility(context.Background(), git, diagnosis.syncOpts, diagnosis.checkpoint, operation.LocalHead); err != nil {
		diagnosis.outcome, diagnosis.reason = "locally_incompatible", err.Error()
		return diagnosis
	}
	ctx := gitmeta.ContextWithLogger(context.Background(), logging.ForTask(runner.Logger, runner.RepositoryID, runner.TaskID))
	if err := branchsync.RollbackTaskBranchConflictResolution(ctx, git, diagnosis.syncOpts, diagnosis.checkpoint); err != nil {
		diagnosis.outcome, diagnosis.reason = "rollback_failed", err.Error()
		return diagnosis
	}
	if _, err := runner.CommitHeld(context.Background(), externalreview.RollbackChange(operation.Address, diagnosis.reason)); err != nil {
		diagnosis.outcome, diagnosis.reason = "rollback_failed", "rollback succeeded but state recording failed"
		return diagnosis
	}
	diagnosis.outcome = "rolled_back"
	return diagnosis
}

func syncConflictExecutionInspection(execution *taskstate.AgentExecution, probe phaseexec.ProcessProbe) phaseexec.AttachedExecutionInspection {
	if execution == nil {
		return phaseexec.AttachedExecutionInspection{Condition: phaseexec.AttachedExecutionRecoverable, Reason: "resolver_not_started"}
	}
	if execution.Status != taskstate.RunStatusRunning {
		return phaseexec.AttachedExecutionInspection{Condition: phaseexec.AttachedExecutionRecoverable, Reason: "resolver_process_outcome_observed"}
	}
	return phaseexec.InspectAttachedExecution(*execution, probe)
}

func diagnoseImplementationExecutions(
	result *Result,
	store taskstate.Store,
	usage usageReader,
	repo registry.Repo,
	taskState taskstate.TaskState,
	executionDirs []string,
	fix bool,
) error {
	for index, run := range taskState.Runs {
		ref := executionRef{
			repoID:        repo.ID,
			taskID:        taskState.TaskID,
			activity:      "implementation",
			attempt:       run.Attempt,
			step:          "-",
			execution:     run.Execution,
			executionDirs: usage.executionDirs(taskState, run.Execution, executionDirs),
			upperBoundAt:  nextSharedSessionStart(taskState.Runs, index, usage.sameSession),
		}
		if err := appendDiagnosticRow(result, store, usage, ref, fix); err != nil {
			return err
		}
	}
	return nil
}

// nextSharedSessionStart returns the earliest later execution's StartedAt that
// resumed this execution's session, bounding interrupted recovery cleanly.
func nextSharedSessionStart(
	runs []taskstate.RunAttempt,
	index int,
	sameSession func(*taskstate.AgentSession, *taskstate.AgentSession) (bool, error),
) time.Time {
	if index < 0 || index >= len(runs) {
		return time.Time{}
	}
	execution := runs[index].Execution
	currentSession := execution.Session
	if currentSession == nil && execution.Launch != nil && execution.Launch.Mode == taskstate.AgentLaunchResumed {
		currentSession = execution.Launch.SourceSession
	}
	for laterIndex := index + 1; laterIndex < len(runs); laterIndex++ {
		later := runs[laterIndex].Execution
		if later.Launch == nil || later.Launch.Mode != taskstate.AgentLaunchResumed {
			continue
		}
		if later.Launch.SourceExecution != nil && execution.Address.Equal(*later.Launch.SourceExecution) {
			return later.StartedAt
		}
		if currentSession != nil && later.Launch.SourceSession != nil {
			if same, err := sameSession(currentSession, later.Launch.SourceSession); err == nil && same {
				return later.StartedAt
			}
		}
	}
	return time.Time{}
}

func diagnoseReviewExecutions(
	result *Result,
	store taskstate.Store,
	usage usageReader,
	repo registry.Repo,
	taskState taskstate.TaskState,
	executionDirs []string,
	fix bool,
) error {
	for _, reviewAttempt := range taskState.Reviews {
		for _, step := range reviewAttempt.Steps {
			if step.Execution == nil {
				continue
			}
			ref := executionRef{
				repoID:        repo.ID,
				taskID:        taskState.TaskID,
				activity:      "review-agent",
				attempt:       reviewAttempt.Attempt,
				step:          step.Name,
				execution:     *step.Execution,
				executionDirs: usage.executionDirs(taskState, *step.Execution, executionDirs),
			}
			if err := appendDiagnosticRow(result, store, usage, ref, fix); err != nil {
				return err
			}
		}
	}
	return nil
}

func diagnoseSyncConflictExecutions(
	result *Result,
	paths state.Paths,
	store taskstate.Store,
	usage usageReader,
	repo registry.Repo,
	taskState taskstate.TaskState,
	fix bool,
) error {
	for _, event := range taskState.Events {
		// Started and terminal events project the same execution. Recalculation
		// also includes unfinished resolvers, so select only start events.
		include := isTerminalSyncConflictEvent(event)
		if usage.recalculate {
			include = event.Type == taskstate.EventSyncConflictStarted
		}
		if !include || event.Execution == nil {
			continue
		}
		ref := executionRef{
			repoID:             repo.ID,
			taskID:             taskState.TaskID,
			activity:           "sync-conflict-resolution",
			attempt:            event.Attempt,
			step:               "-",
			execution:          *event.Execution,
			executionDirGroups: usage.syncConflictExecutionDirGroups(paths, repo, taskState, event),
		}
		if err := appendDiagnosticRow(result, store, usage, ref, fix); err != nil {
			return err
		}
	}
	return nil
}

func appendDiagnosticRow(
	result *Result,
	store taskstate.Store,
	usage usageReader,
	ref executionRef,
	fix bool,
) error {
	diagnosis := diagnoseExecution(usage, ref)
	if diagnosis == nil {
		return nil
	}
	row := diagnosis.Row
	row.RepoID, row.TaskID, row.Activity, row.Attempt, row.Step = ref.repoID, ref.taskID, ref.activity, ref.attempt, ref.step
	record := store.RecordExecutionUsage
	if usage.recalculate {
		row.Gap = "recalculate_usage"
		record = store.ReplaceExecutionUsage
	}
	if fix && diagnosis.Supplement != nil {
		if err := record(ref.execution.Address, *diagnosis.Supplement); err != nil {
			return fmt.Errorf("doctor recover %s usage for %s/%s: %w", ref.activity, ref.repoID, ref.taskID, err)
		}
		if row.Outcome == OutcomeWouldRecover {
			row.Outcome = OutcomeRecovered
		}
	}
	appendRow(result, row)
	return nil
}

func diagnoseExecution(usage usageReader, ref executionRef) *UsageDiagnosis {
	execution := ref.execution
	if usage.recalculate {
		if _, failed := execution.Process.(*work.StartFailedProcess); failed || !agent.SupportedUsageHarness(execution.Harness) {
			return nil
		}
	} else if !agent.NeedsUsageRecovery(execution) {
		return nil
	}
	if len(executionDirGroups(ref)) == 0 {
		return unknownUsage(execution, "missing_task_execution_directory")
	}
	if execution.StartedAt.IsZero() {
		return unknownUsage(execution, "missing_execution_started_at")
	}
	observation := captureUsageWithDirectoryPriority(usage, ref)
	agrees := usage.agreesWithStoredSession(execution.Session, observation.Session)
	if !usage.recalculate {
		return AssessObservedUsage(execution, observation, agrees)
	}
	if agrees && execution.Launch != nil && execution.Launch.Mode == taskstate.AgentLaunchResumed {
		agrees = usage.agreesWithStoredSession(execution.Launch.SourceSession, observation.Session)
	}
	return assessRecalculation(execution, observation, agrees)
}

func (usage usageReader) agreesWithStoredSession(stored, matched *taskstate.AgentSession) bool {
	if matched == nil {
		return false
	}
	if stored == nil || strings.TrimSpace(stored.LogPath) == "" {
		return stored == nil || strings.TrimSpace(stored.ID) == "" || strings.TrimSpace(stored.ID) == matched.ID
	}
	expected := *stored
	if strings.TrimSpace(expected.ID) == "" {
		expected.ID = matched.ID
	}
	same, err := usage.sameSession(&expected, matched)
	return err == nil && same
}

// A reset can move the task. Re-read each log against its owning workflow's
// prepared directory rather than the current checkout.
func (usage usageReader) executionDirs(task taskstate.TaskState, execution taskstate.AgentExecution, fallback []string) []string {
	if usage.recalculate {
		if owner := task.Work.Workflows[execution.Address.Workflow].Context(); owner != nil {
			return []string{owner.Directory}
		}
	}
	return fallback
}

func taskExecutionDirs(paths state.Paths, repo registry.Repo, taskState taskstate.TaskState) []string {
	dirs := make([]string, 0, 2)
	if facts, ok := taskstate.GitFactsFor(paths, taskState); ok {
		dirs = appendTaskExecutionDir(dirs, facts.Worktree)
	}
	if len(dirs) == 0 {
		dirs = appendTaskExecutionDir(dirs, repo.Path)
	}
	return dirs
}

func (usage usageReader) syncConflictExecutionDirGroups(
	paths state.Paths,
	repo registry.Repo,
	taskState taskstate.TaskState,
	event taskstate.Event,
) [][]string {
	primary := appendTaskExecutionDir(nil, event.Worktree)
	if len(primary) > 0 && (usage.recalculate || strings.TrimSpace(event.Execution.Harness) == "pi") {
		return [][]string{primary}
	}
	fallbacks := make([]string, 0, 2)
	if facts, ok := taskstate.GitFactsFor(paths, taskState); ok {
		fallbacks = appendTaskExecutionDir(fallbacks, facts.Worktree)
	}
	fallbacks = appendTaskExecutionDir(fallbacks, repo.Path)
	fallbacks = removeTaskExecutionDirs(fallbacks, primary)

	groups := make([][]string, 0, 2)
	if len(primary) > 0 {
		groups = append(groups, primary)
	}
	if len(fallbacks) > 0 {
		groups = append(groups, fallbacks)
	}
	return groups
}

func isTerminalSyncConflictEvent(event taskstate.Event) bool {
	return event.Type == taskstate.EventSyncConflictFinished ||
		event.Type == taskstate.EventSyncConflictFailed
}

func appendTaskExecutionDir(dirs []string, dir string) []string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return dirs
	}
	for _, existing := range dirs {
		if existing == dir {
			return dirs
		}
	}
	return append(dirs, dir)
}

func removeTaskExecutionDirs(dirs []string, removed []string) []string {
	if len(dirs) == 0 || len(removed) == 0 {
		return dirs
	}
	kept := dirs[:0]
	for _, dir := range dirs {
		if !containsTaskExecutionDir(removed, dir) {
			kept = append(kept, dir)
		}
	}
	return kept
}

func containsTaskExecutionDir(dirs []string, dir string) bool {
	for _, existing := range dirs {
		if existing == dir {
			return true
		}
	}
	return false
}

func executionDirGroups(ref executionRef) [][]string {
	if len(ref.executionDirGroups) > 0 {
		return ref.executionDirGroups
	}
	if len(ref.executionDirs) == 0 {
		return nil
	}
	return [][]string{ref.executionDirs}
}

func captureUsageWithDirectoryPriority(
	usage usageReader,
	ref executionRef,
) taskstate.RecordRunUsageOptions {
	var exitAt time.Time
	if exit, ok := ref.execution.Process.(*work.ExitedProcess); ok && exit != nil {
		exitAt = exit.At
	}
	sessionPath := ""
	if ref.execution.Session != nil {
		sessionPath = strings.TrimSpace(ref.execution.Session.LogPath)
	}
	if sessionPath == "" && ref.execution.Launch != nil && ref.execution.Launch.Mode == taskstate.AgentLaunchResumed && ref.execution.Launch.SourceSession != nil {
		sessionPath = strings.TrimSpace(ref.execution.Launch.SourceSession.LogPath)
	}
	var firstUnknown *taskstate.RecordRunUsageOptions
	for _, dirs := range executionDirGroups(ref) {
		if len(dirs) == 0 {
			continue
		}
		usageOpts := usage.capture(agent.UsageCaptureOptions{
			Harness:          ref.execution.Harness,
			Model:            ref.execution.Model,
			Command:          ref.execution.Command,
			Args:             ref.execution.Args,
			ExecutionDirs:    dirs,
			SessionName:      ref.execution.SessionName,
			SessionPath:      sessionPath,
			ForRecalculation: usage.recalculate,
			StartedAt:        ref.execution.StartedAt,
			ObservedExitAt:   exitAt,
			UpperBoundAt:     ref.upperBoundAt,
			Env:              usage.environment,
			Launch:           ref.execution.Launch,
		})
		if usageCaptureHasCandidate(usageOpts) {
			return usageOpts
		}
		if firstUnknown == nil {
			captured := usageOpts
			firstUnknown = &captured
		}
	}
	if firstUnknown != nil {
		return *firstUnknown
	}
	return taskstate.RecordRunUsageOptions{
		UsageCapture: taskstate.AgentUsageCapture{
			Status: taskstate.UsageCaptureUnknown,
			Reason: "missing_task_execution_directory",
		},
	}
}

func usageCaptureHasCandidate(usageOpts taskstate.RecordRunUsageOptions) bool {
	return usageOpts.UsageCapture.Status == taskstate.UsageCaptureCaptured ||
		usageOpts.UsageCapture.Status == taskstate.UsageCaptureAmbiguous ||
		usageOpts.Session != nil ||
		usageOpts.UsageCapture.CandidateCount > 0 ||
		len(usageOpts.Candidates) > 0
}

func appendRow(result *Result, row Row) {
	result.Rows = append(result.Rows, row)
	result.Summary.Checked++
	switch row.Outcome {
	case OutcomeWouldRecover:
		result.Summary.Recoverable++
	case OutcomeRecovered:
		result.Summary.Recoverable++
		result.Summary.Recovered++
	case OutcomeAmbiguous:
		result.Summary.Ambiguous++
	default:
		result.Summary.UnresolvedUnknowns++
	}
}
