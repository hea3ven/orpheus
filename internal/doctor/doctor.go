// Package doctor contains local diagnostics and safe repair routines.
package doctor

import (
	"context"
	"fmt"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"path/filepath"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
)

const (
	OutcomeWouldRecover = "would_recover"
	OutcomeRecovered    = "recovered"
	OutcomeUnknown      = "unknown"
	OutcomeAmbiguous    = "ambiguous"
)

// Options describes one doctor diagnostics run.
type Options struct {
	Effects        Effects
	Paths          state.Paths
	Registry       registry.Registry
	Sources        []task.RepositorySource
	BackendFactory task.BackendFactory
	Fix            bool
	Env            map[string]string
	Probe          phaseexec.ProcessProbe
	CleanupGit     finalization.ClosedTaskWorktreeGit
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
	repoID                string
	taskID                string
	activity              string
	attempt               int
	step                  string
	reviewAttempt         int
	execution             taskstate.AgentExecution
	executionDirs         []string
	executionDirGroups    [][]string
	resumeBoundary        *agent.ResumedUsageBoundary
	resumeBoundaryFailure string
	event                 taskstate.Event
}

// Run executes doctor diagnostics across registered repositories and local task state.
func Run(opts Options) (Result, error) {
	opts = opts.withDefaults()
	store := taskstate.NewStore(opts.Paths)
	env := opts.Env
	if env == nil {
		env = agent.UsageCaptureEnvironment()
	}

	usage := usageReader{environment: env, capture: opts.Effects.CaptureUsage, sameSession: opts.Effects.SameSession}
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
		var backend task.Getter
		var backendErr error
		if sourceOK {
			var readBackend task.ReadBackend
			readBackend, backendErr = opts.BackendFactory(source)
			if backendErr == nil {
				backend = readBackend
			}
		}
		for _, taskID := range taskIDs {
			taskState, err := store.Load(repo.ID, taskID)
			if err != nil {
				return Result{}, fmt.Errorf("doctor repo %s task %s: %w", repo.ID, taskID, err)
			}
			if err := diagnoseClosedTaskWorktree(&result, opts, store, source, sourceOK, backend, backendErr, taskState); err != nil {
				return Result{}, fmt.Errorf("doctor repo %s task %s worktree cleanup: %w", repo.ID, taskID, err)
			}
			if err := diagnoseTask(&result, opts.Paths, store, usage, repo, taskState, opts.Fix, opts.Probe, opts.Effects.SyncGit); err != nil {
				return Result{}, err
			}
		}
	}
	return result, nil
}

func doctorSourcesByRepoID(sources []task.RepositorySource) map[string]task.RepositorySource {
	byID := make(map[string]task.RepositorySource, len(sources))
	for _, source := range sources {
		byID[source.Repository.ID] = source
	}
	return byID
}

