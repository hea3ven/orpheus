package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskbranch"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// DeliveryOverrides distinguishes omitted flags from empty values (inherit).
type DeliveryOverrides struct {
	IntegrationFlow *string
	PRDraft         *string
}

func (opts DeliveryOverrides) apply(cfg *work.WorkflowConfig) error {
	if opts.IntegrationFlow != nil {
		flow := strings.TrimSpace(*opts.IntegrationFlow)
		if err := publication.ValidateIntegrationFlow(publication.IntegrationFlow(flow)); err != nil {
			return err
		}
		cfg.IntegrationFlow = flow
	}
	if opts.PRDraft != nil {
		switch draft := strings.TrimSpace(*opts.PRDraft); draft {
		case "":
			cfg.PRDraft = nil
		case "true", "false":
			cfg.PRDraft = new(draft == "true")
		default:
			return fmt.Errorf("--pr-draft must be true, false, or empty")
		}
	}
	return nil
}

// StartTaskOptions specifies initial workflow configuration for an open task.
type StartTaskOptions struct {
	TaskID       string
	RepoRoot     *bool
	AgentName    string
	Interactive  bool
	PipelineName string
	Delivery     DeliveryOverrides
}

// StartTaskResult reports the persisted workflow configuration created by StartTask.
type StartTaskResult struct {
	TaskID string
	Config work.WorkflowConfig
}

// ConfigureTaskOptions specifies partial updates to an active workflow's Config.
// Nil fields are left unchanged; empty strings clear overrides back to defaults.
type ConfigureTaskOptions struct {
	TaskID         string
	RepoRoot       *bool
	Implementer    *string
	Interactive    *bool
	ReviewPipeline *string
	Delivery       DeliveryOverrides
}

// ConfigureTaskResult reports the active workflow's Config after ConfigureTask.
type ConfigureTaskResult struct {
	TaskID  string
	Config  work.WorkflowConfig
	Changed bool
}

// StartTask validates eligibility and workflow configuration overrides, captures
// experiments, and persists a new intent-only Workflow (Phases: nil) without
// running Git or mutating task-source status.
func (s Controller) StartTask(ctx context.Context, opts StartTaskOptions) (StartTaskResult, error) {
	base, err := s.resolveTask(ctx, opts.TaskID, "task start", false)
	if err != nil {
		return StartTaskResult{}, err
	}
	if base.Task.IssueType == task.IssueTypeEpic {
		return StartTaskResult{}, fmt.Errorf("task start %s: epics use epic lifecycle activation, not task workflow start", base.TaskID())
	}

	cfg, err := s.validateStartConfig(base.Source.Repository, base.TaskID(), opts)
	if err != nil {
		return StartTaskResult{}, err
	}
	if err := s.validateStartTaskStatus(ctx, base); err != nil {
		return StartTaskResult{}, err
	}

	runner := s.runner(base.RepoID(), base.TaskID())
	current, err := runner.Load(ctx)
	if err != nil {
		return StartTaskResult{}, err
	}
	if current.ActiveWorkflow() != nil {
		return StartTaskResult{}, alreadyStartedError(base.TaskID())
	}
	if err := checkRunSource(base.Task, current); err != nil {
		return StartTaskResult{}, fmt.Errorf("task start %s: %w", base.TaskID(), err)
	}
	if err := s.validateInitialEligibility(ctx, base, "task start"); err != nil {
		return StartTaskResult{}, err
	}

	_, err = s.startWorkflow(ctx, runner, base, current, cfg, "task start")
	if err != nil {
		return StartTaskResult{}, err
	}
	return StartTaskResult{TaskID: base.TaskID(), Config: cfg}, nil
}

