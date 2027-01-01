package implementation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// CompletionGit observes the active Git branch before recording a handoff.
type CompletionGit interface {
	CurrentBranch(ctx context.Context, dir string) (string, error)
}

// CompleteOptions describes the agent-authored completion payload.
type CompleteOptions struct {
	PublicationCommitSubject string
	PublicationCommitBody    string
	CommitSubject            string
	CommitBody               string
	PRDescription            string
	TechnicalExplanation     string
}

// CompletionResult reports the completion outcome needed for caller presentation
// and diagnostics.
type CompletionResult struct {
	RepositoryID string
	TaskID       string
	Attempt      int
	TargetKind   agent.ExecutionTarget
	Repeated     bool
}

// RecordCompletion validates active context, checkout branch, and required handoff
// content, then records the handoff through the phase runner under the caller's
// task ownership.
func RecordCompletion(
	ctx context.Context,
	paths state.Paths,
	store phaseexec.Store,
	resolver agent.ActiveContextResolver,
	git CompletionGit,
	logger *slog.Logger,
	opts CompleteOptions,
) (CompletionResult, error) {
	validated, err := validateCompletionOptions(opts)
	if err != nil {
		return CompletionResult{}, err
	}
	activeContext, err := resolveCompletionContext(ctx, resolver, logger)
	if err != nil {
		return CompletionResult{}, err
	}

	result := CompletionResult{
		RepositoryID: activeContext.Repository.ID,
		TaskID:       activeContext.Task.ID,
		Attempt:      activeContext.Run.Attempt,
		TargetKind:   activeContext.Target.Kind,
	}
	if activeContext.Run.HandoffRecorded {
		result.Repeated = true
		return result, nil
	}

	if err := checkCompletionBranch(ctx, git, activeContext.Target); err != nil {
		return CompletionResult{}, err
	}
	if err := persistCompletion(ctx, paths, store, logger, activeContext, validated); err != nil {
		return CompletionResult{}, err
	}
	return result, nil
}

func validateCompletionOptions(opts CompleteOptions) (CompleteOptions, error) {
	summary := strings.TrimSpace(opts.CommitSubject)
	if summary == "" {
		return CompleteOptions{}, errors.New("completion commit subject is required")
	}
	if strings.TrimSpace(opts.CommitBody) == "" {
		return CompleteOptions{}, errors.New("completion commit body is required")
	}
	if strings.TrimSpace(opts.TechnicalExplanation) == "" {
		return CompleteOptions{}, errors.New("completion technical explanation is required")
	}
	opts.CommitSubject = summary
	return opts, nil
}

func resolveCompletionContext(
	ctx context.Context,
	resolver agent.ActiveContextResolver,
	logger *slog.Logger,
) (agent.ActiveContext, error) {
	span := logging.Start(ctx, logger, "agent completion context resolution",
		slog.String("component", "workflow"),
		slog.String("operation", "agent_done"),
	)
	activeContext, err := resolver.Resolve(ctx)
	if err != nil {
		span.FinishError(ctx, err)
		return agent.ActiveContext{}, fmt.Errorf("resolve active context: %w", err)
	}
	span.Finish(ctx, logging.StatusSuccess,
		slog.String("repo_id", activeContext.Repository.ID),
		slog.String("task_id", activeContext.Task.ID),
		slog.Int("attempt", activeContext.Run.Attempt),
		slog.String("target_kind", string(activeContext.Target.Kind)),
	)
	return activeContext, nil
}

func checkCompletionBranch(ctx context.Context, git CompletionGit, target agent.ContextTarget) error {
	currentBranch, err := git.CurrentBranch(ctx, target.Path)
	if err != nil {
		return fmt.Errorf("inspect current Git branch: %w", err)
	}
	if currentBranch != target.Branch {
		return fmt.Errorf("current Git branch is %q, expected task branch %q", currentBranch, target.Branch)
	}
	return nil
}

func persistCompletion(
	ctx context.Context,
	paths state.Paths,
	store phaseexec.Store,
	logger *slog.Logger,
	activeContext agent.ActiveContext,
	opts CompleteOptions,
) error {
	span := logging.Start(ctx, logger, "agent completion persistence",
		slog.String("component", "workflow"),
		slog.String("operation", "agent_done"),
		slog.String("repo_id", activeContext.Repository.ID),
		slog.String("task_id", activeContext.Task.ID),
		slog.Int("attempt", activeContext.Run.Attempt),
	)
	runner := phaseexec.Runner{
		Paths:        paths,
		Store:        store,
		RepositoryID: activeContext.Run.Address.RepositoryID,
		TaskID:       activeContext.Run.Address.TaskID,
		Logger:       logger,
	}
	if _, err := runner.Commit(ctx, CompletionChange(activeContext.Run.Address, opts, time.Now().UTC())); err != nil {
		span.FinishError(ctx, err)
		return fmt.Errorf("record completion: %w", err)
	}
	span.Finish(ctx, logging.StatusSuccess)
	return nil
}