func diagnoseClosedTaskWorktree(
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
		err := state.WithGlobalMutationLock(opts.Paths, "doctor closed-task worktree cleanup", func() error {
			confirmed, err := backend.Get(context.Background(), taskState.TaskID)
			if err != nil {
				return fmt.Errorf("confirm task source closure before cleanup: %w", err)
			}
			if !confirmed.Status.Terminal() {
				cleanup = finalization.WorktreeCleanupResult{Outcome: finalization.WorktreeCleanupNotApplicable}
				return nil
			}
			cleanupOpts.Task = confirmed
			cleanup = finalization.CleanClosedTaskWorktree(context.Background(), cleanupOpts)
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
	gitState finalization.ClosedTaskWorktreeGit,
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
	inspection := gitState.InspectClosedTaskWorktree(ctx, gitmeta.ClosedTaskWorktreeOptions{
		RepoID: repo.ID, RepoName: repo.Name, RepoPath: repo.Path, DefaultBranch: repo.DefaultBranch,
		TaskID: taskState.TaskID, Branch: target.Branch, Paths: paths,
	})
	return inspection.Outcome == gitmeta.ClosedTaskWorktreeAbsent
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
	result *Result,
	paths state.Paths,
	store taskstate.Store,
	usage usageReader,
	repo registry.Repo,
	taskState taskstate.TaskState,
	fix bool,
	probe phaseexec.ProcessProbe,
	git externalreview.RecoveryGit,
) error {
	runner := phaseexec.Runner{Store: workstate.NewStore(paths), Paths: paths, RepositoryID: repo.ID, TaskID: taskState.TaskID}
	if err := diagnoseImplementationRunRecovery(result, runner, taskState, fix, probe); err != nil {
		return err
	}
	if err := diagnoseReviewRecovery(result, runner, taskState, fix, probe); err != nil {
		return err
	}
	if fix {
		if err := state.WithGlobalMutationLock(paths, "doctor sync recovery", func() error {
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
		reconciled, err := implementation.ReconcileRun(context.Background(), runner, run.Attempt, "doctor_fix", probe)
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
		reconciled, err := review.ReconcileExecution(context.Background(), runner, execution.Attempt, "doctor_fix", probe)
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
	syncOpts   gitmeta.TaskBranchSyncOptions
	checkpoint gitmeta.TaskBranchConflictCheckpoint
}

func diagnoseSyncConflictRecovery(
	result *Result,
	runner phaseexec.Runner,
	repo registry.Repo,
	taskState taskstate.TaskState,
	fix bool,
	probe phaseexec.ProcessProbe,
	git externalreview.RecoveryGit,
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
	git externalreview.RecoveryGit,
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
	git externalreview.RecoveryGit,
) syncConflictRecoveryDiagnosis {
	syncOpts := gitmeta.TaskBranchSyncOptions{
		RepoPath: repo.Path, DefaultBranch: operation.DefaultBranch, Branch: operation.Branch, Worktree: operation.Worktree,
	}
	remoteHead, err := git.InspectRemoteTaskBranchHead(context.Background(), syncOpts)
	if err != nil {
		return syncConflictRecoveryDiagnosis{outcome: "unverifiable", reason: "remote inspection failed: " + err.Error()}
	}
	diagnosis := syncConflictRecoveryDiagnosis{
		remoteHead: remoteHead,
		syncOpts:   syncOpts,
		checkpoint: gitmeta.TaskBranchConflictCheckpoint{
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
	if err := git.InspectTaskBranchConflictRollbackEligibility(context.Background(), syncOpts, diagnosis.checkpoint, operation.LocalHead); err != nil {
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
	git externalreview.RecoveryGit,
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
	git externalreview.RecoveryGit,
) syncConflictRecoveryDiagnosis {
	if err := git.InspectTaskBranchConflictRollbackEligibility(context.Background(), diagnosis.syncOpts, diagnosis.checkpoint, operation.LocalHead); err != nil {
		diagnosis.outcome, diagnosis.reason = "locally_incompatible", err.Error()
		return diagnosis
	}
	if err := git.RollbackTaskBranchConflictResolution(context.Background(), diagnosis.syncOpts, diagnosis.checkpoint); err != nil {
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
		boundary, boundaryFailure := nextResumedUsageBoundary(taskState.Runs, index, usage.sameSession)
		ref := executionRef{
			repoID:                repo.ID,
			taskID:                taskState.TaskID,
			activity:              "implementation",
			attempt:               run.Attempt,
			step:                  "-",
			execution:             run.Execution,
			executionDirs:         executionDirs,
			resumeBoundary:        boundary,
			resumeBoundaryFailure: boundaryFailure,
		}
		if err := appendDiagnosticRow(result, store, usage, ref, fix); err != nil {
			return err
		}
	}
	return nil
}

func nextResumedUsageBoundary(
	runs []taskstate.RunAttempt,
	index int,
	sameSession func(*taskstate.AgentSession, *taskstate.AgentSession) (bool, error),
) (*agent.ResumedUsageBoundary, string) {
	if index < 0 || index >= len(runs) {
		return nil, ""
	}
	execution := runs[index].Execution
	// Pi can validate the original launch window directly against native entry
	// timestamps, rather than treating a later pre-launch total as an exit snapshot.
	if !strings.EqualFold(strings.TrimSpace(execution.Harness), "codex") {
		return nil, ""
	}
	launch := execution.Launch
	if launch == nil || launch.Mode != taskstate.AgentLaunchResumed {
		if hasLaterResumeFrom(execution.Address, runs[index+1:]) {
			return nil, "fresh_codex_session_reused_by_resume"
		}
		return nil, ""
	}
	if launch.SourceSession == nil {
		return nil, ""
	}

	for laterIndex := index + 1; laterIndex < len(runs); laterIndex++ {
		laterExecution := runs[laterIndex].Execution
		laterLaunch := laterExecution.Launch
		if laterLaunch == nil || laterLaunch.Mode != taskstate.AgentLaunchResumed || laterLaunch.SourceSession == nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(execution.Harness), strings.TrimSpace(laterExecution.Harness)) {
			continue
		}
		matching, err := sameSession(launch.SourceSession, laterLaunch.SourceSession)
		if err != nil {
			return nil, fmt.Sprintf(
				"resumed_session_reuse_boundary_unsafe_at_run_%d: %v",
				runs[laterIndex].Attempt,
				err,
			)
		}
		if !matching {
			continue
		}
		if laterLaunch.UsageBaseline == nil {
			return nil, fmt.Sprintf(
				"resumed_session_reused_at_run_%d_without_usage_upper_bound",
				runs[laterIndex].Attempt,
			)
		}
		return &agent.ResumedUsageBoundary{
			Session:   laterLaunch.SourceSession,
			Usage:     laterLaunch.UsageBaseline,
			StartedAt: laterExecution.StartedAt,
		}, ""
	}
	return nil, ""
}

// A resume baseline is cumulative, not a verified observation of the fresh
// process's exit. Do not recover fresh usage from a log known to include a resume.
func hasLaterResumeFrom(source work.AttemptRef, later []taskstate.RunAttempt) bool {
	for _, run := range later {
		launch := run.Execution.Launch
		if launch != nil && launch.Mode == taskstate.AgentLaunchResumed &&
			launch.SourceExecution != nil && source.Equal(*launch.SourceExecution) {
			return true
		}
	}
	return false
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
				reviewAttempt: reviewAttempt.Attempt,
				execution:     *step.Execution,
				executionDirs: executionDirs,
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
		if !isTerminalSyncConflictEvent(event) || event.Execution == nil {
			continue
		}
		ref := executionRef{
			repoID:             repo.ID,
			taskID:             taskState.TaskID,
			activity:           "sync-conflict-resolution",
			attempt:            event.Attempt,
			step:               "-",
			execution:          *event.Execution,
			executionDirGroups: syncConflictExecutionDirGroups(paths, repo, taskState, event),
			event:              event,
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
	row, err := diagnoseExecution(store, usage, ref, fix)
	if err != nil {
		return err
	}
	appendRow(result, row)
	return nil
}

func diagnoseExecution(
	store taskstate.Store,
	usage usageReader,
	ref executionRef,
	fix bool,
) (*Row, error) {
	unverifiedZero := agent.UnverifiedZeroUsageReason(ref.execution)
	// Pi may still have an independently recoverable reported estimate.
	if unverifiedZero != "" && (strings.TrimSpace(ref.execution.Harness) != "pi" || ref.execution.UsageCost != nil) {
		return unknownRow(ref, unverifiedZero), nil
	}
	if !needsUsageDiagnostic(ref.execution) {
		return nil, nil
	}
	if row, handled, err := diagnoseStoredCodexCostEstimate(store, ref, fix); handled || err != nil {
		return row, err
	}
	if len(executionDirGroups(ref)) == 0 {
		return unknownRow(ref, "missing_task_execution_directory"), nil
	}
	if ref.execution.StartedAt.IsZero() {
		return unknownRow(ref, "missing_execution_started_at"), nil
	}
	if ref.resumeBoundaryFailure != "" {
		return unknownRow(ref, ref.resumeBoundaryFailure), nil
	}
	usageOpts := captureUsageWithDirectoryPriority(usage, ref)
	harness := strings.TrimSpace(ref.execution.Harness)
	if harness == "pi" {
		return diagnosePiRecovery(store, usage, ref, usageOpts, unverifiedZero, fix)
	}
	if harness == "codex" && usageOpts.Session != nil &&
		!usage.agreesWithStoredSession(ref.execution.Session, usageOpts.Session) {
		return unknownRow(ref, "codex_session_recovery_conflicts_with_recorded_session"), nil
	}
	return diagnoseMatchedUsage(store, ref, usageOpts, fix)
}

func diagnosePiRecovery(store taskstate.Store, usage usageReader, ref executionRef, observation taskstate.RecordRunUsageOptions, unverifiedZero string, fix bool) (*Row, error) {
	if row, err := diagnosePiSessionAmbiguity(store, ref, observation, fix); row != nil || err != nil {
		return row, err
	}
	missingCostOnly := missingPiCostOnly(ref.execution)
	costOnly := missingCostOnly || unverifiedZero != "" || observation.UsageCapture.Status != taskstate.UsageCaptureCaptured
	canRecoverCost := canRecoverPiCostOnly(ref.execution, observation)
	if costOnly && !canRecoverCost && unverifiedZero != "" {
		return unknownRow(ref, unverifiedZero), nil
	}
	// A resumed reader can return the proposed source even when it could not
	// validate the log or its baseline. A session alone is not a match.
	matchedWithoutCost := missingCostOnly && observation.Session != nil && observation.UsageCapture.Status == taskstate.UsageCaptureCaptured
	if (!costOnly || canRecoverCost || matchedWithoutCost) && !usage.agreesWithStoredSession(ref.execution.Session, observation.Session) {
		return unknownRow(ref, "pi_session_recovery_conflicts_with_recorded_session"), nil
	}
	switch {
	case !costOnly:
		return diagnoseMatchedUsage(store, ref, observation, fix)
	case canRecoverCost:
		return recoverPiCostOnly(store, ref, observation, fix)
	case matchedWithoutCost && observation.UsageCost == nil:
		observation.UsageCapture.Reason = "matching_pi_session_has_no_reported_cost"
	}
	return unresolvedRow(ref, observation.UsageCapture, observation.Candidates), nil
}

func diagnoseMatchedUsage(store taskstate.Store, ref executionRef, usageOpts taskstate.RecordRunUsageOptions, fix bool) (*Row, error) {
	codex := strings.TrimSpace(ref.execution.Harness) == "codex"
	if codex && codexRecoveryModelConflicts(ref.execution, usageOpts.Model) {
		return unknownRow(ref, "codex_session_recovery_conflicts_with_recorded_model"), nil
	}
	usageOpts = preserveStoredExecutionFacts(ref.execution, usageOpts)
	if usageOpts.UsageCapture.Status != taskstate.UsageCaptureCaptured ||
		usageOpts.Session == nil ||
		usageOpts.Usage == nil {
		return unresolvedRow(ref, usageOpts.UsageCapture, usageOpts.Candidates), nil
	}
	if needsPiCost(ref.execution) && usageOpts.UsageCost == nil && !hasRecoverableUsageDetails(ref.execution) {
		return unresolvedRow(ref, taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureUnknown,
			Reason:         "matching_pi_session_has_no_reported_cost",
			CandidateCount: usageOpts.UsageCapture.CandidateCount,
		}, usageOpts.Candidates), nil
	}

	if codex && ref.execution.UsageCost == nil {
		// Price the same facts that recovery will persist.
		execution := ref.execution
		execution.Usage, execution.UsageCapture = usageOpts.Usage, usageOpts.UsageCapture
		if usageOpts.Model != "" {
			execution.Model = usageOpts.Model
		}
		usageOpts.UsageCost, _ = agent.EstimateMissingExecutionUsageCost(execution)
	}
	return recoverMeasurements(store, ref, usageOpts, fix)
}

func codexRecoveryModelConflicts(execution taskstate.AgentExecution, observed string) bool {
	recorded := execution.Model
	if execution.Launch != nil && execution.Launch.Mode == taskstate.AgentLaunchResumed {
		// A resumed log describes the source model, not the repair selection.
		// Keep verified deltas but let pricing check the model independently.
		recorded = execution.ObservedModel
	}
	recorded, observed = strings.TrimSpace(recorded), strings.TrimSpace(observed)
	return recorded != "" && observed != "" && recorded != observed
}

func canRecoverPiCostOnly(execution taskstate.AgentExecution, observation taskstate.RecordRunUsageOptions) bool {
	if execution.UsageCost != nil || observation.Session == nil || observation.UsageCost == nil {
		return false
	}
	if observation.UsageCapture.Status != taskstate.UsageCaptureCaptured &&
		(observation.UsageCapture.Status != taskstate.UsageCaptureUnknown || observation.Usage != nil) {
		return false
	}
	cost, ok := agent.UsageCostFromStored(*observation.UsageCost)
	return ok && cost.Kind == agent.UsageCostKindPiReportedEstimated
}

func recoverPiCostOnly(store taskstate.Store, ref executionRef, observation taskstate.RecordRunUsageOptions, fix bool) (*Row, error) {
	// Use the match to attribute the estimate, but don't add token or session
	// facts in a cost-only repair.
	observation.Usage = agent.ReportableUsage(ref.execution)
	if reason := agent.UnverifiedZeroUsageReason(ref.execution); reason != "" {
		observation.UsageCapture.Reason = reason
	}
	row := recoveredRow(ref, observation, fix)
	if fix {
		if err := persistRecovery(store, ref, taskstate.RecordRunUsageOptions{UsageCost: observation.UsageCost}); err != nil {
			return nil, err
		}
	}
	return &row, nil
}

func recoverMeasurements(store taskstate.Store, ref executionRef, usageOpts taskstate.RecordRunUsageOptions, fix bool) (*Row, error) {
	row := recoveredRow(ref, usageOpts, fix)
	if fix {
		if err := persistRecovery(store, ref, usageOpts); err != nil {
			return nil, err
		}
	}
	return &row, nil
}

// diagnosePiSessionAmbiguity retains observed ambiguity without attaching session
// facts. Later log retention cannot make the remaining candidate authoritative.
func diagnosePiSessionAmbiguity(
	store taskstate.Store, ref executionRef, result taskstate.RecordRunUsageOptions, fix bool,
) (*Row, error) {
	prior := ref.execution.UsageCapture
	if result.UsageCapture.Status == taskstate.UsageCaptureAmbiguous {
		if fix {
			if err := recordNewPiAmbiguity(store, ref, result.UsageCapture); err != nil {
				return nil, err
			}
		}
		return unresolvedRow(ref, result.UsageCapture, result.Candidates), nil
	}
	if ref.execution.HasAmbiguousFreshSession() {
		prior.Status = taskstate.UsageCaptureAmbiguous
		prior.Reason = "prior_pi_session_ambiguity_unresolved"
		prior.CandidateCount = max(prior.CandidateCount, ref.execution.SessionAmbiguityCount)
		return unresolvedRow(ref, prior, nil), nil
	}
	return nil, nil
}

func recordNewPiAmbiguity(store taskstate.Store, ref executionRef, capture taskstate.AgentUsageCapture) error {
	execution := ref.execution
	if execution.HasAmbiguousFreshSession() || (execution.Launch != nil && execution.Launch.Mode == taskstate.AgentLaunchResumed) {
		return nil
	}
	if execution.UsageCapture.Status == taskstate.UsageCaptureCaptured {
		// Keep the original capture diagnostics alongside the new observation.
		return persistRecovery(store, ref, taskstate.RecordRunUsageOptions{SessionAmbiguityCount: capture.CandidateCount})
	}
	return persistRecovery(store, ref, taskstate.RecordRunUsageOptions{UsageCapture: capture})
}

// agreesWithStoredSession only checks agreement after correlation; stored
// fresh-session matches are not independent launch evidence.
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

func needsUsageDiagnostic(execution taskstate.AgentExecution) bool {
	switch strings.TrimSpace(execution.Harness) {
	case "codex":
		// Recorded usage is never sent back through session recovery, even
		// when its estimate is already present or it is a verified zero.
		if execution.Usage != nil {
			return missingCodexCostEstimate(execution)
		}
	case "pi":
	default:
		return false
	}
	return needsPiCost(execution) || hasRecoverableUsageDetails(execution)
}

func missingCodexCostEstimate(execution taskstate.AgentExecution) bool {
	return strings.TrimSpace(execution.Harness) == "codex" &&
		execution.Usage != nil &&
		execution.UsageCost == nil && *execution.Usage != (taskstate.AgentUsage{})
}

// diagnoseStoredCodexCostEstimate repairs a missing Codex estimate directly
// from recorded launch facts and execution-attributed usage. It must
// not re-correlate session logs because historical logs may no longer exist.
func diagnoseStoredCodexCostEstimate(
	store taskstate.Store,
	ref executionRef,
	fix bool,
) (*Row, bool, error) {
	if !missingCodexCostEstimate(ref.execution) {
		return nil, false, nil
	}
	cost, reason := agent.EstimateMissingExecutionUsageCost(ref.execution)
	if cost == nil {
		return unknownRow(ref, reason), true, nil
	}
	usageOpts := taskstate.RecordRunUsageOptions{
		Session:      ref.execution.Session,
		Usage:        ref.execution.Usage,
		UsageCost:    cost,
		UsageCapture: ref.execution.UsageCapture,
		Model:        ref.execution.Model,
	}
	row := recoveredRow(ref, usageOpts, fix)
	if !fix {
		return &row, true, nil
	}
	if err := persistRecovery(store, ref, taskstate.RecordRunUsageOptions{UsageCost: cost}); err != nil {
		return nil, true, err
	}
	return &row, true, nil
}

func preserveStoredExecutionFacts(execution taskstate.AgentExecution, usageOpts taskstate.RecordRunUsageOptions) taskstate.RecordRunUsageOptions {
	if execution.Usage != nil {
		usageOpts.Usage = execution.Usage
	}
	if execution.UsageCost != nil {
		usageOpts.UsageCost = execution.UsageCost
	}
	if execution.ObservedModel != "" {
		usageOpts.Model = execution.ObservedModel
	}
	modelConflict := usageOpts.UsageCapture.ModelConflict || execution.UsageCapture.ModelConflict
	if execution.UsageCapture.Status == taskstate.UsageCaptureCaptured {
		usageOpts.UsageCapture = execution.UsageCapture
	}
	usageOpts.UsageCapture.ModelConflict = modelConflict
	if execution.Session != nil {
		session := taskstate.AgentSession{}
		if usageOpts.Session != nil {
			session = *usageOpts.Session
		}
		if execution.Session.ID != "" {
			session.ID = execution.Session.ID
		}
		if execution.Session.LogPath != "" {
			session.LogPath = execution.Session.LogPath
		}
		usageOpts.Session = &session
	}
	return usageOpts
}

func missingPiCostOnly(execution taskstate.AgentExecution) bool {
	return needsPiCost(execution) && agent.ReportableUsage(execution) != nil && !hasRecoverableUsageDetails(execution) &&
		strings.TrimSpace(execution.Session.ID) != "" && strings.TrimSpace(execution.Session.LogPath) != ""
}

func needsPiCost(execution taskstate.AgentExecution) bool {
	return strings.TrimSpace(execution.Harness) == "pi" && execution.UsageCost == nil
}

func usageDiagnosticGap(execution taskstate.AgentExecution) string {
	switch {
	case agent.ReportableUsage(execution) == nil:
		return "usage_missing"
	case missingPiCostOnly(execution) || missingCodexCostEstimate(execution):
		return "cost_only"
	default:
		return "usage_details_missing"
	}
}

func hasRecoverableUsageDetails(execution taskstate.AgentExecution) bool {
	if execution.Usage == nil || execution.Session == nil {
		return true
	}
	return (strings.TrimSpace(execution.Session.ID) == "" && strings.TrimSpace(execution.Session.LogPath) == "") ||
		strings.TrimSpace(execution.Model) == "" || execution.UsageCapture.Status != taskstate.UsageCaptureCaptured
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

func syncConflictExecutionDirGroups(
	paths state.Paths,
	repo registry.Repo,
	taskState taskstate.TaskState,
	event taskstate.Event,
) [][]string {
	primary := appendTaskExecutionDir(nil, event.Worktree)
	if len(primary) > 0 && event.Execution != nil && strings.TrimSpace(event.Execution.Harness) == "pi" {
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
	var firstUnknown *taskstate.RecordRunUsageOptions
	for _, dirs := range executionDirGroups(ref) {
		if len(dirs) == 0 {
			continue
		}
		usageOpts := usage.capture(agent.UsageCaptureOptions{
			Harness:        ref.execution.Harness,
			Command:        ref.execution.Command,
			Args:           ref.execution.Args,
			ExecutionDirs:  dirs,
			SessionName:    ref.execution.SessionName,
			StartedAt:      ref.execution.StartedAt,
			ObservedExitAt: exitAt,
			Env:            usage.environment,
			Launch:         ref.execution.Launch,
			ResumeBoundary: ref.resumeBoundary,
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

func unresolvedRow(
	ref executionRef,
	capture taskstate.AgentUsageCapture,
	candidates []taskstate.UsageCaptureCandidate,
) *Row {
	outcome := OutcomeUnknown
	if capture.Status == taskstate.UsageCaptureAmbiguous {
		outcome = OutcomeAmbiguous
	}
	reason := strings.TrimSpace(capture.Reason)
	if reason == "" {
		reason = "usage_not_recorded"
	}
	row := &Row{
		RepoID:         ref.repoID,
		TaskID:         ref.taskID,
		Activity:       ref.activity,
		Attempt:        ref.attempt,
		Step:           ref.step,
		Gap:            usageDiagnosticGap(ref.execution),
		Outcome:        outcome,
		Reason:         reason,
		CandidateCount: capture.CandidateCount,
		Candidates:     candidates,
	}
	row.setMeasurements(agent.ReportableUsage(ref.execution), ref.execution.UsageCost)
	return row
}

func unknownRow(ref executionRef, reason string) *Row {
	return unresolvedRow(ref, taskstate.AgentUsageCapture{
		Status: taskstate.UsageCaptureUnknown,
		Reason: reason,
	}, nil)
}

func recoveredRow(ref executionRef, usageOpts taskstate.RecordRunUsageOptions, fix bool) Row {
	outcome := OutcomeWouldRecover
	if fix {
		outcome = OutcomeRecovered
	}
	row := Row{
		RepoID:         ref.repoID,
		TaskID:         ref.taskID,
		Activity:       ref.activity,
		Attempt:        ref.attempt,
		Step:           ref.step,
		Gap:            usageDiagnosticGap(ref.execution),
		Outcome:        outcome,
		Reason:         usageOpts.UsageCapture.Reason,
		CandidateCount: usageOpts.UsageCapture.CandidateCount,
		Model:          usageOpts.Model,
	}
	if usageOpts.Session != nil {
		row.SessionID = usageOpts.Session.ID
		row.LogPath = usageOpts.Session.LogPath
	}
	row.setMeasurements(usageOpts.Usage, usageOpts.UsageCost)
	return row
}

func (row *Row) setMeasurements(usage *taskstate.AgentUsage, cost *taskstate.AgentUsageCost) {
	if usage != nil {
		total := usage.TotalTokens
		row.TotalTokens = &total
	}
	if cost == nil {
		return
	}
	if known, ok := agent.UsageCostFromStored(*cost); ok {
		row.CostMicroUSD = &known.AmountMicroUSD
	}
}

func persistRecovery(
	store taskstate.Store,
	ref executionRef,
	usageOpts taskstate.RecordRunUsageOptions,
) error {
	if err := store.RecordExecutionUsage(ref.execution.Address, usageOpts); err != nil {
		return fmt.Errorf("doctor recover %s usage for %s/%s: %w", ref.activity, ref.repoID, ref.taskID, err)
	}
	return nil
}

func appendRow(result *Result, row *Row) {
	if row == nil {
		return
	}
	result.Rows = append(result.Rows, *row)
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
