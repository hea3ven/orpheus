package delivery

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// PullRequestContent is the generated title/body for a pull request.
type PullRequestContent struct {
	Title string
	Body  string
}

// PublicationOptions controls generated pull-request publication content.
type PublicationOptions struct {
	TitleTemplate        string
	IncludeReviewProcess bool
}

// ResolvePublicationOptions applies global and repository publication policy.
func ResolvePublicationOptions(paths state.Paths, repo task.Repository) (PublicationOptions, error) {
	reviewConfig, err := review.LoadConfig(paths)
	if err != nil {
		return PublicationOptions{}, err
	}
	return PublicationOptions{
		TitleTemplate:        repo.TitleTemplate,
		IncludeReviewProcess: reviewConfig.ResolveIncludePRReviewProcess(repo.IncludePRReviewProcess),
	}, nil
}

// BuildPublicationPullRequestContent derives the PR title from the workflow's
// publication subject. The commit body never supplies the PR description.
func BuildPublicationPullRequestContent(titleTemplate string, taskItem task.Task, authored *work.PublicationContent) (PullRequestContent, error) {
	if strings.TrimSpace(taskItem.ID) == "" {
		return PullRequestContent{}, errors.New("task id is required")
	}
	if authored == nil {
		return PullRequestContent{}, errors.New("publication content is required")
	}
	renderedTitle, err := publication.RenderTitle(titleTemplate, authored.CommitSubject, taskItem.ExternalRef)
	if err != nil {
		return PullRequestContent{}, err
	}
	title := singleLine(renderedTitle)
	if title == "" {
		return PullRequestContent{}, errors.New("publication commit subject is required")
	}
	if strings.TrimSpace(authored.PRDescription) == "" {
		return PullRequestContent{}, errors.New("PR description is required")
	}
	return PullRequestContent{Title: title, Body: authored.PRDescription}, nil
}

// BuildPublicationPullRequestContentFromState returns PR text from the
// workflow publication content plus any recorded review process.
func BuildPublicationPullRequestContentFromState(
	titleTemplate string,
	taskItem task.Task,
	state taskstate.TaskState,
) (PullRequestContent, error) {
	return BuildPublicationPullRequestContentFromStateWithOptions(PublicationOptions{
		TitleTemplate:        titleTemplate,
		IncludeReviewProcess: true,
	}, taskItem, state)
}

// BuildPublicationPullRequestContentFromStateWithOptions returns PR text from
// workflow publication content and optional review-process history.
func BuildPublicationPullRequestContentFromStateWithOptions(
	options PublicationOptions,
	taskItem task.Task,
	state taskstate.TaskState,
) (PullRequestContent, error) {
	if state.Work == nil || state.Work.ActiveWorkflow() == nil {
		return PullRequestContent{}, errors.New("workflow publication content is required")
	}
	content, err := BuildPublicationPullRequestContent(options.TitleTemplate, taskItem, state.Work.ActiveWorkflow().Publication)
	if err != nil {
		return PullRequestContent{}, err
	}
	if options.IncludeReviewProcess {
		content.Body = appendReviewProcess(content.Body, state)
	}
	return content, nil
}

func appendReviewProcess(body string, state taskstate.TaskState) string {
	if len(state.Reviews) == 0 {
		return body
	}

	var builder strings.Builder
	builder.WriteString(strings.TrimRight(body, "\n"))
	builder.WriteString("\n\n## Review process\n")
	for _, review := range state.Reviews {
		appendReviewAttempt(&builder, review, state.Runs)
	}
	return builder.String()
}

func appendReviewAttempt(builder *strings.Builder, review taskstate.ReviewAttempt, runs []taskstate.RunAttempt) {
	builder.WriteString("\n### Review attempt ")
	builder.WriteString(strconv.Itoa(review.Attempt))
	builder.WriteString(" — ")
	builder.WriteString(reviewProcessStatus(review.Status))
	builder.WriteString("\n\n")

	for i, step := range review.Steps {
		if h := review.AgentHandoff; h != nil && i == h.ManualStep {
			for _, skipped := range h.Skipped {
				fmt.Fprintf(builder, "- `%s`: skipped (not run: autonomous follow-up limit)\n", skipped.Name)
			}
		}
		fmt.Fprintf(builder, "- `%s`: %s", step.Name, reviewProcessStatus(taskstate.ReviewStatus(step.Outcome)))
		if step.Verdict != nil {
			fmt.Fprintf(builder, " (verdict: %s)", step.Verdict.Decision)
			if step.LimitDecision != nil {
				fmt.Fprintf(builder, " (limit route: %s)", step.LimitDecision.Route)
			}
		}
		builder.WriteByte('\n')
	}
	if review.AutonomousBudgetExhausted {
		builder.WriteString("- Autonomous follow-up limit reached.\n")
	}
	for _, run := range runs {
		if run.Address.Workflow == review.Address.Workflow && run.ReviewFollowUp != nil && run.ReviewFollowUp.ReviewAttempt == review.Attempt {
			outcome := string(run.Status)
			if run.Status == taskstate.RunStatusSucceeded && run.Completion == nil {
				outcome = "incomplete (no handoff recorded)"
			}
			fmt.Fprintf(builder, "- Follow-up implementation attempt %d: %s\n", run.Attempt, outcome)
		}
	}
}

func reviewProcessStatus(status taskstate.ReviewStatus) string {
	statusText := strings.TrimSpace(string(status))
	if statusText == "" {
		return "unknown"
	}
	return statusText
}

func singleLine(value string) string {
	fields := strings.Fields(strings.TrimSpace(value))
	if len(fields) == 0 {
		return ""
	}
	return strings.Join(fields, " ")
}