func (s Controller) startWorkflow(ctx context.Context, runner phaseexec.Runner, base resolvedTask, current work.State, cfg work.WorkflowConfig, operation string) (work.State, error) {
	selections, err := s.captureExperiments()
	if err != nil {
		return work.State{}, err
	}
	return runner.Execute(ctx, current, phaseexec.Operation{
		Name:           operation,
		SharedMutation: base.Task.Status == task.StatusOpen && strings.TrimSpace(base.Task.Relations.ParentID) != "",
		Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
			if err := s.recheckInitialParent(ctx, base, operation); err != nil {
				return phaseexec.Prepared{}, err
			}
			snapshot.Workflows = append(snapshot.Workflows, work.Workflow{Config: cfg, Experiments: selections})
			return phaseexec.Prepared{Changed: true}, nil
		},
	})
}

func (s Controller) validateStartConfig(repo task.Repository, taskID string, opts StartTaskOptions) (work.WorkflowConfig, error) {
	agentName := strings.TrimSpace(opts.AgentName)
	pipelineName := strings.TrimSpace(opts.PipelineName)
	if agentName != "" {
		if err := validateWorkflowImplementer(s.Paths, agentName); err != nil {
			return work.WorkflowConfig{}, fmt.Errorf("task start %s: %w", taskID, err)
		}
	}
	if pipelineName != "" {
		if err := validateWorkflowPipeline(s.Paths, repo, pipelineName); err != nil {
			return work.WorkflowConfig{}, fmt.Errorf("task start %s: %w", taskID, err)
		}
	}
	workDir, err := s.resolveWorkDirectoryMode(repo, opts.RepoRoot)
	if err != nil {
		return work.WorkflowConfig{}, fmt.Errorf("task start %s: %w", taskID, err)
	}
	cfg := work.WorkflowConfig{WorkDirectory: workDir, Implementer: agentName, Interactive: opts.Interactive, ReviewPipeline: pipelineName}
	if err := opts.Delivery.apply(&cfg); err != nil {
		return work.WorkflowConfig{}, fmt.Errorf("task start %s: %w", taskID, err)
	}
	return cfg, nil
}

func (s Controller) resolveWorkDirectoryMode(repo task.Repository, override *bool) (work.WorkDirectoryMode, error) {
	taskConfig, err := taskbranch.LoadConfig(s.Paths)
	if err != nil {
		return "", err
	}
	var explicit taskbranch.WorkDirectory
	if override != nil {
		if *override {
			explicit = taskbranch.WorkDirectoryRepoRoot
		} else {
			explicit = taskbranch.WorkDirectoryWorktree
		}
	}
	if taskbranch.ResolveWorkDirectory(explicit, taskbranch.WorkDirectory(repo.WorkDirectory), taskConfig.WorkDirectory) == taskbranch.WorkDirectoryRepoRoot {
		return work.WorkDirectoryRepoRoot, nil
	}
	return work.WorkDirectoryWorktree, nil
}

func (s Controller) validateStartTaskStatus(ctx context.Context, base resolvedTask) error {
	switch base.Task.Status {
	case task.StatusCancelled, task.StatusClosed:
		return fmt.Errorf("task start %s: task is %s", base.TaskID(), base.Task.Status)
	case task.StatusInProgress:
		return fmt.Errorf("task start %s: task is already %s; use `orpheus task config %s` to update workflow configuration or `orpheus task run %s` to continue", base.TaskID(), base.Task.Status, base.TaskID(), base.TaskID())
	case task.StatusOpen:
		return nil
	default:
		return s.validateInitialEligibility(ctx, base, "task start")
	}
}

func alreadyStartedError(taskID string) error {
	return fmt.Errorf("task start %s: task already has an active workflow; use `orpheus task config %s` to update configuration or `orpheus task run %s` to continue", taskID, taskID, taskID)
}

