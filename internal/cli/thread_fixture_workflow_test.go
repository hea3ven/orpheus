//go:build integration

package cli_test

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// scriptedAssessment replaces the terminal, leaving decision admission and the
// atomic save to the production controller. Subsequent prompts share its reader.
func scriptedAssessment(input io.Reader, prompt review.ManualStepPrompt) (review.ManualResult, error) {
	reader := input.(*bufio.Reader)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return review.ManualResult{}, nil
		}
		key := strings.TrimSpace(line)
		switch key {
		case "a", "c":
			handoff := prompt.Review.AgentHandoff != nil && prompt.Review.AgentHandoff.ManualStep == len(prompt.Review.Steps)-1
			if prompt.CheckFollowUp || (key == "c") != handoff {
				continue
			}
			if key == "c" {
				return threadAssessment(review.ManualContinue, review.ThreadEdits{}), nil
			}
			return threadAssessment(review.ManualApprove, review.ThreadEdits{}), nil
		case "b":
			return threadAssessment(review.ManualRequestChanges, review.ThreadEdits{}), nil
		case "q", "p":
			return review.ManualResult{}, nil
		}
	}
}

func threadAssessment(decision review.ManualDecision, edits review.ThreadEdits) review.ManualResult {
	return review.ManualResult{Submission: &review.ManualSubmission{Decision: decision, Threads: edits}}
}

func agentSubcommand(options cli.CommandOptions, args ...string) (string, error) {
	var out, stderr strings.Builder
	cmd := cli.NewRootCommandWithOptions(options)
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	if err != nil && stderr.Len() != 0 {
		return out.String(), fmt.Errorf("%w: %s", err, stderr.String())
	}
	return out.String(), err
}
