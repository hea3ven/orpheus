package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/spf13/cobra"
)

func newTaskShowReviewCommand(opts *rootOptions) *cobra.Command {
	var jsonOutput bool
	var workflowNumber, stepNumber string
	cmd := &cobra.Command{
		Use:   "review <task-id> [review-attempt] [finding-number]",
		Short: "Inspect review history, an attempt, a step, or a finding",
		Long: "Read retained review state without advancing the workflow. With only a task ID, show lists attempts across workflows. " +
			"Add an attempt number to inspect it, then a finding number or --step to read one finding or step occurrence. " +
			"Attempt numbers default to the current workflow; use --workflow to select an earlier one. Audit-only reports are available through --step.",
		Example: `  orpheus task show review op-123
  orpheus task show review op-123 2
  orpheus task show review op-123 2 --step 3
  orpheus task show review op-123 2 1 --workflow 1 --json`,
		RunE: func(command *cobra.Command, args []string) error {
			scope, err := parseReviewShowScope(args)
			if err != nil {
				return err
			}
			if err := scope.selectOptions(command, workflowNumber, stepNumber); err != nil {
				return err
			}
			return runTaskShowReview(command, opts, args[0], scope, jsonOutput)
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "write the selected review view as JSON")
	cmd.Flags().StringVar(&workflowNumber, "workflow", "", "select a workflow by its one-based number")
	cmd.Flags().StringVar(&stepNumber, "step", "", "select a recorded step occurrence by its one-based ID (requires a review attempt)")
	return cmd
}

type reviewShowScope struct {
	workflow      int
	reviewAttempt int
	stepNumber    int
	findingNumber int
}

func parseReviewShowScope(args []string) (reviewShowScope, error) {
	if len(args) < 1 || len(args) > 3 {
		return reviewShowScope{}, fmt.Errorf("accepts a task ID, optional positive review attempt, and optional positive finding number")
	}
	var scope reviewShowScope
	var err error
	if len(args) >= 2 {
		scope.reviewAttempt, err = positiveReviewShowNumber("review attempt", args[1])
		if err != nil {
			return reviewShowScope{}, err
		}
	}
	if len(args) == 3 {
		scope.findingNumber, err = positiveReviewShowNumber("finding number", args[2])
	}
	return scope, err
}

func (s *reviewShowScope) selectOptions(cmd *cobra.Command, workflowNumber, stepNumber string) error {
	if cmd.Flags().Changed("workflow") {
		n, err := positiveReviewShowNumber("--workflow", workflowNumber)
		if err != nil {
			return err
		}
		s.workflow = n
	}
	if !cmd.Flags().Changed("step") {
		return nil
	}
	if s.reviewAttempt == 0 || s.findingNumber != 0 {
		return fmt.Errorf("--step requires a review attempt and cannot be combined with a finding number")
	}
	var err error
	s.stepNumber, err = positiveReviewShowNumber("--step", stepNumber)
	return err
}

func positiveReviewShowNumber(label, raw string) (int, error) {
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", label, raw)
	}
	return value, nil
}

func runTaskShowReview(command *cobra.Command, opts *rootOptions, taskID string, scope reviewShowScope, jsonOutput bool) error {
	deps, err := opts.invocation(command)
	if err != nil {
		return err
	}
	resolved, err := resolveTaskContextWithScope(command, deps, "task show review", taskID, false)
	if err != nil {
		return err
	}
	repo := resolved.Resolved.Source.Repository
	state, err := deps.taskStateStore.Load(repo.ID, resolved.Resolved.TaskID)
	if err != nil {
		return fmt.Errorf("task show review %s: load local task-state for repo %s: %w", resolved.Resolved.TaskID, repo.ID, err)
	}
	opts.log().DebugContext(command.Context(), "loaded review state", slog.String("operation", "task_show_review"),
		slog.String("repo_id", repo.ID), slog.String("task_id", resolved.Resolved.TaskID), slog.Int("review_count", len(state.Reviews)))
	if jsonOutput {
		view, err := selectReviewRead(reviewReadIdentity{TaskID: resolved.Task.ID, RepositoryName: repo.Name}, state, scope)
		if err != nil {
			return err
		}
		return json.NewEncoder(command.OutOrStdout()).Encode(view)
	}
	return renderTaskShowReview(command.OutOrStdout(), repo.Name, resolved.Task, state, scope)
}