// ConfigureTask updates durable workflow configuration on an active workflow
// using normal CAS persistence. Empty strings clear overrides back to defaults;
// work-directory mode can only be changed before Preparation prepares, records, or establishes a checkout.
func (s Controller) ConfigureTask(ctx context.Context, opts ConfigureTaskOptions) (ConfigureTaskResult, error) {
	if opts.RepoRoot == nil && opts.Implementer == nil && opts.Interactive == nil && opts.ReviewPipeline == nil && opts.Delivery == (DeliveryOverrides{}) {
		return ConfigureTaskResult{}, fmt.Errorf("task config %s: specify at least one of --agent, --interactive, --pipeline, --integration-flow, --pr-draft, or --repo-root", strings.TrimSpace(opts.TaskID))
	}
	base, err := s.resolveTask(ctx, opts.TaskID, "task config", false)
	if err != nil {
		return ConfigureTaskResult{}, err
	}
	if base.Task.IssueType == task.IssueTypeEpic {
		return ConfigureTaskResult{}, fmt.Errorf("task config %s: epics do not have a task workflow", base.TaskID())
	}
	if base.Task.Status.Terminal() {
		return ConfigureTaskResult{}, fmt.Errorf("task config %s: task is %s", base.TaskID(), base.Task.Status)
	}

	patch, err := s.validateConfigPatch(base, opts)
	if err != nil {
		return ConfigureTaskResult{}, err
	}

	runner := s.runner(base.RepoID(), base.TaskID())
	if err := s.probePreparedCheckout(ctx, runner, base, &patch); err != nil {
		return ConfigureTaskResult{}, err
	}
	var resultCfg work.WorkflowConfig
	var changed bool
	_, err = runner.Commit(ctx, func(snapshot *work.State) (bool, error) {
		var applyErr error
		resultCfg, changed, applyErr = applyWorkflowConfigPatch(snapshot, base.TaskID(), patch)
		return changed, applyErr
	})
	if err != nil {
		return ConfigureTaskResult{}, err
	}
	return ConfigureTaskResult{TaskID: base.TaskID(), Config: resultCfg, Changed: changed}, nil
}

type workflowConfigPatch struct {
	repoRoot            *bool
	hasRecordedTarget   bool
	recordedTargetErr   error
	hasPreparedCheckout bool
	implementer         *string
	interactive         *bool
	reviewPipeline      *string
	delivery            DeliveryOverrides
}

func (p workflowConfigPatch) needsCheckoutProbe() bool {
	return p.repoRoot != nil && !p.hasRecordedTarget && p.recordedTargetErr == nil
}

func (s Controller) probePreparedCheckout(ctx context.Context, runner phaseexec.Runner, base resolvedTask, patch *workflowConfigPatch) error {
	if !patch.needsCheckoutProbe() || s.DispatchGit == nil {
		return nil
	}
	current, err := runner.Load(ctx)
	if err != nil {
		return err
	}
	w := current.ActiveWorkflow()
	if w == nil || w.Context() != nil || w.ResetRequestedAt != nil {
		return nil
	}
	repo := base.Source.Repository
	probe := preparation.PreparedCheckoutProbe{
		RepoPath:    repo.Path,
		BaselineRef: preparation.BaselineRef(repo.ID, base.TaskID(), len(current.Workflows)-1),
	}
	if targets, err := tasktarget.ExpectedTargetsForTaskItem(repo, base.Task, s.Paths); err == nil {
		probe.Branch = targets.WorktreeTeam.Branch
		probe.WorktreePath = targets.WorktreeTeam.Worktree
	}
	prepared, err := preparation.HasPreparedTaskCheckout(ctx, s.DispatchGit, probe)
	if err != nil {
		return fmt.Errorf("task config %s: inspect prepared checkout: %w", base.TaskID(), err)
	}
	patch.hasPreparedCheckout = prepared
	return nil
}

