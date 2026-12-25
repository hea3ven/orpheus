package cli

import (
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/spf13/cobra"
)

func newTaskSyncCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "sync",
		Short: "Batch-reconcile published PRs and pending finalization across registered repositories",
		Long: "Batch-reconcile published PRs and pending finalization across all registered repositories.\n\n" +
			"task sync discovers tasks in external review or with pending finalization (including verified direct deliveries and closed-task worktree cleanup) and advances each through the same workflow controller as `task run`. " +
			"For open PRs, batch sync leaves conflict-free branches unchanged and updates only branches that require the configured conflict resolver. " +
			"Use `orpheus task run <task-id>` to reconcile a single task, merge the integration branch into a conflict-free open PR branch, or retry finalization for one task.",
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return runTaskSync(command, opts)
		},
	}
}

func runTaskSync(command *cobra.Command, opts *rootOptions) error {
	ctx := command.Context()
	logger := opts.log().With(
		slog.String("component", "cli"),
		slog.String("operation", "task_sync"),
	)
	span := logging.Start(ctx, logger, "task sync workflow",
		slog.String("component", "cli"),
		slog.String("operation", "task_sync"),
	)

	deps, err := opts.invocation(command)
	if err != nil {
		span.FinishError(ctx, err)
		return err
	}
	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		span.FinishError(ctx, err)
		return err
	}

	controller := newTaskWorkflowController(command, opts, deps, taskCtx, newPromptInput(command.InOrStdin(), deps.terminal))
	candidates, scanFailures := controller.DiscoverSyncCandidates(ctx)

	failures := make([]workflow.SyncFailure, 0, len(scanFailures))
	for _, failure := range scanFailures {
		failures = append(failures, failure)
		if err := renderTaskSyncFailure(command.ErrOrStderr(), failure); err != nil {
			span.FinishError(ctx, err)
			return err
		}
	}
	if len(candidates) == 0 && len(failures) == 0 {
		span.Finish(ctx, logging.StatusSuccess, slog.Int("candidate_count", 0), slog.Int("failure_count", 0))
		_, err := fmt.Fprintln(command.OutOrStdout(), "No published tasks awaiting sync across registered repositories.")
		return err
	}

	reporter := newProgressRenderer(command, deps.terminal, deps.noColor(), opts.log())
	for _, candidate := range candidates {
		failure, err := syncBatchCandidate(command, opts, candidate, reporter)
		if err != nil {
			span.FinishError(ctx, err)
			return err
		}
		if failure != nil {
			failures = append(failures, *failure)
		}
	}

	if len(failures) > 0 {
		err := taskSyncFailureError{failures: failures}
		span.FinishError(ctx, err, slog.Int("candidate_count", len(candidates)), slog.Int("failure_count", len(failures)))
		return err
	}
	span.Finish(ctx, logging.StatusSuccess, slog.Int("candidate_count", len(candidates)), slog.Int("failure_count", 0))
	return nil
}

func syncBatchCandidate(
	command *cobra.Command,
	opts *rootOptions,
	candidate workflow.SyncCandidate,
	reporter progress.Reporter,
) (*workflow.SyncFailure, error) {
	var result workflow.AdvanceResult
	advanceErr := withWorkflowController(command, opts, candidate.TaskID, func(controller workflow.Controller) error {
		controller.Reporter = reporter
		var err error
		result, err = controller.Advance(command.Context(), workflow.AdvanceOptions{
			TaskID:    candidate.TaskID,
			BatchSync: true,
		})
		return err
	})
	if advanceErr != nil {
		if result.Delivery != nil || result.Finalization != nil || result.ExternalReview != nil {
			if renderErr := renderTaskRunAdvanceResult(command, candidate.TaskID, result); renderErr != nil {
				return nil, renderErr
			}
		}
		failure := workflow.SyncFailure{
			Repository: candidate.Repository,
			TaskID:     candidate.TaskID,
			Operation:  "sync",
			Err:        advanceErr,
		}
		if err := renderTaskSyncFailure(command.ErrOrStderr(), failure); err != nil {
			return nil, err
		}
		return &failure, nil
	}
	if result.SyncSkipped {
		return nil, nil
	}
	return nil, renderTaskRunAdvanceResult(command, candidate.TaskID, result)
}

func renderTaskSyncFailure(output io.Writer, failure workflow.SyncFailure) error {
	taskID := strings.TrimSpace(failure.TaskID)
	if taskID == "" {
		_, err := fmt.Fprintf(output, "Error: repo %s: %s: %v\n", failure.Repository.ID, failure.Operation, failure.Err)
		return err
	}
	_, err := fmt.Fprintf(output, "Error: %s (%s): %s: %v\n", taskID, failure.Repository.ID, failure.Operation, failure.Err)
	return err
}

type taskSyncFailureError struct {
	failures []workflow.SyncFailure
}

func (e taskSyncFailureError) Error() string {
	return fmt.Sprintf("task sync failed for %d item(s)", len(e.failures))
}