func renderReviewNextStep(output io.Writer, item task.Task, taskState taskstate.TaskState, review taskstate.ReviewAttempt) error {
	taskID := item.ID
	if taskState.Work != nil {
		view, err := workflow.InspectTask(item, taskState)
		if err != nil {
			return err
		}
		return renderWorkflowNext(output, view)
	}
	switch review.Status {
	case taskstate.ReviewStatusWaitingForAutomatedDecision:
		return renderReviewNextStepMessage(output, pausedAutomatedDecisionNextStep(taskID, review))
	case taskstate.ReviewStatusWaitingForManual:
		return renderReviewNextStepMessage(output, manualReviewNextStep(taskID, review))
	case taskstate.ReviewStatusBlocked:
		return renderReviewNextStepMessage(output, blockedReviewNextStep(taskID, taskState, review))
	case taskstate.ReviewStatusFailed, taskstate.ReviewStatusAborted:
		return renderReviewNextStepMessage(output, fmt.Sprintf("run `orpheus task run %s` when ready.", taskID))
	default:
		return nil
	}
}

func pausedAutomatedDecisionNextStep(taskID string, review taskstate.ReviewAttempt) string {
	return fmt.Sprintf(
		"automated blocker decision is paused; run `orpheus task run %s` to resume step %s.",
		taskID,
		formatReviewValue(review.Step),
	)
}

func manualReviewNextStep(taskID string, review taskstate.ReviewAttempt) string {
	return fmt.Sprintf("run `orpheus task run %s` to resume manual step %s.", taskID, formatReviewValue(review.Step))
}

func blockedReviewNextStep(taskID string, taskState taskstate.TaskState, review taskstate.ReviewAttempt) string {
	switch {
	case review.AutomatedBlockerDecisionInterrupted:
		return freshReviewNextStep(taskID, "automated blocker decisions were interrupted")
	case taskstate.HasUnkeptAutomatedBlockingFindingsInState(taskState, review):
		return freshReviewNextStep(taskID, "automated blockers need operator decisions")
	case review.AutonomousBudgetExhausted:
		return freshBudgetNextStep(taskID)
	case taskstate.ReviewHasOpenBlockersInState(taskState, review):
		return openBlockingFindingsNextStep(taskID, taskstate.HasFailedReviewFollowUpTargets(taskState, review))
	default:
		return fmt.Sprintf("run `orpheus task run %s` after targeted follow-up work completes.", taskID)
	}
}

func freshReviewNextStep(taskID, reason string) string {
	return fmt.Sprintf("%s; run `orpheus task run %s` to start a fresh review.", reason, taskID)
}

func freshBudgetNextStep(taskID string) string {
	return fmt.Sprintf("autonomous review attempts are exhausted; run `orpheus task run %s` to continue with a fresh budget.", taskID)
}

func openBlockingFindingsNextStep(taskID string, retry bool) string {
	if retry {
		return fmt.Sprintf("retry `orpheus task run %s` to address open blocking findings; it starts a fresh review after repair.", taskID)
	}
	return fmt.Sprintf("run `orpheus task run %s` to address open blocking findings; it starts a fresh review after repair.", taskID)
}

func renderReviewNextStepMessage(output io.Writer, message string) error {
	_, err := fmt.Fprintf(output, "\nNext step: %s\n", message)
	return err
}

func formatReviewValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "-"
	}
	return value
}