func (s Controller) validateConfigPatch(base resolvedTask, opts ConfigureTaskOptions) (workflowConfigPatch, error) {
	repo, taskID := base.Source.Repository, base.TaskID()
	patch := workflowConfigPatch{repoRoot: opts.RepoRoot, interactive: opts.Interactive, delivery: opts.Delivery}
	if opts.RepoRoot != nil {
		_, patch.hasRecordedTarget, patch.recordedTargetErr = preparation.RecordedMetadataTarget(repo, base.Task, s.Paths)
	}
	if opts.Implementer != nil {
		trimmed := strings.TrimSpace(*opts.Implementer)
		if trimmed != "" {
			if err := validateWorkflowImplementer(s.Paths, trimmed); err != nil {
				return workflowConfigPatch{}, fmt.Errorf("task config %s: %w", taskID, err)
			}
		}
		patch.implementer = &trimmed
	}
	if opts.ReviewPipeline != nil {
		trimmed := strings.TrimSpace(*opts.ReviewPipeline)
		if trimmed != "" {
			if err := validateWorkflowPipeline(s.Paths, repo, trimmed); err != nil {
				return workflowConfigPatch{}, fmt.Errorf("task config %s: %w", taskID, err)
			}
		}
		patch.reviewPipeline = &trimmed
	}
	return patch, nil
}

func applyWorkflowConfigPatch(snapshot *work.State, taskID string, patch workflowConfigPatch) (work.WorkflowConfig, bool, error) {
	w := snapshot.ActiveWorkflow()
	if w == nil {
		return work.WorkflowConfig{}, false, fmt.Errorf("task config %s: task has no active workflow; run `orpheus task start %s` first", taskID, taskID)
	}
	next := w.Config
	if patch.repoRoot != nil {
		if err := validateRepoRootConfigChange(w, taskID, patch); err != nil {
			return work.WorkflowConfig{}, false, err
		}
		if *patch.repoRoot {
			next.WorkDirectory = work.WorkDirectoryRepoRoot
		} else {
			next.WorkDirectory = work.WorkDirectoryWorktree
		}
	}
	if patch.implementer != nil {
		next.Implementer = *patch.implementer
	}
	if patch.interactive != nil {
		next.Interactive = *patch.interactive
	}
	if patch.reviewPipeline != nil {
		next.ReviewPipeline = *patch.reviewPipeline
	}
	if err := patch.delivery.apply(&next); err != nil {
		return work.WorkflowConfig{}, false, fmt.Errorf("task config %s: %w", taskID, err)
	}
	reported := next
	reported.WorkDirectory = reported.EffectiveWorkDirectory()
	if reflect.DeepEqual(next, w.Config) {
		return reported, false, nil
	}
	w.Config = next
	return reported, true, nil
}

func validateRepoRootConfigChange(w *work.Workflow, taskID string, patch workflowConfigPatch) error {
	if w.Context() != nil || w.ResetRequestedAt != nil {
		return fmt.Errorf("task config %s: --repo-root cannot be changed once preparation has established a checkout", taskID)
	}
	if patch.recordedTargetErr != nil {
		return fmt.Errorf("task config %s: --repo-root cannot be changed while task-source checkout metadata is invalid: %w", taskID, patch.recordedTargetErr)
	}
	if patch.hasRecordedTarget {
		return fmt.Errorf("task config %s: --repo-root cannot be changed once preparation has recorded a checkout in the task source", taskID)
	}
	if patch.hasPreparedCheckout {
		return fmt.Errorf("task config %s: --repo-root cannot be changed once preparation has prepared a checkout", taskID)
	}
	return nil
}

func validateWorkflowImplementer(paths state.Paths, name string) error {
	cfg, err := agent.LoadConfig(paths)
	if err != nil {
		return fmt.Errorf("resolve agent profile %q: %w", name, err)
	}
	if _, _, err := cfg.ResolveImplementerProfile(name); err != nil {
		return fmt.Errorf("resolve agent profile %q: %w", name, err)
	}
	return nil
}

func validateWorkflowPipeline(paths state.Paths, repo task.Repository, name string) error {
	_, err := review.ResolveTaskReviewPipeline(paths, repo, name)
	return err
}
